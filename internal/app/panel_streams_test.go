package app

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// liveStream reads a panel stream in the background until the server ends it.
type liveStream struct {
	first chan string
	done  chan struct{}
}

func openLiveStream(t *testing.T, server *httptest.Server, host, path string, cookie *http.Cookie, token string) (*liveStream, int) {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, server.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Host = host
	if cookie != nil {
		req.AddCookie(cookie)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); resp.Body.Close() })
	if resp.StatusCode != http.StatusOK {
		io.Copy(io.Discard, resp.Body)
		return nil, resp.StatusCode
	}
	s := &liveStream{first: make(chan string, 1), done: make(chan struct{})}
	go func() {
		defer close(s.done)
		lines := bufio.NewReader(resp.Body)
		for {
			line, err := lines.ReadString('\n')
			if err != nil {
				return
			}
			// The first line after the SSE retry hint is data from the server.
			if line != "\n" && !strings.HasPrefix(line, "retry:") {
				select {
				case s.first <- line:
				default:
				}
			}
		}
	}()
	select {
	case <-s.first:
	case <-time.After(3 * time.Second):
		t.Fatal("the stream sent no data")
	}
	return s, http.StatusOK
}

func (s *liveStream) ended(t *testing.T, what string) {
	t.Helper()
	select {
	case <-s.done:
	case <-time.After(3 * time.Second):
		t.Fatalf("%s: the stream stayed open", what)
	}
}

func (s *liveStream) open(t *testing.T, what string) {
	t.Helper()
	select {
	case <-s.done:
		t.Fatalf("%s: an unrelated stream ended", what)
	case <-time.After(100 * time.Millisecond):
	}
}

func (s *panelStreams) count(user int64) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for stream := range s.open {
		if stream.user == user {
			n++
		}
	}
	return n
}

func TestPanelEventStreamsEndWhenAccessIsRevoked(t *testing.T) {
	f := newPanelFixture(t)
	server := httptest.NewServer(f.handler)
	t.Cleanup(server.Close)
	events := func(who string) *liveStream {
		t.Helper()
		var cookie *http.Cookie
		token := ""
		if strings.HasPrefix(who, "rqk_") {
			token = who
		} else {
			cookie = f.cookies[who]
		}
		s, code := openLiveStream(t, server, f.access.cfg.host, "/api/events", cookie, token)
		if code != http.StatusOK {
			t.Fatalf("%s events: HTTP %d", who, code)
		}
		return s
	}
	rec := f.call(http.MethodPost, "/api/tokens", `{"name":"live","scope":"fleet:read","days":1}`, "viewer", true)
	f.expect(rec, http.StatusCreated)
	var token struct {
		ID     int64  `json:"id"`
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	second, err := f.access.startSession(t.Context(), panelIdentity{GitHubID: 101, Login: "fleet-admin"})
	if err != nil {
		t.Fatal(err)
	}
	f.cookies["admin-2"] = &http.Cookie{Name: f.access.cookieName("session"), Value: second}

	admin, adminOther := events("admin"), events("admin-2")
	viewer, viewerToken, operator := events("viewer"), events(token.Secret), events("operator")

	// Signing out ends that session's stream, not the same member's token stream.
	f.expect(f.call(http.MethodPost, "/api/logout", "", "viewer", true), http.StatusNoContent)
	viewer.ended(t, "logout")
	viewerToken.open(t, "logout")
	admin.open(t, "logout")
	if _, code := openLiveStream(t, server, f.access.cfg.host, "/api/events", f.cookies["viewer"], ""); code != http.StatusUnauthorized {
		t.Fatalf("reconnect after logout: HTTP %d", code)
	}

	f.expect(f.call(http.MethodDelete, "/api/tokens/"+strconv.FormatInt(token.ID, 10), "", "admin", true), http.StatusNoContent)
	viewerToken.ended(t, "token revoke")
	operator.open(t, "token revoke")

	// A role change ends the member's streams; the reconnect is authorized with the new role.
	f.expect(f.call(http.MethodPut, "/api/team/103", `{"role":"viewer"}`, "admin", true), http.StatusNoContent)
	operator.ended(t, "demotion")
	admin.open(t, "demotion")
	operator = events("operator")
	f.expect(f.call(http.MethodPut, "/api/team/103", `{"role":"viewer","disabled":true}`, "admin", true), http.StatusNoContent)
	operator.ended(t, "disable")
	if _, code := openLiveStream(t, server, f.access.cfg.host, "/api/events", f.cookies["operator"], ""); code != http.StatusUnauthorized {
		t.Fatalf("reconnect after disable: HTTP %d", code)
	}

	// Signing out elsewhere keeps the caller's own stream.
	f.expect(f.call(http.MethodPost, "/api/logout/others", "", "admin", true), http.StatusNoContent)
	adminOther.ended(t, "logout others")
	admin.open(t, "logout others")

	// Enrolling an existing member again with another role ends their streams too.
	f.access.oauth.Transport = panelTransport(func(r *http.Request) (*http.Response, error) {
		body := `{"id":102,"login":"fleet-viewer","type":"User"}`
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(body)), Header: make(http.Header)}, nil
	})
	key, err := f.access.startSession(t.Context(), panelIdentity{GitHubID: 102, Login: "fleet-viewer"})
	if err != nil {
		t.Fatal(err)
	}
	f.cookies["viewer"].Value = key
	viewer = events("viewer")
	f.expect(f.call(http.MethodPost, "/api/team", `{"login":"fleet-viewer","role":"operator"}`, "admin", true), http.StatusOK)
	viewer.ended(t, "re-enrollment")
	admin.open(t, "re-enrollment")
	waitFor(t, "ended streams to be released", func() bool {
		return f.access.streams.count(102) == 0 && f.access.streams.count(103) == 0 && f.access.streams.count(101) == 1
	})
}

// A change committed between authorization and tracking is still seen.
func TestPanelStreamRefusesAccessChangedBeforeTracking(t *testing.T) {
	f := newPanelFixture(t)
	var ran bool
	handler := f.access.require("fleet:read", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		if _, err := f.q.Exec(`UPDATE panel_users SET role = 'viewer' WHERE github_id = 103`); err != nil {
			t.Error(err)
		}
		f.access.stream(func(http.ResponseWriter, *http.Request, panelIdentity) { ran = true })(w, r, user)
	})
	req := httptest.NewRequest(http.MethodGet, f.access.cfg.origin+"/api/events", nil)
	req.AddCookie(f.cookies["operator"])
	rec := httptest.NewRecorder()
	handler(rec, req)
	if rec.Code != http.StatusForbidden || ran {
		t.Fatalf("stale role: HTTP %d, ran %v", rec.Code, ran)
	}
	if n := f.access.streams.count(103); n != 0 {
		t.Fatalf("%d refused streams stayed tracked", n)
	}
}

func TestPanelStreamEndsWhenItsSessionExpires(t *testing.T) {
	f := newPanelFixture(t)
	server := httptest.NewServer(f.handler)
	t.Cleanup(server.Close)
	digest := panelDigest(f.cookies["viewer"].Value)
	if _, err := f.q.Exec(`UPDATE panel_sessions SET expires_at = ? WHERE digest = ?`, time.Now().Add(time.Second).Unix()+1, digest[:]); err != nil {
		t.Fatal(err)
	}
	viewer, code := openLiveStream(t, server, f.access.cfg.host, "/api/events", f.cookies["viewer"], "")
	if code != http.StatusOK {
		t.Fatalf("events: HTTP %d", code)
	}
	admin, _ := openLiveStream(t, server, f.access.cfg.host, "/api/events", f.cookies["admin"], "")
	viewer.ended(t, "session expiry")
	admin.open(t, "session expiry")
}

func TestRunnerLogFollowEndsWhenTheMemberIsDemoted(t *testing.T) {
	f := newLogFixture(t)
	f.shell = "echo started; sleep 60"
	f.handler.(*http.ServeMux).HandleFunc("PUT /api/team/{id}", f.access.require("admin", f.access.setTeamUser))
	server := httptest.NewServer(f.handler)
	t.Cleanup(server.Close)
	path := "/api/runners/runquill-1-abcdef012345/logs?follow=1"
	operator, code := openLiveStream(t, server, f.access.cfg.host, path, f.cookies["operator"], "")
	if code != http.StatusOK {
		t.Fatalf("operator follow: HTTP %d", code)
	}
	admin, code := openLiveStream(t, server, f.access.cfg.host, path, f.cookies["admin"], "")
	if code != http.StatusOK {
		t.Fatalf("admin follow: HTTP %d", code)
	}
	f.expect(f.call(http.MethodPut, "/api/team/103", `{"role":"viewer"}`, "admin", true), http.StatusNoContent)
	operator.ended(t, "demotion")
	admin.open(t, "demotion")
	if _, code := openLiveStream(t, server, f.access.cfg.host, path, f.cookies["operator"], ""); code != http.StatusForbidden {
		t.Fatalf("follow after demotion: HTTP %d", code)
	}
}
