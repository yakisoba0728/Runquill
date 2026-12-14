package app

import (
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"database/sql"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	panelCallbackPath    = "/auth/github/callback"
	panelSessionLifetime = 12 * time.Hour
	panelLoginLifetime   = 10 * time.Minute
	panelSecretLength    = 43
)

var errPanelUnauthorized = errors.New("panel sign-in required")

type panelOAuthConfig struct {
	origin, host, clientID, clientSecret string
	secure                               bool
	bootstrapID                          int64
	// auditRetention is how long audit events are kept; 0 keeps them forever.
	auditRetention time.Duration
	// github is the instance that signs people in; the zero value is github.com.
	github githubEndpoints
}

type panelIdentity struct {
	GitHubID   int64  `json:"github_id"`
	Login      string `json:"login"`
	Role       string `json:"role"`
	Scope      string `json:"-"`
	credential [32]byte
	expires    int64 // Unix time the session or token expires
}

// panelAccess keeps no table of pending sign-ins, so anonymous requests cannot
// crowd out other browsers. The state and PKCE verifier travel in a sealed
// cookie; only states of completed sign-ins are remembered until they expire.
type panelAccess struct {
	db    *sql.DB
	cfg   panelOAuthConfig
	oauth *http.Client
	login cipher.AEAD
	mu    sync.Mutex
	used  map[[32]byte]time.Time
	// streams ends long-lived responses when their access is revoked.
	streams panelStreams
	// failures refuses addresses that keep presenting sessions, tokens or
	// sign-in callbacks that fail.
	failures *authFailures
	// notify receives committed audit records for the audit alert kind; nil without notifications.
	notify *notifier
}

const panelAccessSchema = `
CREATE TABLE IF NOT EXISTS panel_users (
    github_id INTEGER PRIMARY KEY CHECK (github_id > 0),
    login TEXT NOT NULL DEFAULT '',
    role TEXT NOT NULL CHECK (role IN ('viewer','operator','admin')),
    disabled INTEGER NOT NULL DEFAULT 0 CHECK (disabled IN (0, 1))
);
CREATE TABLE IF NOT EXISTS panel_sessions (
    digest BLOB PRIMARY KEY,
    user_id INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS panel_sessions_expiry ON panel_sessions(expires_at);
CREATE TABLE IF NOT EXISTS panel_tokens (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    digest BLOB NOT NULL UNIQUE,
    user_id INTEGER NOT NULL,
    name TEXT NOT NULL,
    scope TEXT NOT NULL CHECK (scope IN ('fleet:read','hosts:write','jobs:write','audit:read')),
    expires_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS panel_tokens_user ON panel_tokens(user_id);
CREATE TABLE IF NOT EXISTS panel_audit (
    id INTEGER PRIMARY KEY,
    actor INTEGER NOT NULL,
    action TEXT NOT NULL,
    target TEXT NOT NULL,
    occurred_at INTEGER NOT NULL
);
`

// widenPanelTokenScopes rebuilds a panel_tokens table created before the
// jobs:write or audit:read scope, because SQLite cannot alter a CHECK
// constraint in place. An older release reads the rebuilt table unchanged and
// refuses audit:read tokens as an unknown scope.
func widenPanelTokenScopes(ctx context.Context, db *sql.DB) error {
	var definition string
	err := db.QueryRowContext(ctx, "SELECT sql FROM sqlite_master WHERE type = 'table' AND name = 'panel_tokens'").Scan(&definition)
	if errors.Is(err, sql.ErrNoRows) || err == nil && strings.Contains(definition, "'audit:read'") {
		return nil
	}
	if err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `
ALTER TABLE panel_tokens RENAME TO panel_tokens_old;
CREATE TABLE panel_tokens (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    digest BLOB NOT NULL UNIQUE,
    user_id INTEGER NOT NULL,
    name TEXT NOT NULL,
    scope TEXT NOT NULL CHECK (scope IN ('fleet:read','hosts:write','jobs:write','audit:read')),
    expires_at INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);
INSERT INTO panel_tokens (id, digest, user_id, name, scope, expires_at, created_at)
    SELECT id, digest, user_id, name, scope, expires_at, created_at FROM panel_tokens_old;
DROP TABLE panel_tokens_old;
CREATE INDEX IF NOT EXISTS panel_tokens_user ON panel_tokens(user_id);`); err != nil {
		return err
	}
	return tx.Commit()
}

func loadPanelOAuthConfig() (panelOAuthConfig, error) {
	cfg, err := parsePanelOAuthConfig(
		os.Getenv("RUNQUILL_PANEL_URL"), os.Getenv("RUNQUILL_PANEL_GITHUB_CLIENT_ID"),
		os.Getenv("RUNQUILL_PANEL_GITHUB_CLIENT_SECRET"), os.Getenv("RUNQUILL_PANEL_BOOTSTRAP_ID"),
	)
	if err != nil {
		return cfg, err
	}
	if cfg.github, err = githubEndpointsFromEnv(); err != nil {
		return cfg, err
	}
	cfg.auditRetention, err = parseAuditRetention(os.Getenv("RUNQUILL_AUDIT_RETENTION"))
	return cfg, err
}

const defaultAuditRetention = 365 * 24 * time.Hour

// parseAuditRetention reads RUNQUILL_AUDIT_RETENTION like the cleanup
// retentions: unset keeps 365 days, and 0 or off keeps every audit event.
func parseAuditRetention(raw string) (time.Duration, error) {
	if strings.TrimSpace(raw) == "" {
		return defaultAuditRetention, nil
	}
	return parseRetention("RUNQUILL_AUDIT_RETENTION", raw)
}

func describeAuditRetention(d time.Duration) string {
	if d == 0 {
		return "kept forever"
	}
	return "deleted after " + formatRetention(d)
}

func parsePanelOAuthConfig(origin, id, secret, bootstrap string) (panelOAuthConfig, error) {
	u, err := parsePanelURL(origin)
	if err != nil {
		return panelOAuthConfig{}, err
	}
	if id == "" || secret == "" {
		return panelOAuthConfig{}, errors.New("set RUNQUILL_PANEL_GITHUB_CLIENT_ID and RUNQUILL_PANEL_GITHUB_CLIENT_SECRET")
	}
	var bootstrapID int64
	if bootstrap != "" {
		bootstrapID, err = strconv.ParseInt(bootstrap, 10, 64)
		if err != nil || bootstrapID < 1 {
			return panelOAuthConfig{}, errors.New("RUNQUILL_PANEL_BOOTSTRAP_ID must be a positive GitHub user ID")
		}
	}
	return panelOAuthConfig{origin: u.String(), host: u.Host, clientID: id, clientSecret: secret,
		secure: u.Scheme == "https", bootstrapID: bootstrapID}, nil
}

func parsePanelURL(origin string) (*url.URL, error) {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || strings.ContainsAny(origin, "#$\\'\"") || (u.EscapedPath() != "" && u.EscapedPath() != "/") ||
		(u.Scheme != "https" && !(u.Scheme == "http" && isPanelLoopback(u.Hostname()))) {
		return nil, errors.New("set RUNQUILL_PANEL_URL to its HTTPS origin or an HTTP loopback origin")
	}
	if strings.HasSuffix(u.Host, ":") {
		return nil, errors.New("RUNQUILL_PANEL_URL has an invalid port")
	}
	if port := u.Port(); port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return nil, errors.New("RUNQUILL_PANEL_URL has an invalid port")
		}
		if u.Scheme == "https" && n == 443 || u.Scheme == "http" && n == 80 {
			u.Host = strings.TrimSuffix(u.Host, ":"+port)
		}
	}
	u.Host = strings.ToLower(u.Host)
	u.Path, u.RawPath = "", ""
	return u, nil
}

func (cfg panelOAuthConfig) callbackURL() string {
	return cfg.origin + panelCallbackPath
}

func isPanelLoopback(host string) bool {
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

func newPanelAccess(ctx context.Context, db *sql.DB, cfg panelOAuthConfig) (*panelAccess, error) {
	if err := widenPanelTokenScopes(ctx, db); err != nil {
		return nil, err
	}
	if _, err := db.ExecContext(ctx, panelAccessSchema); err != nil {
		return nil, err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	var empty bool
	if err := tx.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM panel_users)").Scan(&empty); err != nil {
		return nil, err
	}
	if empty {
		if cfg.bootstrapID == 0 {
			return nil, errors.New("set RUNQUILL_PANEL_BOOTSTRAP_ID to the numeric GitHub ID of the first administrator")
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO panel_users(github_id, role) VALUES (?, 'admin')", cfg.bootstrapID); err != nil {
			return nil, err
		}
		if err := auditPanel(ctx, tx, cfg.bootstrapID, "user.bootstrap", strconv.FormatInt(cfg.bootstrapID, 10)); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	// A key made at startup only invalidates sign-ins in progress on restart.
	var key [32]byte
	rand.Read(key[:])
	block, err := aes.NewCipher(key[:])
	if err != nil {
		return nil, err
	}
	login, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	return &panelAccess{db: db, cfg: cfg, login: login, used: make(map[[32]byte]time.Time), failures: newAuthFailures("panel"), oauth: &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}, nil
}

func panelSecret() string {
	var key [32]byte
	rand.Read(key[:])
	return base64.RawURLEncoding.EncodeToString(key[:])
}

func panelDigest(key string) [32]byte {
	return sha256.Sum256([]byte(key))
}

func (a *panelAccess) cookieName(suffix string) string {
	name := "rq_" + suffix
	if a.cfg.secure {
		return "__Host-" + name
	}
	return name
}

func (a *panelAccess) setCookie(w http.ResponseWriter, suffix, value string, seconds int) {
	http.SetCookie(w, &http.Cookie{Name: a.cookieName(suffix), Value: value, Path: "/",
		Secure: a.cfg.secure, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: seconds})
}

const panelLoginLabel = "runquill panel sign-in v1"

// sealLogin encrypts the state, PKCE verifier and expiry for the rq_oauth
// cookie, so the browser can neither read the verifier nor alter the state.
func (a *panelAccess) sealLogin(state, verifier string, expires time.Time) string {
	plain := binary.BigEndian.AppendUint64(nil, uint64(expires.Unix()))
	plain = append(append(plain, state...), verifier...)
	nonce := make([]byte, a.login.NonceSize(), a.login.NonceSize()+len(plain)+a.login.Overhead())
	rand.Read(nonce)
	return base64.RawURLEncoding.EncodeToString(a.login.Seal(nonce, nonce, plain, []byte(panelLoginLabel)))
}

func (a *panelAccess) openLogin(value string, now time.Time) (state, verifier string, ok bool) {
	sealed, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil || len(sealed) < a.login.NonceSize() {
		return "", "", false
	}
	n := a.login.NonceSize()
	plain, err := a.login.Open(nil, sealed[:n], sealed[n:], []byte(panelLoginLabel))
	if err != nil || len(plain) != 8+2*panelSecretLength ||
		!time.Unix(int64(binary.BigEndian.Uint64(plain)), 0).After(now) {
		return "", "", false
	}
	return string(plain[8 : 8+panelSecretLength]), string(plain[8+panelSecretLength:]), true
}

// spent reports whether a completed sign-in already used state. Only enrolled
// accounts that finished a sign-in add entries, and they expire with the cookie.
func (a *panelAccess) spent(state string, now time.Time) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	for key, expires := range a.used {
		if !expires.After(now) {
			delete(a.used, key)
		}
	}
	_, ok := a.used[panelDigest(state)]
	return ok
}

func (a *panelAccess) spend(state string, now time.Time) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.used[panelDigest(state)] = now.Add(panelLoginLifetime)
}

func (a *panelAccess) githubLogin(w http.ResponseWriter, r *http.Request) {
	state, verifier := panelSecret(), panelSecret()
	a.setCookie(w, "oauth", a.sealLogin(state, verifier, time.Now().Add(panelLoginLifetime)), int(panelLoginLifetime.Seconds()))
	challenge := panelDigest(verifier)
	query := url.Values{"client_id": {a.cfg.clientID}, "redirect_uri": {a.cfg.callbackURL()},
		"state": {state}, "code_challenge": {base64.RawURLEncoding.EncodeToString(challenge[:])},
		"code_challenge_method": {"S256"}, "allow_signup": {"false"}}
	http.Redirect(w, r, a.cfg.github.webURL()+"/login/oauth/authorize?"+query.Encode(), http.StatusFound)
}

func (a *panelAccess) githubCallback(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	now := time.Now()
	state, code := r.URL.Query().Get("state"), r.URL.Query().Get("code")
	cookie, err := r.Cookie(a.cookieName("oauth"))
	a.setCookie(w, "oauth", "", -1)
	// A failed state check counts toward the address's limit on the panel API.
	// The check is cheap and the answer is the same redirect, so a callback
	// is never refused: a sign-in in progress always finishes.
	if err != nil || len(state) != panelSecretLength {
		a.failures.fail(r, [32]byte{})
		signInFailed(w, r, "expired")
		return
	}
	sealed, verifier, ok := a.openLogin(cookie.Value, now)
	if !ok || subtle.ConstantTimeCompare([]byte(sealed), []byte(state)) != 1 {
		a.failures.fail(r, [32]byte{})
		signInFailed(w, r, "expired")
		return
	}
	if a.spent(state, now) || code == "" || len(code) > 512 {
		signInFailed(w, r, "cancelled")
		return
	}
	var user panelIdentity
	if err := a.exchangeGitHubIdentity(ctx, code, verifier, &user); err != nil {
		signInFailed(w, r, "github")
		return
	}
	key, err := a.startSession(ctx, user)
	if errors.Is(err, sql.ErrNoRows) {
		signInFailed(w, r, "not_enrolled")
		return
	}
	if err != nil {
		signInFailed(w, r, "unavailable")
		return
	}
	a.spend(state, now)
	a.failures.trust(panelDigest(key))
	a.setCookie(w, "session", key, int(panelSessionLifetime.Seconds()))
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

// signInFailed returns the browser to the panel with a fixed reason code, which
// the sign-in screen shows translated; nothing from the request is reflected.
func signInFailed(w http.ResponseWriter, r *http.Request, code string) {
	http.Redirect(w, r, "/?signin="+code, http.StatusSeeOther)
}

func (a *panelAccess) exchangeGitHubIdentity(ctx context.Context, code, verifier string, user *panelIdentity) error {
	form := url.Values{"client_id": {a.cfg.clientID}, "client_secret": {a.cfg.clientSecret},
		"code": {code}, "code_verifier": {verifier}, "redirect_uri": {a.cfg.callbackURL()}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.cfg.github.webURL()+"/login/oauth/access_token", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	var token struct {
		Access string `json:"access_token"`
	}
	if err := a.readGitHub(req, &token); err != nil {
		return err
	}
	if token.Access == "" {
		return errors.New("GitHub returned no access token")
	}

	req, err = http.NewRequestWithContext(ctx, http.MethodGet, a.cfg.github.apiURL()+"/user", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token.Access)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2026-03-10")
	var reply struct {
		ID    int64  `json:"id"`
		Login string `json:"login"`
	}
	if err := a.readGitHub(req, &reply); err != nil {
		return err
	}
	if reply.ID <= 0 || reply.Login == "" || len(reply.Login) > 100 {
		return errors.New("GitHub returned an invalid identity")
	}
	user.GitHubID, user.Login = reply.ID, reply.Login
	return nil
}

func (a *panelAccess) readGitHub(req *http.Request, value any) error {
	resp, err := a.oauth.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GitHub answered HTTP %d", resp.StatusCode)
	}
	return json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(value)
}

func (a *panelAccess) startSession(ctx context.Context, user panelIdentity) (string, error) {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var role string
	err = tx.QueryRowContext(ctx, `UPDATE panel_users SET login = ?
        WHERE github_id = ? AND disabled = 0 RETURNING role`, user.Login, user.GitHubID).Scan(&role)
	if err != nil {
		return "", err
	}
	key := panelSecret()
	digest := panelDigest(key)
	now := time.Now()
	if _, err := tx.ExecContext(ctx, "DELETE FROM panel_sessions WHERE expires_at <= ?", now.Unix()); err != nil {
		return "", err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO panel_sessions(digest,user_id,expires_at) VALUES(?,?,?)",
		digest[:], user.GitHubID, now.Add(panelSessionLifetime).Unix()); err != nil {
		return "", err
	}
	if err := auditPanel(ctx, tx, user.GitHubID, "session.login", ""); err != nil {
		return "", err
	}
	return key, tx.Commit()
}

// panelCredential reads the credential a request presents. Only a Bearer
// header is a token. Another scheme, such as Basic auth added by a proxy in
// front of the panel, leaves the session cookie in charge. presented is false
// when the request carries neither; digest is zero when the credential is
// malformed.
func (a *panelAccess) panelCredential(r *http.Request) (digest [32]byte, token, presented bool) {
	scheme, credentials, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	if strings.EqualFold(scheme, "Bearer") {
		if key, ok := strings.CutPrefix(credentials, "rqk_"); ok && len(key) == 43 {
			digest = panelDigest(key)
		}
		return digest, true, true
	}
	cookie, err := r.Cookie(a.cookieName("session"))
	if err != nil {
		return digest, false, false
	}
	if len(cookie.Value) == 43 {
		digest = panelDigest(cookie.Value)
	}
	return digest, false, true
}

func (a *panelAccess) identify(r *http.Request) (panelIdentity, error) {
	var identity panelIdentity
	now := time.Now().Unix()
	digest, token, _ := a.panelCredential(r)
	if digest == ([32]byte{}) {
		return identity, errPanelUnauthorized
	}
	identity.credential = digest
	var err error
	if token {
		err = a.db.QueryRowContext(r.Context(), `SELECT github_id, login, role, scope, expires_at
            FROM panel_tokens JOIN panel_users ON user_id = github_id
            WHERE digest = ? AND expires_at > ? AND disabled = 0`, digest[:], now).
			Scan(&identity.GitHubID, &identity.Login, &identity.Role, &identity.Scope, &identity.expires)
	} else {
		err = a.db.QueryRowContext(r.Context(), `SELECT github_id,login,role,expires_at
            FROM panel_sessions JOIN panel_users ON user_id = github_id
            WHERE digest = ? AND expires_at > ? AND disabled = 0`, digest[:], now).
			Scan(&identity.GitHubID, &identity.Login, &identity.Role, &identity.expires)
	}
	if errors.Is(err, sql.ErrNoRows) {
		return identity, errPanelUnauthorized
	}
	return identity, err
}

// panelPruneInterval spaces the deletion of expired sessions and API tokens,
// which otherwise stay in the queue database and its backups.
const panelPruneInterval = time.Hour

// pruneExpired deletes sessions and API tokens that expired before now, and
// audit events older than the retention. Signing in also deletes expired
// sessions, but a quiet panel may not see one for weeks.
func (a *panelAccess) pruneExpired(ctx context.Context, now time.Time) error {
	if _, err := a.db.ExecContext(ctx, "DELETE FROM panel_sessions WHERE expires_at <= ?", now.Unix()); err != nil {
		return err
	}
	if _, err := a.db.ExecContext(ctx, "DELETE FROM panel_tokens WHERE expires_at <= ?", now.Unix()); err != nil {
		return err
	}
	pruned, err := a.pruneAudit(ctx, now)
	if pruned > 0 {
		slog.Info("pruned panel audit events", "count", pruned, "retention", formatRetention(a.cfg.auditRetention))
	}
	return err
}

// panelAuditPruneBatch bounds each delete, so a large backlog never holds the
// queue's write lock for long.
const panelAuditPruneBatch = 1000

// pruneAudit deletes audit events that occurred before now minus the retention.
func (a *panelAccess) pruneAudit(ctx context.Context, now time.Time) (int64, error) {
	if a.cfg.auditRetention <= 0 {
		return 0, nil
	}
	cutoff := now.Add(-a.cfg.auditRetention).Unix()
	var pruned int64
	for {
		result, err := a.db.ExecContext(ctx, `DELETE FROM panel_audit WHERE id IN (
            SELECT id FROM panel_audit WHERE occurred_at < ? ORDER BY id LIMIT ?)`, cutoff, panelAuditPruneBatch)
		if err != nil {
			return pruned, err
		}
		n, err := result.RowsAffected()
		pruned += n
		if err != nil || n < panelAuditPruneBatch {
			return pruned, err
		}
	}
}

// runPrune prunes expired credentials now and then every interval until ctx ends.
func (a *panelAccess) runPrune(ctx context.Context, interval time.Duration) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := a.pruneExpired(ctx, time.Now()); err != nil && ctx.Err() == nil {
			slog.Warn("prune expired panel sessions, tokens and audit events", "error", err)
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			return
		}
	}
}

func auditPanel(ctx context.Context, tx *sql.Tx, actor int64, action, target string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO panel_audit(actor,action,target,occurred_at) VALUES (?,?,?,?)`,
		actor, action, target, time.Now().Unix())
	return err
}
