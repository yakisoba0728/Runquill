package app

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Detectors for the incident kinds that the scheduler, the image puller, the
// authentication limiter, the usage rollup, the panel and the alert watcher
// observe. Like deriveNotifyEvents, a problem event repeats while its
// condition lasts, so the notifier's cooldown decides when to notify again,
// and its recovery is sent once. Each reads its thresholds from the rule in
// force (notifier.rule), so a changed rule applies on the next observation.

// fleetObservation is what one scheduler tick saw.
type fleetObservation struct {
	hosts []hostCapacity
	// unassigned counts slots held by runners on no configured host; limit is the global slot limit.
	unassigned, limit int
	// pools are the worker pools; warm says the runtime keeps warm runners.
	pools workerPools
	warm  bool
	// capped says a per-repository cap can hold jobs back.
	capped bool
	now    time.Time
}

// launchStreak is a run of failed runner launches on a host or pool.
type launchStreak struct {
	// failures are the times of the latest failures in a row, at most the rule's count.
	failures []time.Time
	total    int
	hosts    map[string]bool
	open     bool
	// unproven are the jobs whose runner started and was released before it took the job.
	unproven map[int64]bool
}

// fleetSeedKinds are the fleet kinds whose open incidents a restarted manager resumes.
var fleetSeedKinds = []string{incidentLaunchFailing, incidentCapacitySaturated, incidentWarmTargetUnmet}

// seedFleet resumes the incidents a previous run left open, so the first
// healthy observation closes them.
func (a *fleetAlerts) seedFleet(ctx context.Context) error {
	open := make(map[string]map[string]bool, len(fleetSeedKinds))
	for _, kind := range fleetSeedKinds {
		scopes, err := a.notifier.incidents.openScopes(ctx, kind)
		if err != nil {
			return err
		}
		open[kind] = scopes
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.launches = make(map[string]*launchStreak)
	for scope := range open[incidentLaunchFailing] {
		a.launches[scope] = &launchStreak{hosts: make(map[string]bool), open: true}
	}
	a.saturatedOpen = open[incidentCapacitySaturated][""]
	a.warmShort, a.warmOpen = make(map[string]time.Time), make(map[string]bool)
	for scope := range open[incidentWarmTargetUnmet] {
		if host, ok := strings.CutPrefix(scope, "host:"); ok {
			a.warmOpen[host] = true
		}
	}
	return nil
}

// observeFleet returns the capacity and warm runner events of one observation.
// waiting counts the jobs that wait for a slot.
func (a *fleetAlerts) observeFleet(obs fleetObservation, waiting int) []notifyEvent {
	capacity, warm := a.notifier.rule(incidentCapacitySaturated), a.notifier.rule(incidentWarmTargetUnmet)
	a.mu.Lock()
	defer a.mu.Unlock()
	events := a.capacityLocked(obs, waiting, capacity)
	events = append(events, a.warmLocked(obs, warm)...)
	// A host removed while its launches failed or it lacked warm runners is forgotten without a recovery.
	present := make(map[string]bool, len(obs.hosts))
	for _, host := range obs.hosts {
		present[host.Name] = true
	}
	for scope, streak := range a.launches {
		if host, ok := strings.CutPrefix(scope, "host:"); ok && !present[host] {
			if streak.open {
				events = append(events, notifyEvent{Kind: notifyLaunchRecovered, Host: host, Time: obs.now, forget: true})
			}
			delete(a.launches, scope)
		}
	}
	return events
}

// capacityLocked reports capacity_saturated: jobs wait while the share of usable
// slots in use stays at or above the rule's ratio for its duration.
func (a *fleetAlerts) capacityLocked(obs fleetObservation, waiting int, rule alertKindRule) []notifyEvent {
	used, usable := obs.unassigned, obs.unassigned
	for _, host := range obs.hosts {
		used += host.Occupied
		if host.Containers != nil && host.Err == nil && !host.Cordoned && host.ImageWait == "" {
			usable += max(host.Limit, host.Occupied)
		} else {
			// Slots on a host that cannot take jobs count only while they are held.
			usable += host.Occupied
		}
	}
	usable = min(usable, obs.limit)
	share := 1.0
	if usable > 0 {
		share = min(1, float64(used)/float64(usable))
	}
	if waiting > 0 && share >= rule.Ratio {
		if a.saturatedSince.IsZero() {
			a.saturatedSince = obs.now
		}
		lasting := obs.now.Sub(a.saturatedSince)
		if lasting < rule.For {
			return nil
		}
		a.saturatedOpen = true
		return []notifyEvent{{Kind: notifyCapacitySaturated, Value: share, Limit: rule.Ratio, Count: waiting,
			Waiting: lasting, Time: obs.now}}
	}
	a.saturatedSince = time.Time{}
	if !a.saturatedOpen {
		return nil
	}
	a.saturatedOpen = false
	return []notifyEvent{{Kind: notifyCapacityRecovered, Time: obs.now}}
}

// warmLocked reports warm_target_unmet: a host keeps fewer idle warm runners
// than its pool asks for, within the slots left free, for the rule's duration.
// Hosts that cannot start runners have no target.
func (a *fleetAlerts) warmLocked(obs fleetObservation, rule alertKindRule) []notifyEvent {
	if !obs.warm {
		return nil
	}
	free := obs.limit - obs.unassigned
	for _, host := range obs.hosts {
		free -= host.Occupied
	}
	var events []notifyEvent
	seen := make(map[string]bool, len(obs.hosts))
	for _, host := range obs.hosts {
		seen[host.Name] = true
		pool := cmp.Or(host.Pool, defaultWorkerPool)
		target := 0
		if host.Containers != nil && host.Err == nil && !host.Cordoned && host.ImageWait == "" {
			want, _ := obs.pools[pool].warmAt(obs.now)
			target = max(0, min(want, host.Limit-host.Occupied, free))
			free -= target
		}
		if host.Warm < target {
			since, ok := a.warmShort[host.Name]
			if !ok {
				since = obs.now
				a.warmShort[host.Name] = since
			}
			if obs.now.Sub(since) >= rule.For {
				a.warmOpen[host.Name] = true
				events = append(events, notifyEvent{Kind: notifyWarmTargetUnmet, Host: host.Name, Pool: pool,
					Value: float64(host.Warm), Limit: float64(target), Time: obs.now})
			}
			continue
		}
		delete(a.warmShort, host.Name)
		if a.warmOpen[host.Name] {
			delete(a.warmOpen, host.Name)
			events = append(events, notifyEvent{Kind: notifyWarmTargetMet, Host: host.Name, Pool: pool, Time: obs.now})
		}
	}
	for host := range a.warmShort {
		if !seen[host] {
			delete(a.warmShort, host)
		}
	}
	for host := range a.warmOpen {
		if !seen[host] {
			delete(a.warmOpen, host)
			events = append(events, notifyEvent{Kind: notifyWarmTargetMet, Host: host, Time: obs.now, forget: true})
		}
	}
	return events
}

// launched records a runner launch on host in pool: failure is nil when it
// started. Only failures that count against the job (not rate limits or
// launches GitHub already claimed) are passed. launch_failing opens for a host
// when the rule's count of launches in a row fails within its window, and for
// a pool when such a run spans more than one host.
func (a *fleetAlerts) launched(host, pool string, now time.Time, failure error) {
	a.recordLaunch(host, pool, now, failure, 0, 0, false)
}

// started records a runner that started for job: a launch, unless the job's
// previous runner started too and was released before it took the job.
func (a *fleetAlerts) started(job int64, host, pool string, now time.Time) {
	a.recordLaunch(host, pool, now, nil, job, 0, false)
}

// released records the runner of job on host that was released before it took
// the job, such as a Kubernetes Pod that could not pull its image, as a failed
// launch. running says the runtime had started it, so the job's next start is
// no recovery. inARow counts the job's failed launches in a row, this one
// included: once it reaches the rule's count, the incident opens although the
// failures span more than the window, since each attempt waits at least
// idleTimeout before its runner is released.
func (a *fleetAlerts) released(job int64, inARow int, running bool, host, pool string, now time.Time, failure error) {
	a.recordLaunch(host, pool, now, failure, job, inARow, running)
}

func (a *fleetAlerts) recordLaunch(host, pool string, now time.Time, failure error, job int64, inARow int, running bool) {
	if a == nil || a.notifier == nil {
		return
	}
	rule := a.notifier.rule(incidentLaunchFailing)
	pool = cmp.Or(pool, defaultWorkerPool)
	var events []notifyEvent
	a.mu.Lock()
	if a.launches == nil {
		a.launches = make(map[string]*launchStreak)
	}
	for _, on := range [2]string{host, ""} {
		scope := launchScope(on, pool)
		streak := a.launches[scope]
		if failure == nil {
			if streak != nil && streak.unproven[job] {
				// The job's previous runner started as well; only its taking the job would prove the launch.
				delete(streak.unproven, job)
				continue
			}
			if streak != nil && streak.open {
				events = append(events, notifyEvent{Kind: notifyLaunchRecovered, Host: on, Pool: pool, Time: now})
			}
			delete(a.launches, scope)
			continue
		}
		if streak == nil {
			streak = &launchStreak{hosts: make(map[string]bool)}
			a.launches[scope] = streak
		}
		streak.total++
		streak.hosts[host] = true
		if running {
			if streak.unproven == nil {
				streak.unproven = make(map[int64]bool)
			}
			streak.unproven[job] = true
		}
		streak.failures = append(streak.failures, now)
		if over := len(streak.failures) - max(rule.Count, 1); over > 0 {
			streak.failures = streak.failures[over:]
		}
		spans := on != "" || len(streak.hosts) > 1
		due := len(streak.failures) >= rule.Count && (now.Sub(streak.failures[0]) <= rule.Window || inARow >= max(rule.Count, 1))
		if !streak.open && (!spans || !due) {
			continue
		}
		streak.open = true
		events = append(events, notifyEvent{Kind: notifyLaunchFailing, Host: on, Pool: pool, Count: streak.total,
			Reason: notifyReason(failure.Error()), Time: now})
	}
	a.mu.Unlock()
	for _, ev := range events {
		a.notifier.Notify(ev)
	}
}

// jobOOM reports a job whose runner the engine killed for memory.
func (a *fleetAlerts) jobOOM(j job, pool string, now time.Time) {
	if a == nil {
		return
	}
	a.notifier.Notify(notifyEvent{Kind: notifyJobOOM, Repository: j.repository, Job: j.route, JobID: j.id,
		Pool: cmp.Or(pool, defaultWorkerPool), Time: now})
}

// imagePullAlerts reports runner images a host cannot pull. The puller starts
// before the notifier, which attach connects later.
type imagePullAlerts struct {
	notifier atomic.Pointer[notifier]
	mu       sync.Mutex
	failing  map[[2]string]bool // host and image
}

// attach starts reporting to n and resumes the incidents a previous run left open.
func (a *imagePullAlerts) attach(ctx context.Context, n *notifier) error {
	if a == nil || n == nil {
		return nil
	}
	scopes, err := n.incidents.openScopes(ctx, incidentImagePullFailed)
	if err != nil {
		return err
	}
	a.mu.Lock()
	if a.failing == nil {
		a.failing = make(map[[2]string]bool)
	}
	for scope := range scopes {
		host, image, ok := strings.Cut(scope, " image:")
		if host, found := strings.CutPrefix(host, "host:"); found && ok {
			a.failing[[2]string{host, image}] = true
		}
	}
	a.mu.Unlock()
	a.notifier.Store(n)
	return nil
}

// failed reports a pull of an image the host does not have.
func (a *imagePullAlerts) failed(host, image, reason string, now time.Time) {
	n := a.load()
	if n == nil {
		return
	}
	a.mu.Lock()
	a.failing[[2]string{host, image}] = true
	a.mu.Unlock()
	n.Notify(notifyEvent{Kind: notifyImagePullFailed, Host: host, Subject: image, Reason: notifyReason(reason), Time: now})
}

// ready reports that host has image, after a pull or because it was there.
func (a *imagePullAlerts) ready(host, image string, now time.Time) {
	n := a.load()
	if n == nil {
		return
	}
	a.mu.Lock()
	key := [2]string{host, image}
	failing := a.failing[key]
	delete(a.failing, key)
	a.mu.Unlock()
	if failing {
		n.Notify(notifyEvent{Kind: notifyImagePullRecovered, Host: host, Subject: image, Time: now})
	}
}

func (a *imagePullAlerts) load() *notifier {
	if a == nil {
		return nil
	}
	return a.notifier.Load()
}

// authFailureAlerts receives the addresses the authentication limiters start
// refusing; nil until the manager's notifier starts.
var authFailureAlerts atomic.Pointer[notifier]

func notifyAuthRefused(surface, client string, now time.Time) {
	if n := authFailureAlerts.Load(); n != nil {
		n.Notify(notifyEvent{Kind: notifyAuthFailures, Subject: surface, Detail: client, Time: now})
	}
}

// jobConclusionFailures are the GitHub conclusions job_conclusion reports.
var jobConclusionFailures = []string{"failure"}

// jobsConcluded reports finished jobs that GitHub concluded as failed, in the
// repositories job_conclusion covers.
func (n *notifier) jobsConcluded(jobs []job, now time.Time) {
	if n == nil || len(jobs) == 0 {
		return
	}
	rule := n.rule(incidentJobConclusion)
	if !rule.Enabled {
		return
	}
	for _, j := range jobs {
		if slices.Contains(jobConclusionFailures, j.conclusion) && rule.reports(j.repository) {
			n.Notify(notifyEvent{Kind: notifyJobConclusion, Repository: j.repository, Job: j.route, JobID: j.id,
				Detail: j.conclusion, Time: now})
		}
	}
}

// auditAlertActions are the audited actions the audit kind reports: who can
// act, the settings, and copies of the queue leaving the manager.
var auditAlertActions = []string{"token.create", "token.revoke", "user.set.viewer", "user.set.operator", "user.set.admin",
	"user.disable", "settings.update", "usage_cost.update", "queue.backup", "notify.channel.create",
	"notify.channel.update", "notify.channel.delete", "alerts.rules.update", "silence.create", "silence.delete"}

// audited reports a committed audit record.
func (n *notifier) audited(actor, action, target string) {
	if n == nil || !slices.Contains(auditAlertActions, action) {
		return
	}
	n.Notify(notifyEvent{Kind: notifyAudit, Actor: actor, Subject: action, Detail: notifyReason(target)})
}

const (
	// alertWatchEvery spaces the alert watcher's checks; costs are read less often.
	alertWatchEvery = 30 * time.Second
	alertCostEvery  = 5 * time.Minute

	costBudgetDaily   = "daily"
	costBudgetMonthly = "monthly"
)

// alertWatchDeps are what the alert watcher reads. Only notify is required.
type alertWatchDeps struct {
	github     *github
	notify     *notifier
	operations *operations
	queue      *queue
	backups    *backupScheduleConfig
	status     *backupStatus
	now        func() time.Time
}

// alertWatch carries the watcher's state between checks.
type alertWatch struct {
	deps    alertWatchDeps
	github  githubAlerts
	rateLow bool
	// backupBase is when the latest backup succeeded before this run, or when the run started.
	backupBase  time.Time
	backupStale bool
	costChecked time.Time
	// budgets are the budget periods already reported, such as "daily/2026-12-14".
	budgets map[string]bool
}

// watchAlerts checks GitHub, the rate limit, backup age and cost budgets until ctx ends.
func watchAlerts(ctx context.Context, deps alertWatchDeps) {
	if deps.notify == nil {
		return
	}
	w, err := newAlertWatch(ctx, deps)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("start alert checks", "error", err)
		}
		return
	}
	ticker := time.NewTicker(alertWatchEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			w.check(ctx, w.deps.now())
		}
	}
}

func newAlertWatch(ctx context.Context, deps alertWatchDeps) (*alertWatch, error) {
	if deps.now == nil {
		deps.now = time.Now
	}
	w := &alertWatch{deps: deps, budgets: make(map[string]bool), backupBase: deps.now()}
	n := deps.notify
	var err error
	// An incident left open by an earlier run makes the first healthy observation resolve it.
	if w.github.unreachable, err = n.incidents.isOpen(ctx, incidentGitHubUnreachable, ""); err != nil {
		return nil, err
	}
	if w.rateLow, err = n.incidents.isOpen(ctx, incidentGitHubRateLow, ""); err != nil {
		return nil, err
	}
	if w.backupStale, err = n.incidents.isOpen(ctx, incidentBackupStale, ""); err != nil {
		return nil, err
	}
	if deps.backups != nil {
		if latest, ok := latestLocalBackupTime(deps.backups.dir); ok {
			w.backupBase = latest
		}
	}
	for _, period := range []string{costBudgetDaily, costBudgetMonthly} {
		detail, err := n.incidents.latestDetail(ctx, incidentCostBudget, "budget:"+period)
		if err != nil {
			return nil, err
		}
		if detail.Detail != "" {
			w.budgets[period+"/"+detail.Detail] = true
		}
	}
	return w, nil
}

func (w *alertWatch) check(ctx context.Context, now time.Time) {
	n := w.deps.notify
	var events []notifyEvent
	if api := w.deps.github; api != nil {
		w.github.after = n.rule(incidentGitHubUnreachable).For
		events = append(events, w.github.observe(now, githubProblem(api, now))...)
		if share, ok := api.rate.lowest(now); ok {
			events = append(events, w.rate(now, share)...)
		}
	}
	events = append(events, w.backup(now)...)
	if now.Sub(w.costChecked) >= alertCostEvery {
		w.costChecked = now
		budget, err := w.cost(ctx, now)
		if err != nil && ctx.Err() == nil {
			slog.Warn("check cost budgets", "error", err)
		}
		events = append(events, budget...)
	}
	for _, ev := range events {
		n.Notify(ev)
	}
	if err := w.digests(ctx, now); err != nil && ctx.Err() == nil {
		slog.Warn("send daily digests", "error", err)
	}
}

// rate reports github_rate_low while the lowest share of the rate limit seen since the last check is under the rule's ratio.
func (w *alertWatch) rate(now time.Time, share float64) []notifyEvent {
	rule := w.deps.notify.rule(incidentGitHubRateLow)
	if share < rule.Ratio {
		w.rateLow = true
		return []notifyEvent{{Kind: notifyGitHubRateLow, Value: share, Limit: rule.Ratio, Time: now}}
	}
	if !w.rateLow {
		return nil
	}
	w.rateLow = false
	return []notifyEvent{{Kind: notifyGitHubRateRecovered, Time: now}}
}

// backup reports backup_stale while the latest successful scheduled backup is
// older than the rule's factor times the backup interval.
func (w *alertWatch) backup(now time.Time) []notifyEvent {
	if w.deps.backups == nil || w.deps.status == nil {
		return nil
	}
	last := w.deps.status.Snapshot().LastSuccess
	if last.IsZero() || last.Before(w.backupBase) {
		last = w.backupBase
	}
	limit := time.Duration(w.deps.notify.rule(incidentBackupStale).Factor * float64(w.deps.backups.interval))
	if age := now.Sub(last); age > limit {
		w.backupStale = true
		return []notifyEvent{{Kind: notifyBackupStale, Waiting: age, Threshold: limit, Time: now}}
	}
	if !w.backupStale {
		return nil
	}
	w.backupStale = false
	return []notifyEvent{{Kind: notifyBackupFresh, Time: now}}
}

// cost reports cost_budget once per UTC day or month whose runner cost passes its budget.
func (w *alertWatch) cost(ctx context.Context, now time.Time) ([]notifyEvent, error) {
	if w.deps.operations == nil || w.deps.queue == nil {
		return nil, nil
	}
	state := w.deps.operations.current.Load()
	rates := state.policy.UsageCost
	if rates == nil || rates.DailyBudget == nil && rates.MonthlyBudget == nil {
		return nil, nil
	}
	today := now.UTC().Truncate(24 * time.Hour)
	month := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	usage, err := readUsage(ctx, w.deps.queue.DB, usageQuery{from: month, to: today, group: "day"}, state.runners.pools, rates)
	if err != nil {
		return nil, err
	}
	var day *float64
	for _, group := range usage.Series {
		if group.Key == today.Format(time.DateOnly) {
			day = group.Cost
		}
	}
	var events []notifyEvent
	for _, check := range []struct {
		period, label string
		budget, cost  *float64
	}{{costBudgetDaily, today.Format(time.DateOnly), rates.DailyBudget, day},
		{costBudgetMonthly, month.Format("2006-01"), rates.MonthlyBudget, usage.Totals.Cost}} {
		key := check.period + "/" + check.label
		if check.budget == nil || check.cost == nil || *check.cost <= *check.budget || w.budgets[key] {
			continue
		}
		for reported := range w.budgets {
			if strings.HasPrefix(reported, check.period+"/") {
				delete(w.budgets, reported)
			}
		}
		w.budgets[key] = true
		events = append(events, notifyEvent{Kind: notifyCostBudget, Subject: check.period, Detail: check.label,
			Value: *check.cost, Limit: *check.budget, Unit: rates.Currency, Time: now})
	}
	return events, nil
}

// openScopes returns the scopes of kind's open incidents.
func (t *incidentTracker) openScopes(ctx context.Context, kind string) (map[string]bool, error) {
	scopes := make(map[string]bool)
	if t == nil {
		return scopes, nil
	}
	rows, err := t.db.QueryContext(ctx, "SELECT scope FROM incidents WHERE kind = ? AND resolved_at IS NULL", kind)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var scope string
		if err := rows.Scan(&scope); err != nil {
			return nil, err
		}
		scopes[scope] = true
	}
	return scopes, rows.Err()
}

// latestDetail returns the detail of the latest incident of kind and scope, open or not.
func (t *incidentTracker) latestDetail(ctx context.Context, kind, scope string) (incidentDetail, error) {
	var detail incidentDetail
	if t == nil {
		return detail, nil
	}
	var raw string
	err := t.db.QueryRowContext(ctx, "SELECT detail FROM incidents WHERE kind = ? AND scope = ? ORDER BY id DESC LIMIT 1",
		kind, scope).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return detail, nil
	}
	if err != nil {
		return detail, err
	}
	json.Unmarshal([]byte(raw), &detail)
	return detail, nil
}
