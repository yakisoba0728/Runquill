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
			"panel.example.com:80": 403, "panel.example.com:8443": 403, "other.example.com:443": 403},
		"http://localhost": {"localhost": 401, "localhost:80": 401, "localhost:443": 403, "localhost:8080": 403},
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
		"logout": func(w http.ResponseWriter, user panelIdentity) {
			req := httptest.NewRequest("POST", origin+"/api/logout", nil)
			req.AddCookie(admin)
			h.access.logout(w, req, user)
		},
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
