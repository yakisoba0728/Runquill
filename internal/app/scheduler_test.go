package app

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func testGitHub(t *testing.T, handler http.HandlerFunc) *github {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	api := httptest.NewServer(handler)
	t.Cleanup(api.Close)
	return &github{base: api.URL, client: api.Client(), key: key, appID: "123", owner: "owner"}
}

func testQueue(t *testing.T) *queue {
	t.Helper()
	q, err := openQueue(filepath.Join(t.TempDir(), "queue.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	return q
}

func recordTestJob(t *testing.T, q *queue, id int64, route string, now time.Time) job {
	t.Helper()
	j := job{id: id, repository: "owner/repo", repositoryID: 2, installationID: 1, route: route}
	if _, err := q.record(t.Context(), j, now); err != nil {
		t.Fatal(err)
	}
	return j
}

func readJob(t *testing.T, q *queue, id int64) job {
	t.Helper()
	jobs, err := q.jobs(t.Context(), "WHERE job_id = ?", id)
	if err != nil || len(jobs) != 1 {
		t.Fatalf("read job %d: %+v, %v", id, jobs, err)
	}
	return jobs[0]
}

func TestSchedulerRetryHonoursGitHubRetryAt(t *testing.T) {
	q := testQueue(t)
	now := time.Unix(1_800_000_000, 0)
	j := recordTestJob(t, q, 1, "runquill-1-1-ci", now)
	s := &scheduler{queue: q}
	for _, test := range []struct {
		cause error
		want  time.Time
	}{
		{errors.New("docker unavailable"), now.Add(retryDelay)},
		{fmt.Errorf("provision: %w", &githubError{status: 403, retryAt: now.Add(10 * time.Minute)}), now.Add(10 * time.Minute)},
		{&githubError{status: 429, retryAt: now.Add(time.Second)}, now.Add(retryDelay)},
	} {
		if err := s.retry(t.Context(), j, now, "provision runner", test.cause); err != nil {
			t.Fatal(err)
		}
		got := readJob(t, q, j.id)
		if got.retryAt != test.want.Unix() || got.phase != queued || got.failure != "" ||
			got.retryReason != retryMessage("provision runner", test.cause) {
			t.Errorf("retry after %v: %+v, want retry at %d", test.cause, got, test.want.Unix())
		}
	}
}

func TestSchedulerRetryAtBackoffLimit(t *testing.T) {
	for _, tt := range []struct {
		name      string
		cancel    bool
		rateDelay time.Duration
		wantDelay time.Duration
	}{
		{"repeated launch failures", false, 0, maxLaunchDelay},
		{"GitHub rate limit exceeds backoff cap", false, time.Hour, time.Hour},
		{"cancelled attempt keeps existing retry", true, time.Hour, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := testQueue(t)
			now := time.Unix(1_800_000_000, 0)
			j := recordTestJob(t, q, 9, "runquill-1-1-ci", now)
			if _, err := q.ExecContext(t.Context(), `UPDATE jobs SET launch_failures = 20,
				retry_at = ?, retry_reason = 'previous attempt' WHERE job_id = ?`, now.Unix(), j.id); err != nil {
				t.Fatal(err)
			}
			want := readJob(t, q, j.id)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var wantErr error
			if tt.cancel {
				cancel()
				wantErr = context.Canceled
			}
			s := &scheduler{queue: q}
			cause := &githubError{status: http.StatusTooManyRequests, retryAt: now.Add(tt.rateDelay)}
			if err := s.retryAfter(ctx, want, now, "provision runner", cause, launchDelay(want.launchFailures), true); !errors.Is(err, wantErr) {
				t.Fatalf("retry returned %v, want %v", err, wantErr)
			}
			if !tt.cancel {
				want.launchFailures++
				want.retryAt = now.Add(tt.wantDelay).Unix()
				want.retryReason = retryMessage("provision runner", cause)
			}
			if got := readJob(t, q, j.id); got != want {
				t.Fatalf("stored job = %+v, want %+v", got, want)
			}
		})
	}
}

func TestSchedulerDoesNotClaimJobCancelledDuringLookup(t *testing.T) {
	q := testQueue(t)
	now := time.Unix(1_800_000_000, 0)
	j := recordTestJob(t, q, 9, "runquill-1-1-ci", now)
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/1/access_tokens":
			fmt.Fprint(w, `{"token":"stub"}`)
		case "GET /repos/owner/repo":
			fmt.Fprint(w, `{"id":2,"private":true,"owner":{"login":"owner"}}`)
		case "GET /repos/owner/repo/actions/jobs/9":
			if changed, err := q.fail(r.Context(), j.id, now, "cancelled by operator"); err != nil || !changed {
				t.Errorf("cancel while checking job: changed %v, error %v", changed, err)
				w.WriteHeader(http.StatusInternalServerError)
				return
			}
			fmt.Fprint(w, `{"status":"queued"}`)
		default:
			t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	s := &scheduler{queue: q, github: gh}
	if claimed, err := s.launch(t.Context(), j, "local", defaultWorkerPool, now); err != nil || claimed {
		t.Fatalf("launch after cancellation: claimed %v, error %v", claimed, err)
	}
	if got := readJob(t, q, j.id); got.phase != completed || got.runnerName != "" || got.failure != "cancelled by operator" {
		t.Fatalf("job after cancellation: %+v", got)
	}
}

// A re-run keeps the run's labels, so a completed job's idle runner can take the new job.
func TestSchedulerKeepsBusyRunnerOfCompletedJob(t *testing.T) {
	const runner = "runquill-9-0123456789ab"
	for _, tt := range []struct {
		lookup  int
		busy    bool
		removed bool
	}{
		{http.StatusOK, true, false},
		{http.StatusOK, false, true},
		{http.StatusServiceUnavailable, false, false},
	} {
		t.Run(fmt.Sprintf("status %d busy %v", tt.lookup, tt.busy), func(t *testing.T) {
			q := testQueue(t)
			ctx := t.Context()
			now := time.Unix(1_800_000_000, 0)
			j := recordTestJob(t, q, 9, "runquill-1-1-ci", now)
			if _, err := q.ExecContext(ctx, `UPDATE jobs SET phase = ?, changed_at = ?, runner_name = ?, runner_host = 'local',
				runner_id = 55, launched_at = ? WHERE job_id = ?`, completed, now.Add(-time.Minute).Unix(), runner,
				now.Add(-2*time.Minute).Unix(), j.id); err != nil {
				t.Fatal(err)
			}
			var deleted atomic.Int32
			gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /app/installations/1/access_tokens":
					fmt.Fprint(w, `{"token":"stub"}`)
				case "GET /repos/owner/repo/actions/runners":
					w.WriteHeader(tt.lookup)
					fmt.Fprintf(w, `{"runners":[{"id":55,"name":%q,"busy":%v}]}`, runner, tt.busy)
				case "DELETE /repos/owner/repo/actions/runners/55":
					deleted.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{runner: "running"}}}}
			s := &scheduler{queue: q, github: gh, runtime: runtime}
			if err := s.tick(ctx, now); err != nil {
				t.Fatal(err)
			}
			got := readJob(t, q, j.id)
			if tt.removed {
				if len(runtime.removed) != 1 || deleted.Load() != 1 || got.runnerName != "" {
					t.Fatalf("idle runner kept: removed %v, deleted %d, job %+v", runtime.removed, deleted.Load(), got)
				}
			} else if len(runtime.removed) != 0 || deleted.Load() != 0 || got.runnerName != runner {
				t.Fatalf("runner removed: removed %v, deleted %d, job %+v", runtime.removed, deleted.Load(), got)
			}
		})
	}
}

func TestSchedulerReconcilesLeaseOnRecordedHost(t *testing.T) {
	const runner = "runquill-9-0123456789ab"
	for _, tt := range []struct {
		name      string
		owner     string
		local     map[string]string
		other     map[string]string
		wantOwner string
		removed   bool
		// released is a lease cleaned up without removing a container: the owner does not have it.
		released bool
	}{
		{"owner offline", "local", nil, map[string]string{}, "local", false, false},
		// Only the owner's report counts once the owner is observed: a compromised agent:// worker that
		// reports another host's runner name must not keep that lease from being cleaned up.
		{"runner reported only by another host", "local", map[string]string{}, map[string]string{runner: "running"}, "", false, true},
		{"legacy lease adopts observed host", "", map[string]string{runner: "running"}, nil, "local", false, false},
		{"legacy lease reported by two hosts", "", map[string]string{runner: "running"}, map[string]string{runner: "running"}, "", false, false},
		{"duplicate on another host", "local", map[string]string{runner: "exited"}, map[string]string{runner: "running"}, "", true, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := testQueue(t)
			ctx := t.Context()
			now := time.Unix(1_800_000_000, 0)
			j := recordTestJob(t, q, 9, "runquill-1-1-ci", now)
			if _, err := q.ExecContext(ctx, `UPDATE jobs SET phase = ?, runner_name = ?, runner_host = nullif(?, ''),
				runner_id = 55, launched_at = ? WHERE job_id = ?`, completed, runner, tt.owner, now.Unix(), j.id); err != nil {
				t.Fatal(err)
			}
			var deleted atomic.Int32
			gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /app/installations/1/access_tokens":
					fmt.Fprint(w, `{"token":"stub"}`)
				case "DELETE /repos/owner/repo/actions/runners/55":
					deleted.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			runtime := &testRuntime{hosts: []dockerHostSnapshot{
				{Name: "local", Containers: tt.local}, {Name: "other", Containers: tt.other},
			}}
			s := &scheduler{queue: q, github: gh, runtime: runtime}
			if err := s.tick(ctx, now); err != nil {
				t.Fatal(err)
			}
			got := readJob(t, q, j.id)
			if got.runnerHost != tt.wantOwner || got.phase != completed {
				t.Fatalf("reconciled job = %+v, want host %q and completed phase", got, tt.wantOwner)
			}
			if tt.removed || tt.released {
				removed := 0
				if tt.removed {
					removed = 1
				}
				if got.runnerName != "" || got.runnerID != 0 || got.launchedAt != 0 || deleted.Load() != 1 ||
					len(runtime.removed) != removed || tt.local[runner] != "" || tt.other[runner] != "running" {
					t.Fatalf("cleanup left job %+v, removed %v and deleted %d registrations", got, runtime.removed, deleted.Load())
				}
			} else if got.runnerName != runner || got.runnerID != 55 || deleted.Load() != 0 || len(runtime.removed) != 0 {
				t.Fatalf("cleanup altered lease %+v, removed %v and deleted %d registrations", got, runtime.removed, deleted.Load())
			}
		})
	}
}

func TestGitHubRemoveFindsRunnerByNameWithoutID(t *testing.T) {
	var deleted []string
	var mu sync.Mutex
	const name = "runquill-5-0123456789ab"
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/1/access_tokens":
			fmt.Fprint(w, `{"token":"stub"}`)
		case "GET /repos/owner/repo/actions/runners":
			if r.URL.Query().Get("name") == name {
				fmt.Fprintf(w, `{"runners":[{"id":3,"name":"runquill-5-other"},{"id":77,"name":%q}]}`, name)
				return
			}
			fmt.Fprint(w, `{"runners":[]}`)
		default:
			if r.Method == http.MethodDelete {
				mu.Lock()
				deleted = append(deleted, r.URL.Path)
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
			t.Errorf("unexpected API request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	j := job{id: 5, repository: "owner/repo", repositoryID: 2, installationID: 1, runnerName: name}
	if err := gh.remove(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	j.runnerName = "runquill-5-ffffffffffff"
	if err := gh.remove(t.Context(), j); err != nil {
		t.Fatal(err)
	}
	if len(deleted) != 1 || deleted[0] != "/repos/owner/repo/actions/runners/77" {
		t.Fatalf("deleted %v, want only the runner named %s", deleted, name)
	}
}

type failingStartRuntime struct {
	*testRuntime
	err error
}

func (r *failingStartRuntime) startOn(ctx context.Context, host, name, jit string) error {
	if r.err != nil {
		return r.err
	}
	return r.testRuntime.startOn(ctx, host, name, jit)
}

func TestSchedulerReleasesRunnerWhenStartFailsAfterProvisioning(t *testing.T) {
	var deleted atomic.Int32
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/1/access_tokens":
			fmt.Fprint(w, `{"token":"stub"}`)
		case "GET /repos/owner/repo":
			fmt.Fprint(w, `{"id":2,"private":true,"owner":{"login":"owner"}}`)
		case "GET /repos/owner/repo/actions/jobs/9":
			fmt.Fprint(w, `{"status":"queued"}`)
		case "POST /repos/owner/repo/actions/runners/generate-jitconfig":
			fmt.Fprint(w, `{"runner":{"id":55},"encoded_jit_config":"test-config"}`)
		case "DELETE /repos/owner/repo/actions/runners/55":
			deleted.Add(1)
			w.WriteHeader(http.StatusNoContent)
		default:
			t.Errorf("unexpected API request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	q := testQueue(t)
	now := time.Now()
	recordTestJob(t, q, 9, "runquill-1-1-ci", now)
	runtime := &failingStartRuntime{&testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{}}}},
		errors.New("docker create failed")}
	s := &scheduler{queue: q, github: gh, runtime: runtime, limit: 1}
	if err := s.tick(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	leased := readJob(t, q, 9)
	if leased.runnerName == "" || leased.runnerID != 55 || leased.phase != queued ||
		leased.retryAt != now.Add(retryDelay).Unix() || !strings.Contains(leased.retryReason, "docker create failed") {
		t.Fatalf("failed start must keep the lease for cleanup and retry later: %+v", leased)
	}
	later := now.Add(retryDelay + time.Second)
	if err := s.tick(t.Context(), later); err != nil {
		t.Fatal(err)
	}
	released := readJob(t, q, 9)
	if released.runnerName != "" || released.runnerID != 0 || deleted.Load() != 1 || released.phase != queued ||
		released.retryAt != later.Add(retryDelay).Unix() {
		t.Fatalf("missing container must release the lease and GitHub registration: %+v, deletes=%d", released, deleted.Load())
	}
	runtime.err = nil
	if err := s.tick(t.Context(), later.Add(retryDelay)); err != nil {
		t.Fatal(err)
	}
	if started := readJob(t, q, 9); len(runtime.started) != 1 || started.runnerName != runtime.started[0] || started.retryReason != "" {
		t.Fatalf("job was not relaunched after the start failure: %+v, started %v", started, runtime.started)
	}
	rows, err := readStatusJobs(t.Context(), q.DB)
	if err != nil || len(rows) != 1 {
		t.Fatalf("read status after successful retry: %v, %v", rows, err)
	}
	row := rows[0]
	if row.jitRequestedMS == 0 || row.jitRegisteredMS < row.jitRequestedMS || row.runnerLaunchMS < row.jitRegisteredMS {
		t.Fatalf("successful retry did not record ordered registration and launch: %+v", row)
	}
}

func TestSchedulerRecordsJITRequestWhenRegistrationFails(t *testing.T) {
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/1/access_tokens":
			fmt.Fprint(w, `{"token":"stub"}`)
		case "GET /repos/owner/repo":
			fmt.Fprint(w, `{"id":2,"private":true,"owner":{"login":"owner"}}`)
		case "GET /repos/owner/repo/actions/jobs/9":
			fmt.Fprint(w, `{"status":"queued"}`)
		case "POST /repos/owner/repo/actions/runners/generate-jitconfig":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			t.Errorf("unexpected API request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	q := testQueue(t)
	now := time.Now()
	recordTestJob(t, q, 9, "runquill-1-1-ci", now)
	runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{}}}}
	s := scheduler{queue: q, github: gh, runtime: runtime, limit: 1}
	if err := s.tick(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	rows, err := readStatusJobs(t.Context(), q.DB)
	if err != nil || len(rows) != 1 {
		t.Fatalf("read status after failed registration: %v, %v", rows, err)
	}
	row := rows[0]
	if row.jitRequestedMS == 0 || row.jitRegisteredMS != 0 || row.runnerLaunchMS != 0 || len(runtime.started) != 0 {
		t.Fatalf("failed registration should record only the attempted stage: %+v", row)
	}
}

func TestSchedulerFailsJobsThatCannotRun(t *testing.T) {
	q := testQueue(t)
	now := time.Now()
	recordTestJob(t, q, 1, "runquill-1-1-pool__missing__build", now)
	recordTestJob(t, q, 2, "runquill-1-1-old", now.Add(-queueExpiry-time.Minute))
	if _, err := q.ExecContext(t.Context(), "UPDATE jobs SET retry_reason = 'provision runner: boom', retry_at = ? WHERE job_id = 2",
		now.Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	recordTestJob(t, q, 3, "runquill-1-1-waiting", now)
	runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Pool: defaultWorkerPool, Containers: map[string]string{}}}}
	// The default pool has no capacity so only selection and expiry run.
	s := &scheduler{queue: q, github: &github{}, runtime: runtime, limit: 1, hostLimits: map[string]int{"local": 1},
		pools: workerPools{defaultWorkerPool: {}}}
	runtime.hosts[0].Containers["busy"] = "running"
	if err := s.tick(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if j := readJob(t, q, 2); j.phase != completed || j.failure != "not started within 24 hours; last error: provision runner: boom" {
		t.Errorf("expired job: %+v", j)
	}
	if j := readJob(t, q, 3); j.phase != queued || j.failure != "" {
		t.Errorf("waiting job must stay queued: %+v", j)
	}
	delete(runtime.hosts[0].Containers, "busy")
	if _, err := q.ExecContext(t.Context(), "UPDATE jobs SET retry_at = ? WHERE job_id = 3", now.Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := s.tick(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	// Fixing the pool settings must be able to start the job, so it waits instead of failing.
	if j := readJob(t, q, 1); j.phase != queued || j.failure != "" ||
		j.retryReason != `select worker pool: worker pool "missing" is not configured` {
		t.Errorf("unconfigured pool must keep waiting with a reason: %+v", j)
	}
	// A late webhook cannot reopen or clear a failed job.
	if _, err := q.record(t.Context(), job{id: 2, repository: "owner/repo", repositoryID: 2, installationID: 1,
		route: "runquill-1-1-old", phase: completed}, now); err != nil {
		t.Fatal(err)
	}
	if j := readJob(t, q, 2); j.phase != completed || j.failure == "" {
		t.Errorf("webhook cleared the failure: %+v", j)
	}
}

func TestGitHubTokenCache(t *testing.T) {
	var mints, unauthorized atomic.Int32
	var lifetime atomic.Int64
	lifetime.Store(int64(time.Hour))
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/1/access_tokens":
			expires := time.Now().Add(time.Duration(lifetime.Load()))
			fmt.Fprintf(w, `{"token":"token-%d","expires_at":%q}`, mints.Add(1), expires.Format(time.RFC3339))
		case "GET /repos/owner/repo":
			if unauthorized.Load() > 0 {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			fmt.Fprint(w, `{"id":2}`)
		default:
			t.Errorf("unexpected API request %s %s", r.Method, r.URL)
		}
	})
	gh.ready = &readiness{}
	j := job{id: 1, repository: "owner/repo", repositoryID: 2, installationID: 1}
	for range 3 {
		if token, err := gh.token(t.Context(), j); err != nil || token != "token-1" {
			t.Fatalf("token %q, %v", token, err)
		}
	}
	other := j
	other.repositoryID = 3
	if token, err := gh.token(t.Context(), other); err != nil || token != "token-2" || mints.Load() != 2 {
		t.Fatalf("tokens for different repositories must not be shared: %q, %v", token, err)
	}
	unauthorized.Store(1)
	if _, _, err := gh.eligible(t.Context(), j, "token-1"); err == nil {
		t.Fatal("expected 401")
	}
	if token, err := gh.token(t.Context(), j); err != nil || token != "token-3" {
		t.Fatalf("a rejected token must be replaced: %q, %v", token, err)
	}
	lifetime.Store(int64(tokenRefreshMargin - time.Second))
	gh.tokens = nil
	for range 2 {
		if _, err := gh.token(t.Context(), j); err != nil {
			t.Fatal(err)
		}
	}
	if mints.Load() != 5 {
		t.Fatalf("tokens near expiry must be refreshed: %d mints", mints.Load())
	}
	lifetime.Store(int64(time.Hour))
	gh.repositoryScope = scopeSelected
	for range 2 {
		if _, err := gh.token(t.Context(), j); err != nil {
			t.Fatal(err)
		}
	}
	if mints.Load() != 7 {
		t.Fatalf("selected installations must mint to notice removed repositories: %d mints", mints.Load())
	}
	if report := gh.ready.report(time.Now()); report.GitHubAuth != "ok" {
		t.Fatalf("successful token mint not recorded: %+v", report)
	}
}

func TestSchedulerStopsCallingGitHubAfterRateLimit(t *testing.T) {
	reset := time.Now().Add(10 * time.Minute).Unix()
	var calls atomic.Int32
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/1/access_tokens":
			fmt.Fprintf(w, `{"token":"stub","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case "GET /repos/owner/repo":
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset, 10))
			w.WriteHeader(http.StatusForbidden)
		default:
			t.Errorf("unexpected API request %s %s", r.Method, r.URL)
		}
	})
	gh.ready = &readiness{}
	q := testQueue(t)
	now := time.Now()
	for id := range int64(3) {
		recordTestJob(t, q, id+1, "runquill-1-1-ci", now)
	}
	runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{}}}}
	s := &scheduler{queue: q, github: gh, runtime: runtime, limit: 3}
	if err := s.tick(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if calls.Load() != 2 {
		t.Fatalf("scheduler kept calling GitHub after a rate limit: %d calls", calls.Load())
	}
	if j := readJob(t, q, 1); j.retryAt != reset+1 || j.launchFailures != 0 {
		t.Errorf("limited job retry at %d after %d launch failures, want %d after none", j.retryAt, j.launchFailures, reset+1)
	}
	for _, id := range []int64{2, 3} {
		if j := readJob(t, q, id); j.retryAt != 0 || j.retryReason != "" {
			t.Errorf("job %d must wait untouched: %+v", id, j)
		}
	}
	err := gh.request(withRateGate(t.Context()), http.MethodGet, "/repos/owner/repo", "stub", nil, nil)
	var apiErr *githubError
	if !errors.As(err, &apiErr) || !apiErr.deferred || apiErr.retryAt.Unix() != reset+1 || calls.Load() != 2 {
		t.Fatalf("scheduler request during backoff reached GitHub or lost its retry time: %v", err)
	}
	// Webhook verification and the poller keep their own handling of GitHub's answer.
	if err := gh.request(t.Context(), http.MethodGet, "/repos/owner/repo", "stub", nil, nil); !errors.As(err, &apiErr) ||
		apiErr.deferred || calls.Load() != 3 {
		t.Fatalf("ungated request was deferred: %v", err)
	}
	if report := gh.ready.report(time.Now()); !report.Ready || report.Scheduler != "ok" {
		t.Fatalf("a rate-limited tick is still a successful tick: %+v", report)
	}
}

func TestSchedulerFailsJobsOfIneligibleRepositories(t *testing.T) {
	for _, test := range []struct {
		organization bool
		repo, reason string
	}{
		{false, `{"id":2,"private":false,"owner":{"login":"owner"}}`, "repository is public"},
		{false, `{"id":2,"private":true,"archived":true,"owner":{"login":"owner"}}`, "repository is archived"},
		{false, `{"id":2,"private":true,"disabled":true,"owner":{"login":"owner"}}`, "repository is disabled"},
		{false, `{"id":3,"private":true,"owner":{"login":"owner"}}`, "GitHub repository ID is 3, not 2"},
		{true, `{"id":2,"private":true,"visibility":"internal","owner":{"login":"owner"}}`, "repository is internal"},
	} {
		gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.Method + " " + r.URL.Path {
			case "GET /repos/owner/repo/installation":
				fmt.Fprint(w, `{"id":1,"account":{"login":"owner","type":"Organization"},"repository_selection":"all"}`)
			case "POST /app/installations/1/access_tokens":
				fmt.Fprint(w, `{"token":"stub"}`)
			case "GET /repos/owner/repo":
				fmt.Fprint(w, test.repo)
			default:
				t.Errorf("unexpected API request %s %s", r.Method, r.URL)
				w.WriteHeader(http.StatusNotFound)
			}
		})
		gh.organization = test.organization
		q := testQueue(t)
		now := time.Now()
		recordTestJob(t, q, 9, "runquill-1-1-ci", now)
		runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{}}}}
		s := &scheduler{queue: q, github: gh, runtime: runtime, limit: 1}
		if err := s.tick(t.Context(), now); err != nil {
			t.Fatal(err)
		}
		// The panel must show why the job never ran instead of a plain completion.
		want := "repository is no longer eligible: " + test.reason
		if j := readJob(t, q, 9); j.phase != completed || j.failure != want || j.runnerName != "" || len(runtime.started) != 0 {
			t.Errorf("ineligible repository %s: %+v, want failure %q", test.repo, j, want)
		}
	}
}

// A runner that took another job with its label stays busy for as long as that job runs.
func TestSchedulerRechecksBusyRunnerSparingly(t *testing.T) {
	const runner = "runquill-9-0123456789ab"
	for _, tt := range []struct {
		name  string
		phase phase
	}{
		{"completed job", completed},
		{"idle queued job", queued},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := testQueue(t)
			ctx := t.Context()
			start := time.Unix(1_800_000_000, 0)
			j := recordTestJob(t, q, 9, "runquill-1-1-ci", start)
			if _, err := q.ExecContext(ctx, `UPDATE jobs SET phase = ?, changed_at = ?, runner_name = ?, runner_host = 'local',
				runner_id = 55, launched_at = ? WHERE job_id = ?`, tt.phase, start.Add(-10*time.Minute).Unix(), runner,
				start.Add(-10*time.Minute).Unix(), j.id); err != nil {
				t.Fatal(err)
			}
			var lookups, calls atomic.Int32
			gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				switch r.Method + " " + r.URL.Path {
				case "POST /app/installations/1/access_tokens":
					fmt.Fprintf(w, `{"token":"stub","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
				case "GET /repos/owner/repo/actions/jobs/9":
					fmt.Fprint(w, `{"status":"queued"}`)
				case "GET /repos/owner/repo/actions/runners":
					lookups.Add(1)
					fmt.Fprintf(w, `{"runners":[{"id":55,"name":%q,"busy":true}]}`, runner)
				default:
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{runner: "running"}}}}
			s := &scheduler{queue: q, github: gh, runtime: runtime}
			const span, step = 10 * time.Minute, 2 * time.Second
			for now := start; now.Before(start.Add(span)); now = now.Add(step) {
				if err := s.tick(ctx, now); err != nil {
					t.Fatal(err)
				}
			}
			if want := int32(span/busyRunnerRecheck) + 1; lookups.Load() > want || lookups.Load() < want-2 {
				t.Fatalf("looked up the busy runner %d times in %v, want about %d", lookups.Load(), span, want)
			}
			if calls.Load() > 3*lookups.Load()+1 {
				t.Fatalf("%d GitHub requests for %d runner lookups", calls.Load(), lookups.Load())
			}
			got := readJob(t, q, j.id)
			if got.runnerName != runner || got.retryReason != busyRunnerReason || len(runtime.removed) != 0 {
				t.Fatalf("busy runner lease changed: %+v, removed %v", got, runtime.removed)
			}
		})
	}
}

// recordingRuntime logs runner removals in order with the GitHub requests of the same test.
type recordingRuntime struct {
	*testRuntime
	record func(string)
}

func (r *recordingRuntime) removeOn(ctx context.Context, host, name string) error {
	r.record("remove container")
	return r.testRuntime.removeOn(ctx, host, name)
}

// GitHub can give an idle runner a job until its registration is deleted, so the container goes last.
func TestSchedulerDeletesIdleRunnerRegistrationBeforeContainer(t *testing.T) {
	const runner = "runquill-9-0123456789ab"
	for _, tt := range []struct {
		name   string
		delete int
		want   []string
	}{
		{"idle runner", http.StatusNoContent, []string{"delete registration", "remove container"}},
		{"job assigned after lookup", http.StatusUnprocessableEntity, []string{"delete registration"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := testQueue(t)
			ctx := t.Context()
			now := time.Unix(1_800_000_000, 0)
			j := recordTestJob(t, q, 9, "runquill-1-1-ci", now)
			if _, err := q.ExecContext(ctx, `UPDATE jobs SET phase = ?, changed_at = ?, runner_name = ?, runner_host = 'local',
				runner_id = 55, launched_at = ? WHERE job_id = ?`, completed, now.Add(-time.Minute).Unix(), runner,
				now.Add(-2*time.Minute).Unix(), j.id); err != nil {
				t.Fatal(err)
			}
			var mu sync.Mutex
			var events []string
			record := func(event string) {
				mu.Lock()
				defer mu.Unlock()
				events = append(events, event)
			}
			gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /app/installations/1/access_tokens":
					fmt.Fprint(w, `{"token":"stub"}`)
				case "GET /repos/owner/repo/actions/runners":
					fmt.Fprintf(w, `{"runners":[{"id":55,"name":%q,"busy":false}]}`, runner)
				case "DELETE /repos/owner/repo/actions/runners/55":
					record("delete registration")
					w.WriteHeader(tt.delete)
				default:
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			runtime := &recordingRuntime{&testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{runner: "running"}}}}, record}
			s := &scheduler{queue: q, github: gh, runtime: runtime}
			if err := s.tick(ctx, now); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			defer mu.Unlock()
			if fmt.Sprint(events) != fmt.Sprint(tt.want) {
				t.Fatalf("cleanup steps %v, want %v", events, tt.want)
			}
			got := readJob(t, q, j.id)
			if tt.delete == http.StatusNoContent {
				if got.runnerName != "" {
					t.Fatalf("idle runner lease kept: %+v", got)
				}
				return
			}
			if got.runnerName != runner || got.retryAt != now.Add(busyRunnerRecheck).Unix() || got.retryReason != busyRunnerReason {
				t.Fatalf("runner that took a job must keep its lease and wait: %+v", got)
			}
		})
	}
}

// A job another runner took has no lease, so nothing else asks GitHub how it ended in polling-only mode.
func TestSchedulerCompletesUnleasedJobsFromGitHub(t *testing.T) {
	q := testQueue(t)
	ctx := t.Context()
	start := time.Unix(1_800_000_000, 0)
	for id, changed := range map[int64]time.Duration{9: 12 * time.Minute, 10: 11 * time.Minute, 11: 10 * time.Minute, 12: 0} {
		recordTestJob(t, q, id, fmt.Sprintf("runquill-1-%d-ci", id), start)
		if _, err := q.ExecContext(ctx, "UPDATE jobs SET phase = ?, changed_at = ? WHERE job_id = ?",
			inProgress, start.Add(-changed).Unix(), id); err != nil {
			t.Fatal(err)
		}
	}
	var checks [13]atomic.Int32
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		var id int
		_, scanErr := fmt.Sscanf(r.URL.Path, "/repos/owner/repo/actions/jobs/%d", &id)
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/1/access_tokens":
			fmt.Fprintf(w, `{"token":"stub","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
		case r.Method == http.MethodGet && scanErr == nil && id >= 9 && id <= 12:
			checks[id].Add(1)
			switch id {
			case 9:
				fmt.Fprint(w, `{"status":"completed","conclusion":"success","completed_at":"2027-01-15T08:00:00Z"}`)
			case 11:
				w.WriteHeader(http.StatusNotFound)
			default:
				fmt.Fprint(w, `{"status":"in_progress"}`)
			}
		default:
			t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	s := &scheduler{queue: q, github: gh, runtime: &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{}}}}}
	if err := s.tick(ctx, start); err != nil {
		t.Fatal(err)
	}
	if checks[9].Load() != 1 || checks[10].Load() != 1 || checks[11].Load() != 0 || checks[12].Load() != 0 {
		t.Fatalf("first pass checked jobs 9-12 %d, %d, %d, %d times, want the two oldest once",
			checks[9].Load(), checks[10].Load(), checks[11].Load(), checks[12].Load())
	}
	const span, step = 2 * time.Hour, 30 * time.Second
	for now := start.Add(step); now.Before(start.Add(span)); now = now.Add(step) {
		if err := s.tick(ctx, now); err != nil {
			t.Fatal(err)
		}
		if now.Before(start.Add(unleasedRecheck)) && checks[12].Load() != 0 {
			t.Fatalf("job 12 checked %v after its last change", now.Sub(start))
		}
	}
	var conclusion string
	if err := q.QueryRowContext(ctx, "SELECT coalesce(conclusion, '') FROM jobs WHERE job_id = 9").Scan(&conclusion); err != nil {
		t.Fatal(err)
	}
	if j := readJob(t, q, 9); j.phase != completed || conclusion != "success" || checks[9].Load() != 1 {
		t.Fatalf("completed job: %+v, conclusion %q, %d checks", j, conclusion, checks[9].Load())
	}
	if j := readJob(t, q, 11); j.phase != completed || checks[11].Load() != 1 {
		t.Fatalf("deleted job: %+v, %d checks", j, checks[11].Load())
	}
	// A running job is checked after 11, 22, 44 and 88 minutes without a change, then hourly.
	for _, id := range []int64{10, 12} {
		if j := readJob(t, q, id); j.phase != inProgress || checks[id].Load() < 2 || checks[id].Load() > 6 {
			t.Fatalf("running job %d: %+v, %d checks in %v", id, j, checks[id].Load(), span)
		}
	}
}

// Usage is bucketed and pruned by changed_at, so a late check must not move the job to the day it noticed.
func TestSchedulerUnleasedJobKeepsGitHubCompletionTime(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	changed := now.Add(-3 * 24 * time.Hour)
	for _, tt := range []struct {
		name        string
		completedAt string
		want        time.Time
	}{
		{"GitHub completion time", now.Add(-2 * 24 * time.Hour).UTC().Format(time.RFC3339), now.Add(-2 * 24 * time.Hour)},
		{"never before the last change", now.Add(-4 * 24 * time.Hour).UTC().Format(time.RFC3339), changed},
		{"never in the future", now.Add(time.Hour).UTC().Format(time.RFC3339), now},
		{"missing completion time", "", now},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := testQueue(t)
			j := recordTestJob(t, q, 9, "runquill-1-1-ci", now)
			if _, err := q.ExecContext(t.Context(), "UPDATE jobs SET phase = ?, changed_at = ? WHERE job_id = ?",
				inProgress, changed.Unix(), j.id); err != nil {
				t.Fatal(err)
			}
			gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /app/installations/1/access_tokens":
					fmt.Fprint(w, `{"token":"stub"}`)
				case "GET /repos/owner/repo/actions/jobs/9":
					fmt.Fprintf(w, `{"status":"completed","conclusion":"success","completed_at":%q}`, tt.completedAt)
				default:
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			s := &scheduler{queue: q, github: gh}
			if err := s.recheckUnleased(t.Context(), now); err != nil {
				t.Fatal(err)
			}
			if got := readJob(t, q, j.id); got.phase != completed || got.changedAt != tt.want.Unix() {
				t.Fatalf("completed job changed at %v, want %v", time.Unix(got.changedAt, 0).UTC(), tt.want.UTC())
			}
		})
	}
}

// A repository removed from a selected installation is discarded, as reconcile does for a leased job.
func TestSchedulerDiscardsUnleasedJobOutsideInstallation(t *testing.T) {
	q := testQueue(t)
	now := time.Unix(1_800_000_000, 0)
	j := recordTestJob(t, q, 9, "runquill-1-1-ci", now)
	if _, err := q.ExecContext(t.Context(), "UPDATE jobs SET phase = ?, changed_at = ? WHERE job_id = ?",
		inProgress, now.Add(-time.Hour).Unix(), j.id); err != nil {
		t.Fatal(err)
	}
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/1/access_tokens":
			w.WriteHeader(http.StatusUnprocessableEntity)
		case "GET /repos/owner/repo/installation":
			w.WriteHeader(http.StatusNotFound)
		default:
			t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	gh.repositoryScope = scopeSelected
	s := &scheduler{queue: q, github: gh}
	if err := s.recheckUnleased(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if jobs, err := q.jobs(t.Context(), "WHERE job_id = ?", j.id); err != nil || len(jobs) != 0 {
		t.Fatalf("job outside the installation kept: %+v, %v", jobs, err)
	}
}

// The busy wait describes the runner, not the job, so it ends once GitHub shows the job running
// and never becomes the reason a released job waits or fails.
func TestSchedulerClearsBusyRunnerReason(t *testing.T) {
	const runner = "runquill-9-0123456789ab"
	for _, tt := range []struct {
		name, state, status string
		wantPhase           phase
		wantLease           string
		wantReason          string
	}{
		{"job started on the runner", "running", "in_progress", inProgress, runner, ""},
		{"runner released while the job is queued", "", "queued", queued, "", "runner became unavailable while the job was queued"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := testQueue(t)
			now := time.Unix(1_800_000_000, 0)
			j := recordTestJob(t, q, 9, "runquill-1-1-ci", now)
			if _, err := q.ExecContext(t.Context(), `UPDATE jobs SET changed_at = ?, runner_name = ?, runner_host = 'local',
				runner_id = 55, launched_at = ?, retry_at = ?, retry_reason = ? WHERE job_id = ?`, now.Add(-10*time.Minute).Unix(), runner,
				now.Add(-10*time.Minute).Unix(), now.Add(-time.Second).Unix(), busyRunnerReason, j.id); err != nil {
				t.Fatal(err)
			}
			gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /app/installations/1/access_tokens":
					fmt.Fprint(w, `{"token":"stub"}`)
				case "GET /repos/owner/repo/actions/jobs/9":
					fmt.Fprintf(w, `{"status":%q}`, tt.status)
				case "DELETE /repos/owner/repo/actions/runners/55":
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			s := &scheduler{queue: q, github: gh}
			if _, err := s.reconcile(t.Context(), readJob(t, q, j.id), tt.state, jobDiagnostic{}, now); err != nil {
				t.Fatal(err)
			}
			got := readJob(t, q, j.id)
			if got.phase != tt.wantPhase || got.runnerName != tt.wantLease || got.retryReason != tt.wantReason ||
				tt.wantLease != "" && got.retryAt != 0 {
				t.Fatalf("job after reconcile: %+v", got)
			}
		})
	}
}

// GitHub answers 404 for a job whose workflow run or repository was deleted. As in reconcile, the
// launch treats it as a job that no longer exists instead of retrying it for 24 hours.
func TestSchedulerFailsJobsGitHubNoLongerHas(t *testing.T) {
	for _, gone := range []string{"GET /repos/owner/repo/actions/jobs/9", "GET /repos/owner/repo"} {
		var calls atomic.Int32
		gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
			calls.Add(1)
			request := r.Method + " " + r.URL.Path
			switch {
			case request == gone:
				w.WriteHeader(http.StatusNotFound)
				fmt.Fprint(w, `{"message":"Not Found"}`)
			case request == "POST /app/installations/1/access_tokens":
				fmt.Fprint(w, `{"token":"stub"}`)
			case request == "GET /repos/owner/repo":
				fmt.Fprint(w, `{"id":2,"private":true,"owner":{"login":"owner"}}`)
			default:
				t.Errorf("unexpected API request: %s", request)
				w.WriteHeader(http.StatusInternalServerError)
			}
		})
		q := testQueue(t)
		now := time.Now()
		recordTestJob(t, q, 9, "runquill-1-1-ci", now)
		runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{}}}}
		s := &scheduler{queue: q, github: gh, runtime: runtime, limit: 1}
		if err := s.tick(t.Context(), now); err != nil {
			t.Fatal(err)
		}
		got := readJob(t, q, 9)
		if got.phase != completed || !strings.HasPrefix(got.failure, jobGoneReason) || got.runnerName != "" || got.launchFailures != 0 {
			t.Fatalf("%s: a job GitHub no longer has must fail once: %+v", gone, got)
		}
		before := calls.Load()
		if err := s.tick(t.Context(), now.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		if calls.Load() != before || len(runtime.started) != 0 {
			t.Errorf("%s: the failed job was retried: %d more GitHub calls", gone, calls.Load()-before)
		}
	}
}

// The tick buffers one result per launch it can attempt, not per slot of the configured limit, so
// a very large limit does not allocate or panic.
func TestSchedulerHugeSlotLimitStartsRunners(t *testing.T) {
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/1/access_tokens":
			fmt.Fprint(w, `{"token":"stub"}`)
		case "GET /repos/owner/repo":
			fmt.Fprint(w, `{"id":2,"private":true,"owner":{"login":"owner"}}`)
		case "GET /repos/owner/repo/actions/jobs/9":
			fmt.Fprint(w, `{"status":"queued"}`)
		case "POST /repos/owner/repo/actions/runners/generate-jitconfig":
			fmt.Fprint(w, `{"runner":{"id":55},"encoded_jit_config":"test-config"}`)
		default:
			t.Errorf("unexpected API request: %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
	q := testQueue(t)
	now := time.Now()
	recordTestJob(t, q, 9, "runquill-1-1-ci", now)
	runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{}}}}
	s := &scheduler{queue: q, github: gh, runtime: runtime, limit: 1 << 50, hostLimits: map[string]int{"local": 1 << 50}}
	if err := s.tick(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	if len(runtime.started) != 1 {
		t.Fatalf("started %v", runtime.started)
	}
}
