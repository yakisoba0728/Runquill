package app

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// keepingRuntime is a testRuntime whose hosts keep the runners of failed jobs.
type keepingRuntime struct {
	*testRuntime
	policy keepFailedPolicy
}

func (r keepingRuntime) keepFailed(string) keepFailedPolicy { return r.policy }

func (r keepingRuntime) inspectKept(host, name string) []string {
	return []string{"inspect " + host + " " + name}
}

func TestConfigurePoolsChecksKeepFailed(t *testing.T) {
	fleet, err := parseDockerFleet("runquill-runner:local", "local,ssh://builder@worker.example.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, raw := range []string{
		`{"default":{"keep_failed_minutes":-1}}`,
		`{"default":{"keep_failed_minutes":10081}}`,
		`{"default":{"keep_failed_minutes":60,"keep_failed_max":21}}`,
		`{"default":{"keep_failed_max":-1}}`,
	} {
		if _, err := fleet.configurePools(raw); err == nil || !strings.Contains(err.Error(), "keep_failed") {
			t.Errorf("configurePools(%s) = %v, want a keep_failed error", raw, err)
		}
	}
	pools, err := fleet.configurePools(`{"build":{"hosts":["ssh://builder@worker.example.com"],"keep_failed_minutes":90,"keep_failed_max":5},
		"default":{"keep_failed_minutes":30}}`)
	if err != nil {
		t.Fatal(err)
	}
	if pool := pools["build"]; pool.KeepFailedMinutes != 90 || pool.KeepFailedMax != 5 {
		t.Fatalf("build pool = %+v", pool)
	}
	for host, want := range map[string]keepFailedPolicy{
		"ssh://builder@worker.example.com": {ttl: 90 * time.Minute, max: 5},
		"local":                            {ttl: 30 * time.Minute, max: defaultKeepFailedMax},
		"agent://missing":                  {},
	} {
		if got := fleet.keepFailed(host); got != want {
			t.Errorf("keepFailed(%s) = %+v, want %+v", host, got, want)
		}
	}
	if _, err := fleet.configurePools(`{"default":{}}`); err != nil {
		t.Fatal(err)
	}
	if got := fleet.keepFailed("local"); got != (keepFailedPolicy{}) {
		t.Fatalf("a pool without keep_failed_minutes keeps runners: %+v", got)
	}
}

func TestKubernetesKeepFailedSettings(t *testing.T) {
	t.Setenv("RUNQUILL_K8S_RUNNER_NAMESPACE", "runquill-runners")
	t.Setenv("RUNQUILL_K8S_KEEP_FAILED_MINUTES", "120")
	t.Setenv("RUNQUILL_K8S_KEEP_FAILED_MAX", "")
	opts, err := readKubeRunnerOptions("runner:test")
	if err != nil {
		t.Fatal(err)
	}
	kube := &kubeRunners{options: opts}
	if got := kube.keepFailed(kubeHost); got != (keepFailedPolicy{ttl: 2 * time.Hour, max: defaultKeepFailedMax}) {
		t.Fatalf("keepFailed = %+v", got)
	}
	if got := kube.inspectKept(kubeHost, "runquill-9-0123456789ab"); !slices.Contains(got, "kubectl -n runquill-runners logs runquill-9-0123456789ab -c runner") {
		t.Fatalf("inspect commands = %q", got)
	}
	for name, value := range map[string]string{"RUNQUILL_K8S_KEEP_FAILED_MINUTES": "10081", "RUNQUILL_K8S_KEEP_FAILED_MAX": "x"} {
		t.Run(name, func(t *testing.T) {
			t.Setenv(name, value)
			if _, err := readKubeRunnerOptions("runner:test"); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("accepted %s=%s: %v", name, value, err)
			}
		})
	}
}

func TestDockerKeptRunnerInspectCommands(t *testing.T) {
	t.Setenv("RUNQUILL_CONTAINER_ENGINE", "docker")
	fleet, err := parseDockerFleet("runquill-runner:local", "local,ssh://builder@worker.example.com,agent://edge")
	if err != nil {
		t.Fatal(err)
	}
	const name = "runquill-9-0123456789ab"
	for host, want := range map[string]string{
		"local":                            "docker logs " + name,
		"ssh://builder@worker.example.com": "docker --host ssh://builder@worker.example.com cp " + name + ":/home/runner/_work ./" + name + "-work",
		"agent://edge":                     "docker cp " + name + ":/home/runner/_diag ./" + name + "-diag",
	} {
		if got := fleet.inspectKept(host, name); !slices.Contains(got, want) {
			t.Errorf("inspectKept(%s) = %q, want %q among them", host, got, want)
		}
	}
}

func TestSchedulerKeepsRunnerOfFailedPrivateJob(t *testing.T) {
	const runner = "runquill-9-0123456789ab"
	hour := keepFailedPolicy{ttl: time.Hour, max: 2}
	for _, tt := range []struct {
		name       string
		policy     keepFailedPolicy
		phase      phase
		conclusion string
		github     string // the GitHub job, when the scheduler asks
		private    bool
		kept       int // runners the host already keeps
		wantKept   bool
		wantLease  bool
	}{
		{name: "failed private job", policy: hour, phase: completed, conclusion: "failure", private: true, wantKept: true},
		{name: "timed out", policy: hour, phase: completed, conclusion: "timed_out", private: true, wantKept: true},
		{name: "public repository", policy: hour, phase: completed, conclusion: "failure"},
		{name: "successful job", policy: hour, phase: completed, conclusion: "success", private: true},
		{name: "cancelled job", policy: hour, phase: completed, conclusion: "cancelled", private: true},
		{name: "keeping off", phase: completed, conclusion: "failure", private: true},
		{name: "host full", policy: hour, phase: completed, conclusion: "failure", private: true, kept: 2},
		{name: "result from GitHub", policy: hour, phase: inProgress, github: `{"status":"completed","conclusion":"failure"}`, private: true, wantKept: true},
		{name: "GitHub still running", policy: hour, phase: inProgress, github: `{"status":"in_progress"}`, private: true, wantLease: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			q := testQueue(t)
			ctx := t.Context()
			now := time.Unix(1_800_000_000, 0)
			j := recordTestJob(t, q, 9, "runquill-1-1-ci", now)
			if _, err := q.ExecContext(ctx, `UPDATE jobs SET phase = ?, changed_at = ?, runner_name = ?, runner_host = 'local',
				runner_id = 55, launched_at = ?, conclusion = nullif(?, '') WHERE job_id = ?`, tt.phase, now.Add(-time.Minute).Unix(), runner,
				now.Add(-2*time.Minute).Unix(), tt.conclusion, j.id); err != nil {
				t.Fatal(err)
			}
			for i := range tt.kept {
				if _, err := q.ExecContext(ctx, `INSERT INTO kept_runners VALUES (?, 'local', ?, 'owner/repo', 'runquill-1-1-ci', 'failure', ?, ?)`,
					fmt.Sprintf("runquill-%d-0123456789ab", 100+i), 100+i, now.Unix(), now.Add(time.Hour).Unix()); err != nil {
					t.Fatal(err)
				}
			}
			var deleted atomic.Int32
			gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.Method + " " + r.URL.Path {
				case "POST /app/installations/1/access_tokens":
					fmt.Fprint(w, `{"token":"stub"}`)
				case "GET /repos/owner/repo":
					fmt.Fprintf(w, `{"id":2,"private":%v,"owner":{"login":"owner"}}`, tt.private)
				case "GET /repos/owner/repo/actions/jobs/9":
					if tt.github == "" {
						t.Errorf("asked GitHub for a job the queue already completed")
					}
					fmt.Fprint(w, tt.github)
				case "DELETE /repos/owner/repo/actions/runners/55":
					deleted.Add(1)
					w.WriteHeader(http.StatusNoContent)
				default:
					t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
				}
			})
			containers := map[string]string{runner: "exited"}
			runtime := keepingRuntime{&testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: containers}}}, tt.policy}
			s := &scheduler{queue: q, github: gh, runtime: runtime}
			if err := s.tick(ctx, now); err != nil {
				t.Fatal(err)
			}
			if removed := slices.Contains(runtime.removed, runner); removed == (tt.wantKept || tt.wantLease) {
				t.Fatalf("removed %v, want kept %v or leased %v", runtime.removed, tt.wantKept, tt.wantLease)
			}
			var kept bool
			if err := q.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM kept_runners WHERE runner_name = ?)", runner).Scan(&kept); err != nil {
				t.Fatal(err)
			}
			got := readJob(t, q, j.id)
			if kept != tt.wantKept || (got.runnerName != "") != tt.wantLease {
				t.Fatalf("kept %v, job %+v; want kept %v, lease %v", kept, got, tt.wantKept, tt.wantLease)
			}
			if tt.wantLease {
				if got.phase != inProgress || got.retryReason != keepWaitReason {
					t.Fatalf("waiting job = %+v", got)
				}
				return
			}
			if got.phase != completed || deleted.Load() != 1 {
				t.Fatalf("released job %+v, registrations deleted %d", got, deleted.Load())
			}
			if tt.wantKept {
				var expires int64
				if err := q.QueryRowContext(ctx, "SELECT expires_at FROM kept_runners WHERE runner_name = ?", runner).Scan(&expires); err != nil || expires != now.Add(time.Hour).Unix() {
					t.Fatalf("kept until %d, %v", expires, err)
				}
				// The kept runner holds no lease and no slot, so the next pass leaves it alone.
				if err := s.tick(ctx, now.Add(time.Minute)); err != nil {
					t.Fatal(err)
				}
				if len(runtime.removed) != 0 || containers[runner] != "exited" {
					t.Fatalf("a later pass touched the kept runner: %v", runtime.removed)
				}
			}
		})
	}
}

// A runner to be kept gets longer than completionGrace to stop by itself.
func TestSchedulerWaitsForRunnerToStopBeforeKeepingIt(t *testing.T) {
	const runner = "runquill-9-0123456789ab"
	q := testQueue(t)
	ctx := t.Context()
	now := time.Unix(1_800_000_000, 0)
	j := recordTestJob(t, q, 9, "runquill-1-1-ci", now)
	if _, err := q.ExecContext(ctx, `UPDATE jobs SET phase = ?, changed_at = ?, runner_name = ?, runner_host = 'local',
		runner_id = 55, launched_at = ?, conclusion = 'failure' WHERE job_id = ?`, completed, now.Add(-time.Minute).Unix(), runner,
		now.Add(-2*time.Minute).Unix(), j.id); err != nil {
		t.Fatal(err)
	}
	gh := testGitHub(t, func(w http.ResponseWriter, r *http.Request) {
		t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
	})
	runtime := keepingRuntime{&testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{runner: "running"}}}},
		keepFailedPolicy{ttl: time.Hour, max: 1}}
	s := &scheduler{queue: q, github: gh, runtime: runtime}
	if err := s.tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	if len(runtime.removed) != 0 || readJob(t, q, j.id).runnerName != runner {
		t.Fatalf("removed %v a minute after the job failed", runtime.removed)
	}
}

func TestSweepKeptRunners(t *testing.T) {
	q := testQueue(t)
	ctx := t.Context()
	now := time.Unix(1_800_000_000, 0)
	insert := func(name, host string, expires time.Time) {
		t.Helper()
		if _, err := q.ExecContext(ctx, `INSERT INTO kept_runners VALUES (?, ?, 9, 'owner/repo', 'runquill-1-1-ci', 'failure', ?, ?)`,
			name, host, now.Add(-time.Hour).Unix(), expires.Unix()); err != nil {
			t.Fatal(err)
		}
	}
	insert("runquill-1-00000000000a", "local", now.Add(-time.Second)) // expired
	insert("runquill-2-00000000000b", "local", now.Add(time.Hour))    // still kept
	insert("runquill-3-00000000000c", "local", now.Add(time.Hour))    // removed by hand
	insert("runquill-4-00000000000d", "offline", now.Add(-time.Hour)) // host unreachable
	insert("runquill-5-00000000000e", "gone", now.Add(time.Hour))     // host no longer configured
	runtime := &testRuntime{hosts: []dockerHostSnapshot{
		{Name: "local", Containers: map[string]string{"runquill-1-00000000000a": "exited", "runquill-2-00000000000b": "exited"}},
		{Name: "offline"},
	}}
	s := &scheduler{queue: q, runtime: runtime}
	snapshots, err := runtime.snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.sweepKeptRunners(ctx, snapshots, now); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(runtime.removed, []string{"runquill-1-00000000000a"}) {
		t.Fatalf("removed %v", runtime.removed)
	}
	kept, err := readKeptRunners(ctx, q.DB)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, k := range kept {
		names = append(names, k.name)
	}
	if !slices.Equal(names, []string{"runquill-2-00000000000b", "runquill-4-00000000000d"}) {
		t.Fatalf("kept runners after the sweep: %v", names)
	}
}

func TestKeptRunnersInStatusAndGC(t *testing.T) {
	q := testQueue(t)
	ctx := t.Context()
	now := time.Now()
	j := recordTestJob(t, q, 9, "runquill-77-1-ci", now)
	if _, err := q.ExecContext(ctx, "UPDATE jobs SET workflow_name = 'CI' WHERE job_id = ?", j.id); err != nil {
		t.Fatal(err)
	}
	const name = "runquill-9-0123456789ab"
	if _, err := q.ExecContext(ctx, `INSERT INTO kept_runners VALUES (?, 'local', 9, 'owner/repo', 'runquill-77-1-ci', 'failure', ?, ?)`,
		name, now.Unix(), now.Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	kept, err := readKeptRunners(ctx, q.DB)
	if err != nil {
		t.Fatal(err)
	}
	hosts := []hostCapacity{{dockerHostSnapshot: dockerHostSnapshot{Name: "local", Pool: "build", Containers: map[string]string{name: "exited"}}}}
	var report statusReport
	runtime := keepingRuntime{&testRuntime{}, keepFailedPolicy{}}
	report.describeKept(kept, hosts, &hostSerialRuntime{runnerRuntime: runtime})
	if len(report.KeptRunners) != 1 {
		t.Fatalf("kept runners = %+v", report.KeptRunners)
	}
	row := report.KeptRunners[0]
	if row.Pool != "build" || row.RuntimeState != "exited" || row.WorkflowName != "CI" || row.Conclusion != "failure" ||
		!strings.HasSuffix(row.URL, "/owner/repo/actions/runs/77/job/9") || !slices.Equal(row.InspectCommands, []string{"inspect local " + name}) {
		t.Fatalf("kept runner row = %+v", row)
	}
	var text bytes.Buffer
	if err := report.writeText(&text); err != nil || !strings.Contains(text.String(), "KEPT RUNNER") || !strings.Contains(text.String(), "inspect local "+name) {
		t.Fatalf("status text = %q, %v", text.String(), err)
	}
	inventory := panelRunnerInventory(hosts, nil, report.KeptRunners)
	if len(inventory) != 1 || inventory[0].JobID != 9 || inventory[0].KeptUntil == nil {
		t.Fatalf("inventory = %+v", inventory)
	}

	var out bytes.Buffer
	if err := writeGCInventory(ctx, &out, q.DB, []dockerHostSnapshot{hosts[0].dockerHostSnapshot}, func(context.Context, job) (string, error) {
		return "completed", nil
	}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "kept until") {
		t.Fatalf("gc --dry-run output: %s", out.String())
	}
	host := &testOrphanHost{runners: []runnerContainer{{name: name, id: "kept", state: "exited", owned: true, created: now.Add(-time.Hour)}}}
	out.Reset()
	loadAPI := func() (*github, error) { t.Fatal("asked GitHub about a kept runner"); return nil, nil }
	if err := removeOrphans(ctx, &out, q.DB, []orphanHost{host}, loadAPI, time.Minute, now); err != nil {
		t.Fatal(err)
	}
	if len(host.removed) != 0 || !strings.Contains(out.String(), "kept for debugging") {
		t.Fatalf("gc --remove-orphans removed %v: %s", host.removed, out.String())
	}
}

func TestPanelRemovesKeptRunner(t *testing.T) {
	q := testQueue(t)
	ctx := t.Context()
	now := time.Now()
	const name = "runquill-9-0123456789ab"
	if _, err := q.ExecContext(ctx, `INSERT INTO kept_runners VALUES (?, 'local', 9, 'owner/repo', 'runquill-77-1-ci', 'failure', ?, ?)`,
		name, now.Unix(), now.Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Containers: map[string]string{name: "exited"}}}}
	ops := &operations{}
	ops.current.Store(&operationState{runners: runnerConfiguration{runtime: runtime}})
	panel := newPanel(config{})
	panel.operations = ops
	panel.snapshot.Fleet = &statusReport{Hosts: []statusHost{{Name: "local", Status: "UP"}},
		KeptRunners: []statusKeptRunner{{Name: name, Host: "local", JobID: 9}}}
	until := now.Add(time.Hour)
	panel.snapshot.Inventory = []panelRunner{{Name: name, Host: "local", JobID: 9, KeptUntil: &until}}
	access := panelAccessForTest(t, q)
	if _, err := q.Exec("INSERT INTO panel_users(github_id, role) VALUES (102, 'operator')"); err != nil {
		t.Fatal(err)
	}
	login := func(id int64) string {
		t.Helper()
		key, err := access.startSession(ctx, panelIdentity{GitHubID: id, Login: "fixture"})
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	admin, operator := login(101), login(102)
	handler := panelHandler(panel, access)
	remove := func(session, runner string, want int) {
		t.Helper()
		req := httptest.NewRequest(http.MethodDelete, access.cfg.origin+"/api/runners/"+runner+"/kept", nil)
		req.Header.Set("Origin", access.cfg.origin)
		req.AddCookie(&http.Cookie{Name: access.cookieName("session"), Value: session})
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != want {
			t.Fatalf("DELETE kept runner %s returned %d, want %d: %s", runner, res.Code, want, res.Body)
		}
	}
	remove(operator, name, http.StatusForbidden)
	remove(admin, "runquill-10-0123456789ab", http.StatusNotFound)
	remove(admin, name, http.StatusNoContent)
	if !slices.Equal(runtime.removed, []string{name}) {
		t.Fatalf("removed %v", runtime.removed)
	}
	if kept, err := readKeptRunners(ctx, q.DB); err != nil || len(kept) != 0 {
		t.Fatalf("kept runners after removal: %+v, %v", kept, err)
	}
	if len(panel.snapshot.Fleet.KeptRunners) != 0 || len(panel.snapshot.Inventory) != 0 {
		t.Fatalf("snapshot still lists the removed runner: %+v", panel.snapshot)
	}
	var action, target string
	if err := q.QueryRowContext(ctx, "SELECT action, target FROM panel_audit ORDER BY id DESC LIMIT 1").Scan(&action, &target); err != nil ||
		action != "runner.kept.remove" || target != name {
		t.Fatalf("audit = %s %s, %v", action, target, err)
	}
	remove(admin, name, http.StatusNotFound)
}
