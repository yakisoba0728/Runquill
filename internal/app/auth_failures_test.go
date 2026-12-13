package app

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

func authRequest(addr string) *http.Request {
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = addr
	return r
}

func fakeAuthClock(l *authFailures) *time.Time {
	clock := time.Unix(1_800_000_000, 0)
	l.now = func() time.Time { return clock }
	return &clock
}

func TestAuthFailuresRefuseAnAddressUntilTheWindowPasses(t *testing.T) {
	l := newAuthFailures("test")
	clock := fakeAuthClock(l)
	var none [32]byte
	client := authRequest("198.51.100.7:4000")
	for i := range authFailureLimit {
		if _, refused := l.refused(client, none); refused {
			t.Fatalf("refused after %d failures", i)
		}
		if _, over := l.fail(client, none); over {
			t.Fatalf("failure %d answered as over the limit", i+1)
		}
	}
	*clock = clock.Add(20 * time.Second)
	// Another port of the same address shares the count.
	if wait, refused := l.refused(authRequest("198.51.100.7:5000"), none); !refused || wait != 40*time.Second {
		t.Fatalf("refused %v, wait %v; want 40s", refused, wait)
	}
	if wait, over := l.fail(client, none); !over || wait != 40*time.Second {
		t.Fatalf("a failure over the limit: over %v, wait %v", over, wait)
	}
	// IPv4-mapped IPv6 is the same client.
	if _, refused := l.refused(authRequest("[::ffff:198.51.100.7]:1"), none); !refused {
		t.Fatal("an IPv4-mapped address escaped the limit")
	}
	if _, refused := l.refused(authRequest("198.51.100.8:4000"), none); refused {
		t.Fatal("a neighbouring address was refused")
	}
	*clock = clock.Add(40 * time.Second)
	if _, refused := l.refused(client, none); refused {
		t.Fatal("still refused after the window passed")
	}
	if _, over := l.fail(client, none); over {
		t.Fatal("the count did not start over after the window")
	}
}

func TestAuthFailuresKeyIPv6ByPrefix(t *testing.T) {
	l := newAuthFailures("test")
	fakeAuthClock(l)
	var none [32]byte
	for range authFailureLimit {
		l.fail(authRequest("[2001:db8:1:2::1]:443"), none)
	}
	if _, refused := l.refused(authRequest("[2001:db8:1:2:ffff::9]:443"), none); !refused {
		t.Fatal("another address in the same /64 escaped the limit")
	}
	if _, refused := l.refused(authRequest("[2001:db8:1:3::1]:443"), none); refused {
		t.Fatal("another /64 was refused")
	}
}

func TestAuthFailuresAdmitRecentlyTrustedCredentials(t *testing.T) {
	l := newAuthFailures("test")
	clock := fakeAuthClock(l)
	client := authRequest("203.0.113.5:1")
	good, bad := sha256.Sum256([]byte("good")), sha256.Sum256([]byte("bad"))
	l.trust(good)
	l.trust([32]byte{})
	for range authFailureLimit {
		l.fail(client, bad)
	}
	if _, refused := l.refused(client, good); refused {
		t.Fatal("a trusted credential was refused")
	}
	for _, digest := range [][32]byte{{}, bad, sha256.Sum256([]byte("other"))} {
		if _, refused := l.refused(client, digest); !refused {
			t.Fatalf("credential %x passed a refused address", digest[:4])
		}
	}
	// A trusted credential that fails, such as a revoked token, loses its pass.
	l.fail(client, good)
	if _, refused := l.refused(client, good); !refused {
		t.Fatal("a credential that failed kept its pass")
	}

	l.trust(good)
	*clock = clock.Add(authTrustedLifetime)
	for range authFailureLimit {
		l.fail(client, bad)
	}
	if _, refused := l.refused(client, good); !refused {
		t.Fatal("a pass outlived authTrustedLifetime")
	}
}

func TestAuthFailuresStayBounded(t *testing.T) {
	l := newAuthFailures("test")
	clock := fakeAuthClock(l)
	for i := range authFailureKeys + 10 {
		*clock = clock.Add(time.Millisecond)
		l.fail(authRequest(fmt.Sprintf("10.%d.%d.%d:1", byte(i>>16), byte(i>>8), byte(i))), [32]byte{})
	}
	if len(l.clients) != authFailureKeys {
		t.Fatalf("%d clients tracked, want %d", len(l.clients), authFailureKeys)
	}
	if _, ok := l.clients[authClient(authRequest("10.0.0.0:1"))]; ok {
		t.Fatal("the oldest client was kept over the newest")
	}
	for i := range authTrustedKeys + 10 {
		*clock = clock.Add(time.Millisecond)
		l.trust(sha256.Sum256([]byte(strconv.Itoa(i))))
	}
	if len(l.trusted) != authTrustedKeys {
		t.Fatalf("%d credentials trusted, want %d", len(l.trusted), authTrustedKeys)
	}
	if _, ok := l.trusted[sha256.Sum256([]byte("0"))]; ok {
		t.Fatal("the oldest pass was kept over the newest")
	}
	var unset *authFailures
	unset.trust(sha256.Sum256([]byte("x")))
	if _, refused := unset.refused(authRequest("10.0.0.1:1"), [32]byte{}); refused {
		t.Fatal("a nil limiter refused a request")
	}
}

// A client presenting bad tokens is refused before the lookup once it reaches
// the limit, while members whose credential passed recently keep working.
func TestPanelRefusesAnAddressThatKeepsFailingAuthentication(t *testing.T) {
	f := newPanelFixture(t)
	from := func(addr, who string, apply func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodGet, f.access.cfg.origin+"/api/me", nil)
		req.RemoteAddr = addr
		if strings.HasPrefix(who, "rqk_") {
			req.Header.Set("Authorization", "Bearer "+who)
		} else if cookie := f.cookies[who]; cookie != nil {
			req.AddCookie(cookie)
		}
		if apply != nil {
			apply(req)
		}
		rec := httptest.NewRecorder()
		f.handler.ServeHTTP(rec, req)
		return rec
	}
	const proxy, other = "192.0.2.1:1234", "198.51.100.9:1234"

	// A dead session cookie is dropped, so the browser stops presenting it.
	rec := from(other, "", func(r *http.Request) {
		r.AddCookie(&http.Cookie{Name: f.cookies["admin"].Name, Value: strings.Repeat("x", 43)})
	})
	f.expect(rec, http.StatusUnauthorized)
	if cookies := rec.Result().Cookies(); len(cookies) != 1 || cookies[0].Name != f.cookies["admin"].Name || cookies[0].MaxAge >= 0 {
		t.Fatalf("a dead session cookie was not cleared: %v", cookies)
	}

	// The admin's session passes once, which trusts it.
	f.expect(f.call(http.MethodGet, "/api/me", "", "admin", false), http.StatusOK)
	bad := "rqk_" + strings.Repeat("A", 43)
	for range authFailureLimit - 1 {
		f.expect(from(proxy, bad, nil), http.StatusUnauthorized)
	}
	f.expect(from(proxy, "rqk_short", nil), http.StatusUnauthorized) // malformed tokens count too
	rec = from(proxy, bad, nil)
	f.expect(rec, http.StatusTooManyRequests)
	if seconds, err := strconv.Atoi(rec.Header().Get("Retry-After")); err != nil || seconds < 1 || seconds > 60 {
		t.Fatalf("Retry-After %q", rec.Header().Get("Retry-After"))
	}
	if body := rec.Body.String(); body != "Too many failed sign-ins from this address. Try again later.\n" {
		t.Fatalf("429 body %q", body)
	}
	// Without a credential the answer is still the sign-in prompt.
	f.expect(from(proxy, "", nil), http.StatusUnauthorized)
	// The trusted session passes; a valid one not seen yet waits; other addresses are unaffected.
	f.expect(from(proxy, "admin", nil), http.StatusOK)
	f.expect(from(proxy, "viewer", nil), http.StatusTooManyRequests)
	f.expect(from(other, "viewer", nil), http.StatusOK)

	// A token is trusted when it is issued, so a new CLI login works at once.
	rec = f.call(http.MethodPost, "/api/tokens", `{"name":"cli","scope":"fleet:read","days":1}`, "admin", true)
	f.expect(rec, http.StatusCreated)
	var token struct {
		Secret string `json:"secret"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &token); err != nil {
		t.Fatal(err)
	}
	// It passes authentication; /api/me itself is for browser sessions only.
	f.expect(from(proxy, token.Secret, nil), http.StatusForbidden)
	// Revoking a token makes it fail like any other.
	var id int64
	if err := f.q.QueryRow("SELECT id FROM panel_tokens WHERE name = 'cli'").Scan(&id); err != nil {
		t.Fatal(err)
	}
	f.expect(f.call(http.MethodDelete, fmt.Sprintf("/api/tokens/%d", id), "", "admin", true), http.StatusNoContent)
	f.expect(from(proxy, token.Secret, nil), http.StatusUnauthorized)
	f.expect(from(proxy, token.Secret, nil), http.StatusTooManyRequests)
}

// The webhook signature is always checked: an address over the limit gets 429
// instead of 401 for its failures, and GitHub's deliveries still pass.
func TestWebhookThrottlesBadSignaturesAndAcceptsGitHub(t *testing.T) {
	q := testQueue(t)
	secret := []byte("fixture-secret")
	handler := webhook(q, &github{owner: "owner"}, secret, nil)
	const body = `{"zen":"Keep it logically awesome."}`
	send := func(sign func(*http.Request)) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(body))
		req.Header.Set("X-GitHub-Event", "ping")
		sign(req)
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, req)
		return rec
	}
	wrong := func(r *http.Request) { signWebhookFixture(r, []byte("wrong-key"), body) }
	missing := func(*http.Request) {}
	valid := func(r *http.Request) { signWebhookFixture(r, secret, body) }
	for range authFailureLimit {
		if rec := send(wrong); rec.Code != http.StatusUnauthorized {
			t.Fatalf("bad signature under the limit: HTTP %d", rec.Code)
		}
	}
	for _, sign := range []func(*http.Request){wrong, missing} {
		rec := send(sign)
		if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
			t.Fatalf("bad signature over the limit: HTTP %d, Retry-After %q", rec.Code, rec.Header().Get("Retry-After"))
		}
	}
	if rec := send(valid); rec.Code != http.StatusAccepted {
		t.Fatalf("a signed delivery from a throttled address: HTTP %d", rec.Code)
	}
}

func TestWorkerPollThrottlesBadTokensAndAcceptsTheWorker(t *testing.T) {
	fleet, _ := workerTestFleet(t)
	requests := workerRequests{t: t, handler: fleet.workers.route(http.NotFoundHandler()), session: rand.Text()}
	wrong := strings.Repeat("a", 64)
	for range authFailureLimit {
		if code := requests.pollFor(testWorkerName, wrong, "worker-engine", time.Second); code != http.StatusUnauthorized {
			t.Fatalf("bad token under the limit: HTTP %d", code)
		}
	}
	for _, token := range []string{wrong, "short"} {
		if code := requests.pollFor(testWorkerName, token, "worker-engine", time.Second); code != http.StatusTooManyRequests {
			t.Fatalf("bad token over the limit: HTTP %d", code)
		}
	}
	if code := requests.pollFor(testWorkerName, testWorkerToken, "worker-engine", 50*time.Millisecond); code != http.StatusOK {
		t.Fatalf("the worker's own poll from a throttled address: HTTP %d", code)
	}
}

// Enrollment codes are looked up in the database, so an address over the limit
// is refused first, except with a code the panel issued recently.
func TestWorkerEnrollmentThrottlesBadCodesAndAcceptsAnIssuedOne(t *testing.T) {
	t.Setenv("RUNQUILL_WORKER_AUTH_FILE", "")
	t.Setenv("RUNQUILL_WORKER_ENROLLMENT_URL", "https://workers.example.test")
	fixture := newPanelFixture(t)
	f := enrollmentTestFleet(t, fixture, "agent://builder")
	requests := workerRequests{t: t, handler: f.workers.route(http.NotFoundHandler())}
	digest := workerDigest(testWorkerToken)
	for range authFailureLimit {
		if code := requests.enroll("builder", workerSecret(), "engine", digest); code != http.StatusUnauthorized {
			t.Fatalf("unknown code under the limit: HTTP %d", code)
		}
	}
	for _, code := range []string{workerSecret(), "short"} {
		if status := requests.enroll("builder", code, "engine", digest); status != http.StatusTooManyRequests {
			t.Fatalf("bad code over the limit: HTTP %d", status)
		}
	}
	_, code := createTestWorkerEnrollment(t, fixture, "builder")
	if status := requests.enroll("builder", code, "engine", digest); status != http.StatusNoContent {
		t.Fatalf("an issued code from a throttled address: HTTP %d", status)
	}
}
