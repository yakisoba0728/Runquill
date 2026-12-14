package app

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The panel keeps its own time series of the fleet, so trends need no Prometheus.
//
// Once a minute the sampler reads what the manager already holds: the panel snapshot the scheduler
// builds on every tick, the jobs the usage rollup folds in, the GitHub rate limit headers and any
// registered sources. It never asks a host or GitHub for anything. It writes one point per series for
// the minute that just ended, all in one transaction, because the queue has a single SQLite
// connection. A minute in which the manager did not run has no point, so charts show the gap.
//
// The same goroutine then rolls one-minute points into five-minute points and five-minute points into
// hourly ones, computes job latency percentiles for those intervals from the finished job rows, and
// deletes points past their retention. Each statement reads or writes at most metricBatch rows, so
// /healthz and panel reads never wait long for the connection.
const (
	metricMinute = 60
	metricFive   = 300
	metricHour   = 3600
	metricBatch  = 500
	// metricMaxPoints bounds the points of one query response, over all its series.
	metricMaxPoints = 1500
	// metricMaxSeries bounds the series of one query response.
	metricMaxSeries = 20
	// metricTopRepositories repositories with the most jobs in the last week get their own series; the rest share repo:other.
	metricTopRepositories = 20
	metricOtherRepository = "repo:other"
	// A snapshot older than metricStale is not sampled: the scheduler has not observed the fleet since.
	metricStale       = 2 * time.Minute
	metricSampleDelay = time.Second
	// At most this many buckets of each resolution are rolled up per minute, so a backlog after a stall drains gradually.
	metricRollupBuckets = 12
	// At most this many deletes of metricBatch rows run per resolution and minute.
	metricPruneBatches = 20
	metricTickTimeout  = 30 * time.Second
)

// metricResolution is one stored resolution. maxRange is the longest query range served from it.
type metricResolution struct {
	seconds, retention, maxRange int64
}

var metricResolutions = []metricResolution{
	{metricMinute, 24 * 3600, 6 * 3600},
	{metricFive, 7 * 24 * 3600, 7 * 24 * 3600},
	{metricHour, 90 * 24 * 3600, 90 * 24 * 3600},
}

// metricRollups lists each rolled-up resolution with the resolution it is computed from.
var metricRollups = []struct{ resolution, source int64 }{{metricFive, metricMinute}, {metricHour, metricFive}}

func metricRetention(resolution int64) int64 {
	for _, r := range metricResolutions {
		if r.seconds == resolution {
			return r.retention
		}
	}
	return 0
}

const metricSchema = `
CREATE TABLE IF NOT EXISTS metric_series (
    id INTEGER PRIMARY KEY,
    name TEXT NOT NULL,
    scope TEXT NOT NULL DEFAULT '',
    UNIQUE (name, scope)
);
CREATE TABLE IF NOT EXISTS metric_points (
    series INTEGER NOT NULL REFERENCES metric_series(id),
    resolution INTEGER NOT NULL,
    ts INTEGER NOT NULL,
    avg REAL, min REAL, max REAL, sum REAL, p50 REAL, p95 REAL, n INTEGER,
    PRIMARY KEY (series, resolution, ts)
) WITHOUT ROWID;
CREATE TABLE IF NOT EXISTS metric_rollups (
    resolution INTEGER PRIMARY KEY,
    done INTEGER NOT NULL
);`

func migrateMetricSeries(ctx context.Context, db *sql.DB) error {
	_, err := db.ExecContext(ctx, metricSchema)
	return err
}

type metricKind int

const (
	// metricGauge is a value sampled each minute: average, minimum and maximum.
	metricGauge metricKind = iota
	// metricCounter counts events in each minute: sum.
	metricCounter
	// metricLatency is a job stage duration computed for five-minute and hourly intervals from the jobs that finished in them.
	metricLatency
)

// metricDef describes one series name. scopes lists the scope kinds it is recorded for: "" is the
// fleet, then pool, host or repo. aggs lists the aggregations it serves; the first is the default.
type metricDef struct {
	name, unit string
	scopes     []string
	aggs       []string
	kind       metricKind
}

// finest is the finest resolution the series is stored at.
func (d metricDef) finest() int64 {
	if d.kind == metricLatency {
		return metricFive
	}
	return metricMinute
}

var (
	metricFleetOnly   = []string{""}
	metricFleetPool   = []string{"", "pool"}
	metricFleetHost   = []string{"", "host"}
	metricHostOnly    = []string{"host"}
	metricEveryTarget = []string{"", "pool", "host"}
	metricAvgMax      = []string{"avg", "max"}
	metricMaxOnly     = []string{"max"}
	metricSumOnly     = []string{"sum"}
	metricPercentiles = []string{"p50", "p95"}
)

// metricBuiltins are the series the sampler records itself. Notifications and incidents add theirs
// with metricSampler.register.
var metricBuiltins = []metricDef{
	{name: "queue.ready", unit: "jobs", scopes: metricFleetPool, aggs: metricAvgMax},
	{name: "queue.retry", unit: "jobs", scopes: metricFleetPool, aggs: metricAvgMax},
	{name: "queue.oldest_wait", unit: "seconds", scopes: metricFleetPool, aggs: metricMaxOnly},
	{name: "runners.running", unit: "runners", scopes: metricEveryTarget, aggs: metricAvgMax},
	{name: "runners.warm_idle", unit: "runners", scopes: metricEveryTarget, aggs: metricAvgMax},
	{name: "slots.used", unit: "slots", scopes: metricFleetHost, aggs: metricAvgMax},
	{name: "slots.limit", unit: "slots", scopes: metricFleetHost, aggs: metricAvgMax},
	{name: "slots.reserved", unit: "slots", scopes: metricFleetHost, aggs: metricAvgMax},
	{name: "hosts.offline", unit: "hosts", scopes: metricFleetOnly, aggs: metricMaxOnly},
	{name: "host.cpu_reserved", unit: "ratio", scopes: metricHostOnly, aggs: metricAvgMax},
	{name: "host.memory_reserved", unit: "ratio", scopes: metricHostOnly, aggs: metricAvgMax},
	{name: "jobs.finished", unit: "jobs", scopes: []string{"", "pool", "repo"}, aggs: metricSumOnly, kind: metricCounter},
	{name: "jobs.finished.success", unit: "jobs", scopes: metricFleetPool, aggs: metricSumOnly, kind: metricCounter},
	{name: "jobs.finished.failure", unit: "jobs", scopes: metricFleetPool, aggs: metricSumOnly, kind: metricCounter},
	{name: "jobs.finished.cancelled", unit: "jobs", scopes: metricFleetPool, aggs: metricSumOnly, kind: metricCounter},
	{name: "jobs.finished.expired", unit: "jobs", scopes: metricFleetPool, aggs: metricSumOnly, kind: metricCounter},
	{name: "latency.scheduler_wait", unit: "seconds", scopes: metricFleetPool, aggs: metricPercentiles, kind: metricLatency},
	{name: "latency.github_assign", unit: "seconds", scopes: metricFleetPool, aggs: metricPercentiles, kind: metricLatency},
	{name: "latency.execution", unit: "seconds", scopes: metricFleetPool, aggs: metricPercentiles, kind: metricLatency},
	{name: "github.rate_remaining", unit: "ratio", scopes: metricFleetOnly, aggs: []string{"min"}},
	{name: "freshness.webhook", unit: "seconds", scopes: metricFleetOnly, aggs: metricMaxOnly},
	{name: "freshness.poll", unit: "seconds", scopes: metricFleetOnly, aggs: metricMaxOnly},
}

// metricLatencyStages are the latency series in the order jobTimingStages returns their values.
var metricLatencyStages = []string{"latency.scheduler_wait", "latency.github_assign", "latency.execution"}

// metricJobResults are the jobs.finished.* breakdowns. A job with another GitHub conclusion, or none,
// counts only in jobs.finished.
var metricJobResults = []string{"success", "failure", "cancelled", "expired"}

// Runquill's own failure reasons that mark a job as expired or cancelled; scheduler.go and panel_jobs.go write them.
const (
	metricExpiredReason   = "not started within 24 hours"
	metricCancelledReason = "cancelled by "
)

// metricJobResult classifies a finished job for the jobs.finished.* series.
func metricJobResult(failure, conclusion string) string {
	switch {
	case strings.HasPrefix(failure, metricExpiredReason):
		return "expired"
	case strings.HasPrefix(failure, metricCancelledReason), conclusion == "cancelled":
		return "cancelled"
	case failure != "", conclusion == "failure", conclusion == "timed_out", conclusion == "startup_failure":
		return "failure"
	case conclusion == "success":
		return "success"
	}
	return ""
}

type metricKey struct{ name, scope string }

// metricValue is one value a source reports for the minute that just ended.
type metricValue struct {
	name, scope string
	value       float64
}

// metricSource adds series to the sampler without changing it. sample runs on the sampler goroutine
// once a minute, after the built-in series are collected, and must not block; it returns the values
// for the minute that just ended. A counter source returns the events since its previous call, and a
// value for each series it knows even when it is 0, so a gap means the manager did not run.
type metricSource struct {
	defs   []metricDef
	sample func(now time.Time) []metricValue
}

// metricSampler records the time series. It runs only with the panel, whose API and MCP read them.
type metricSampler struct {
	db       *sql.DB
	panel    *panelState
	github   *github
	finished metricJobCounter

	// catalog is metricBuiltins followed by the registered sources' series; the API reads it.
	catalog atomic.Pointer[[]metricDef]
	sources []metricSource

	// The rest belongs to the sampler goroutine.
	ids      map[metricKey]int64
	repos    map[string]bool
	reposAt  time.Time
	prunedAt time.Time
}

func newMetricSampler(db *sql.DB, panel *panelState, api *github) *metricSampler {
	s := &metricSampler{db: db, panel: panel, github: api}
	catalog := slices.Clone(metricBuiltins)
	s.catalog.Store(&catalog)
	return s
}

// register adds a source. Call it before run; a series name may be defined only once.
func (s *metricSampler) register(source metricSource) error {
	catalog := slices.Clone(*s.catalog.Load())
	for _, def := range source.defs {
		if metricDefinition(catalog, def.name) != nil {
			return fmt.Errorf("metric series %s is already defined", def.name)
		}
		if len(def.scopes) == 0 || len(def.aggs) == 0 || def.kind == metricLatency {
			return fmt.Errorf("metric series %s needs scopes and aggregations, and cannot be a latency series", def.name)
		}
		catalog = append(catalog, def)
	}
	s.sources = append(s.sources, source)
	s.catalog.Store(&catalog)
	return nil
}

func (s *metricSampler) definitions() []metricDef {
	if s == nil {
		return metricBuiltins
	}
	return *s.catalog.Load()
}

func metricDefinition(catalog []metricDef, name string) *metricDef {
	index := slices.IndexFunc(catalog, func(d metricDef) bool { return d.name == name })
	if index < 0 {
		return nil
	}
	return &catalog[index]
}

// metricDefinitions is the catalog the panel's API serves.
func (p *panelState) metricDefinitions() []metricDef {
	if p == nil {
		return metricBuiltins
	}
	return p.series.definitions()
}

// metricJobCounter collects the jobs the usage rollup folds in; each finished job arrives once.
type metricJobCounter struct {
	mu     sync.Mutex
	counts map[metricFinishedJob]int
}

type metricFinishedJob struct{ pool, repository, result string }

func (c *metricJobCounter) add(jobs []metricFinishedJob) {
	if c == nil || len(jobs) == 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.counts == nil {
		c.counts = make(map[metricFinishedJob]int)
	}
	for _, j := range jobs {
		c.counts[j]++
	}
}

func (c *metricJobCounter) take() map[metricFinishedJob]int {
	c.mu.Lock()
	defer c.mu.Unlock()
	counts := c.counts
	c.counts = nil
	return counts
}

// run samples a minute after each minute boundary until ctx ends.
func (s *metricSampler) run(ctx context.Context) {
	timer := time.NewTimer(metricNextTick(time.Now()))
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
		}
		if err := s.tick(ctx, time.Now()); err != nil && ctx.Err() == nil {
			slog.Warn("record metric series", "error", err)
		}
		timer.Reset(metricNextTick(time.Now()))
	}
}

func metricNextTick(now time.Time) time.Duration {
	return now.Truncate(time.Minute).Add(time.Minute + metricSampleDelay).Sub(now)
}

// tick records the minute before now, then rolls up and prunes.
func (s *metricSampler) tick(ctx context.Context, now time.Time) error {
	ctx, cancel := context.WithTimeout(ctx, metricTickTimeout)
	defer cancel()
	s.refreshRepositories(ctx, now)
	minute := now.Unix()/metricMinute*metricMinute - metricMinute
	err := s.write(ctx, minute, s.collect(now))
	return errors.Join(err, s.rollup(ctx, now), s.prune(ctx, now))
}

// metricSample holds the values of one minute.
type metricSample map[metricKey]float64

func (m metricSample) set(name, scope string, value float64) { m[metricKey{name, scope}] = value }

func (m metricSample) add(name, scope string, value float64) { m[metricKey{name, scope}] += value }

func (m metricSample) max(name, scope string, value float64) {
	key := metricKey{name, scope}
	if current, ok := m[key]; !ok || value > current {
		m[key] = value
	}
}

func metricPoolScope(pool string) string {
	if pool == "" {
		return ""
	}
	return "pool:" + pool
}

func (s *metricSampler) collect(now time.Time) metricSample {
	values := metricSample{}
	pools := s.configuredPools()
	s.collectSnapshot(now, pools, values)
	s.collectJobs(pools, values)
	if s.github != nil {
		if share, ok := s.github.rate.take(now); ok {
			values.set("github.rate_remaining", "", share)
		}
	}
	for _, source := range s.sources {
		for _, v := range source.sample(now) {
			if !math.IsNaN(v.value) && !math.IsInf(v.value, 0) {
				values.set(v.name, v.scope, v.value)
			}
		}
	}
	return values
}

// configuredPools are the worker pool names; nil without worker pools.
func (s *metricSampler) configuredPools() []string {
	pools := s.panel.usagePools()
	return slices.Sorted(maps.Keys(pools))
}

// collectSnapshot reads the queue, runners, slots and hosts from the panel snapshot. A snapshot the
// scheduler has not refreshed within metricStale is left out, as are the runner and slot series when
// the runtime could not be listed.
func (s *metricSampler) collectSnapshot(now time.Time, pools []string, values metricSample) {
	if s.panel == nil {
		return
	}
	s.panel.mu.RLock()
	snapshot := s.panel.snapshot
	s.panel.mu.RUnlock()
	if snapshot.Webhook && snapshot.LastWebhook != nil {
		values.set("freshness.webhook", "", max(0, now.Sub(*snapshot.LastWebhook).Seconds()))
	}
	if snapshot.Polling && snapshot.LastPoll != nil {
		values.set("freshness.poll", "", max(0, now.Sub(*snapshot.LastPoll).Seconds()))
	}
	fleet := snapshot.Fleet
	if fleet == nil || snapshot.SampledAt == nil || now.Sub(*snapshot.SampledAt) > metricStale {
		return
	}
	at := *snapshot.SampledAt
	for _, scope := range append([]string{""}, metricPoolScopes(pools)...) {
		values.set("queue.ready", scope, 0)
		values.set("queue.retry", scope, 0)
		values.set("queue.oldest_wait", scope, 0)
	}
	for _, j := range fleet.Jobs {
		name := "queue.ready"
		switch {
		case j.Runner != "":
			continue
		case j.Status == "RETRY":
			name = "queue.retry"
		case j.Status != "WAITING":
			continue
		}
		scopes := []string{""}
		if pool := metricPoolScope(j.Pool); pool != "" {
			scopes = append(scopes, pool)
		}
		var since *time.Time
		if j.Timing != nil {
			since = cmp.Or(j.Timing.DiscoveredAt, j.Timing.GitHubCreatedAt)
		}
		for _, scope := range scopes {
			values.add(name, scope, 1)
			if since != nil {
				values.max("queue.oldest_wait", scope, max(0, at.Sub(*since).Seconds()))
			}
		}
	}

	runners := fleet.Runners
	if runners == nil || fleet.DockerError != "" {
		return
	}
	values.set("runners.running", "", float64(runners.KnownRunning))
	values.set("slots.used", "", float64(runners.OccupiedSlots))
	values.set("slots.reserved", "", float64(runners.ReservedSlots))
	values.set("slots.limit", "", float64(fleet.SlotLimit))
	values.set("hosts.offline", "", float64(runners.OfflineHosts))
	values.set("runners.warm_idle", "", 0)
	for _, scope := range metricPoolScopes(pools) {
		values.set("runners.running", scope, 0)
		values.set("runners.warm_idle", scope, 0)
	}
	hostPool := make(map[string]string, len(fleet.Hosts))
	for _, host := range fleet.Hosts {
		scope := "host:" + host.Name
		hostPool[host.Name] = host.Pool
		values.set("slots.used", scope, float64(host.OccupiedSlots))
		values.set("slots.reserved", scope, float64(host.ReservedSlots))
		values.set("slots.limit", scope, float64(host.SlotLimit))
		values.set("runners.running", scope, 0)
		values.set("runners.warm_idle", scope, float64(host.Warm))
		values.add("runners.warm_idle", "", float64(host.Warm))
		if pool := metricPoolScope(host.Pool); pool != "" {
			values.add("runners.warm_idle", pool, float64(host.Warm))
			values.add("runners.running", pool, 0)
		}
	}
	for _, runner := range snapshot.Inventory {
		if runner.RuntimeState != "running" {
			continue
		}
		if runner.Host != "" {
			values.add("runners.running", "host:"+runner.Host, 1)
		}
		if pool := metricPoolScope(cmp.Or(runner.Pool, hostPool[runner.Host])); pool != "" {
			values.add("runners.running", pool, 1)
		}
	}
	for host, share := range s.panel.metricReservations(fleet) {
		if share.cpu >= 0 {
			values.set("host.cpu_reserved", "host:"+host, share.cpu)
		}
		if share.memory >= 0 {
			values.set("host.memory_reserved", "host:"+host, share.memory)
		}
	}
}

func metricPoolScopes(pools []string) []string {
	scopes := make([]string, 0, len(pools))
	for _, pool := range pools {
		scopes = append(scopes, metricPoolScope(pool))
	}
	return scopes
}

// collectJobs counts the jobs the usage rollup folded in since the previous minute. Every known pool,
// the busiest repositories and repo:other get a point even without jobs.
func (s *metricSampler) collectJobs(pools []string, values metricSample) {
	names := append([]string{"jobs.finished"}, metricResultSeries()...)
	for _, scope := range append([]string{""}, metricPoolScopes(pools)...) {
		for _, name := range names {
			values.set(name, scope, 0)
		}
	}
	for repository := range s.repos {
		values.set("jobs.finished", "repo:"+repository, 0)
	}
	values.set("jobs.finished", metricOtherRepository, 0)
	for j, count := range s.finished.take() {
		scopes := []string{""}
		if pool := metricPoolScope(j.pool); pool != "" {
			scopes = append(scopes, pool)
		}
		for _, scope := range scopes {
			values.add("jobs.finished", scope, float64(count))
			if j.result != "" {
				values.add("jobs.finished."+j.result, scope, float64(count))
			}
		}
		repository := metricOtherRepository
		if s.repos[j.repository] {
			repository = "repo:" + j.repository
		}
		values.add("jobs.finished", repository, float64(count))
	}
}

func metricResultSeries() []string {
	names := make([]string, len(metricJobResults))
	for i, result := range metricJobResults {
		names[i] = "jobs.finished." + result
	}
	return names
}

// refreshRepositories picks the repositories with the most jobs in the last seven days from the usage
// statistics, every five minutes.
func (s *metricSampler) refreshRepositories(ctx context.Context, now time.Time) {
	if s.repos != nil && now.Sub(s.reposAt) < 5*time.Minute && !now.Before(s.reposAt) {
		return
	}
	s.reposAt = now
	repos := make(map[string]bool)
	rows, err := s.db.QueryContext(ctx, `SELECT repository FROM usage_daily WHERE day >= ?
        GROUP BY repository ORDER BY sum(jobs) DESC, repository LIMIT ?`,
		usageDay(now.Add(-7*24*time.Hour).Unix()), metricTopRepositories)
	if err == nil {
		for rows.Next() {
			var repository string
			if err = rows.Scan(&repository); err != nil {
				break
			}
			repos[repository] = true
		}
		err = errors.Join(err, rows.Close())
	}
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("read the busiest repositories for metric series", "error", err)
		}
		if s.repos != nil {
			return
		}
	}
	s.repos = repos
}

// metricShare is a host's reserved CPU and memory as shares of its capacity; -1 is unknown.
type metricShare struct{ cpu, memory float64 }

// metricReservations works out what GET /api/hosts/resources reports as reserved, as a share of each
// local or ssh:// Docker host's capacity. It reads only the engine probe that runner placement cached
// and never probes a host. A host whose runners have no CPU or memory limit has no share of that resource.
func (p *panelState) metricReservations(fleet *statusReport) map[string]metricShare {
	hosts, ok := p.resourceHosts()
	if !ok {
		return nil
	}
	occupied := make(map[string]int, len(fleet.Hosts))
	for _, host := range fleet.Hosts {
		occupied[host.Name] = host.OccupiedSlots
	}
	sampled := make(map[string]*hostReservation)
	for _, runner := range p.elastic.report().Runners {
		reservation := sampled[runner.Host]
		if reservation == nil {
			reservation = &hostReservation{}
			sampled[runner.Host] = reservation
		}
		reservation.CPUs += runner.CPUs
		reservation.MemoryBytes += runner.MemoryMiB << 20
	}
	shares := make(map[string]metricShare)
	sized := sizedLeases(fleet)
	for _, host := range hosts {
		info, ok := host.cachedEngineInfo()
		if host.agentName() != "" || !ok {
			continue
		}
		name := host.label()
		reservedCPUs, reservedMemoryMiB := sized[name].reserved(host, occupied[name])
		cpus, memory := reservedCPUs, float64(reservedMemoryMiB<<20)
		cpuKnown, memoryKnown := host.cpus > 0, host.memoryMiB > 0
		if reservation := sampled[name]; reservation != nil {
			cpus, memory, cpuKnown, memoryKnown = reservation.CPUs, float64(reservation.MemoryBytes), true, true
		}
		share := metricShare{cpu: -1, memory: -1}
		if cpuKnown && info.CPUs > 0 {
			share.cpu = cpus / float64(info.CPUs)
		}
		if memoryKnown && info.MemoryBytes > 0 {
			share.memory = memory / float64(info.MemoryBytes)
		}
		shares[name] = share
	}
	return shares
}

// cachedEngineInfo returns the host's last successful engine probe without probing it.
func (d docker) cachedEngineInfo() (engineInfo, bool) {
	if d.security == nil {
		return engineInfo{}, false
	}
	d.security.mu.Lock()
	defer d.security.mu.Unlock()
	if d.security.info == nil {
		return engineInfo{}, false
	}
	return *d.security.info, true
}

// seriesID finds or creates a series. A cached id is dropped when its transaction fails.
func (s *metricSampler) seriesID(ctx context.Context, tx *sql.Tx, key metricKey) (int64, error) {
	if id, ok := s.ids[key]; ok {
		return id, nil
	}
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM metric_series WHERE name = ? AND scope = ?`, key.name, key.scope).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		err = tx.QueryRowContext(ctx, `INSERT INTO metric_series (name, scope) VALUES (?, ?) RETURNING id`, key.name, key.scope).Scan(&id)
	}
	if err != nil {
		return 0, err
	}
	if s.ids == nil {
		s.ids = make(map[metricKey]int64)
	}
	s.ids[key] = id
	return id, nil
}

// metricAggregate is a stored point: a minute's value, or an interval's summary of minutes or jobs.
// n is the number of minutes it covers, or of jobs for a latency point.
type metricAggregate struct {
	avg, min, max, sum float64
	p50, p95           sql.NullFloat64
	n                  int64
}

func metricPointOf(value float64) metricAggregate {
	return metricAggregate{avg: value, min: value, max: value, sum: value, n: 1}
}

// merge folds another stored point in: averages weighted by n, minimum, maximum and sum. Percentiles
// cannot be merged exactly; rollups compute them from jobs instead.
func (a *metricAggregate) merge(other metricAggregate) {
	if other.n <= 0 {
		return
	}
	if a.n == 0 {
		*a = other
		a.p50, a.p95 = sql.NullFloat64{}, sql.NullFloat64{}
		return
	}
	total := a.n + other.n
	a.avg = (a.avg*float64(a.n) + other.avg*float64(other.n)) / float64(total)
	a.min, a.max, a.sum, a.n = min(a.min, other.min), max(a.max, other.max), a.sum+other.sum, total
}

const metricUpsert = `INSERT INTO metric_points (series, resolution, ts, avg, min, max, sum, p50, p95, n)
    VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
    ON CONFLICT (series, resolution, ts) DO UPDATE SET avg = excluded.avg, min = excluded.min, max = excluded.max,
        sum = excluded.sum, p50 = excluded.p50, p95 = excluded.p95, n = excluded.n`

// write stores one minute's values in a single transaction.
func (s *metricSampler) write(ctx context.Context, minute int64, values metricSample) error {
	if len(values) == 0 {
		return nil
	}
	points := make(map[metricKey]metricAggregate, len(values))
	for key, value := range values {
		points[key] = metricPointOf(value)
	}
	return s.store(ctx, metricMinute, minute, points, nil)
}

// store writes points of one resolution and bucket, in transactions of at most metricBatch rows.
// finish runs in the last transaction.
func (s *metricSampler) store(ctx context.Context, resolution, ts int64, points map[metricKey]metricAggregate, finish func(*sql.Tx) error) error {
	keys := slices.SortedFunc(maps.Keys(points), func(a, b metricKey) int {
		return cmp.Or(strings.Compare(a.name, b.name), strings.Compare(a.scope, b.scope))
	})
	for start := 0; start < len(keys) || start == 0; start += metricBatch {
		chunk := keys[start:min(start+metricBatch, len(keys))]
		last := start+metricBatch >= len(keys)
		if err := s.storeChunk(ctx, resolution, ts, chunk, points, last, finish); err != nil {
			s.ids = nil
			return err
		}
		if last {
			break
		}
	}
	return nil
}

func (s *metricSampler) storeChunk(ctx context.Context, resolution, ts int64, keys []metricKey, points map[metricKey]metricAggregate, last bool, finish func(*sql.Tx) error) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	statement, err := tx.PrepareContext(ctx, metricUpsert)
	if err != nil {
		return err
	}
	defer statement.Close()
	for _, key := range keys {
		id, err := s.seriesID(ctx, tx, key)
		if err != nil {
			return err
		}
		p := points[key]
		if _, err := statement.ExecContext(ctx, id, resolution, ts, p.avg, p.min, p.max, p.sum, p.p50, p.p95, p.n); err != nil {
			return err
		}
	}
	if last && finish != nil {
		if err := finish(tx); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// rollup rolls up the complete buckets of each coarser resolution, at most metricRollupBuckets per tick.
func (s *metricSampler) rollup(ctx context.Context, now time.Time) error {
	// Every minute before this one has been sampled or missed for good.
	complete := now.Unix() / metricMinute * metricMinute
	for _, step := range metricRollups {
		if step.source != metricMinute {
			done, err := s.rolledUpTo(ctx, step.source)
			if err != nil {
				return err
			}
			complete = done
		}
		for range metricRollupBuckets {
			bucket, ok, err := s.nextBucket(ctx, step.resolution, step.source, complete, now)
			if err != nil || !ok {
				if err != nil {
					return err
				}
				break
			}
			if err := s.rollBucket(ctx, step.resolution, step.source, bucket); err != nil {
				return fmt.Errorf("roll up %ds points at %d: %w", step.resolution, bucket, err)
			}
		}
	}
	return nil
}

// rolledUpTo returns the end of the last bucket of resolution that was rolled up, or 0.
func (s *metricSampler) rolledUpTo(ctx context.Context, resolution int64) (int64, error) {
	var done int64
	err := s.db.QueryRowContext(ctx, `SELECT done FROM metric_rollups WHERE resolution = ?`, resolution).Scan(&done)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	return done, err
}

// nextBucket finds the first bucket after the last rolled-up one that holds source points and ends by
// complete. Buckets without source points, when the manager was not running, are skipped and stay empty.
func (s *metricSampler) nextBucket(ctx context.Context, resolution, source, complete int64, now time.Time) (int64, bool, error) {
	done, err := s.rolledUpTo(ctx, resolution)
	if err != nil {
		return 0, false, err
	}
	// Source points older than their retention may be partly deleted; a bucket that starts before then is skipped.
	floor := now.Unix() - metricRetention(source)
	start := max(done, (floor+resolution-1)/resolution*resolution)
	var first sql.NullInt64
	// One index lookup per series: the primary key starts with the series.
	if err := s.db.QueryRowContext(ctx, `SELECT min((SELECT min(ts) FROM metric_points p
        WHERE p.series = s.id AND p.resolution = ? AND p.ts >= ?)) FROM metric_series s`, source, start).Scan(&first); err != nil {
		return 0, false, err
	}
	if !first.Valid {
		return 0, false, nil
	}
	bucket := first.Int64 / resolution * resolution
	return bucket, bucket+resolution <= complete, nil
}

// rollBucket summarizes the source points of one bucket for every series and computes the job latency
// percentiles of the jobs that finished in it. The last write transaction records the bucket as done.
func (s *metricSampler) rollBucket(ctx context.Context, resolution, source, bucket int64) error {
	end := bucket + resolution
	catalog := s.definitions()
	type seriesRow struct {
		id  int64
		key metricKey
	}
	var series []seriesRow
	rows, err := s.db.QueryContext(ctx, `SELECT id, name, scope FROM metric_series ORDER BY id`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var row seriesRow
		if err := rows.Scan(&row.id, &row.key.name, &row.key.scope); err != nil {
			rows.Close()
			return err
		}
		// Latency is computed from the jobs, never from finer latency points.
		if def := metricDefinition(catalog, row.key.name); def == nil || def.kind != metricLatency {
			series = append(series, row)
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return err
	}
	points := make(map[metricKey]metricAggregate)
	// Each query reads at most metricBatch points: a series has at most resolution/source of them in a bucket.
	perQuery := max(1, metricBatch/int(resolution/source))
	for start := 0; start < len(series); start += perQuery {
		chunk := series[start:min(start+perQuery, len(series))]
		args := []any{source, bucket, end}
		keys := make(map[int64]metricKey, len(chunk))
		for _, row := range chunk {
			args = append(args, row.id)
			keys[row.id] = row.key
		}
		rows, err := s.db.QueryContext(ctx, `SELECT series, avg, min, max, sum, n FROM metric_points
            WHERE resolution = ? AND ts >= ? AND ts < ? AND series IN (?`+strings.Repeat(", ?", len(chunk)-1)+`)`, args...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			var p metricAggregate
			var avg, low, high, sum sql.NullFloat64
			if err := rows.Scan(&id, &avg, &low, &high, &sum, &p.n); err != nil {
				rows.Close()
				return err
			}
			if !avg.Valid || !low.Valid || !high.Valid || !sum.Valid {
				continue
			}
			p.avg, p.min, p.max, p.sum = avg.Float64, low.Float64, high.Float64, sum.Float64
			key := keys[id]
			merged := points[key]
			merged.merge(p)
			points[key] = merged
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return err
		}
	}
	latency, err := s.latency(ctx, bucket, end)
	if err != nil {
		return err
	}
	maps.Copy(points, latency)
	return s.store(ctx, resolution, bucket, points, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `INSERT INTO metric_rollups (resolution, done) VALUES (?, ?)
            ON CONFLICT (resolution) DO UPDATE SET done = max(done, excluded.done)`, resolution, end)
		return err
	})
}

// latency computes exact job stage percentiles for the jobs that finished in [from, to), for the fleet
// and each pool, reading the finished jobs metricBatch rows at a time.
func (s *metricSampler) latency(ctx context.Context, from, to int64) (map[metricKey]metricAggregate, error) {
	pools := s.panel.usagePools()
	samples := make(map[metricKey][]float64)
	lastChanged, lastSequence := from, int64(0)
	for {
		rows, err := s.db.QueryContext(ctx, `SELECT sequence, changed_at, route, coalesce(discovered_at, 0),
            coalesce(github_started_at, 0), coalesce(github_completed_at, 0), `+jobLaunchTimingColumns+`
            FROM jobs WHERE phase = ? AND changed_at >= ? AND changed_at < ? AND (changed_at > ? OR sequence > ?)
            ORDER BY changed_at, sequence LIMIT ?`, completed, lastChanged, to, lastChanged, lastSequence, metricBatch)
		if err != nil {
			return nil, err
		}
		read := 0
		for rows.Next() {
			var j job
			if err := rows.Scan(&lastSequence, &lastChanged, &j.route, &j.discoveredAt, &j.githubStartedAt, &j.githubCompletedAt,
				&j.jitRequestedMS, &j.jitRegisteredMS, &j.runnerLaunchMS); err != nil {
				rows.Close()
				return nil, err
			}
			read++
			j.phase = completed
			pool, _ := pools.forJob(j)
			scopes := []string{""}
			if scope := metricPoolScope(pool); scope != "" {
				scopes = append(scopes, scope)
			}
			for stage, value := range jobTimingStages(jobTiming(j, time.Unix(lastChanged, 0))) {
				if value < 0 {
					continue
				}
				for _, scope := range scopes {
					key := metricKey{metricLatencyStages[stage], scope}
					samples[key] = append(samples[key], value)
				}
			}
		}
		if err := errors.Join(rows.Err(), rows.Close()); err != nil {
			return nil, err
		}
		if read < metricBatch {
			break
		}
	}
	points := make(map[metricKey]metricAggregate, len(samples))
	for key, values := range samples {
		points[key] = metricLatencyAggregate(values)
	}
	return points, nil
}

// jobTimingStages returns the seconds of the stages the latency series record, or -1 for a stage whose
// timestamps are missing or out of order.
func jobTimingStages(t *statusJobTiming) [3]float64 {
	stages := [3]float64{-1, -1, -1}
	if t == nil {
		return stages
	}
	if t.SchedulerMillis != nil {
		stages[0] = float64(*t.SchedulerMillis) / 1000
	}
	if t.GitHubAssignSeconds != nil {
		stages[1] = float64(*t.GitHubAssignSeconds)
	}
	if t.ExecutionSeconds != nil {
		stages[2] = float64(*t.ExecutionSeconds)
	}
	return stages
}

// metricLatencyAggregate summarizes job durations with nearest-rank percentiles.
func metricLatencyAggregate(values []float64) metricAggregate {
	slices.Sort(values)
	var sum float64
	for _, v := range values {
		sum += v
	}
	n := len(values)
	rank := func(p float64) sql.NullFloat64 {
		index := int(math.Ceil(p*float64(n)-1e-9)) - 1
		return sql.NullFloat64{Float64: values[max(0, min(index, n-1))], Valid: true}
	}
	return metricAggregate{avg: sum / float64(n), min: values[0], max: values[n-1], sum: sum,
		p50: rank(0.50), p95: rank(0.95), n: int64(n)}
}

// prune deletes points past their retention, metricBatch at a time, and once an hour the series left without points.
func (s *metricSampler) prune(ctx context.Context, now time.Time) error {
	for _, r := range metricResolutions {
		cutoff := now.Unix() - r.retention
		for range metricPruneBatches {
			result, err := s.db.ExecContext(ctx, `DELETE FROM metric_points WHERE (series, resolution, ts) IN (
                SELECT p.series, p.resolution, p.ts FROM metric_series s CROSS JOIN metric_points p
                WHERE p.series = s.id AND p.resolution = ? AND p.ts < ? LIMIT ?)`, r.seconds, cutoff, metricBatch)
			if err != nil {
				return err
			}
			if deleted, err := result.RowsAffected(); err != nil || deleted < metricBatch {
				break
			}
		}
	}
	if !s.prunedAt.IsZero() && now.Sub(s.prunedAt) < time.Hour && !now.Before(s.prunedAt) {
		return nil
	}
	s.prunedAt = now
	s.ids = nil
	_, err := s.db.ExecContext(ctx, `DELETE FROM metric_series WHERE id IN (SELECT id FROM metric_series s
        WHERE NOT EXISTS (SELECT 1 FROM metric_points p WHERE p.series = s.id) LIMIT ?)`, metricBatch)
	return err
}
