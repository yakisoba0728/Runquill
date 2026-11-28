package app

import (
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
