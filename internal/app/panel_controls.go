package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
)

type panelAction func(http.ResponseWriter, *http.Request, panelIdentity)

func (a *panelAccess) require(scope string, action panelAction) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// A request without a credential costs no lookup and is never counted.
		// One whose address keeps failing is refused before the lookup, unless
		// its credential passed recently (see authFailures).
		digest, token, presented := a.panelCredential(r)
		if presented {
			if wait, refused := a.failures.refused(r, digest); refused {
				tooManyFailures(w, wait)
				http.Error(w, "Too many failed sign-ins from this address. Try again later.", http.StatusTooManyRequests)
				return
			}
		}
		user, err := a.identify(r)
		if errors.Is(err, errPanelUnauthorized) {
			if presented {
				a.failures.fail(r, digest)
			}
			if presented && !token {
				// Drop the dead cookie, so the browser stops presenting it.
				a.setCookie(w, "session", "", -1)
			}
			http.Error(w, "Sign in to Runquill.", http.StatusUnauthorized)
			return
		}
		if err != nil {
			http.Error(w, "Could not check panel access.", http.StatusServiceUnavailable)
			return
		}
		a.failures.trust(digest)
		if !panelPermission(user, scope) {
			http.Error(w, "You do not have access to this operation.", http.StatusForbidden)
			return
		}
		if user.Scope == "" && r.Method != http.MethodGet && r.Method != http.MethodHead &&
			r.Header.Get("Origin") != a.cfg.origin {
			http.Error(w, "The request must come from the panel origin.", http.StatusForbidden)
			return
		}
		action(w, r, user)
	}
}

func panelPermission(user panelIdentity, required string) bool {
	if user.Scope != "" && user.Scope != required {
		return false
	}
	switch required {
	case "fleet:read", "browser":
		return true
	case "hosts:write", "jobs:write":
		return user.Role == "operator" || user.Role == "admin"
	case "operator":
		// Operator routes, such as acknowledging an incident, take a session:
		// a token carries one scope and never matches this one.
		return user.Role == "operator" || user.Role == "admin"
	case "admin", "audit:read":
		// audit:read is the one administrator route a token may reach: reading the audit log.
		return user.Role == "admin"
	default:
		return false
	}
}

func (a *panelAccess) register(mux *http.ServeMux, panel *panelState) {
	mux.HandleFunc("GET /auth/github", a.githubLogin)
	mux.HandleFunc("GET "+panelCallbackPath, a.githubCallback)
	mux.HandleFunc("GET /api/me", a.require("browser", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		panelJSON(w, http.StatusOK, user)
	}))
	mux.HandleFunc("POST /api/logout", a.require("browser", a.logout))
	mux.HandleFunc("POST /api/logout/others", a.require("browser", a.logoutOthers))
	mux.HandleFunc("GET /api/team", a.require("admin", a.team))
	mux.HandleFunc("POST /api/team", a.require("admin", a.addTeamMember))
	mux.HandleFunc("PUT /api/team/{id}", a.require("admin", a.setTeamUser))
	mux.HandleFunc("GET /api/tokens", a.require("browser", a.tokens))
	mux.HandleFunc("POST /api/tokens", a.require("browser", a.createToken))
	mux.HandleFunc("DELETE /api/tokens/{id}", a.require("browser", a.revokeToken))
	// An admin session passes as well; an audit:read token reaches no other route.
	mux.HandleFunc("GET /api/audit", a.require("audit:read", a.audit))
	mux.HandleFunc("POST /api/backup", a.require("admin", a.downloadBackup))
	mux.HandleFunc("POST /api/diagnose", a.require("admin", panelDiagnose))
	if panel.operations != nil {
		mux.HandleFunc("POST /api/hosts/{name}/enrollment", a.require("admin", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
			a.createWorkerEnrollment(w, r, user, panel.operations)
		}))
		registerWorkerCredentialRoutes(mux, a, panel.operations)
		mux.HandleFunc("GET /api/settings", a.require("admin", panel.operationSettings))
		mux.HandleFunc("PUT /api/settings", a.require("admin", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
			a.saveOperationSettings(w, r, user, panel)
		}))
		mux.HandleFunc("DELETE /api/runners/{name}/kept", a.require("admin", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
			a.removeKeptRunner(w, r, user, panel)
		}))
	}
	mux.HandleFunc("GET /api/jobs", a.require("fleet:read", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		panel.jobHistory(w, r, a.db, user.Scope != "")
	}))
	mux.HandleFunc("GET /api/jobs/{id}", a.require("fleet:read", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		panel.jobDetail(w, r, a.db, user.Scope != "")
	}))
	mux.HandleFunc("POST /api/jobs/{id}/cancel", a.require("jobs:write", a.cancelJob))
	mux.HandleFunc("POST /api/jobs/{id}/retry", a.require("jobs:write", a.retryJob))
	mux.HandleFunc("POST /api/hosts/cordon", a.require("hosts:write", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.cordon(w, r, user, panel)
	}))
	mux.HandleFunc("GET /api/hosts/resources", a.require("fleet:read", func(w http.ResponseWriter, r *http.Request, _ panelIdentity) {
		panel.hostResources(w, r, a.db)
	}))
	mux.HandleFunc("GET /snapshot", a.require("fleet:read", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		panel.mu.RLock()
		snapshot := panel.snapshot
		panel.mu.RUnlock()
		if user.Scope != "" {
			snapshot = classifiedSnapshot(snapshot)
		}
		panelJSON(w, http.StatusOK, snapshot)
	}))
	registerEventRoutes(mux, a, panel)
	registerUsageRoutes(mux, a, panel.usagePools, panel.usageCost, panel.operations)
	registerMetricRoutes(mux, a, panel)
	registerMigrateRoutes(mux, a, migrateDeps{})
	registerRunnerLogRoutes(mux, a, panel)
	registerBackupRoutes(mux, a)
	registerMCPRoutes(mux, a, panel)
	registerIncidentRoutes(mux, a, panel)
	registerNotifyRoutes(mux, a, panel)
	registerAlertRoutes(mux, a, panel)
	registerSilenceRoutes(mux, a, panel)
}

func panelJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(value)
}

func decodePanelJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	return decodePanelJSONLimit(w, r, target, 8<<10)
}

func decodePanelJSONLimit(w http.ResponseWriter, r *http.Request, target any, limit int64) bool {
	contentType, _, _ := strings.Cut(r.Header.Get("Content-Type"), ";")
	if contentType != "application/json" {
		http.Error(w, "Send application/json.", http.StatusUnsupportedMediaType)
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, limit))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil || !errors.Is(decoder.Decode(new(any)), io.EOF) {
		http.Error(w, "Invalid JSON request.", http.StatusBadRequest)
		return false
	}
	return true
}

func (a *panelAccess) logout(w http.ResponseWriter, r *http.Request, _ panelIdentity) {
	cookie, err := r.Cookie(a.cookieName("session"))
	if err != nil {
		http.Error(w, "Sign in to Runquill.", http.StatusUnauthorized)
		return
	}
	// Signing out never depends on the role: a member demoted, or signed out in
	// another tab, while this request ran still loses this session and cookie.
	a.setCookie(w, "session", "", -1)
	digest := panelDigest(cookie.Value)
	if err := a.endSession(r.Context(), digest); err != nil {
		http.Error(w, "Could not end the session.", http.StatusServiceUnavailable)
		return
	}
	a.streams.endCredential(digest)
	w.WriteHeader(http.StatusNoContent)
}

// endSession deletes the session with digest and audits it only when it still existed.
func (a *panelAccess) endSession(ctx context.Context, digest [32]byte) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var owner int64
	err = tx.QueryRowContext(ctx, "DELETE FROM panel_sessions WHERE digest = ? RETURNING user_id", digest[:]).Scan(&owner)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if err := auditPanel(ctx, tx, owner, "session.logout", ""); err != nil {
		return err
	}
	return tx.Commit()
}

// logoutOthers ends every other session of the signed-in member and keeps this one.
func (a *panelAccess) logoutOthers(w http.ResponseWriter, r *http.Request, user panelIdentity) {
	if err := a.change(r.Context(), user, "session.logout_others", "", func(tx *sql.Tx) error {
		_, err := tx.ExecContext(r.Context(), "DELETE FROM panel_sessions WHERE user_id = ? AND digest != ?",
			user.GitHubID, user.credential[:])
		return err
	}); err != nil {
		if !panelPermissionsChanged(w, err) {
			http.Error(w, "Could not end the other sessions.", http.StatusServiceUnavailable)
		}
		return
	}
	a.streams.end(func(stream *panelStream) bool {
		return stream.user == user.GitHubID && !stream.token && stream.credential != user.credential
	})
	w.WriteHeader(http.StatusNoContent)
}

// dropOutOfScopeTokens deletes a member's API tokens whose scope the role no
// longer permits, so a later promotion does not bring them back.
func dropOutOfScopeTokens(ctx context.Context, tx *sql.Tx, id int64, role string) error {
	for _, scope := range panelTokenScopes {
		if panelPermission(panelIdentity{Role: role}, scope) {
			continue
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM panel_tokens WHERE user_id = ? AND scope = ?", id, scope); err != nil {
			return err
		}
	}
	return nil
}

type panelMember struct {
	panelIdentity
	Disabled bool `json:"disabled"`
}

const panelTeamPageSize = 100

func (a *panelAccess) team(w http.ResponseWriter, r *http.Request, user panelIdentity) {
	var after int64
	if cursor := r.URL.Query().Get("after"); cursor != "" {
		var err error
		after, err = strconv.ParseInt(cursor, 10, 64)
		if err != nil || after < 0 {
			http.Error(w, "Use a non-negative GitHub account ID for after.", http.StatusBadRequest)
			return
		}
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT github_id, login, role, disabled
        FROM panel_users WHERE github_id > ? ORDER BY github_id LIMIT ?`, after, panelTeamPageSize)
	if err != nil {
		http.Error(w, "Could not read team members.", http.StatusServiceUnavailable)
		return
	}
	defer rows.Close()
	members := make([]panelMember, 0)
	for rows.Next() {
		var m panelMember
		if err := rows.Scan(&m.GitHubID, &m.Login, &m.Role, &m.Disabled); err != nil {
			http.Error(w, "Could not read team members.", http.StatusServiceUnavailable)
			return
		}
		members = append(members, m)
	}
	if rows.Err() != nil {
		http.Error(w, "Could not read team members.", http.StatusServiceUnavailable)
		return
	}
	panelJSON(w, http.StatusOK, members)
}

var errLastPanelAdmin = errors.New("At least one active administrator is required.")

func (a *panelAccess) setTeamUser(w http.ResponseWriter, r *http.Request, user panelIdentity) {
	rawID := r.PathValue("id")
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "Use a positive GitHub account ID.", http.StatusBadRequest)
		return
	}
	var change struct {
		Role     string `json:"role"`
		Disabled bool   `json:"disabled"`
	}
	if !decodePanelJSON(w, r, &change) {
		return
	}
	switch change.Role {
	case "viewer", "operator", "admin":
	default:
		http.Error(w, "Choose viewer, operator, or admin.", http.StatusBadRequest)
		return
	}

	ctx := r.Context()
	action := "user.set." + change.Role
	if change.Disabled {
		action = "user.disable"
	}
	err = a.change(ctx, user, action, strconv.FormatInt(id, 10), func(tx *sql.Tx) error {
		if change.Disabled || change.Role != "admin" {
			var isLastAdmin bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS (
                SELECT 1 FROM panel_users WHERE github_id = ? AND role = 'admin' AND disabled = 0
                AND NOT EXISTS (SELECT 1 FROM panel_users WHERE github_id != ? AND role = 'admin' AND disabled = 0)
            )`, id, id).Scan(&isLastAdmin)
			if err != nil {
				return err
			}
			if isLastAdmin {
				return errLastPanelAdmin
			}
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO panel_users(github_id,role,disabled)
            VALUES (?,?,?) ON CONFLICT(github_id) DO UPDATE SET role=excluded.role, disabled=excluded.disabled`,
			id, change.Role, change.Disabled); err != nil {
			return err
		}
		if err := dropOutOfScopeTokens(ctx, tx, id, change.Role); err != nil {
			return err
		}
		if change.Disabled {
			if _, err := tx.ExecContext(ctx, "DELETE FROM panel_sessions WHERE user_id = ?", id); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, "DELETE FROM panel_tokens WHERE user_id = ?", id); err != nil {
				return err
			}
		}
		return nil
	})
	if errors.Is(err, errLastPanelAdmin) {
		http.Error(w, err.Error(), http.StatusConflict)
		return
	}
	if err != nil {
		if !panelPermissionsChanged(w, err) {
			http.Error(w, "Could not update the team member.", http.StatusServiceUnavailable)
		}
		return
	}
	a.streams.endMember(id)
	w.WriteHeader(http.StatusNoContent)
}

type panelToken struct {
	ID        int64  `json:"id"`
	UserID    int64  `json:"user_id"`
	Name      string `json:"name"`
	Scope     string `json:"scope"`
	ExpiresAt int64  `json:"expires_at"`
}

// panelTokenLimit caps the unexpired API tokens one member may hold.
const panelTokenLimit = 50

// tokens pages newest first by ID: pass the last ID as before for the next page.
func (a *panelAccess) tokens(w http.ResponseWriter, r *http.Request, user panelIdentity) {
	query := r.URL.Query()
	limit, before, valid := 100, int64(math.MaxInt64), true
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		valid = err == nil && n > 0
		limit = min(n, 100)
	}
	if raw := query.Get("before"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		valid = valid && err == nil && n > 0
		before = n
	}
	if !valid {
		http.Error(w, "Use a positive limit and before.", http.StatusBadRequest)
		return
	}
	rows, err := a.db.QueryContext(r.Context(), `SELECT id,user_id,name,scope,expires_at FROM panel_tokens
        WHERE (user_id = ? OR ?) AND expires_at > ? AND id < ? ORDER BY id DESC LIMIT ?`,
		user.GitHubID, user.Role == "admin", time.Now().Unix(), before, limit)
	if err != nil {
		http.Error(w, "Could not read API tokens.", http.StatusServiceUnavailable)
		return
	}
	defer rows.Close()
	tokens := make([]panelToken, 0)
	for rows.Next() {
		var token panelToken
		if err := rows.Scan(&token.ID, &token.UserID, &token.Name, &token.Scope, &token.ExpiresAt); err != nil {
			http.Error(w, "Could not read API tokens.", http.StatusServiceUnavailable)
			return
		}
		tokens = append(tokens, token)
	}
	if rows.Err() != nil {
		http.Error(w, "Could not read API tokens.", http.StatusServiceUnavailable)
		return
	}
	panelJSON(w, http.StatusOK, tokens)
}

func (a *panelAccess) createToken(w http.ResponseWriter, r *http.Request, user panelIdentity) {
	var input struct {
		Name  string `json:"name"`
		Scope string `json:"scope"`
		Days  int    `json:"days"`
	}
	if !decodePanelJSON(w, r, &input) {
		return
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 80 || input.Days < 1 || input.Days > 90 {
		http.Error(w, "Use a token name and an expiry between 1 and 90 days.", http.StatusBadRequest)
		return
	}
	if !slices.Contains(panelTokenScopes, input.Scope) || !panelPermission(user, input.Scope) {
		http.Error(w, "Choose a token scope that your role permits.", http.StatusForbidden)
		return
	}
	ctx := r.Context()
	key := panelSecret()
	digest := panelDigest(key)
	now := time.Now()
	token := panelToken{UserID: user.GitHubID, Name: input.Name, Scope: input.Scope,
		ExpiresAt: now.Add(time.Duration(input.Days) * 24 * time.Hour).Unix()}
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		http.Error(w, "Could not create the token.", http.StatusServiceUnavailable)
		return
	}
	defer tx.Rollback()
	if err := verifyPanelActor(ctx, tx, user); err != nil {
		http.Error(w, "Your panel permissions changed. Reload and try again.", http.StatusForbidden)
		return
	}
	var held int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM panel_tokens WHERE user_id = ? AND expires_at > ?",
		user.GitHubID, now.Unix()).Scan(&held); err != nil {
		http.Error(w, "Could not create the token.", http.StatusServiceUnavailable)
		return
	}
	if held >= panelTokenLimit {
		http.Error(w, fmt.Sprintf("You already have %d active API tokens. Revoke one before creating another.", panelTokenLimit), http.StatusConflict)
		return
	}
	err = tx.QueryRowContext(ctx, `INSERT INTO panel_tokens (digest,user_id,name,scope,expires_at,created_at)
        VALUES (?,?,?,?,?,?) RETURNING id`, digest[:], token.UserID, token.Name, token.Scope, token.ExpiresAt, now.Unix()).Scan(&token.ID)
	if err == nil {
		err = auditPanel(ctx, tx, user.GitHubID, "token.create", strconv.FormatInt(token.ID, 10))
	}
	if err == nil {
		err = tx.Commit()
	}
	if err != nil {
		http.Error(w, "Could not create the token.", http.StatusServiceUnavailable)
		return
	}
	a.notify.audited(user.Login, "token.create", strconv.FormatInt(token.ID, 10))
	a.failures.trust(digest)
	panelJSON(w, http.StatusCreated, struct {
		panelToken
		Secret string `json:"secret"`
	}{token, "rqk_" + key})
}

func (a *panelAccess) revokeToken(w http.ResponseWriter, r *http.Request, user panelIdentity) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id < 1 {
		http.NotFound(w, r)
		return
	}
	ctx := r.Context()
	var digest []byte
	err = a.change(ctx, user, "token.revoke", strconv.FormatInt(id, 10), func(tx *sql.Tx) error {
		return tx.QueryRowContext(ctx, `DELETE FROM panel_tokens WHERE id = ? AND (user_id = ? OR ?) RETURNING digest`,
			id, user.GitHubID, user.Role == "admin").Scan(&digest)
	})
	if errors.Is(err, sql.ErrNoRows) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		if !panelPermissionsChanged(w, err) {
			http.Error(w, "Could not revoke the token.", http.StatusServiceUnavailable)
		}
		return
	}
	var credential [32]byte
	copy(credential[:], digest)
	a.streams.endCredential(credential)
	w.WriteHeader(http.StatusNoContent)
}

type panelAuditEvent struct {
	ID         int64  `json:"id"`
	Actor      int64  `json:"actor"`
	ActorLogin string `json:"actor_login,omitempty"`
	Action     string `json:"action"`
	Target     string `json:"target"`
	OccurredAt int64  `json:"occurred_at"`
}

// audit pages newest first by ID. action matches exactly, or as a prefix when
// it ends with a dot ("user."); actor is a numeric GitHub ID or a login.
func (a *panelAccess) audit(w http.ResponseWriter, r *http.Request, user panelIdentity) {
	query := r.URL.Query()
	limit, before := 50, int64(math.MaxInt64)
	action, actor := strings.TrimSpace(query.Get("action")), strings.TrimPrefix(strings.TrimSpace(query.Get("actor")), "@")
	valid := len(action) <= 64 && len(actor) <= 100
	if raw := query.Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		valid = valid && err == nil && n > 0
		limit = min(n, 200)
	}
	if raw := query.Get("before"); raw != "" {
		n, err := strconv.ParseInt(raw, 10, 64)
		valid = valid && err == nil && n > 0
		before = n
	}
	if !valid {
		http.Error(w, "Use a valid audit filter and page.", http.StatusBadRequest)
		return
	}
	actorID, err := strconv.ParseInt(actor, 10, 64)
	if err != nil {
		actorID = 0
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	rows, err := a.db.QueryContext(ctx, `SELECT a.id, a.actor, coalesce(u.login, ''), a.action, a.target, a.occurred_at
        FROM panel_audit a LEFT JOIN panel_users u ON u.github_id = a.actor
        WHERE a.id < ?
        AND (? = '' OR a.action = ? OR (substr(?, -1) = '.' AND substr(a.action, 1, length(?)) = ?))
        AND (? = '' OR a.actor = ? OR u.login = ? COLLATE NOCASE)
        ORDER BY a.id DESC LIMIT ?`,
		before, action, action, action, action, action, actor, actorID, actor, limit)
	if err != nil {
		http.Error(w, "Could not read audit entries.", http.StatusServiceUnavailable)
		return
	}
	defer rows.Close()
	events := make([]panelAuditEvent, 0)
	for rows.Next() {
		var e panelAuditEvent
		if err := rows.Scan(&e.ID, &e.Actor, &e.ActorLogin, &e.Action, &e.Target, &e.OccurredAt); err != nil {
			http.Error(w, "Could not read audit entries.", http.StatusServiceUnavailable)
			return
		}
		events = append(events, e)
	}
	if rows.Err() != nil {
		http.Error(w, "Could not read audit entries.", http.StatusServiceUnavailable)
		return
	}
	panelJSON(w, http.StatusOK, events)
}

func (a *panelAccess) cordon(w http.ResponseWriter, r *http.Request, user panelIdentity, panel *panelState) {
	var input struct {
		Host     string `json:"host"`
		Cordoned *bool  `json:"cordoned"`
	}
	if !decodePanelJSON(w, r, &input) {
		return
	}
	if input.Host == "" || input.Cordoned == nil {
		http.Error(w, "Choose a host and maintenance state.", http.StatusBadRequest)
		return
	}
	panel.mu.RLock()
	var known bool
	if panel.snapshot.Fleet != nil {
		for _, host := range panel.snapshot.Fleet.Hosts {
			if host.Name == input.Host {
				known = true
				break
			}
		}
	}
	panel.mu.RUnlock()
	if !known {
		http.Error(w, "This host has no current observation.", http.StatusNotFound)
		return
	}
	action := "host.uncordon"
	if *input.Cordoned {
		action = "host.cordon"
	}
	ctx := r.Context()
	err := a.change(ctx, user, action, input.Host, func(tx *sql.Tx) error {
		return writeHostCordon(ctx, tx, input.Host, *input.Cordoned)
	})
	if err != nil {
		if !panelPermissionsChanged(w, err) {
			http.Error(w, "Could not update the host.", http.StatusServiceUnavailable)
		}
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (a *panelAccess) change(ctx context.Context, user panelIdentity, action, target string, apply func(*sql.Tx) error) error {
	tx, err := a.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := verifyPanelActor(ctx, tx, user); err != nil {
		return err
	}
	if err := apply(tx); err != nil {
		return err
	}
	if err := auditPanel(ctx, tx, user.GitHubID, action, target); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	a.notify.audited(user.Login, action, target)
	return nil
}

// panelPermissionsChanged answers 403 and reports true when a change failed
// because the caller's credential or role changed during the request.
func panelPermissionsChanged(w http.ResponseWriter, err error) bool {
	if !errors.Is(err, errPanelUnauthorized) {
		return false
	}
	http.Error(w, "Your panel permissions changed. Reload and try again.", http.StatusForbidden)
	return true
}

func verifyPanelActor(ctx context.Context, tx *sql.Tx, user panelIdentity) error {
	table := "panel_sessions"
	if user.Scope != "" {
		table = "panel_tokens"
	}
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS(
        SELECT 1 FROM `+table+` JOIN panel_users ON github_id = user_id
        WHERE digest = ? AND user_id = ? AND expires_at > ? AND disabled = 0 AND role = ?)`,
		user.credential[:], user.GitHubID, time.Now().Unix(), user.Role).Scan(&active)
	if err != nil {
		return err
	}
	if !active {
		return errPanelUnauthorized
	}
	return nil
}
