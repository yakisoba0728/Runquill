package app

import (
	"database/sql"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
	"time"
)

func metricTestQueue(t testing.TB) *queue {
	t.Helper()
	q, err := openQueue(filepath.Join(t.TempDir(), "queue.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	if err := migrateUsage(t.Context(), q.DB); err != nil {
		t.Fatal(err)
	}
	if err := migrateMetricSeries(t.Context(), q.DB); err != nil {
		t.Fatal(err)
	}
	return q
}

// metricPointsAt reads every point of one resolution and bucket.
func metricPointsAt(t *testing.T, db *sql.DB, resolution, ts int64) map[metricKey]metricAggregate {
	t.Helper()
	rows, err := db.Query(`SELECT s.name, s.scope, p.avg, p.min, p.max, p.sum, p.p50, p.p95, p.n
        FROM metric_points p JOIN metric_series s ON s.id = p.series WHERE p.resolution = ? AND p.ts = ?`, resolution, ts)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	points := make(map[metricKey]metricAggregate)
	for rows.Next() {
		var key metricKey
		var p metricAggregate
		if err := rows.Scan(&key.name, &key.scope, &p.avg, &p.min, &p.max, &p.sum, &p.p50, &p.p95, &p.n); err != nil {
			t.Fatal(err)
		}
		points[key] = p
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return points
}

// metricBucketsOf lists the buckets of one resolution that hold a point of the series.
func metricBucketsOf(t *testing.T, db *sql.DB, name string, resolution int64) []int64 {
	t.Helper()
	rows, err := db.Query(`SELECT p.ts FROM metric_points p JOIN metric_series s ON s.id = p.series
        WHERE s.name = ? AND s.scope = '' AND p.resolution = ? ORDER BY p.ts`, name, resolution)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var buckets []int64
	for rows.Next() {
		var ts int64
		if err := rows.Scan(&ts); err != nil {
			t.Fatal(err)
		}
		buckets = append(buckets, ts)
	}
	return buckets
}

func TestMetricSamplerRecordsTheFleetEachMinute(t *testing.T) {
	ctx := t.Context()
	q := metricTestQueue(t)
	now := time.Date(2026, 12, 14, 10, 7, 1, 0, time.UTC)
	minute := now.Unix()/60*60 - 60
	fleet := &dockerFleet{hosts: []docker{
		{security: &engineSecurity{info: &engineInfo{CPUs: 8, MemoryBytes: 16 << 30}}, cpus: 2, memoryMiB: 4096, pool: "default"},
		// A host never probed and an outbound worker have no capacity to compare with.
		{host: "ssh://build", security: &engineSecurity{}, cpus: 4, pool: "gpu"},
		{host: "agent://edge", cpus: 1, pool: "gpu"},
	}}
	panel := newPanel(config{})
	panel.operations = &operations{}
	panel.operations.current.Store(&operationState{runners: runnerConfiguration{runtime: fleet, kind: "docker",
		pools: workerPools{"default": {}, "gpu": {}}}})
	sampled, webhookAt, pollAt := now.Add(-2*time.Second), now.Add(-90*time.Second), now.Add(-30*time.Second)
	discovered, created := now.Add(-5*time.Minute), now.Add(-10*time.Minute)
	panel.snapshot = panelSnapshot{SampledAt: &sampled, Webhook: true, LastWebhook: &webhookAt, Polling: true, LastPoll: &pollAt,
		Fleet: &statusReport{SlotLimit: 6,
			Runners: &statusRunners{KnownRunning: 2, OccupiedSlots: 3, ReservedSlots: 1, OfflineHosts: 1},
			Hosts: []statusHost{
				{Name: "local", Pool: "default", Status: "UP", SlotLimit: 4, OccupiedSlots: 3, Warm: 1},
				{Name: "ssh://build", Pool: "gpu", Status: "OFFLINE", SlotLimit: 2, ReservedSlots: 1},
			},
			Jobs: []statusJob{
				{ID: 1, Status: "WAITING", Pool: "default", Timing: &statusJobTiming{DiscoveredAt: &discovered}},
				{ID: 2, Status: "RETRY", Pool: "gpu", Timing: &statusJobTiming{GitHubCreatedAt: &created}},
				// A leased runner GitHub reports busy is not queued.
				{ID: 3, Status: "RETRY", Pool: "default", Runner: "busy"},
				{ID: 4, Status: "RUNNING", Pool: "default", Runner: "r1"},
			}},
		Inventory: []panelRunner{
			{Name: "r1", Host: "local", Pool: "default", RuntimeState: "running"},
			{Name: "r2", Host: "local", Pool: "default", RuntimeState: "running"},
			{Name: "r3", Host: "local", Pool: "default", RuntimeState: "exited"},
		}}
	api := &github{}
	header := http.Header{}
	header.Set("X-RateLimit-Remaining", "1200")
	header.Set("X-RateLimit-Limit", "5000")
	api.rate.observe(header, now, 0)
	header.Set("X-RateLimit-Remaining", "4000")
	api.rate.observe(header, now, 0)
	if _, err := q.Exec(`INSERT INTO usage_daily (day, repository, pool, host, jobs) VALUES (?, 'owner/busy', 'default', 'local', 5)`,
		usageDay(now.Unix())); err != nil {
		t.Fatal(err)
	}
	sampler := newMetricSampler(q.DB, panel, api)
	sampler.finished.add([]metricFinishedJob{{"default", "owner/busy", "success"}, {"gpu", "owner/rare", "failure"}, {"gpu", "owner/rare", ""}})
	if err := sampler.tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	want := map[metricKey]float64{
		{"queue.ready", ""}: 1, {"queue.ready", "pool:default"}: 1, {"queue.ready", "pool:gpu"}: 0,
		{"queue.retry", ""}: 1, {"queue.retry", "pool:default"}: 0, {"queue.retry", "pool:gpu"}: 1,
		{"queue.oldest_wait", ""}: 598, {"queue.oldest_wait", "pool:default"}: 298, {"queue.oldest_wait", "pool:gpu"}: 598,
		{"runners.running", ""}: 2, {"runners.running", "pool:default"}: 2, {"runners.running", "pool:gpu"}: 0,
		{"runners.running", "host:local"}: 2, {"runners.running", "host:ssh://build"}: 0,
		{"runners.warm_idle", ""}: 1, {"runners.warm_idle", "pool:default"}: 1, {"runners.warm_idle", "pool:gpu"}: 0,
		{"runners.warm_idle", "host:local"}: 1, {"runners.warm_idle", "host:ssh://build"}: 0,
		{"slots.used", ""}: 3, {"slots.used", "host:local"}: 3, {"slots.used", "host:ssh://build"}: 0,
		{"slots.reserved", ""}: 1, {"slots.reserved", "host:local"}: 0, {"slots.reserved", "host:ssh://build"}: 1,
		{"slots.limit", ""}: 6, {"slots.limit", "host:local"}: 4, {"slots.limit", "host:ssh://build"}: 2,
		{"hosts.offline", ""}:               1,
		{"host.cpu_reserved", "host:local"}: 0.75, {"host.memory_reserved", "host:local"}: 0.75,
		{"freshness.webhook", ""}: 90, {"freshness.poll", ""}: 30,
		{"github.rate_remaining", ""}: 0.24,
		{"jobs.finished", ""}:         3, {"jobs.finished", "pool:default"}: 1, {"jobs.finished", "pool:gpu"}: 2,
		{"jobs.finished", "repo:owner/busy"}: 1, {"jobs.finished", metricOtherRepository}: 2,
		{"jobs.finished.success", ""}: 1, {"jobs.finished.success", "pool:default"}: 1, {"jobs.finished.success", "pool:gpu"}: 0,
		{"jobs.finished.failure", ""}: 1, {"jobs.finished.failure", "pool:default"}: 0, {"jobs.finished.failure", "pool:gpu"}: 1,
	}
	for _, result := range []string{"cancelled", "expired"} {
		for _, scope := range []string{"", "pool:default", "pool:gpu"} {
			want[metricKey{"jobs.finished." + result, scope}] = 0
		}
	}
	got := metricPointsAt(t, q.DB, metricMinute, minute)
	for key, value := range want {
		p, ok := got[key]
		if !ok || p.n != 1 || p.avg != value || p.min != value || p.max != value || p.sum != value || p.p50.Valid {
			t.Errorf("%v = %+v (present %t), want %v", key, p, ok, value)
		}
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			t.Errorf("unexpected series %v", key)
		}
	}
	for key := range want {
		if metricDefinition(metricBuiltins, key.name) == nil {
			t.Errorf("%s is not in the catalog", key.name)
		}
	}

	// A snapshot the scheduler stopped refreshing is not sampled; the other sources still are, and the
	// rate limit share stands until its window resets.
	later := now.Add(3 * time.Minute)
	if err := sampler.tick(ctx, later); err != nil {
		t.Fatal(err)
	}
	got = metricPointsAt(t, q.DB, metricMinute, minute+180)
	if _, ok := got[metricKey{"queue.ready", ""}]; ok {
		t.Fatalf("sampled a stale snapshot: %v", slices.Collect(maps.Keys(got)))
	}
	if got[metricKey{"github.rate_remaining", ""}].avg != 0.8 || got[metricKey{"jobs.finished", ""}].sum != 0 ||
		got[metricKey{"freshness.poll", ""}].max != 210 {
		t.Fatalf("minute without a fresh snapshot: %+v", got)
	}
}

func TestMetricRollupsComputeExactLatencyAndLeaveGaps(t *testing.T) {
	ctx := t.Context()
	q := metricTestQueue(t)
	base := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	panel := newPanel(config{})
	panel.operations = &operations{}
	panel.operations.current.Store(&operationState{runners: runnerConfiguration{pools: workerPools{"default": {}, "gpu": {}}}})
	sampler := newMetricSampler(q.DB, panel, nil)
	// A registered gauge cycles through 1..5 within every five minutes.
	if err := sampler.register(metricSource{defs: []metricDef{{name: "test.gauge", unit: "things", scopes: metricFleetOnly, aggs: metricAvgMax}},
		sample: func(now time.Time) []metricValue {
			return []metricValue{{"test.gauge", "", float64((now.Unix()/60-1)%5 + 1)}}
		}}); err != nil {
		t.Fatal(err)
	}
	if err := sampler.register(metricSource{defs: []metricDef{{name: "queue.ready", scopes: metricFleetOnly, aggs: metricAvgMax}}}); err == nil {
		t.Fatal("registered a built-in series twice")
	}
	insert := func(id, changed, wait, assign, execution int64, route string, p phase) {
		t.Helper()
		discovered := changed - 5000
		requested := (discovered + wait) * 1000
		launched := requested + 2000
		started := launched/1000 + assign
		if _, err := q.Exec(`INSERT INTO jobs (job_id, repository, repository_id, installation_id, route, phase, changed_at,
            discovered_at, jit_requested_ms, jit_registered_ms, runner_launch_ms, github_started_at, github_completed_at)
            VALUES (?, 'owner/repo', 1, 1, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			id, route, p, changed, discovered, requested, requested+1000, launched, started, started+execution); err != nil {
			t.Fatal(err)
		}
	}
	// Twenty jobs finish in the first five minutes, one in the next, and two are outside any finished bucket.
	for i := int64(1); i <= 20; i++ {
		insert(i, base.Unix()+i*10, i, 2*i, 10*i, "runquill-1-1-build", completed)
	}
	insert(21, base.Unix()+300, 1000, 1000, 1000, "runquill-1-1-pool__gpu__build", completed)
	insert(22, base.Unix()+100, 5000, 5000, 5000, "runquill-1-1-build", inProgress)
	insert(23, base.Unix()-1, 5000, 5000, 5000, "runquill-1-1-build", completed)

	tick := func(at time.Time) {
		t.Helper()
		if err := sampler.tick(ctx, at); err != nil {
			t.Fatal(err)
		}
	}
	// Minutes 10:00 to 10:04, then nothing until 10:20 to 10:59.
	for m := 1; m <= 5; m++ {
		if m == 1 || m == 4 {
			sampler.finished.add([]metricFinishedJob{{"default", "owner/repo", "success"}, {"default", "owner/repo", "failure"}})
		}
		tick(base.Add(time.Duration(m)*time.Minute + time.Second))
	}
	five := metricPointsAt(t, q.DB, metricFive, base.Unix())
	if g := five[metricKey{"test.gauge", ""}]; g.avg != 3 || g.min != 1 || g.max != 5 || g.n != 5 {
		t.Fatalf("five-minute gauge %+v", g)
	}
	if c := five[metricKey{"jobs.finished", ""}]; c.sum != 4 || c.n != 5 || five[metricKey{"jobs.finished.failure", "pool:default"}].sum != 2 {
		t.Fatalf("five-minute counter %+v", five)
	}
	for _, check := range []struct {
		name               string
		p50, p95, min, max float64
	}{
		{"latency.scheduler_wait", 10, 19, 1, 20}, {"latency.github_assign", 20, 38, 2, 40}, {"latency.execution", 100, 190, 10, 200},
	} {
		for _, scope := range []string{"", "pool:default"} {
			p := five[metricKey{check.name, scope}]
			if p.n != 20 || p.p50.Float64 != check.p50 || p.p95.Float64 != check.p95 || p.min != check.min || p.max != check.max ||
				math.Abs(p.avg-(check.min+check.max)/2) > 1e-9 {
				t.Errorf("%s %q = %+v", check.name, scope, p)
			}
		}
	}
	if _, ok := five[metricKey{"latency.execution", "pool:gpu"}]; ok {
		t.Fatal("a pool without finished jobs has a latency point")
	}
	if points := metricPointsAt(t, q.DB, metricMinute, base.Unix()); points[metricKey{"latency.execution", ""}].n != 0 {
		t.Fatal("latency is recorded at one-minute resolution")
	}

	for m := 21; m <= 61; m++ {
		tick(base.Add(time.Duration(m)*time.Minute + time.Second))
	}
	// The minutes the manager missed stay empty at every resolution.
	if got, want := metricBucketsOf(t, q.DB, "test.gauge", metricFive), []int64{base.Unix(), base.Unix() + 1200, base.Unix() + 1500,
		base.Unix() + 1800, base.Unix() + 2100, base.Unix() + 2400, base.Unix() + 2700, base.Unix() + 3000, base.Unix() + 3300}; !slices.Equal(got, want) {
		t.Fatalf("five-minute buckets %v, want %v", got, want)
	}
	if got := metricBucketsOf(t, q.DB, "latency.scheduler_wait", metricFive); !slices.Equal(got, []int64{base.Unix()}) {
		t.Fatalf("latency buckets %v: the bucket of job 21 was not running and stays empty", got)
	}
	hour := metricPointsAt(t, q.DB, metricHour, base.Unix())
	if g := hour[metricKey{"test.gauge", ""}]; g.avg != 3 || g.min != 1 || g.max != 5 || g.n != 45 {
		t.Fatalf("hourly gauge %+v", g)
	}
	if c := hour[metricKey{"jobs.finished", ""}]; c.sum != 4 || c.n != 45 {
		t.Fatalf("hourly counter %+v", c)
	}
	// The hour's percentiles come from all 21 jobs that finished in it, not from five-minute points.
	if p := hour[metricKey{"latency.scheduler_wait", ""}]; p.n != 21 || p.p50.Float64 != 11 || p.p95.Float64 != 20 || p.max != 1000 {
		t.Fatalf("hourly latency %+v", p)
	}
	if p := hour[metricKey{"latency.scheduler_wait", "pool:gpu"}]; p.n != 1 || p.p50.Float64 != 1000 || p.p95.Float64 != 1000 {
		t.Fatalf("hourly gpu latency %+v", p)
	}
	var done int64
	if err := q.QueryRow(`SELECT done FROM metric_rollups WHERE resolution = ?`, metricHour).Scan(&done); err != nil || done != base.Unix()+3600 {
		t.Fatalf("hourly rollup progress %d, %v", done, err)
	}

	// Rolling a bucket again after a crash writes the same points.
	if err := sampler.rollBucket(ctx, metricFive, metricMinute, base.Unix()); err != nil {
		t.Fatal(err)
	}
	if again := metricPointsAt(t, q.DB, metricFive, base.Unix()); !maps.Equal(again, five) {
		t.Fatalf("rolled the same bucket differently:\n%+v\n%+v", again, five)
	}
}

func TestMetricRetentionDeletesInBatches(t *testing.T) {
	ctx := t.Context()
	q := metricTestQueue(t)
	now := time.Date(2026, 12, 14, 10, 0, 30, 0, time.UTC)
	if _, err := q.Exec(`INSERT INTO metric_series (id, name, scope) VALUES (1, 'queue.ready', ''), (2, 'slots.used', 'host:gone')`); err != nil {
		t.Fatal(err)
	}
	tx, err := q.Begin()
	if err != nil {
		t.Fatal(err)
	}
	add := func(series, resolution, ts int64) {
		if _, err := tx.Exec(`INSERT INTO metric_points (series, resolution, ts, avg, min, max, sum, n) VALUES (?, ?, ?, 1, 1, 1, 1, 1)`,
			series, resolution, ts); err != nil {
			t.Fatal(err)
		}
	}
	type expectation struct{ resolution, kept, removed int64 }
	expect := []expectation{{metricMinute, 10, 1300}, {metricFive, 4, 3}, {metricHour, 2, 2}}
	for _, e := range expect {
		cutoff := now.Unix() - metricRetention(e.resolution)
		for i := range e.removed {
			add(1, e.resolution, (cutoff-1)/e.resolution*e.resolution-i*e.resolution)
		}
		for i := range e.kept {
			add(1, e.resolution, (cutoff+e.resolution-1)/e.resolution*e.resolution+i*e.resolution)
		}
		add(2, e.resolution, cutoff-e.resolution*1000)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	sampler := newMetricSampler(q.DB, nil, nil)
	if err := sampler.prune(ctx, now); err != nil {
		t.Fatal(err)
	}
	for _, e := range expect {
		var kept, old int64
		if err := q.QueryRow(`SELECT count(*), count(*) FILTER (WHERE ts < ?) FROM metric_points WHERE resolution = ?`,
			now.Unix()-metricRetention(e.resolution), e.resolution).Scan(&kept, &old); err != nil {
			t.Fatal(err)
		}
		if kept != e.kept || old != 0 {
			t.Errorf("%ds: %d points kept and %d past retention, want %d and 0", e.resolution, kept, old, e.kept)
		}
	}
	var series []string
	rows, err := q.Query(`SELECT name FROM metric_series ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var name string
		rows.Scan(&name)
		series = append(series, name)
	}
	rows.Close()
	if !slices.Equal(series, []string{"queue.ready"}) {
		t.Fatalf("series left without points were kept: %v", series)
	}
}

func TestMetricBackupKeepsOnlyHourlyPoints(t *testing.T) {
	ctx := t.Context()
	t.Setenv("RUNQUILL_OWNER", "owner")
	t.Setenv("RUNQUILL_APP_ID", "123")
	dir := t.TempDir()
	live := filepath.Join(dir, "live.sqlite3")
	q, err := openQueue(live)
	if err != nil {
		t.Fatal(err)
	}
	defer q.close()
	if err := migrateMetricSeries(ctx, q.DB); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Exec(`INSERT INTO metric_series (id, name, scope) VALUES (7, 'queue.ready', ''), (8, 'latency.execution', 'pool:gpu');
        INSERT INTO metric_points (series, resolution, ts, avg, min, max, sum, p50, p95, n) VALUES
            (7, 60, 3600, 1, 1, 1, 1, NULL, NULL, 1), (7, 300, 3600, 2, 1, 3, 10, NULL, NULL, 5),
            (7, 3600, 3600, 2, 1, 3, 120, NULL, NULL, 60), (8, 300, 3600, 5, 1, 9, 50, 4, 9, 10),
            (8, 3600, 3600, 5, 1, 9, 50, 4, 9, 10);
        INSERT INTO metric_rollups VALUES (300, 7200), (3600, 7200)`); err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(dir, "backup.sqlite3")
	if err := backupQueue(ctx, io.Discard, live, archive); err != nil {
		t.Fatal(err)
	}
	counts := func(path string) string {
		t.Helper()
		db, err := openQueueDB(path, "ro")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		var out string
		if err := db.QueryRow(`SELECT (SELECT group_concat(id || ':' || name || ':' || scope, ',') FROM metric_series) || ' ' ||
            coalesce((SELECT group_concat(series || '@' || resolution || '=' || sum, ',') FROM metric_points), '') || ' ' ||
            (SELECT count(*) FROM metric_rollups)`).Scan(&out); err != nil {
			t.Fatal(err)
		}
		return out
	}
	if got := counts(archive); got != "7:queue.ready:,8:latency.execution:pool:gpu 7@3600=120.0,8@3600=50.0 0" {
		t.Fatalf("backup holds %q; it must keep the series and only hourly points", got)
	}
	recovered := filepath.Join(dir, "recovered.sqlite3")
	if err := restoreQueue(ctx, io.Discard, archive, recovered); err != nil {
		t.Fatal(err)
	}
	if got := counts(recovered); got != "7:queue.ready:,8:latency.execution:pool:gpu 7@3600=120.0,8@3600=50.0 0" {
		t.Fatalf("restore holds %q", got)
	}

	// A backup made before the time series existed still restores, without points.
	db, err := openQueueDB(archive, "rw")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`DROP TABLE metric_points; DROP TABLE metric_series; DROP TABLE metric_rollups`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	older := filepath.Join(dir, "older.sqlite3")
	if err := restoreQueue(ctx, io.Discard, archive, older); err != nil {
		t.Fatal(err)
	}
	restored, err := openQueueDB(older, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer restored.Close()
	var points int
	if err := restored.QueryRow(`SELECT count(*) FROM metric_points`).Scan(&points); err != nil || points != 0 {
		t.Fatalf("restored an older backup with %d points, %v", points, err)
	}
}

func TestMetricJobResultsFollowFailureReasons(t *testing.T) {
	for _, c := range []struct{ failure, conclusion, want string }{
		{"", "success", "success"},
		{"", "failure", "failure"}, {"", "timed_out", "failure"}, {"", "startup_failure", "failure"},
		{"", "cancelled", "cancelled"}, {"cancelled by GitHub ID 7", "", "cancelled"},
		{"not started within 24 hours; last error: boom", "cancelled", "expired"},
		{"repository is no longer eligible: archived", "", "failure"},
		{"", "skipped", ""}, {"", "", ""},
	} {
		if got := metricJobResult(c.failure, c.conclusion); got != c.want {
			t.Errorf("metricJobResult(%q, %q) = %q, want %q", c.failure, c.conclusion, got, c.want)
		}
	}

	// The scheduler's own expiry reaches the sampler as expired, once, through the usage rollup.
	q := metricTestQueue(t)
	var counter metricJobCounter
	q.finished = &counter
	now := time.Now()
	recordTestJob(t, q, 2, "runquill-1-1-old", now.Add(-queueExpiry-time.Minute))
	runtime := &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Pool: defaultWorkerPool, Containers: map[string]string{"busy": "running"}}}}
	s := &scheduler{queue: q, github: &github{}, runtime: runtime, limit: 1, hostLimits: map[string]int{"local": 1},
		pools: workerPools{defaultWorkerPool: {}}}
	for range 2 {
		if err := s.tick(t.Context(), now); err != nil {
			t.Fatal(err)
		}
	}
	if got := counter.take(); !maps.Equal(got, map[metricFinishedJob]int{{"default", "owner/repo", "expired"}: 1}) {
		t.Fatalf("finished jobs %v", got)
	}
}

func TestGitHubRateLimitShare(t *testing.T) {
	now := time.Date(2026, 12, 14, 10, 0, 0, 0, time.UTC)
	var rate githubRate
	if _, ok := rate.take(now); ok {
		t.Fatal("reported a share before any response")
	}
	header := func(remaining, limit, reset, resource string) http.Header {
		h := http.Header{}
		for name, value := range map[string]string{"X-RateLimit-Remaining": remaining, "X-RateLimit-Limit": limit,
			"X-RateLimit-Reset": reset, "X-RateLimit-Resource": resource} {
			if value != "" {
				h.Set(name, value)
			}
		}
		return h
	}
	reset := strconv.FormatInt(now.Add(30*time.Minute).Unix(), 10)
	rate.observe(header("3000", "5000", reset, "core"), now, 0)
	rate.observe(header("500", "5000", reset, ""), now, 0)
	rate.observe(header("4900", "5000", reset, "core"), now, 0)
	rate.observe(header("1", "5000", reset, "search"), now, 0)
	rate.observe(header("x", "5000", reset, ""), now, 0)
	rate.observe(header("10", "0", reset, ""), now, 0)
	if share, ok := rate.take(now); !ok || share != 0.1 {
		t.Fatalf("lowest share %v, %t", share, ok)
	}
	if share, ok := rate.take(now.Add(time.Minute)); !ok || share != 0.98 {
		t.Fatalf("a minute without responses keeps the latest share: %v, %t", share, ok)
	}
	// GitHub's clock runs a minute ahead, so its window resets a minute earlier by the local clock.
	rate.observe(header("10", "5000", reset, ""), now, time.Minute)
	rate.take(now)
	if share, _ := rate.take(now.Add(29 * time.Minute)); share != 1 {
		t.Fatalf("after the window resets the whole limit is left, got %v", share)
	}

	// Every GitHub response is observed.
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "250")
		w.Header().Set("X-RateLimit-Limit", "1000")
		w.WriteHeader(http.StatusNotFound)
	}))
	defer server.Close()
	api := &github{base: server.URL, client: server.Client()}
	api.request(t.Context(), http.MethodGet, "/repos/owner/repo", "token", nil, nil)
	if share, ok := api.rate.take(time.Now()); !ok || share != 0.25 {
		t.Fatalf("share from a GitHub response %v, %t", share, ok)
	}
}

// fakeMetricPoints writes count points of one resolution, value(i) for the i-th bucket before the one
// that holds end.
func fakeMetricPoints(t testing.TB, db *sql.DB, name, scope string, resolution, end int64, count int, value func(int) float64) {
	t.Helper()
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := tx.QueryRow(`INSERT INTO metric_series (name, scope) VALUES (?, ?)
        ON CONFLICT (name, scope) DO UPDATE SET name = excluded.name RETURNING id`, name, scope).Scan(&id); err != nil {
		t.Fatal(err)
	}
	for i := range count {
		v := value(i)
		ts := end/resolution*resolution - int64(i+1)*resolution
		if _, err := tx.Exec(metricUpsert, id, resolution, ts, v, v, v, v, nil, nil, 1); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func TestMetricSamplerTicksOnMinuteBoundaries(t *testing.T) {
	for _, c := range []struct{ at, want string }{{"10:00:00", "1m1s"}, {"10:00:59", "2s"}, {"10:00:01.5", "59.5s"}} {
		at, err := time.Parse("15:04:05", c.at)
		if err != nil {
			t.Fatal(err)
		}
		if got := metricNextTick(at); fmt.Sprint(got) != c.want {
			t.Errorf("next tick after %s in %s, want %s", c.at, got, c.want)
		}
	}
}
