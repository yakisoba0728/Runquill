package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func issueTestWorkerCode(t *testing.T, fixture *panelFixture, path string) (workerEnrollmentCommand, string) {
	t.Helper()
	rec := fixture.call(http.MethodPost, path, "", "admin", true)
	fixture.expect(rec, http.StatusCreated)
	var result workerEnrollmentCommand
	if err := json.Unmarshal(rec.Body.Bytes(), &result); err != nil {
		t.Fatal(err)
	}
	code, _ := enrollmentCommandCode(result.Command)
	if !validHex32(code) || strings.Contains(result.StartCommand, code) || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatal("administrator did not receive a private, single enrollment code")
	}
	return result, code
}

// workerRequests drives the worker endpoints the way an agent does, in one session.
type workerRequests struct {
	t       *testing.T
	handler http.Handler
	session string
}

func (w workerRequests) enroll(name, code, engine, digest string) int {
	w.t.Helper()
	body, _ := json.Marshal(workerAuthority{Engine: engine, Digest: digest})
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1/worker/v1/"+name+"/enroll", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+code)
	rec := httptest.NewRecorder()
	w.handler.ServeHTTP(rec, req)
	return rec.Code
}

// poll reports whether the manager accepted token: an accepted poll waits for a task until the request is cancelled.
func (w workerRequests) poll(name, token, engine string) bool {
	return w.pollFor(name, token, engine, 50*time.Millisecond) != http.StatusUnauthorized
}

// pollFor answers the status of one poll cancelled after wait, or 200 when it was cancelled without an answer.
func (w workerRequests) pollFor(name, token, engine string, wait time.Duration) int {
	body, _ := json.Marshal(workerReport{Engine: engine, Session: w.session,
		Observation: workerObservation{Image: testWorkerImage, Containers: map[string]string{}}})
	ctx, cancel := context.WithTimeout(w.t.Context(), wait)
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "http://127.0.0.1/worker/v1/"+name+"/poll", bytes.NewReader(body))
	req.RemoteAddr = "127.0.0.1:1234"
	req.Header.Set("Authorization", "Bearer "+token)
	rec := httptest.NewRecorder()
	w.handler.ServeHTTP(rec, req)
	return rec.Code
}

// waitingPoll starts a poll with token and returns once it waits for a task; the channel receives its status.
func (w workerRequests) waitingPoll(remote *remoteWorker, name, token, engine string) <-chan int {
	w.t.Helper()
	status := make(chan int, 1)
	go func() { status <- w.pollFor(name, token, engine, 3*time.Second) }()
	for deadline := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
		remote.mu.Lock()
		polling := remote.polling
		remote.mu.Unlock()
		if polling {
			return status
		}
		if time.Now().After(deadline) {
			w.t.Fatal("the poll did not start waiting")
		}
	}
}

func expectEndedPoll(t *testing.T, status <-chan int) {
	t.Helper()
	select {
	case code := <-status:
		if code != http.StatusUnauthorized {
			t.Fatalf("a poll waiting with the old token answered HTTP %d", code)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a poll waiting with the old token was not ended")
	}
}

func auditedWorkerActions(t *testing.T, fixture *panelFixture) []string {
	t.Helper()
	rows, err := fixture.q.Query("SELECT action || ' ' || target FROM panel_audit WHERE action LIKE 'worker.%' ORDER BY id")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatal(err)
		}
		actions = append(actions, action)
	}
	return actions
}

func TestWorkerCredentialRotationKeepsTheOldTokenUntilTheWorkerEnrolls(t *testing.T) {
	t.Setenv("RUNQUILL_WORKER_AUTH_FILE", "")
	t.Setenv("RUNQUILL_WORKER_ENROLLMENT_URL", "https://workers.example.test")
	fixture := newPanelFixture(t)
	f := enrollmentTestFleet(t, fixture, "agent://builder,agent://other")
	worker := workerRequests{t, f.workers.route(http.NotFoundHandler()), rand.Text()}
	const rotate = "/api/hosts/builder/credentials/rotate"
	fixture.expect(fixture.call(http.MethodPost, rotate, "", "admin", true), http.StatusConflict)
	_, code := createTestWorkerEnrollment(t, fixture, "builder")
	oldToken, newToken := workerSecret(), workerSecret()
	if status := worker.enroll("builder", code, "engine", workerDigest(oldToken)); status != http.StatusNoContent {
		t.Fatalf("first enrollment: HTTP %d", status)
	}
	_, otherCode := createTestWorkerEnrollment(t, fixture, "other")
	if status := worker.enroll("other", otherCode, "other-engine", workerDigest(workerSecret())); status != http.StatusNoContent {
		t.Fatalf("other enrollment: HTTP %d", status)
	}

	fixture.expect(fixture.call(http.MethodPost, rotate, "", "", true), http.StatusUnauthorized)
	fixture.expect(fixture.call(http.MethodPost, rotate, "", "operator", true), http.StatusForbidden)
	fixture.expect(fixture.call(http.MethodPost, rotate, "", "admin", false), http.StatusForbidden)
	fixture.expect(fixture.call(http.MethodPost, "/api/hosts/unknown/credentials/rotate", "", "admin", true), http.StatusBadRequest)
	fixture.expect(fixture.call(http.MethodPost, "/api/hosts/builder/enrollment", "", "admin", true), http.StatusConflict)
	// Rotation does not wait for the worker to drain, because the new token must come from the same engine.
	if _, err := fixture.q.Exec("INSERT INTO docker_hosts (host, untracked_slots) VALUES ('agent://builder', 1)"); err != nil {
		t.Fatal(err)
	}
	result, rotation := issueTestWorkerCode(t, fixture, rotate)
	if !strings.Contains(result.Command, "--token-file 'runquill-builder.token.new'") ||
		!strings.HasSuffix(result.Command, "&& mv -f 'runquill-builder.token.new' 'runquill-builder.token'") ||
		!strings.Contains(result.StartCommand, "--token-file 'runquill-builder.token'") {
		t.Fatal("the rotation command does not enroll a new token file beside the running worker's")
	}
	if !worker.poll("builder", oldToken, "engine") {
		t.Fatal("issuing a rotation code revoked the current token")
	}
	checks := []struct {
		engine, digest string
		want           int
	}{
		{"other-engine", workerDigest(newToken), http.StatusPreconditionFailed},
		{"new-engine", workerDigest(newToken), http.StatusPreconditionFailed},
		{"engine", workerDigest(oldToken), http.StatusConflict},
		{"engine", workerDigest(newToken), http.StatusNoContent},
		{"engine", workerDigest(workerSecret()), http.StatusUnauthorized},
	}
	var waiting <-chan int
	for _, check := range checks {
		if check.want == http.StatusNoContent {
			waiting = worker.waitingPoll(f.workers.hosts["builder"], "builder", oldToken, "engine")
		}
		if status := worker.enroll("builder", rotation, check.engine, check.digest); status != check.want {
			t.Fatalf("rotation enrollment with engine %s: HTTP %d, want %d", check.engine, status, check.want)
		}
	}
	expectEndedPoll(t, waiting)
	if worker.poll("builder", oldToken, "engine") || !worker.poll("builder", newToken, "engine") {
		t.Fatal("the rotated token did not replace the old one")
	}
	var saved string
	if err := fixture.q.QueryRow("SELECT token_digest FROM worker_authorities WHERE host = 'builder'").Scan(&saved); err != nil || saved != workerDigest(newToken) {
		t.Fatal("the rotated token was not saved", err)
	}
	// Each used code is audited with its engine and kind; refused attempts are not.
	want := []string{"worker.enrollment.create agent://builder", "worker.enrollment.use agent://builder engine engine (first enrollment)",
		"worker.enrollment.create agent://other", "worker.enrollment.use agent://other engine other-engine (first enrollment)",
		"worker.enrollment.rotate agent://builder", "worker.enrollment.use agent://builder engine engine (rotation)"}
	if got := auditedWorkerActions(t, fixture); !slices.Equal(got, want) {
		t.Fatalf("audit = %q, want %q", got, want)
	}
	var workerActors int
	if err := fixture.q.QueryRow("SELECT count(*) FROM panel_audit WHERE action = 'worker.enrollment.use' AND actor = 0").Scan(&workerActors); err != nil || workerActors != 3 {
		t.Fatalf("enrollment uses with no panel actor: %d, %v", workerActors, err)
	}
}

func TestWorkerCredentialRevocationWaitsForRunnersAndStopsTheToken(t *testing.T) {
	t.Setenv("RUNQUILL_WORKER_AUTH_FILE", "")
	t.Setenv("RUNQUILL_WORKER_ENROLLMENT_URL", "https://workers.example.test")
	fixture := newPanelFixture(t)
	f := enrollmentTestFleet(t, fixture, testWorkerHost)
	worker := workerRequests{t, f.workers.route(http.NotFoundHandler()), rand.Text()}
	const revoke = "/api/hosts/builder/credentials"
	fixture.expect(fixture.call(http.MethodDelete, revoke, "", "admin", true), http.StatusConflict)
	_, code := createTestWorkerEnrollment(t, fixture, testWorkerName)
	token := workerSecret()
	if status := worker.enroll(testWorkerName, code, "engine", workerDigest(token)); status != http.StatusNoContent {
		t.Fatalf("enrollment: HTTP %d", status)
	}
	if observed, err := f.snapshot(t.Context()); err != nil || observed[0].WorkerCredential != "enrolled" {
		t.Fatal("an enrolled worker was not reported as revocable", err)
	}
	fixture.expect(fixture.call(http.MethodDelete, revoke, "", "", true), http.StatusUnauthorized)
	fixture.expect(fixture.call(http.MethodDelete, revoke, "", "operator", true), http.StatusForbidden)
	fixture.expect(fixture.call(http.MethodDelete, revoke, "", "admin", false), http.StatusForbidden)
	fixture.expect(fixture.call(http.MethodDelete, "/api/hosts/unknown/credentials", "", "admin", true), http.StatusBadRequest)

	// A reserved slot or a runner the worker reports keeps its credentials, as when removing a worker.
	if _, err := fixture.q.Exec("INSERT INTO docker_hosts (host, untracked_slots) VALUES (?, 1)", testWorkerHost); err != nil {
		t.Fatal(err)
	}
	fixture.expect(fixture.call(http.MethodDelete, revoke, "", "admin", true), http.StatusConflict)
	if _, err := fixture.q.Exec("UPDATE docker_hosts SET untracked_slots = 0"); err != nil {
		t.Fatal(err)
	}
	remote := f.workers.hosts[testWorkerName]
	remote.mu.Lock()
	remote.seen, remote.snapshot.Containers = time.Now(), map[string]string{testWorkerJob: "running"}
	remote.mu.Unlock()
	fixture.expect(fixture.call(http.MethodDelete, revoke, "", "admin", true), http.StatusConflict)
	remote.mu.Lock()
	remote.snapshot.Containers = map[string]string{}
	remote.mu.Unlock()
	// The scheduler holds the worker list during a tick.
	f.workers.operations.topology.RLock()
	fixture.expect(fixture.call(http.MethodDelete, revoke, "", "admin", true), http.StatusConflict)
	f.workers.operations.topology.RUnlock()
	if !worker.poll(testWorkerName, token, "engine") {
		t.Fatal("a refused revocation stopped the token")
	}

	_, rotation := issueTestWorkerCode(t, fixture, "/api/hosts/builder/credentials/rotate")
	waiting := worker.waitingPoll(remote, testWorkerName, token, "engine")
	fixture.expect(fixture.call(http.MethodDelete, revoke, "", "admin", true), http.StatusNoContent)
	expectEndedPoll(t, waiting)
	if worker.poll(testWorkerName, token, "engine") {
		t.Fatal("the revoked token still polls")
	}
	if status := worker.enroll(testWorkerName, rotation, "engine", workerDigest(workerSecret())); status != http.StatusUnauthorized {
		t.Fatalf("a rotation code outlived the revocation: HTTP %d", status)
	}
	var rows int
	if err := fixture.q.QueryRow("SELECT (SELECT count(*) FROM worker_authorities) + (SELECT count(*) FROM worker_enrollment_codes)").Scan(&rows); err != nil || rows != 0 {
		t.Fatal("revoked credentials or codes stayed in the queue", err)
	}
	observed, err := f.snapshot(t.Context())
	if err != nil || !observed[0].UnregisteredWorker || !observed[0].EnrollmentAvailable || observed[0].WorkerCredential != "" {
		t.Fatal("the revoked worker does not await a new enrollment", err)
	}
	if capacity, _ := fleetCapacity(observed, nil, nil, nil, 1); capacity[0].Occupied != 0 {
		t.Fatal("the revoked worker kept scheduler capacity")
	}
	fixture.expect(fixture.call(http.MethodDelete, revoke, "", "admin", true), http.StatusConflict)
	_, code = createTestWorkerEnrollment(t, fixture, testWorkerName)
	if status := worker.enroll(testWorkerName, code, "new-engine", workerDigest(workerSecret())); status != http.StatusNoContent {
		t.Fatalf("enrollment after revocation: HTTP %d", status)
	}
	want := []string{"worker.enrollment.create " + testWorkerHost, "worker.enrollment.use " + testWorkerHost + " engine engine (first enrollment)",
		"worker.enrollment.rotate " + testWorkerHost, "worker.credentials.revoke " + testWorkerHost, "worker.enrollment.create " + testWorkerHost,
		"worker.enrollment.use " + testWorkerHost + " engine new-engine (first enrollment)"}
	if got := auditedWorkerActions(t, fixture); !slices.Equal(got, want) {
		t.Fatalf("audit = %q, want %q", got, want)
	}
}

func TestFileWorkerCredentialsCannotBeRotatedOrRevokedFromThePanel(t *testing.T) {
	fixture := newPanelFixture(t)
	authFile := filepath.Join(t.TempDir(), "workers.json")
	if err := os.WriteFile(authFile, fmt.Appendf(nil, `{"builder":{"engine_id":"engine","token_sha256":%q}}`, workerDigest(testWorkerToken)), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUNQUILL_WORKER_AUTH_FILE", authFile)
	t.Setenv("RUNQUILL_WORKER_ENROLLMENT_URL", "https://workers.example.test")
	f := enrollmentTestFleet(t, fixture, testWorkerHost)
	for _, rec := range []*httptest.ResponseRecorder{
		fixture.call(http.MethodPost, "/api/hosts/builder/credentials/rotate", "", "admin", true),
		fixture.call(http.MethodDelete, "/api/hosts/builder/credentials", "", "admin", true),
	} {
		fixture.expect(rec, http.StatusConflict)
		if !strings.Contains(rec.Body.String(), "RUNQUILL_WORKER_AUTH_FILE") {
			t.Fatalf("the file credential refusal does not name the file: %s", rec.Body)
		}
	}
	if f.workers.hosts[testWorkerName].authority.Load() == nil {
		t.Fatal("the file credential was removed")
	}
	if observed, err := f.snapshot(t.Context()); err != nil || observed[0].WorkerCredential != "file" {
		t.Fatal("a file credential was not reported as such", err)
	}

	// Without an enrollment URL the manager would not start with an unregistered worker, so nothing is revoked.
	t.Setenv("RUNQUILL_WORKER_AUTH_FILE", "")
	t.Setenv("RUNQUILL_WORKER_ENROLLMENT_URL", "")
	if _, err := fixture.q.Exec("INSERT INTO worker_authorities VALUES (?, ?, ?)", testWorkerName, "engine", workerDigest(testWorkerToken)); err != nil {
		t.Fatal(err)
	}
	enrollmentTestFleet(t, fixture, testWorkerHost)
	rec := fixture.call(http.MethodDelete, "/api/hosts/builder/credentials", "", "admin", true)
	fixture.expect(rec, http.StatusConflict)
	if !strings.Contains(rec.Body.String(), "RUNQUILL_WORKER_ENROLLMENT_URL") {
		t.Fatalf("revocation without enrollment did not explain why: %s", rec.Body)
	}
	var kept int
	if err := fixture.q.QueryRow("SELECT count(*) FROM worker_authorities").Scan(&kept); err != nil || kept != 1 {
		t.Fatal("the refused revocation removed the credential", err)
	}
}
