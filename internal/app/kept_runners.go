package app

// A pool with keep_failed_minutes, or RUNQUILL_K8S_KEEP_FAILED_MINUTES on Kubernetes, keeps the stopped runner of a
// failed job of a private repository for a while, so an operator can read its files and logs. The job's lease is
// released as usual, so GitHub job deduplication and lease reconciliation do not change. A stopped container or a
// finished Pod holds no slot. The kept_runners table remembers each kept runner across manager restarts until its
// time runs out, it disappears, or an administrator removes it in the panel.

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxKeepFailedMinutes = 7 * 24 * 60
	defaultKeepFailedMax = 2
	maxKeepFailedPerHost = 20
	// keepExitGrace is how long after its failed job ended a runner to be kept may take to stop by itself.
	// A runner still running then is removed as usual.
	keepExitGrace = 2 * time.Minute
)

// keepFailedConclusions are the GitHub workflow_job conclusions whose runner is kept.
var keepFailedConclusions = []string{"failure", "timed_out"}

// keepFailedPolicy is how long a host keeps the runner of a failed job and how many it keeps; ttl 0 keeps none.
type keepFailedPolicy struct {
	ttl time.Duration
	max int
}

func checkKeepFailed(minutes, most int) error {
	switch {
	case minutes < 0 || minutes > maxKeepFailedMinutes:
		return fmt.Errorf("keep_failed_minutes must be between 0 and %d", maxKeepFailedMinutes)
	case most < 0 || most > maxKeepFailedPerHost:
		return fmt.Errorf("keep_failed_max must be between 0 and %d", maxKeepFailedPerHost)
	}
	return nil
}

func keepFailedPolicyOf(minutes, most int) keepFailedPolicy {
	if minutes <= 0 {
		return keepFailedPolicy{}
	}
	return keepFailedPolicy{ttl: time.Duration(minutes) * time.Minute, max: cmp.Or(most, defaultKeepFailedMax)}
}

func envKeepFailed(name string, most int) (int, error) {
	raw := strings.TrimSpace(os.Getenv(name))
	if raw == "" {
		return 0, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 0 || value > most {
		return 0, fmt.Errorf("%s must be a whole number from 0 to %d", name, most)
	}
	return value, nil
}

// failedRunnerKeeper is implemented by runtimes that can keep the stopped runner of a failed job.
type failedRunnerKeeper interface {
	keepFailed(host string) keepFailedPolicy
	// inspectKept returns commands that read a kept runner's logs and files.
	inspectKept(host, name string) []string
}

func (f *dockerFleet) keepFailed(name string) keepFailedPolicy {
	host, err := f.host(name)
	if err != nil {
		return keepFailedPolicy{}
	}
	return host.keepFailed
}

func (f *dockerFleet) inspectKept(name, runner string) []string {
	host, err := f.host(name)
	if err != nil {
		return nil
	}
	prefix := "docker"
	if host.agentName() == "" {
		// An outbound worker's commands run on the worker itself.
		engine, err := host.containerEngine()
		if err != nil {
			return nil
		}
		prefix = engine.name
		if host.host != "" {
			prefix += " " + strings.Join(engine.remoteArgs(host.host), " ")
		}
	}
	return []string{
		prefix + " logs " + runner,
		prefix + " cp " + runner + ":/home/runner/_work ./" + runner + "-work",
		prefix + " cp " + runner + ":/home/runner/_diag ./" + runner + "-diag",
	}
}

func (k *kubeRunners) keepFailed(host string) keepFailedPolicy {
	if host != kubeHost {
		return keepFailedPolicy{}
	}
	return k.options.keepFailed
}

func (k *kubeRunners) inspectKept(host, runner string) []string {
	if host != kubeHost {
		return nil
	}
	prefix := "kubectl -n " + k.options.namespace
	return []string{prefix + " logs " + runner + " -c runner", prefix + " describe pod " + runner}
}

const keptRunnerSchema = `
CREATE TABLE IF NOT EXISTS kept_runners (
    runner_name TEXT PRIMARY KEY NOT NULL,
    host TEXT NOT NULL,
    job_id INTEGER NOT NULL,
    repository TEXT NOT NULL,
    route TEXT NOT NULL,
    conclusion TEXT NOT NULL,
    kept_at INTEGER NOT NULL,
    expires_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS kept_runners_host ON kept_runners(host);`

type keptRunner struct {
	name, host, repository, route, conclusion, workflowName string
	jobID                                                   int64
	keptAt, expiresAt                                       time.Time
}

// readKeptRunners lists the kept runners, oldest first. A queue the manager has not migrated yet has none.
func readKeptRunners(ctx context.Context, db *sql.DB) ([]keptRunner, error) {
	var exists bool
	err := db.QueryRowContext(ctx, `SELECT EXISTS (
        SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'kept_runners'
    )`).Scan(&exists)
	if err != nil || !exists {
		return nil, err
	}
	workflow := "''"
	if present, err := hasJobColumn(ctx, db, "workflow_name"); err != nil {
		return nil, err
	} else if present {
		workflow = "coalesce((SELECT workflow_name FROM jobs WHERE jobs.job_id = k.job_id), '')"
	}
	rows, err := db.QueryContext(ctx, `SELECT runner_name, host, job_id, repository, route, conclusion, kept_at, expires_at, `+workflow+`
        FROM kept_runners k ORDER BY kept_at, runner_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var kept []keptRunner
	for rows.Next() {
		var r keptRunner
		var keptAt, expiresAt int64
		if err := rows.Scan(&r.name, &r.host, &r.jobID, &r.repository, &r.route, &r.conclusion, &keptAt, &expiresAt, &r.workflowName); err != nil {
			return nil, err
		}
		r.keptAt, r.expiresAt = time.Unix(keptAt, 0), time.Unix(expiresAt, 0)
		kept = append(kept, r)
	}
	return kept, rows.Err()
}

func (s *scheduler) keepPolicy(host string) keepFailedPolicy {
	keeper, ok := unwrapRuntime(s.runtime).(failedRunnerKeeper)
	if !ok || s.github == nil {
		return keepFailedPolicy{}
	}
	return keeper.keepFailed(host)
}

type keepDecision int

const (
	keepRemove keepDecision = iota
	keepKept
	// keepWait leaves the exited runner and its lease until GitHub reports the job's result.
	keepWait
)

const keepWaitReason = "waiting for GitHub to finish the job after the runner exited"

// keepFailedRunner decides whether the exited runner of j stays for debugging. It asks GitHub for the job's
// result when no webhook has reported it yet, and keeps the runner only for a failed job of a private repository
// while its host keeps fewer than keep.max runners.
func (s *scheduler) keepFailedRunner(ctx context.Context, j *job, keep keepFailedPolicy, now time.Time) (keepDecision, error) {
	if j.phase != completed {
		token, err := s.github.token(ctx, *j)
		var observed workflowJob
		if err == nil {
			observed, err = s.github.jobDetails(ctx, *j, token)
		}
		switch {
		case githubNotFound(err) || errors.Is(err, errRepositoryOutsideInstallation):
			// reconcile handles a job that is gone or outside the installation.
			return keepRemove, nil
		case err != nil:
			return keepRemove, err
		case observed.Status == "in_progress":
			// Only GitHub's result says whether the runner stays, so it waits in place; an exited runner holds no slot.
			if err := s.queue.advanceGitHubJob(ctx, j.id, inProgress, now, observed); err != nil {
				return keepRemove, err
			}
			_, err := s.queue.ExecContext(ctx, `UPDATE jobs SET retry_at = ?, retry_reason = ?
                WHERE job_id = ? AND phase < ?`, now.Add(retryDelay).Unix(), keepWaitReason, j.id, completed)
			return keepWait, err
		case observed.Status != "completed":
			return keepRemove, nil
		}
		if err := s.queue.advanceGitHubJob(ctx, j.id, completed, now, observed); err != nil {
			return keepRemove, err
		}
		j.phase, j.conclusion = completed, cmp.Or(j.conclusion, observed.Conclusion)
	}
	if !slices.Contains(keepFailedConclusions, j.conclusion) {
		return keepRemove, nil
	}
	var known bool
	if err := s.queue.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM kept_runners WHERE runner_name = ?)", j.runnerName).Scan(&known); err != nil || known {
		// A restart between keeping the runner and releasing its lease finds the record here.
		return keepKept, err
	}
	// Public repositories never keep runners: anyone can start some of their jobs, and the workspace could hold secrets.
	token, err := s.github.token(ctx, *j)
	var repo repository
	if err == nil {
		repo, _, err = s.github.eligible(ctx, *j, token)
	}
	switch {
	case githubNotFound(err) || errors.Is(err, errRepositoryOutsideInstallation):
		return keepRemove, nil
	case err != nil:
		return keepRemove, err
	case repo.ID != j.repositoryID || !repo.privateFor(s.github.owner):
		return keepRemove, nil
	}
	result, err := s.queue.ExecContext(ctx, `INSERT INTO kept_runners
        (runner_name, host, job_id, repository, route, conclusion, kept_at, expires_at)
        SELECT ?, ?, ?, ?, ?, ?, ?, ? WHERE (SELECT count(*) FROM kept_runners WHERE host = ?) < ?
        ON CONFLICT (runner_name) DO NOTHING`,
		j.runnerName, j.runnerHost, j.id, j.repository, j.route, j.conclusion, now.Unix(), now.Add(keep.ttl).Unix(),
		j.runnerHost, keep.max)
	if err != nil {
		return keepRemove, err
	}
	if count, err := result.RowsAffected(); err != nil || count == 0 {
		if err == nil {
			slog.Info("host keeps its most failed runners; removing this one", "runner", j.runnerName, "runner_host", j.runnerHost,
				"job", j.id, "keep_failed_max", keep.max)
		}
		return keepRemove, err
	}
	slog.Info("keeping failed runner for debugging", "runner", j.runnerName, "runner_host", j.runnerHost, "repository", j.repository,
		"job", j.id, "conclusion", j.conclusion, "until", now.Add(keep.ttl).UTC().Format(time.RFC3339))
	return keepKept, nil
}

// sweepKeptRunners removes kept runners whose time ran out and forgets those that are gone.
func (s *scheduler) sweepKeptRunners(ctx context.Context, snapshots []dockerHostSnapshot, now time.Time) error {
	kept, err := readKeptRunners(ctx, s.queue.DB)
	if err != nil || len(kept) == 0 {
		return err
	}
	observed := make(map[string]dockerHostSnapshot, len(snapshots))
	for _, host := range snapshots {
		observed[host.Name] = host
	}
	forget := func(name string) error {
		_, err := s.queue.ExecContext(ctx, "DELETE FROM kept_runners WHERE runner_name = ?", name)
		return err
	}
	for _, r := range kept {
		host, configured := observed[r.host]
		switch {
		case !configured:
			// Every configured host has a snapshot, even an unreachable one, so this host was removed.
			slog.Warn("forgetting a kept runner on a host that is no longer configured; remove its container there",
				"runner", r.name, "runner_host", r.host)
			if err := forget(r.name); err != nil {
				return err
			}
			continue
		case host.Containers == nil:
			continue
		case host.Containers[r.name] == "":
			slog.Info("kept runner was removed outside Runquill", "runner", r.name, "runner_host", r.host)
			if err := forget(r.name); err != nil {
				return err
			}
			continue
		case now.Before(r.expiresAt):
			continue
		}
		if err := s.runtime.removeOn(ctx, r.host, r.name); err != nil && !errors.Is(err, errRunnerRemovalPending) {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.Warn("remove expired kept runner", "runner", r.name, "runner_host", r.host, "error", err)
			continue
		}
		delete(host.Containers, r.name)
		if err := forget(r.name); err != nil {
			return err
		}
		slog.Info("removed kept runner after its time ran out", "runner", r.name, "runner_host", r.host, "job", r.jobID)
	}
	return nil
}

// statusKeptRunner is a stopped runner of a failed job kept for debugging (keep_failed_minutes).
type statusKeptRunner struct {
	Name         string `json:"name"`
	Host         string `json:"host"`
	Pool         string `json:"pool,omitempty"`
	JobID        int64  `json:"job_id"`
	Repository   string `json:"repository"`
	WorkflowName string `json:"workflow_name,omitempty"`
	// Conclusion is GitHub's result for the job, such as failure or timed_out.
	Conclusion string    `json:"conclusion"`
	URL        string    `json:"url,omitempty"`
	KeptAt     time.Time `json:"kept_at"`
	ExpiresAt  time.Time `json:"expires_at"`
	// RuntimeState is the container or Pod state the latest observation reported; empty when the host was not observed.
	RuntimeState string `json:"runtime_state,omitempty"`
	// InspectCommands read the runner's logs and files; an outbound worker's run on that worker.
	InspectCommands []string `json:"inspect_commands,omitempty"`
}

// describeKept lists the kept runners in the report.
func (r *statusReport) describeKept(kept []keptRunner, hosts []hostCapacity, runtime runnerRuntime) {
	r.KeptRunners = nil
	keeper, _ := unwrapRuntime(runtime).(failedRunnerKeeper)
	for _, k := range kept {
		row := statusKeptRunner{Name: k.name, Host: k.host, JobID: k.jobID, Repository: k.repository, WorkflowName: k.workflowName,
			Conclusion: k.conclusion, URL: jobURL(job{id: k.jobID, repository: k.repository, route: k.route}),
			KeptAt: k.keptAt.UTC(), ExpiresAt: k.expiresAt.UTC()}
		for _, host := range hosts {
			if host.Name == k.host {
				row.Pool, row.RuntimeState = host.Pool, host.Containers[k.name]
			}
		}
		if keeper != nil {
			row.InspectCommands = keeper.inspectKept(k.host, k.name)
		}
		r.KeptRunners = append(r.KeptRunners, row)
	}
}

// removeKeptRunner serves DELETE /api/runners/{name}/kept: an administrator removes a kept runner before its time.
func (a *panelAccess) removeKeptRunner(w http.ResponseWriter, r *http.Request, user panelIdentity, panel *panelState) {
	name := r.PathValue("name")
	ops := panel.operations
	if !runnerLogName.MatchString(name) || ops == nil {
		http.Error(w, "This runner is not kept for debugging.", http.StatusNotFound)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 9*time.Second)
	defer cancel()
	var host string
	err := a.db.QueryRowContext(ctx, "SELECT host FROM kept_runners WHERE runner_name = ?", name).Scan(&host)
	if errors.Is(err, sql.ErrNoRows) {
		http.Error(w, "This runner is not kept for debugging.", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Could not remove the kept runner.", http.StatusServiceUnavailable)
		return
	}
	// Hold the worker list steady while the runner is removed, as a scheduler pass does.
	ops.topology.RLock()
	state := ops.current.Load()
	if state == nil || state.runners.runtime == nil {
		ops.topology.RUnlock()
		http.Error(w, "Could not remove the kept runner.", http.StatusServiceUnavailable)
		return
	}
	err = state.runners.runtime.removeOn(ctx, host, name)
	ops.topology.RUnlock()
	if err != nil && !errors.Is(err, errRunnerRemovalPending) && panel.observesRunner(host, name) {
		slog.Warn("remove kept runner", "runner", name, "runner_host", host, "error", err)
		http.Error(w, "Could not remove the kept runner. Check that its host is reachable and try again.", http.StatusBadGateway)
		return
	}
	err = a.change(ctx, user, "runner.kept.remove", name, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "DELETE FROM kept_runners WHERE runner_name = ?", name)
		return err
	})
	if err != nil {
		if !panelPermissionsChanged(w, err) {
			http.Error(w, "Could not remove the kept runner.", http.StatusServiceUnavailable)
		}
		return
	}
	panel.forgetKept(name)
	w.WriteHeader(http.StatusNoContent)
}

// observesRunner reports whether the latest snapshot still lists the runner on host, or could not look there.
// A failed removal of a runner it no longer lists only clears the record.
func (p *panelState) observesRunner(host, name string) bool {
	p.mu.RLock()
	defer p.mu.RUnlock()
	if p.snapshot.Fleet == nil {
		return true
	}
	for _, runner := range p.snapshot.Inventory {
		if runner.Host == host && runner.Name == name {
			return true
		}
	}
	return !slices.ContainsFunc(p.snapshot.Fleet.Hosts, func(h statusHost) bool { return h.Name == host && h.Status != "OFFLINE" })
}

// forgetKept drops a removed kept runner from the snapshot until the next scheduler pass samples the fleet.
func (p *panelState) forgetKept(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.snapshot.Fleet == nil {
		return
	}
	fleet := *p.snapshot.Fleet
	fleet.KeptRunners = slices.DeleteFunc(slices.Clone(fleet.KeptRunners), func(k statusKeptRunner) bool { return k.Name == name })
	p.snapshot.Fleet = &fleet
	p.snapshot.Inventory = slices.DeleteFunc(slices.Clone(p.snapshot.Inventory), func(runner panelRunner) bool {
		return runner.Name == name && runner.KeptUntil != nil
	})
}
