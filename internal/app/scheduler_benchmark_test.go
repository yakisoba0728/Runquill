package app

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// BenchmarkSchedulerTickFullFleet measures a scheduler tick while every slot is
// busy and a backlog waits: the steady state of a loaded manager, where each tick
// reconciles leases, rolls up usage and refreshes the panel, metrics and
// notifications but starts nothing. history is the number of finished jobs kept
// for the seven-day retention; alerts adds a notifier and a per-repository cap,
// which make each tick look up the oldest stalled job.
func BenchmarkSchedulerTickFullFleet(b *testing.B) {
	for _, alerts := range []bool{false, true} {
		for _, history := range []int{5000, 50000} {
			b.Run(fmt.Sprintf("alerts=%t/history=%d", alerts, history), func(b *testing.B) {
				benchmarkSchedulerTickFullFleet(b, history, alerts)
			})
		}
	}
}

func benchmarkSchedulerTickFullFleet(b *testing.B, history int, alerts bool) {
	s, now := loadedSchedulerFixture(b, history)
	if !alerts {
		s.alerts, s.maxPerRepository = nil, 0
	}
	runtime := s.runtime.(*testRuntime)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		if err := s.tick(b.Context(), now); err != nil {
			b.Fatal(err)
		}
	}
	b.StopTimer()
	s.panel.mu.RLock()
	defer s.panel.mu.RUnlock()
	if s.panel.snapshot.Fleet == nil || len(runtime.started) != 0 {
		b.Fatalf("tick did not run in the full fleet state: started %v", runtime.started)
	}
}

// loadedSchedulerFixture returns a scheduler whose 4 hosts hold 32 busy runners,
// with 500 jobs waiting across 50 repositories and history finished jobs already
// rolled up, together with the time its ticks should use.
func loadedSchedulerFixture(b *testing.B, history int) (*scheduler, time.Time) {
	b.Helper()
	const (
		hosts     = 4
		perHost   = 8
		waiting   = 500
		repoCount = 50
	)
	q, err := openQueue(filepath.Join(b.TempDir(), "queue.sqlite3"))
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(q.close)
	ctx := b.Context()
	if err := migrateUsage(ctx, q.DB); err != nil {
		b.Fatal(err)
	}
	now := time.Now()
	runtime := &testRuntime{}
	limits := make(map[string]int, hosts)
	for h := range hosts {
		name := fmt.Sprintf("host-%d", h)
		limits[name] = perHost
		runtime.hosts = append(runtime.hosts, dockerHostSnapshot{Name: name, Containers: map[string]string{}})
	}
	tx, err := q.BeginTx(ctx, nil)
	if err != nil {
		b.Fatal(err)
	}
	insert := func(id int64, repo int, p phase, changed int64) {
		if _, err := tx.ExecContext(ctx, `INSERT INTO jobs (job_id, repository, repository_id, installation_id, route, phase,
            changed_at, discovered_at, discovery_source, github_created_at) VALUES (?, ?, ?, 1, ?, ?, ?, ?, 'webhook', ?)`,
			id, fmt.Sprintf("owner/repo-%02d", repo), repo+1, fmt.Sprintf("runquill-%d-1-build", repo+1), p, changed, changed, changed); err != nil {
			b.Fatal(err)
		}
	}
	id := int64(1)
	// Finished jobs spread over the last six days, with their runners cleaned up.
	for i := range history {
		at := now.Add(-time.Duration(i%(6*24)) * time.Hour).Unix()
		insert(id, i%repoCount, completed, at)
		if _, err := tx.ExecContext(ctx, `UPDATE jobs SET runner_cleaned_at = ?, runner_cleaned_host = 'host-0',
            github_started_at = ?, provisioned_at = ?, conclusion = 'success' WHERE job_id = ?`, at, at, at, id); err != nil {
			b.Fatal(err)
		}
		id++
	}
	// Leased runners that started recently, so reconcile has nothing to ask GitHub.
	for h := range hosts {
		for s := range perHost {
			insert(id, (h*perHost+s)%repoCount, inProgress, now.Unix())
			name := fmt.Sprintf("runquill-%d-bench", id)
			if _, err := tx.ExecContext(ctx, `UPDATE jobs SET runner_name = ?, runner_host = ?, launched_at = ?
                WHERE job_id = ?`, name, runtime.hosts[h].Name, now.Unix(), id); err != nil {
				b.Fatal(err)
			}
			runtime.hosts[h].Containers[name] = "running"
			id++
		}
	}
	for i := range waiting {
		insert(id, i%repoCount, queued, now.Add(-time.Minute).Unix())
		id++
	}
	if err := tx.Commit(); err != nil {
		b.Fatal(err)
	}
	sink := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	b.Cleanup(sink.Close)
	n, err := newNotifier(notifyConfig{URL: sink.URL, StallAfter: time.Hour, Backoff: time.Millisecond, Timeout: time.Second,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil))})
	if err != nil {
		b.Fatal(err)
	}
	b.Cleanup(func() { n.Close(context.Background()) })
	panel := newPanel(config{})
	s := &scheduler{queue: q, runtime: runtime, limit: hosts * perHost, hostLimits: limits,
		panel: panel, metrics: &fleetMetrics{}, alerts: &fleetAlerts{notifier: n}, maxPerRepository: 4}
	// Fold the history into the usage ledger first, as a running manager already has.
	for range history/usageRollupBatch + 2 {
		if err := s.tick(ctx, now); err != nil {
			b.Fatal(err)
		}
	}
	panel.mu.RLock()
	defer panel.mu.RUnlock()
	if fleet := panel.snapshot.Fleet; fleet == nil || len(fleet.Jobs) != hosts*perHost+waiting || len(runtime.started) != 0 {
		b.Fatalf("fixture is not a full fleet: started %v", runtime.started)
	}
	return s, now
}

// BenchmarkHealthzUnderLoad measures GET /healthz while the scheduler ticks back
// to back on the loaded fixture, panel clients page through the job history and
// the metric sampler records, rolls up and prunes the time series, which all
// share the queue database. A manager samples once a minute and ticks every 2
// seconds, so series=manager records a minute every 30 ticks; series=30x records
// one every tick, and series=off leaves the sampler out for comparison.
func BenchmarkHealthzUnderLoad(b *testing.B) {
	for _, c := range []struct {
		name  string
		ticks int
	}{{"series=off", 0}, {"series=manager", 30}, {"series=30x", 1}} {
		b.Run(c.name, func(b *testing.B) { benchmarkHealthzUnderLoad(b, c.ticks) })
	}
}

// benchmarkHealthzUnderLoad samples a minute of time series every ticksPerMinute scheduler ticks; 0 never.
func benchmarkHealthzUnderLoad(b *testing.B, ticksPerMinute int) {
	s, now := loadedSchedulerFixture(b, 5000)
	if err := migrateMetricSeries(b.Context(), s.queue.DB); err != nil {
		b.Fatal(err)
	}
	sampler := newMetricSampler(s.queue.DB, s.panel, s.github)
	if ticksPerMinute > 0 {
		s.queue.finished = &sampler.finished
	}
	// Stopping the load cancels queries mid-flight; keep their warnings out of the results.
	logger := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(io.Discard, nil)))
	b.Cleanup(func() { slog.SetDefault(logger) })
	ctx, cancel := context.WithCancel(b.Context())
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	due := make(chan struct{}, 1)
	wg.Go(func() {
		for ticks := 1; ctx.Err() == nil; ticks++ {
			s.tick(ctx, now)
			if ticksPerMinute > 0 && ticks%ticksPerMinute == 0 {
				select {
				case due <- struct{}{}:
				default:
				}
			}
		}
	})
	for range 4 {
		wg.Go(func() {
			for ctx.Err() == nil {
				readPanelHistory(ctx, s.queue.DB, panelHistoryFilter{limit: 100}, nil, now)
			}
		})
	}
	// The sampler's clock starts with the six days of finished jobs, so the rollups compute their latency,
	// and moves a minute each time. It samples the snapshot the scheduler keeps refreshing.
	var sampled atomic.Int64
	wg.Go(func() {
		clock := now.Add(-6 * 24 * time.Hour).Truncate(time.Minute)
		for {
			select {
			case <-ctx.Done():
				return
			case <-due:
			}
			clock = clock.Add(time.Minute)
			sampler.refreshRepositories(ctx, clock)
			sampler.write(ctx, clock.Unix()-metricMinute, sampler.collect(time.Now()))
			sampler.rollup(ctx, clock)
			sampler.prune(ctx, clock)
			sampled.Add(1)
		}
	})
	handler := webhook(s.queue, &github{}, nil, s.panel)
	var latencies []time.Duration
	b.ResetTimer()
	for b.Loop() {
		started := time.Now()
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		latencies = append(latencies, time.Since(started))
		if w.Code != http.StatusOK {
			b.Fatalf("healthz answered %d", w.Code)
		}
	}
	b.StopTimer()
	slices.Sort(latencies)
	quantile := func(q float64) float64 {
		return float64(latencies[int(q*float64(len(latencies)-1))].Microseconds()) / 1000
	}
	b.ReportMetric(quantile(0.5), "p50-ms")
	b.ReportMetric(quantile(0.99), "p99-ms")
	b.ReportMetric(quantile(1), "max-ms")
	b.ReportMetric(float64(sampled.Load())/b.Elapsed().Seconds(), "sampled-minutes/s")
}
