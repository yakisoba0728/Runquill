package app

import (
	"context"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestNotifyScheduledBackupFailureAndRecovery(t *testing.T) {
	t.Setenv("RUNQUILL_OWNER", "owner")
	t.Setenv("RUNQUILL_APP_ID", "123")
	root := t.TempDir()
	live := filepath.Join(root, "live.sqlite3")
	q, err := openQueue(live)
	if err != nil {
		t.Fatal(err)
	}
	defer q.close()
	cfg, err := loadBackupScheduleConfig(scheduleEnv(filepath.Join(root, "backups")))
	if err != nil {
		t.Fatal(err)
	}
	srv, sink := notifyTestServer(t, nil)
	n := notifyTestNew(t, notifyConfig{URL: srv.URL})
	// Backup names have one-second precision, so each run gets its own hour; two runs in the same second
	// would collide on the name and the second would fail.
	clock := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	status := &backupStatus{}
	deps := backupScheduleDeps{config: cfg, database: live, status: status, notify: n, now: func() time.Time { return clock }}
	missing := deps
	missing.database = filepath.Join(root, "missing.sqlite3")
	run := func(ctx context.Context, deps backupScheduleDeps, wantError bool) {
		t.Helper()
		clock = clock.Add(time.Hour)
		runScheduledBackup(ctx, deps)
		if ctx.Err() == nil && (status.Snapshot().Error != "") != wantError {
			t.Fatalf("backup status %+v, want error %t", status.Snapshot(), wantError)
		}
	}

	run(t.Context(), deps, false)   // nothing to recover from
	run(t.Context(), missing, true) // backup_failed
	run(t.Context(), missing, true) // repeated inside the cooldown
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	run(cancelled, deps, false) // an interrupted run reports nothing
	run(t.Context(), deps, false)
	notifyTestClose(t, n)
	if got, want := sink.kinds(), []string{"backup_failed", "backup_recovered"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kinds = %v, want %v", got, want)
	}
	if reason, _ := sink.bodies[0]["reason"].(string); reason == "" || !strings.Contains(sink.bodies[0]["text"].(string), reason) {
		t.Fatalf("backup_failed without its reason: %v", sink.bodies[0])
	}
}

func TestNotifyBackupUploadFailure(t *testing.T) {
	srv, sink := notifyTestServer(t, nil)
	n := notifyTestNew(t, notifyConfig{URL: srv.URL})
	n.backupObserved(backupSnapshot{Remote: "failed", RemoteError: "HTTP 503", RemotePending: 2})
	n.backupObserved(backupSnapshot{Remote: "uploaded"})
	notifyTestClose(t, n)
	if got, want := sink.kinds(), []string{"backup_failed", "backup_recovered"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("kinds = %v, want %v", got, want)
	}
	if reason := sink.bodies[0]["reason"]; reason != "S3 upload with 2 backups pending: HTTP 503" {
		t.Fatalf("upload failure reason %q", reason)
	}
}

func TestNotifyGitHubIgnoresAStaleAuthFailure(t *testing.T) {
	start := time.Unix(1_800_000_000, 0)
	observeFor := func(api *github, retry time.Duration) []notifyKind {
		var alerts githubAlerts
		var kinds []notifyKind
		for at := time.Duration(0); at < 3*time.Hour; at += githubAlertEvery {
			if retry > 0 && at%retry == 0 {
				api.ready.markAuth(start.Add(at), &githubError{status: http.StatusUnauthorized})
			}
			for _, ev := range alerts.observe(start.Add(at), githubProblem(api, start.Add(at))) {
				kinds = append(kinds, ev.Kind)
			}
		}
		return kinds
	}
	// One refused token at the day's last cleanup, then an idle manager that never authenticates again.
	idle := &github{ready: &readiness{}}
	idle.ready.markAuth(start, &githubError{status: http.StatusUnauthorized})
	if kinds := observeFor(idle, 0); len(kinds) != 0 {
		t.Fatalf("a single stale auth failure notified: %v", kinds)
	}
	// A manager that keeps failing, for example while polling every 5 minutes, is reported.
	if kinds := observeFor(&github{ready: &readiness{}}, 5*time.Minute); len(kinds) == 0 || kinds[0] != notifyGitHubUnreachable {
		t.Fatalf("repeated auth failures were not reported: %v", kinds)
	}
}

func TestNotifyGitHubUnreachable(t *testing.T) {
	api := &github{ready: &readiness{}}
	now := time.Unix(1_800_000_000, 0)
	if problem := githubProblem(api, now); problem != "" {
		t.Fatalf("problem before any failure: %q", problem)
	}
	api.ready.markAuth(now, &githubError{status: http.StatusUnauthorized})
	if problem := githubProblem(api, now); !strings.Contains(problem, "authentication") {
		t.Fatalf("auth failure reported as %q", problem)
	}
	api.ready.markAuth(now, nil)
	api.backoff(now.Add(time.Hour))
	if problem := githubProblem(api, now); !strings.Contains(problem, "rate limit in force until 2027-01-15T09:00:00Z") {
		t.Fatalf("rate limit reported as %q", problem)
	}

	var alerts githubAlerts
	var kinds []notifyKind
	var waited []time.Duration
	observe := func(at time.Duration, problem string) {
		for _, ev := range alerts.observe(now.Add(at), problem) {
			kinds = append(kinds, ev.Kind)
			if ev.Kind == notifyGitHubUnreachable {
				waited = append(waited, ev.Waiting)
				if ev.Reason != problem {
					t.Errorf("reason %q, want %q", ev.Reason, problem)
				}
			}
		}
	}
	observe(0, "")
	observe(time.Minute, "rate limited")
	observe(5*time.Minute, "rate limited")
	observe(6*time.Minute, "") // a short failure is forgotten
	observe(7*time.Minute, "")
	if len(kinds) != 0 {
		t.Fatalf("short failure notified: %v", kinds)
	}
	observe(8*time.Minute, "auth")
	observe(17*time.Minute, "auth")
	observe(18*time.Minute, "auth")
	observe(19*time.Minute, "auth")
	observe(20*time.Minute, "")
	observe(21*time.Minute, "")
	want := []notifyKind{notifyGitHubUnreachable, notifyGitHubUnreachable, notifyGitHubRecovered}
	if !reflect.DeepEqual(kinds, want) || !reflect.DeepEqual(waited, []time.Duration{10 * time.Minute, 11 * time.Minute}) {
		t.Fatalf("kinds = %v after %v, want %v", kinds, waited, want)
	}
}
