package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// alertTestNotifier is a notifier on a queue database with a test clock, sending to a local receiver.
func alertTestNotifier(t *testing.T) (*notifier, *sql.DB, *notifyTestTime) {
	t.Helper()
	srv, _ := notifyTestServer(t, nil)
	db, _ := notifyTestQueue(t)
	clock := newNotifyTestTime()
	return notifyTestNew(t, notifyConfig{URL: srv.URL, DB: db, now: clock.Now}), db, clock
}

// setAlertRule changes kind's rule in force, as a saved rule would.
func setAlertRule(n *notifier, kind string, change func(*alertKindRule)) {
	kinds := maps.Clone(n.rules.Load().kinds)
	rule := kinds[kind]
	change(&rule)
	kinds[kind] = rule
	n.rules.Store(newAlertRuleSet(kinds))
}

// incidentStates lists incidents as "kind scope status", oldest first.
func incidentStates(t *testing.T, db *sql.DB) string {
	t.Helper()
	incidents := listIncidents(t, db)
	lines := make([]string, 0, len(incidents))
	for i := len(incidents) - 1; i >= 0; i-- {
		lines = append(lines, strings.TrimSpace(incidents[i].Kind+" "+incidents[i].Scope)+" "+incidents[i].Status)
	}
	return strings.Join(lines, "\n")
}

func notifyAll(n *notifier, events []notifyEvent) {
	for _, ev := range events {
		n.Notify(ev)
	}
}

func TestAlertRulesDefaultToTheEnvironment(t *testing.T) {
	cfg := notifyConfig{Cooldown: 7 * time.Minute, StallAfter: 3 * time.Minute}
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	rules := builtinAlertRules(cfg)
	for _, kind := range incidentKindNames {
		rule := rules.kinds[kind]
		enabled := kind != incidentJobConclusion && kind != incidentAudit
		if rule.Enabled != enabled || rule.Cooldown != cfg.Cooldown || rule.Severity != incidentKinds[kind].severity ||
			len(rule.Channels) != 0 {
			t.Errorf("%s: %+v", kind, rule)
		}
	}
	if after := rules.kinds[incidentQueueStalled].After; after != 3*time.Minute {
		t.Errorf("queue_stalled after %s, want RUNQUILL_NOTIFY_STALL_AFTER", after)
	}
	n := notifyTestNew(t, notifyConfig{URL: "http://127.0.0.1:1", StallAfter: 3 * time.Minute})
	if got := n.StallAfter(); got != 3*time.Minute {
		t.Fatalf("StallAfter %s", got)
	}
	setAlertRule(n, incidentQueueStalled, func(r *alertKindRule) { r.Enabled = false })
	if got := n.StallAfter(); got != 0 {
		t.Fatalf("StallAfter %s with queue_stalled off", got)
	}
}

func TestAlertKindTurnedOffOpensNoIncident(t *testing.T) {
	n, db, _ := alertTestNotifier(t)
	n.Notify(notifyEvent{Kind: notifyCapacitySaturated, Value: 1, Limit: 0.9, Count: 2})
	setAlertRule(n, incidentCapacitySaturated, func(r *alertKindRule) { r.Enabled = false })
	n.Notify(notifyEvent{Kind: notifyCapacityRecovered})
	n.Notify(notifyEvent{Kind: notifyGitHubRateLow, Value: 0.01, Limit: 0.1})
	setAlertRule(n, incidentGitHubRateLow, func(r *alertKindRule) { r.Enabled = false })
	n.Notify(notifyEvent{Kind: notifyGitHubRateLow, Value: 0.01, Limit: 0.1})
	// The recovery of a kind turned off closes its incident without a message.
	if got, want := incidentStates(t, db), "capacity_saturated resolved\ngithub_rate_low open"; got != want {
		t.Fatalf("incidents\n%s\nwant\n%s", got, want)
	}
	if got := eventsOf(t, db, 0); got != "capacity_saturated,github_rate_low" {
		t.Fatalf("sent %s", got)
	}
}

func TestAlertSeverityAndCooldownFollowTheRule(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	setAlertRule(n, incidentLaunchFailing, func(r *alertKindRule) {
		r.Severity, r.Cooldown = severityCritical, time.Minute
	})
	failing := notifyEvent{Kind: notifyLaunchFailing, Host: "h1", Count: 3}
	n.Notify(failing)
	clock.advance(30 * time.Second)
	n.Notify(failing)
	clock.advance(31 * time.Second)
	n.Notify(failing)
	if got := eventsOf(t, db, 0); got != "launch_failing,launch_failing" {
		t.Fatalf("sent %s with a one-minute cooldown", got)
	}
	if got := listIncidents(t, db); len(got) != 1 || got[0].Severity != severityCritical {
		t.Fatalf("incidents %+v", got)
	}
}

func TestAlertLaunchFailing(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	alerts := &fleetAlerts{notifier: n}
	boom := errors.New("docker run: exit status 125")
	fail := func(host string, after time.Duration) {
		clock.advance(after)
		alerts.launched(host, "", clock.Now(), boom)
	}

	// Three failures in a row on one host within ten minutes open its incident.
	fail("ssh://a", 0)
	fail("ssh://a", 4*time.Minute)
	if got := incidentStates(t, db); got != "" {
		t.Fatalf("incident after two failures: %s", got)
	}
	fail("ssh://a", 4*time.Minute)
	if got := incidentStates(t, db); got != "launch_failing host:ssh://a open" {
		t.Fatalf("incidents %q", got)
	}
	incident := listIncidents(t, db)[0]
	if incident.Detail.Count != 3 || incident.Detail.Pool != defaultWorkerPool || !strings.Contains(incident.Detail.Reason, "exit status 125") {
		t.Fatalf("detail %+v", incident.Detail)
	}
	alerts.launched("ssh://a", "", clock.Now(), nil)
	if got := incidentStates(t, db); got != "launch_failing host:ssh://a resolved" {
		t.Fatalf("incidents after a launch %q", got)
	}

	// Failures spread over more than the window do not.
	fail("ssh://b", time.Hour)
	fail("ssh://b", 6*time.Minute)
	fail("ssh://b", 6*time.Minute)
	if got := len(listIncidents(t, db)); got != 1 {
		t.Fatalf("%d incidents after slow failures", got)
	}

	// A run of failures over several hosts opens the pool's incident instead.
	alerts.launched("ssh://b", "", clock.Now(), nil)
	fail("ssh://a", time.Hour)
	fail("ssh://b", time.Minute)
	fail("ssh://a", time.Minute)
	if got := incidentStates(t, db); got != "launch_failing host:ssh://a resolved\nlaunch_failing pool:default open" {
		t.Fatalf("incidents %q", got)
	}
	alerts.launched("ssh://b", "", clock.Now(), nil)
	if got := eventsOf(t, db, 0); got != "launch_failing,launch_recovered,launch_failing,launch_recovered" {
		t.Fatalf("sent %s", got)
	}
}

func TestAlertLaunchFailingResumesAndForgetsRemovedHosts(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	for _, host := range []string{"ssh://kept", "ssh://gone"} {
		n.Notify(notifyEvent{Kind: notifyLaunchFailing, Host: host, Count: 3})
	}
	// After a restart, a launch on the kept host closes its incident, and the removed host's incident closes quietly.
	alerts := &fleetAlerts{notifier: n}
	if err := alerts.seedFleet(t.Context()); err != nil {
		t.Fatal(err)
	}
	kept := hostCapacity{dockerHostSnapshot: dockerHostSnapshot{Name: "ssh://kept", Containers: map[string]string{}}, Limit: 2}
	notifyAll(n, alerts.observeFleet(fleetObservation{hosts: []hostCapacity{kept}, limit: 2, now: clock.Now()}, 0))
	alerts.launched("ssh://kept", "", clock.Now(), nil)
	if got, want := incidentStates(t, db), "launch_failing host:ssh://kept resolved\nlaunch_failing host:ssh://gone resolved"; got != want {
		t.Fatalf("incidents\n%s\nwant\n%s", got, want)
	}
	if got := eventsOf(t, db, 0); got != "launch_failing,launch_failing,launch_recovered" {
		t.Fatalf("sent %s", got)
	}
}

func TestAlertJobOOMOncePerJob(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	if err := migrateUsage(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if !recordJobOOM(t.Context(), db, 41, true) {
		t.Fatal("first kill not reported")
	}
	if recordJobOOM(t.Context(), db, 41, true) || recordJobOOM(t.Context(), db, 42, false) {
		t.Fatal("a kill reported twice, or a runner that was not killed")
	}
	alerts := &fleetAlerts{notifier: n}
	j := job{id: 41, repository: "owner/app", route: "runquill-build"}
	alerts.jobOOM(j, "gpu", clock.Now())
	alerts.jobOOM(job{id: 43, repository: "owner/app"}, "gpu", clock.Now())
	if got := incidentStates(t, db); got != "job_oom pool:gpu open" {
		t.Fatalf("incidents %q", got)
	}
	if got := eventsOf(t, db, 0); got != "job_oom,job_oom" {
		t.Fatalf("sent %s, want each job once", got)
	}
	// One-shot: it resolves without a new kill.
	n.housekeep(t.Context(), clock.Now().Add(incidentEventQuiet+time.Minute))
	if got := incidentStates(t, db); got != "job_oom pool:gpu resolved" {
		t.Fatalf("incidents %q", got)
	}
}

func TestAlertImagePull(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	alerts := &imagePullAlerts{}
	alerts.failed("local", "runner:1", "ignored before the notifier starts", clock.Now())
	if err := alerts.attach(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	alerts.ready("local", "runner:1", clock.Now())
	alerts.failed("local", "runner:1", "manifest unknown", clock.Now())
	if got := incidentStates(t, db); got != "image_pull_failed host:local image:runner:1 open" {
		t.Fatalf("incidents %q", got)
	}
	// A restarted manager resumes the incident and closes it once the image is there.
	restarted := &imagePullAlerts{}
	if err := restarted.attach(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	restarted.ready("local", "runner:1", clock.Now())
	if got := incidentStates(t, db); got != "image_pull_failed host:local image:runner:1 resolved" {
		t.Fatalf("incidents %q", got)
	}
	if got := eventsOf(t, db, 0); got != "image_pull_failed,image_pull_recovered" {
		t.Fatalf("sent %s", got)
	}
}

func TestAlertImagePullerReportsFailedPulls(t *testing.T) {
	n, db, _ := alertTestNotifier(t)
	alerts := &imagePullAlerts{}
	if err := alerts.attach(t.Context(), n); err != nil {
		t.Fatal(err)
	}
	images := testImagePull(t, "missing")
	pulls := 0
	deps := imagePullerDeps{Images: images, Alerts: alerts, Now: time.Now,
		Run: func(_ context.Context, _ docker, _ time.Duration, args ...string) (string, error) {
			if args[0] == "pull" {
				pulls++
				if pulls == 1 {
					return "", errors.New("pull access denied")
				}
			}
			return "", nil
		}}
	pull := func() {
		images.pulls.Add(1)
		deps.pull(t.Context(), imagePair{target: docker{}, image: "runner:2"}, false)
	}
	pull()
	if got := incidentStates(t, db); got != "image_pull_failed host:local image:runner:2 open" {
		t.Fatalf("incidents %q", got)
	}
	pull()
	if got := incidentStates(t, db); got != "image_pull_failed host:local image:runner:2 resolved" {
		t.Fatalf("incidents %q", got)
	}
}

func TestAlertCapacitySaturated(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	alerts := &fleetAlerts{notifier: n}
	if err := alerts.seedFleet(t.Context()); err != nil {
		t.Fatal(err)
	}
	host := func(occupied int) []hostCapacity {
		return []hostCapacity{{dockerHostSnapshot: dockerHostSnapshot{Name: "h1", Containers: map[string]string{}}, Limit: 10, Occupied: occupied},
			// A cordoned host's free slots are not usable.
			{dockerHostSnapshot: dockerHostSnapshot{Name: "h2", Containers: map[string]string{}}, Limit: 10, Cordoned: true}}
	}
	observe := func(occupied, waiting int, after time.Duration) {
		clock.advance(after)
		notifyAll(n, alerts.observeFleet(fleetObservation{hosts: host(occupied), limit: 40, now: clock.Now()}, waiting))
	}
	observe(9, 3, 0)
	observe(9, 0, 10*time.Minute) // nothing waits: not saturated
	observe(9, 3, time.Minute)
	observe(9, 3, 14*time.Minute)
	if got := incidentStates(t, db); got != "" {
		t.Fatalf("incident before 15 minutes: %q", got)
	}
	observe(10, 4, time.Minute)
	incidents := listIncidents(t, db)
	if len(incidents) != 1 || incidents[0].Kind != incidentCapacitySaturated || incidents[0].Detail.Count != 4 ||
		*incidents[0].Detail.Value != 1 || *incidents[0].Detail.Limit != 0.9 {
		t.Fatalf("incidents %+v", incidents)
	}
	observe(5, 4, time.Minute)
	if got := incidentStates(t, db); got != "capacity_saturated resolved" {
		t.Fatalf("incidents %q", got)
	}
}

func TestAlertWarmTargetUnmet(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	alerts := &fleetAlerts{notifier: n}
	if err := alerts.seedFleet(t.Context()); err != nil {
		t.Fatal(err)
	}
	pools := workerPools{defaultWorkerPool: {Warm: 2}, "gpu": {}}
	observe := func(warm int, after time.Duration) {
		clock.advance(after)
		hosts := []hostCapacity{
			{dockerHostSnapshot: dockerHostSnapshot{Name: "h1", Containers: map[string]string{}, Warm: warm}, Limit: 4},
			// No target: a pool without warm runners, a host waiting for its image, an offline host.
			{dockerHostSnapshot: dockerHostSnapshot{Name: "g1", Pool: "gpu", Containers: map[string]string{}}, Limit: 4},
			{dockerHostSnapshot: dockerHostSnapshot{Name: "h2", Containers: map[string]string{}, ImageWait: "pulling"}, Limit: 4},
			{dockerHostSnapshot: dockerHostSnapshot{Name: "h3"}, Limit: 4},
		}
		notifyAll(n, alerts.observeFleet(fleetObservation{hosts: hosts, limit: 16, pools: pools, warm: true, now: clock.Now()}, 0))
	}
	observe(0, 0)
	observe(1, 9*time.Minute)
	if got := incidentStates(t, db); got != "" {
		t.Fatalf("incident before 10 minutes: %q", got)
	}
	observe(1, time.Minute)
	incidents := listIncidents(t, db)
	if len(incidents) != 1 || incidents[0].Scope != "host:h1" || *incidents[0].Detail.Value != 1 || *incidents[0].Detail.Limit != 2 {
		t.Fatalf("incidents %+v", incidents)
	}
	observe(2, time.Minute)
	if got := incidentStates(t, db); got != "warm_target_unmet host:h1 resolved" {
		t.Fatalf("incidents %q", got)
	}
	// Without free slots there is no target to miss.
	clock.advance(time.Hour)
	hosts := []hostCapacity{{dockerHostSnapshot: dockerHostSnapshot{Name: "h1", Containers: map[string]string{}}, Limit: 4, Occupied: 4}}
	for range 3 {
		clock.advance(10 * time.Minute)
		notifyAll(n, alerts.observeFleet(fleetObservation{hosts: hosts, limit: 16, pools: pools, warm: true, now: clock.Now()}, 0))
	}
	if got := len(listIncidents(t, db)); got != 1 {
		t.Fatalf("%d incidents on a full host", got)
	}
}

func TestAlertGitHubRateLow(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	var rate githubRate
	header := func(remaining int) http.Header {
		return http.Header{"X-Ratelimit-Remaining": {fmt.Sprint(remaining)}, "X-Ratelimit-Limit": {"5000"}}
	}
	rate.observe(header(300), clock.Now(), 0)
	rate.observe(header(4000), clock.Now(), 0)
	if share, ok := rate.lowest(clock.Now()); !ok || share != 0.06 {
		t.Fatalf("lowest %v %v, want the lowest share since the last check", share, ok)
	}
	if share, ok := rate.take(clock.Now()); !ok || share != 0.06 {
		t.Fatalf("take %v %v: the series reads its own lowest share", share, ok)
	}
	watch, err := newAlertWatch(t.Context(), alertWatchDeps{notify: n, now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	notifyAll(n, watch.rate(clock.Now(), 0.06))
	notifyAll(n, watch.rate(clock.Now(), 0.5))
	notifyAll(n, watch.rate(clock.Now(), 0.5))
	if got := incidentStates(t, db); got != "github_rate_low resolved" {
		t.Fatalf("incidents %q", got)
	}
	if got := eventsOf(t, db, 0); got != "github_rate_low,github_rate_recovered" {
		t.Fatalf("sent %s", got)
	}
}

func TestAlertAuthFailures(t *testing.T) {
	n, db, _ := alertTestNotifier(t)
	authFailureAlerts.Store(n)
	t.Cleanup(func() { authFailureAlerts.Store(nil) })
	limiter := newAuthFailures("alert-test")
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	r.RemoteAddr = "198.51.100.9:4000"
	for range authFailureLimit + 5 {
		limiter.fail(r, [32]byte{})
	}
	var scopes []string
	for _, incident := range listIncidents(t, db) {
		if incident.Kind == incidentAuthFailures && strings.Contains(incident.Scope, "alert-test") {
			scopes = append(scopes, incident.Scope)
		}
	}
	if !slices.Equal(scopes, []string{"surface:alert-test client:198.51.100.9/32"}) {
		t.Fatalf("incidents %v", scopes)
	}
	var sent int
	db.QueryRow("SELECT count(*) FROM notify_deliveries WHERE event = 'auth_failures' AND CAST(message AS TEXT) LIKE '%alert-test%'").Scan(&sent)
	if sent != 1 {
		t.Fatalf("%d notifications, want one per window", sent)
	}
}

func TestAlertBackupStale(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	status := &backupStatus{}
	start := clock.Now()
	watch, err := newAlertWatch(t.Context(), alertWatchDeps{notify: n, now: clock.Now, status: status,
		backups: &backupScheduleConfig{interval: time.Hour, dir: t.TempDir()}})
	if err != nil {
		t.Fatal(err)
	}
	notifyAll(n, watch.backup(start.Add(2*time.Hour)))
	if got := incidentStates(t, db); got != "" {
		t.Fatalf("incident at twice the interval: %q", got)
	}
	notifyAll(n, watch.backup(start.Add(2*time.Hour+time.Second)))
	incidents := listIncidents(t, db)
	if len(incidents) != 1 || incidents[0].Kind != incidentBackupStale || incidents[0].Detail.ThresholdSeconds != 7200 {
		t.Fatalf("incidents %+v", incidents)
	}
	status.last = backupSnapshot{LastSuccess: start.Add(150 * time.Minute)}
	notifyAll(n, watch.backup(start.Add(151*time.Minute)))
	if got := incidentStates(t, db); got != "backup_stale resolved" {
		t.Fatalf("incidents %q", got)
	}
	// Without scheduled backups there is nothing to check.
	idle, err := newAlertWatch(t.Context(), alertWatchDeps{notify: n, now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	if events := idle.backup(start.Add(1000 * time.Hour)); len(events) != 0 {
		t.Fatalf("events %v", events)
	}
}

func TestAlertCostBudget(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	q := &queue{DB: db}
	if err := migrateUsage(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	day := clock.Now().UTC().Format(time.DateOnly)
	// Ten runner hours today and earlier this month, at 1.5 per hour.
	for _, d := range []string{day, clock.Now().UTC().AddDate(0, 0, -3).Format(time.DateOnly)} {
		if _, err := db.Exec(`INSERT INTO usage_daily (day, repository, pool, host, jobs, runner_seconds)
            VALUES (?, 'owner/app', 'default', 'h1', 4, 36000)`, d); err != nil {
			t.Fatal(err)
		}
	}
	rate, daily, monthly := 1.5, 12.0, 100.0
	cost, err := (&usageCost{Currency: "USD", RunnerHour: &rate, DailyBudget: &daily, MonthlyBudget: &monthly}).normalize()
	if err != nil {
		t.Fatal(err)
	}
	ops := &operations{}
	ops.current.Store(&operationState{policy: operationPolicy{UsageCost: cost}})
	deps := alertWatchDeps{notify: n, operations: ops, queue: q, now: clock.Now}
	watch, err := newAlertWatch(t.Context(), deps)
	if err != nil {
		t.Fatal(err)
	}
	check := func(w *alertWatch) {
		t.Helper()
		events, err := w.cost(t.Context(), clock.Now())
		if err != nil {
			t.Fatal(err)
		}
		notifyAll(n, events)
	}
	check(watch)
	check(watch)
	incidents := listIncidents(t, db)
	if len(incidents) != 1 || incidents[0].Scope != "budget:daily" || incidents[0].Detail.Detail != day ||
		*incidents[0].Detail.Value != 15 || *incidents[0].Detail.Limit != 12 || incidents[0].Detail.Unit != "USD" {
		t.Fatalf("incidents %+v", incidents)
	}
	// A restarted watcher does not report the same day again; the month passes its budget once.
	restarted, err := newAlertWatch(t.Context(), deps)
	if err != nil {
		t.Fatal(err)
	}
	check(restarted)
	monthly = 10
	cost.MonthlyBudget = &monthly
	check(restarted)
	check(restarted)
	if got := eventsOf(t, db, 0); got != "cost_budget,cost_budget" {
		t.Fatalf("sent %s", got)
	}
	if got := incidentStates(t, db); got != "cost_budget budget:daily open\ncost_budget budget:monthly open" {
		t.Fatalf("incidents %q", got)
	}
	// Budgets need a runner-hour rate to measure against.
	github := 0.008
	if _, err := (&usageCost{Currency: "USD", GitHubMinute: &github, DailyBudget: &daily}).normalize(); !errors.Is(err, errUsageCostBudget) {
		t.Fatalf("budget without a runner-hour rate: %v", err)
	}
	zero := 0.0
	if _, err := (&usageCost{Currency: "USD", RunnerHour: &rate, MonthlyBudget: &zero}).normalize(); !errors.Is(err, errUsageCostBudget) {
		t.Fatalf("zero budget: %v", err)
	}
}

func TestAlertJobConclusionNeedsChosenRepositories(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	failed := []job{{id: 7, repository: "Owner/App", route: "runquill-test", conclusion: "failure"},
		{id: 8, repository: "owner/other", conclusion: "failure"},
		{id: 9, repository: "owner/app", conclusion: "success"}}
	n.jobsConcluded(failed, clock.Now())
	if got := incidentStates(t, db); got != "" {
		t.Fatalf("job_conclusion is off by default, got %q", got)
	}
	setAlertRule(n, incidentJobConclusion, func(r *alertKindRule) {
		r.Enabled, r.Repositories = true, []string{"owner/app"}
	})
	n.jobsConcluded(failed, clock.Now())
	if got := incidentStates(t, db); got != "job_conclusion repo:Owner/App open" {
		t.Fatalf("incidents %q", got)
	}
	if got := eventsOf(t, db, 0); got != "job_conclusion" {
		t.Fatalf("sent %s", got)
	}
}

func TestAlertJobConclusionFromTheUsageRollup(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	setAlertRule(n, incidentJobConclusion, func(r *alertKindRule) {
		r.Enabled, r.Repositories = true, []string{"owner/app"}
	})
	q := &queue{DB: db, notify: n}
	if err := migrateUsage(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	now := clock.Now()
	for id, conclusion := range map[int64]string{1: "failure", 2: "success"} {
		if _, err := db.Exec(`INSERT INTO jobs (job_id, repository_id, installation_id, repository, route, phase, changed_at, conclusion)
            VALUES (?, 1, 2, 'owner/app', 'runquill-x', ?, ?, ?)`,
			id, completed, now.Unix(), conclusion); err != nil {
			t.Fatal(err)
		}
	}
	if err := rollupUsage(t.Context(), q, nil, now); err != nil {
		t.Fatal(err)
	}
	incidents := listIncidents(t, db)
	if len(incidents) != 1 || incidents[0].Detail.JobID != 1 || incidents[0].Detail.Detail != "failure" {
		t.Fatalf("incidents %+v", incidents)
	}
}

func TestAlertAuditIsOffByDefault(t *testing.T) {
	n, db, _ := alertTestNotifier(t)
	n.audited("alice", "token.create", "3")
	if got := incidentStates(t, db); got != "" {
		t.Fatalf("audit is off by default, got %q", got)
	}
	setAlertRule(n, incidentAudit, func(r *alertKindRule) { r.Enabled = true })
	n.audited("alice", "token.create", "3")
	n.audited("alice", "session.login", "")
	n.audited("bob", "user.set.admin", "42")
	if got := eventsOf(t, db, 0); got != "audit,audit" {
		t.Fatalf("sent %s, want each listed action", got)
	}
	if got := incidentStates(t, db); got != "audit open" {
		t.Fatalf("incidents %q", got)
	}
}

func TestAlertAuditFromPanelChanges(t *testing.T) {
	n, db, _ := alertTestNotifier(t)
	setAlertRule(n, incidentAudit, func(r *alertKindRule) { r.Enabled = true })
	access := &panelAccess{db: db, notify: n}
	if _, err := db.Exec(`INSERT INTO panel_users (github_id, login, role) VALUES (5, 'alice', 'admin')`); err != nil {
		t.Fatal(err)
	}
	user := panelIdentity{GitHubID: 5, Login: "alice", Role: "admin", credential: [32]byte{1}}
	if _, err := db.Exec(`INSERT INTO panel_sessions (digest, user_id, expires_at) VALUES (?, 5, ?)`,
		user.credential[:], time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	if err := access.change(t.Context(), user, "settings.update", "slot_limit 4 -> 8", func(*sql.Tx) error { return nil }); err != nil {
		t.Fatal(err)
	}
	incidents := listIncidents(t, db)
	if len(incidents) != 1 || incidents[0].Detail.Actor != "alice" || incidents[0].Detail.Subject != "settings.update" ||
		incidents[0].Detail.Detail != "slot_limit 4 -> 8" {
		t.Fatalf("incidents %+v", incidents)
	}
}

func TestAlertManagerStarted(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	n.Notify(notifyEvent{Kind: notifyManagerStarted, Subject: "v1.2.3"})
	clock.advance(time.Minute)
	n.Notify(notifyEvent{Kind: notifyManagerStarted, Subject: "v1.2.4"})
	if got := eventsOf(t, db, 0); got != "manager_started,manager_started" {
		t.Fatalf("sent %s, want every start", got)
	}
	if got := incidentStates(t, db); got != "manager_started open" {
		t.Fatalf("incidents %q", got)
	}
}

func TestAlertMessagesRenderEveryKind(t *testing.T) {
	for kind := range notifyTitles {
		if kind == notifyTestKind {
			continue
		}
		ev := notifyEvent{Kind: kind, Host: "ssh://a", Pool: "gpu", Repository: "owner/app", Job: "build", JobID: 7,
			Reason: "boom", Waiting: time.Hour, Threshold: time.Minute, Subject: costBudgetDaily, Detail: "failure",
			Actor: "alice", Unit: "USD", Value: 0.95, Limit: 0.9, Count: 3, Time: time.Unix(0, 0)}
		msg := newNotifyMessage(ev)
		for _, locale := range []string{notifyLocaleEnglish, notifyLocaleKorean} {
			text := msg.text(locale, notifyDetailFull)
			if text.Summary == "" || strings.Contains(text.Summary+text.Title, "%!") {
				t.Errorf("%s %s: %q %q", kind, locale, text.Title, text.Summary)
			}
			for _, field := range text.Fields {
				if strings.Contains(field.Value, "%!") {
					t.Errorf("%s %s: field %q", kind, locale, field.Value)
				}
			}
		}
		if legacy := ev.text(); strings.Contains(legacy, "%!") || legacy == "Runquill: "+string(kind) {
			t.Errorf("%s legacy text %q", kind, legacy)
		}
	}
	if got := notifyScopeLabel("host:a image:runner:1", true); got != "호스트 a, 이미지 runner:1" {
		t.Errorf("scope label %q", got)
	}
}
