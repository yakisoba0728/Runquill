package app

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type panelHarness struct {
	t       *testing.T
	q       *queue
	access  *panelAccess
	handler http.Handler
}

func newPanelHarness(t *testing.T) *panelHarness {
	t.Helper()
	path := filepath.Join(t.TempDir(), "queue.sqlite3")
	q, err := openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	access := panelAccessForTest(t, q)
	panel := newPanel(config{})
	return &panelHarness{t: t, q: q, access: access, handler: panelHandler(panel, access, true)}
}

// signIn enrolls the member with role and returns a fresh session cookie.
func (h *panelHarness) signIn(id int64, role string) *http.Cookie {
	h.t.Helper()
	if _, err := h.q.DB.Exec(`INSERT INTO panel_users(github_id, login, role) VALUES (?, ?, ?)
        ON CONFLICT(github_id) DO UPDATE SET role = excluded.role`, id, fmt.Sprint("member-", id), role); err != nil {
		h.t.Fatal(err)
	}
	key, err := h.access.startSession(h.t.Context(), panelIdentity{GitHubID: id, Login: fmt.Sprint("member-", id)})
	if err != nil {
		h.t.Fatal(err)
	}
	return &http.Cookie{Name: h.access.cookieName("session"), Value: key}
}

func (h *panelHarness) do(method, path, body, bearer string, cookie *http.Cookie) *httptest.ResponseRecorder {
	h.t.Helper()
	req := httptest.NewRequest(method, h.access.cfg.origin+path, strings.NewReader(body))
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if method != http.MethodGet {
		req.Header.Set("Origin", h.access.cfg.origin)
	}
	if bearer != "" {
		req.Header.Set("Authorization", "Bearer "+bearer)
	}
	if cookie != nil {
		req.AddCookie(cookie)
	}
	rec := httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	return rec
}

func (h *panelHarness) expect(rec *httptest.ResponseRecorder, status int) {
	h.t.Helper()
	if rec.Code != status {
		h.t.Fatalf("got HTTP %d, want %d: %s", rec.Code, status, rec.Body)
	}
}

func (h *panelHarness) token(cookie *http.Cookie, scope string) string {
	h.t.Helper()
	rec := h.do("POST", "/api/tokens", `{"name":"t","scope":"`+scope+`","days":7}`, "", cookie)
	h.expect(rec, 201)
	var created struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &created); err != nil {
		h.t.Fatal(err)
	}
	return created.Secret
}

func TestPanelRoleDowngradeDeletesOutOfScopeTokens(t *testing.T) {
	h := newPanelHarness(t)
	admin := h.signIn(101, "admin")
	operator := h.signIn(102, "operator")
	read, hosts, jobs := h.token(operator, "fleet:read"), h.token(operator, "hosts:write"), h.token(operator, "jobs:write")

	h.expect(h.do("PUT", "/api/team/102", `{"role":"viewer","disabled":false}`, "", admin), 204)
	h.expect(h.do("PUT", "/api/team/102", `{"role":"operator","disabled":false}`, "", admin), 204)
	// Re-promotion must not revive the write tokens: they were deleted, not just refused.
	h.expect(h.do("POST", "/api/hosts/cordon", `{"host":"local","cordoned":true}`, hosts, nil), 401)
	h.expect(h.do("POST", "/api/jobs/1/cancel", "", jobs, nil), 401)
	h.expect(h.do("GET", "/snapshot", "", read, nil), 200)

	// Re-enrolling by login with a lower role takes the same path.
	jobs = h.token(operator, "jobs:write")
	h.access.oauth.Transport = panelTransport(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"id":102,"login":"member-102","type":"User"}`))}, nil
	})
	h.expect(h.do("POST", "/api/team", `{"login":"member-102","role":"viewer"}`, "", admin), 200)
	h.expect(h.do("PUT", "/api/team/102", `{"role":"operator","disabled":false}`, "", admin), 204)
	h.expect(h.do("POST", "/api/jobs/1/cancel", "", jobs, nil), 401)
	h.expect(h.do("GET", "/snapshot", "", read, nil), 200)
}

// audit:read reaches GET /api/audit and nothing else, only administrators can
// issue it, and lowering an administrator's role deletes it.
func TestPanelAuditReadTokenStaysInScope(t *testing.T) {
	h := newPanelHarness(t)
	admin := h.signIn(101, "admin")
	second := h.signIn(103, "admin")
	operator := h.signIn(102, "operator")
	h.expect(h.do("POST", "/api/tokens", `{"name":"siem","scope":"audit:read","days":7}`, "", operator), 403)
	audit, read := h.token(second, "audit:read"), h.token(second, "fleet:read")

	rec := h.do("GET", "/api/audit?limit=5", "", audit, nil)
	h.expect(rec, 200)
	if !strings.Contains(rec.Body.String(), `"token.create"`) {
		t.Fatalf("audit:read token read %s", rec.Body)
	}
	for _, route := range [][2]string{{"GET", "/snapshot"}, {"GET", "/api/events"}, {"GET", "/api/jobs"}, {"GET", "/api/team"},
		{"GET", "/api/tokens"}, {"POST", "/api/backup"}, {"POST", "/api/hosts/cordon"}, {"POST", "/api/logout/others"}} {
		h.expect(h.do(route[0], route[1], "", audit, nil), 403)
	}
	h.expect(h.do("GET", "/api/audit", "", read, nil), 403)
	h.expect(h.do("GET", "/api/audit", "", "", operator), 403)
	h.expect(h.do("GET", "/api/audit", "", "", admin), 200)

	// A demoted owner loses the token at once, and promotion does not bring it back.
	h.expect(h.do("PUT", "/api/team/103", `{"role":"operator","disabled":false}`, "", admin), 204)
	h.expect(h.do("GET", "/api/audit", "", audit, nil), 401)
	h.expect(h.do("PUT", "/api/team/103", `{"role":"admin","disabled":false}`, "", admin), 204)
	h.expect(h.do("GET", "/api/audit", "", audit, nil), 401)
	h.expect(h.do("GET", "/snapshot", "", read, nil), 200)
}

func TestPanelLogoutOthersKeepsCurrentSession(t *testing.T) {
	h := newPanelHarness(t)
	current, other := h.signIn(101, "admin"), h.signIn(101, "admin")
	teammate := h.signIn(102, "viewer")
	read := h.token(current, "fleet:read")
	h.expect(h.do("POST", "/api/logout/others", "", read, nil), 403)
	h.expect(h.do("POST", "/api/logout/others", "", "", current), 204)
	h.expect(h.do("GET", "/api/me", "", "", current), 200)
	h.expect(h.do("GET", "/api/me", "", "", other), 401)
	h.expect(h.do("GET", "/api/me", "", "", teammate), 200)
	h.expect(h.do("GET", "/snapshot", "", read, nil), 200)
}

func TestPanelStrictTransportSecurityOnlyOverHTTPS(t *testing.T) {
	h := newPanelHarness(t)
	header := func(handler http.Handler, target string) string {
		req := httptest.NewRequest("GET", target+"/api/me", nil)
		req.TLS = nil // a TLS-terminating proxy forwards plain HTTP
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec.Header().Get("Strict-Transport-Security")
	}
	if got := header(h.handler, h.access.cfg.origin); got != "" {
		t.Fatalf("plain HTTP loopback panel sent HSTS %q", got)
	}
	if got := header(panelHandler(nil, nil, true), "http://localhost:8081"); got != "" {
		t.Fatalf("demo panel sent HSTS %q", got)
	}
	cfg, err := parsePanelOAuthConfig("https://panel.example.com", "test-client", "test-secret", "101")
	if err != nil {
		t.Fatal(err)
	}
	secure, err := newPanelAccess(t.Context(), h.q.DB, cfg)
	if err != nil {
		t.Fatal(err)
	}
	if got := header(panelHandler(newPanel(config{}), secure, true), cfg.origin); got != "max-age=31536000" {
		t.Fatalf("HTTPS panel sent HSTS %q", got)
	}
}

func TestPanelTokenLimitAndPages(t *testing.T) {
	h := newPanelHarness(t)
	admin := h.signIn(101, "admin")
	viewer := h.signIn(102, "viewer")
	now := time.Now().Unix()
	for i := range panelTokenLimit + 4 {
		expires := now + 3600
		if i < 5 {
			expires = now - 1 // expired tokens do not count
		}
		if _, err := h.q.DB.Exec(`INSERT INTO panel_tokens(digest,user_id,name,scope,expires_at,created_at)
            VALUES (randomblob(32), 101, 'seed', 'fleet:read', ?, ?)`, expires, now); err != nil {
			t.Fatal(err)
		}
	}
	h.token(admin, "fleet:read")
	rec := h.do("POST", "/api/tokens", `{"name":"t","scope":"fleet:read","days":7}`, "", admin)
	h.expect(rec, 409)
	if !strings.Contains(rec.Body.String(), "Revoke one") {
		t.Fatalf("unclear limit error: %s", rec.Body)
	}
	h.token(viewer, "fleet:read")

	page := func(query string, cookie *http.Cookie) []panelToken {
		t.Helper()
		rec := h.do("GET", "/api/tokens"+query, "", "", cookie)
		h.expect(rec, 200)
		var tokens []panelToken
		if err := json.Unmarshal(rec.Body.Bytes(), &tokens); err != nil {
			t.Fatal(err)
		}
		return tokens
	}
	if all := page("", admin); len(all) != panelTokenLimit+1 {
		t.Fatalf("default page has %d tokens, want %d", len(all), panelTokenLimit+1)
	}
	seen, before := 0, ""
	for {
		tokens := page("?limit=20"+before, admin)
		if len(tokens) == 0 {
			break
		}
		for i := 1; i < len(tokens); i++ {
			if tokens[i].ID >= tokens[i-1].ID {
				t.Fatal("tokens are not newest first")
			}
		}
		seen += len(tokens)
		before = fmt.Sprintf("&before=%d", tokens[len(tokens)-1].ID)
	}
	if seen != panelTokenLimit+1 {
		t.Fatalf("pages returned %d tokens, want %d", seen, panelTokenLimit+1)
	}
	if own := page("", viewer); len(own) != 1 || own[0].UserID != 102 {
		t.Fatalf("viewer saw %+v", own)
	}
	h.expect(h.do("GET", "/api/tokens?limit=0", "", "", admin), 400)
	h.expect(h.do("GET", "/api/tokens?before=x", "", "", admin), 400)
}

func TestPanelAcceptsTheSchemeDefaultPortInHost(t *testing.T) {
	h := newPanelHarness(t)
	for origin, hosts := range map[string]map[string]int{
		"https://panel.example.com:443": {"panel.example.com": 401, "panel.example.com:443": 401, "PANEL.example.com:443": 401,
			"panel.example.com:80": 403, "panel.example.com:8443": 403, "other.example.com:443": 403,
			"panel.example.com:": 403, "[panel.example.com]:443": 403},
		"https://panel.example.com:8443": {"panel.example.com:8443": 401, "panel.example.com:8443:443": 403, "panel.example.com": 403},
		"http://localhost": {"localhost": 401, "localhost:80": 401, "localhost:443": 403, "localhost:8080": 403,
			"localhost:8080:80": 403},
		"http://localhost:8080": {"localhost:8080": 401, "localhost:8080:80": 403},
		"http://[::1]":          {"[::1]": 401, "[::1]:80": 401, "[::1]:8080": 403, "::1:80": 403, "::1": 403},
	} {
		cfg, err := parsePanelOAuthConfig(origin, "test-client", "test-secret", "101")
		if err != nil {
			t.Fatal(err)
		}
		access, err := newPanelAccess(t.Context(), h.q.DB, cfg)
		if err != nil {
			t.Fatal(err)
		}
		handler := panelHandler(newPanel(config{}), access, true)
		for host, want := range hosts {
			req := httptest.NewRequest("GET", cfg.origin+"/api/me", nil)
			req.Host = host
			rec := httptest.NewRecorder()
			handler.ServeHTTP(rec, req)
			if rec.Code != want {
				t.Errorf("%s with Host %q: got HTTP %d, want %d", origin, host, rec.Code, want)
			}
		}
	}
}

func TestPanelSessionWorksBehindProxyBasicAuth(t *testing.T) {
	h := newPanelHarness(t)
	admin := h.signIn(101, "admin")
	read := h.token(admin, "fleet:read")
	send := func(path, authorization string, cookie *http.Cookie) int {
		t.Helper()
		req := httptest.NewRequest("GET", h.access.cfg.origin+path, nil)
		req.Header.Set("Authorization", authorization)
		if cookie != nil {
			req.AddCookie(cookie)
		}
		rec := httptest.NewRecorder()
		h.handler.ServeHTTP(rec, req)
		return rec.Code
	}
	if code := send("/api/me", "Basic dXNlcjpwYXNz", admin); code != 200 {
		t.Fatalf("session with a proxy's Basic auth: got HTTP %d", code)
	}
	if code := send("/api/me", "Basic dXNlcjpwYXNz", nil); code != 401 {
		t.Fatalf("Basic auth without a session: got HTTP %d", code)
	}
	// A Bearer request never falls back to the cookie.
	for _, bad := range []string{"Bearer rqk_" + strings.Repeat("x", 43), "Bearer", "Bearer " + strings.TrimPrefix(read, "rqk_")} {
		if code := send("/api/me", bad, admin); code != 401 {
			t.Fatalf("invalid Bearer header %q with a session: got HTTP %d", bad, code)
		}
	}
	// The scheme is case-insensitive.
	for _, scheme := range []string{"bearer ", "BEARER "} {
		if code := send("/snapshot", scheme+read, nil); code != 200 {
			t.Fatalf("%q scheme: got HTTP %d", scheme, code)
		}
	}
}

// Signing out always ends the session and clears the cookie, even for a member
// demoted or already signed out in another tab while the request ran.
func TestPanelLogoutAlwaysSignsOut(t *testing.T) {
	h := newPanelHarness(t)
	h.signIn(100, "admin")
	origin := h.access.cfg.origin
	logouts := func() int {
		t.Helper()
		var n int
		if err := h.q.DB.QueryRow("SELECT count(*) FROM panel_audit WHERE action = 'session.logout'").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	logout := func(cookie *http.Cookie, user panelIdentity) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest("POST", origin+"/api/logout", nil)
		req.AddCookie(cookie)
		rec := httptest.NewRecorder()
		h.access.logout(rec, req, user)
		return rec
	}
	identify := func(cookie *http.Cookie) panelIdentity {
		t.Helper()
		req := httptest.NewRequest("GET", origin+"/api/me", nil)
		req.AddCookie(cookie)
		user, err := h.access.identify(req)
		if err != nil {
			t.Fatal(err)
		}
		return user
	}
	cleared := func(rec *httptest.ResponseRecorder) bool {
		for _, c := range rec.Result().Cookies() {
			if c.Name == h.access.cookieName("session") && c.MaxAge < 0 {
				return true
			}
		}
		return false
	}

	// Demoted after the request was identified.
	operator := h.signIn(101, "operator")
	user := identify(operator)
	if _, err := h.q.DB.Exec("UPDATE panel_users SET role = 'viewer' WHERE github_id = 101"); err != nil {
		t.Fatal(err)
	}
	rec := logout(operator, user)
	if rec.Code != http.StatusNoContent || !cleared(rec) || logouts() != 1 {
		t.Fatalf("demoted logout: HTTP %d, cleared %v, %d audit rows", rec.Code, cleared(rec), logouts())
	}
	h.expect(h.do("GET", "/api/me", "", "", operator), 401)

	// Signed out in another tab between identify and this logout: no second audit row.
	viewer := h.signIn(102, "viewer")
	user = identify(viewer)
	for range 2 {
		rec = logout(viewer, user)
		if rec.Code != http.StatusNoContent || !cleared(rec) {
			t.Fatalf("double logout: HTTP %d, cleared %v", rec.Code, cleared(rec))
		}
	}
	if logouts() != 2 {
		t.Fatalf("double logout wrote %d audit rows, want 2 in all", logouts())
	}
	h.expect(h.do("GET", "/api/me", "", "", viewer), 401)

	// Through the route: the Origin check stays, and a later logout needs a session.
	other := h.signIn(103, "viewer")
	req := httptest.NewRequest("POST", origin+"/api/logout", nil)
	req.Header.Set("Origin", "https://foreign.invalid")
	req.AddCookie(other)
	rec = httptest.NewRecorder()
	h.handler.ServeHTTP(rec, req)
	h.expect(rec, 403)
	h.expect(h.do("POST", "/api/logout", "", "", other), 204)
	h.expect(h.do("POST", "/api/logout", "", "", other), 401)
}

// A credential revoked or a role changed between identify and the change is
// refused the same way by every handler that records a change.
func TestPanelChangesAfterPermissionsChangeAnswer403(t *testing.T) {
	h := newPanelHarness(t)
	h.signIn(100, "admin")
	admin := h.signIn(101, "admin")
	h.token(admin, "fleet:read")
	var tokenID int64
	if err := h.q.DB.QueryRow("SELECT max(id) FROM panel_tokens").Scan(&tokenID); err != nil {
		t.Fatal(err)
	}
	panel := newPanel(config{})
	panel.snapshot.Fleet = &statusReport{Hosts: []statusHost{{Name: "local"}}}
	origin := h.access.cfg.origin
	for name, call := range map[string]func(http.ResponseWriter, panelIdentity){
		"logout others": func(w http.ResponseWriter, user panelIdentity) {
			h.access.logoutOthers(w, httptest.NewRequest("POST", origin+"/api/logout/others", nil), user)
		},
		"team update": func(w http.ResponseWriter, user panelIdentity) {
			req := httptest.NewRequest("PUT", origin+"/api/team/102", strings.NewReader(`{"role":"viewer","disabled":false}`))
			req.Header.Set("Content-Type", "application/json")
			req.SetPathValue("id", "102")
			h.access.setTeamUser(w, req, user)
		},
		"token revoke": func(w http.ResponseWriter, user panelIdentity) {
			req := httptest.NewRequest("DELETE", fmt.Sprintf("%s/api/tokens/%d", origin, tokenID), nil)
			req.SetPathValue("id", fmt.Sprint(tokenID))
			h.access.revokeToken(w, req, user)
		},
		"cordon": func(w http.ResponseWriter, user panelIdentity) {
			req := httptest.NewRequest("POST", origin+"/api/hosts/cordon", strings.NewReader(`{"host":"local","cordoned":true}`))
			req.Header.Set("Content-Type", "application/json")
			h.access.cordon(w, req, user, panel)
		},
	} {
		req := httptest.NewRequest("GET", origin+"/api/me", nil)
		req.AddCookie(admin)
		user, err := h.access.identify(req)
		if err != nil {
			t.Fatal(err)
		}
		user.Role = "operator" // as if an administrator demoted the caller mid-request
		rec := httptest.NewRecorder()
		call(rec, user)
		if rec.Code != http.StatusForbidden || !strings.Contains(rec.Body.String(), "Your panel permissions changed") {
			t.Errorf("%s: got HTTP %d: %s", name, rec.Code, rec.Body)
		}
	}
}

func TestPanelPrunesExpiredSessionsAndTokens(t *testing.T) {
	h := newPanelHarness(t)
	admin := h.signIn(101, "admin")
	read := h.token(admin, "fleet:read")
	expired := time.Now().Unix() - 1
	if _, err := h.q.DB.Exec(`INSERT INTO panel_sessions(digest,user_id,expires_at) VALUES (randomblob(32), 101, ?)`, expired); err != nil {
		t.Fatal(err)
	}
	if _, err := h.q.DB.Exec(`INSERT INTO panel_tokens(digest,user_id,name,scope,expires_at,created_at)
        VALUES (randomblob(32), 101, 'old', 'fleet:read', ?, ?)`, expired, expired-3600); err != nil {
		t.Fatal(err)
	}
	if err := h.access.pruneExpired(t.Context(), time.Now()); err != nil {
		t.Fatal(err)
	}
	var sessions, tokens int
	if err := h.q.DB.QueryRow(`SELECT (SELECT count(*) FROM panel_sessions), (SELECT count(*) FROM panel_tokens)`).
		Scan(&sessions, &tokens); err != nil {
		t.Fatal(err)
	}
	if sessions != 1 || tokens != 1 {
		t.Fatalf("after pruning: %d sessions and %d tokens, want the live one of each", sessions, tokens)
	}
	h.expect(h.do("GET", "/api/me", "", "", admin), 200)
	h.expect(h.do("GET", "/snapshot", "", read, nil), 200)

	// The loop prunes on start and stops with its context.
	if _, err := h.q.DB.Exec(`INSERT INTO panel_sessions(digest,user_id,expires_at) VALUES (randomblob(32), 101, ?)`, expired); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.access.runPrune(ctx, time.Hour)
	}()
	for deadline := time.Now().Add(5 * time.Second); ; {
		if err := h.q.DB.QueryRow(`SELECT count(*) FROM panel_sessions`).Scan(&sessions); err != nil {
			t.Fatal(err)
		}
		if sessions == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("runPrune did not prune on start")
		}
		time.Sleep(10 * time.Millisecond)
	}
	cancel()
	<-done
}
