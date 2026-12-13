package app

// runquill host forget releases what the queue still holds for a runner host that left the
// configuration: runner leases recorded on it and its docker_hosts row, whose untracked slots
// count toward the global limit while the host stays unreachable. The scheduler never reconciles
// leases on a host it does not run, so without this they hold their slots indefinitely.

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"
)

// strayHost is the queue state of a runner host outside the configuration.
type strayHost struct {
	leases         int
	untrackedSlots int64
	row            bool
}

// configuredRunnerHosts names the runner hosts the manager runs, saved settings first, as
// status, gc and the panel see them.
func configuredRunnerHosts(ctx context.Context, db *sql.DB) (map[string]bool, error) {
	if env("RUNQUILL_BACKEND", "docker") == "kubernetes" {
		return map[string]bool{kubeHost: true}, nil
	}
	runners, err := gcRunners(ctx, db, env("RUNQUILL_RUNNER_IMAGE", "runquill-runner:local"))
	if err != nil {
		return nil, fmt.Errorf("read the runner host configuration: %w", err)
	}
	configured := make(map[string]bool)
	switch fleet := runners.runtime.(type) {
	case *dockerFleet:
		for _, host := range fleet.hosts {
			configured[host.label()] = true
		}
	default:
		configured[kubeHost] = true
	}
	return configured, nil
}

// strayHosts lists the hosts outside configured that still hold runner leases or a host state row.
func strayHosts(ctx context.Context, db *sql.DB, configured map[string]bool) (map[string]strayHost, error) {
	stray := make(map[string]strayHost)
	rows, err := db.QueryContext(ctx, `SELECT runner_host, count(*) FROM jobs
        WHERE runner_name IS NOT NULL AND coalesce(runner_host, '') != '' GROUP BY runner_host`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var host string
		var leases int
		if err := rows.Scan(&host, &leases); err != nil {
			return nil, err
		}
		if !configured[host] {
			stray[host] = strayHost{leases: leases}
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	states, err := readHostStates(ctx, db)
	if err != nil {
		return nil, err
	}
	for host, state := range states {
		if !configured[host] {
			entry := stray[host]
			entry.row, entry.untrackedSlots = true, state.untrackedSlots.Int64
			stray[host] = entry
		}
	}
	return stray, nil
}

const hostForgetUsage = `Usage: runquill host forget [--dry-run] HOST
Release the runner leases and the saved slot count of a runner host that is no longer configured.
Each lease's GitHub runner registration is deleted first; a runner that GitHub reports busy keeps
its lease, so run the command again once its job ends. --dry-run reports what would happen.`

// forgetHost implements runquill host forget. It reports an error when leases remain.
func forgetHost(ctx context.Context, out io.Writer, name string, dryRun bool, loadAPI func() (*github, error), now time.Time) error {
	path := env("RUNQUILL_DB", "runquill.sqlite3")
	mode := "rw"
	if dryRun {
		mode = "ro"
	}
	db, err := openQueueDB(path, mode)
	if err != nil {
		return err
	}
	defer db.Close()
	var initialized bool
	err = db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM sqlite_schema WHERE type='table' AND name='jobs')").Scan(&initialized)
	if err == nil && !initialized {
		err = errors.New("no job table")
	}
	if err != nil {
		return fmt.Errorf("read the queue in %s (start the manager to initialize it): %w", path, err)
	}
	configured, err := configuredRunnerHosts(ctx, db)
	if err != nil {
		return err
	}
	if configured[name] {
		return fmt.Errorf("runner host %s is still configured; remove it from RUNQUILL_DOCKER_HOSTS or the panel's Settings first (pause it with runquill host cordon to let its jobs finish)", name)
	}
	stray, err := strayHosts(ctx, db, configured)
	if err != nil {
		return err
	}
	state, known := stray[name]
	if !known {
		names := slices.Sorted(maps.Keys(stray))
		if len(names) == 0 {
			return fmt.Errorf("the queue holds nothing for runner host %s", name)
		}
		return fmt.Errorf("the queue holds nothing for runner host %s; unconfigured hosts with state: %s", name, strings.Join(names, ", "))
	}
	q := &queue{DB: db}
	leases, err := q.jobs(ctx, "WHERE runner_name IS NOT NULL AND runner_host = ? ORDER BY job_id", name)
	if err != nil {
		return err
	}
	verb := "Released"
	if dryRun {
		verb = "Would release"
	}
	var released, kept int
	var failures []error
	for _, j := range leases {
		reason, err := forgetLease(ctx, q, loadAPI, j, name, dryRun, now)
		if err != nil {
			failures = append(failures, fmt.Errorf("job %d: %w", j.id, err))
			reason = cmp.Or(reason, oneLine(err))
		}
		if reason != "" {
			fmt.Fprintf(out, "Kept job %d runner %s (%s): %s\n", j.id, j.runnerName, j.repository, reason)
			kept++
			continue
		}
		fmt.Fprintf(out, "%s job %d runner %s (%s)\n", verb, j.id, j.runnerName, j.repository)
		released++
	}
	summary := fmt.Sprintf("%d runner leases", released)
	if state.untrackedSlots > 0 {
		summary += fmt.Sprintf(", %d untracked slots", state.untrackedSlots)
	}
	if dryRun {
		if kept == 0 {
			fmt.Fprintf(out, "Would forget runner host %s: %s. Nothing was changed.\n", name, summary)
		} else {
			fmt.Fprintf(out, "Would keep runner host %s while %d leases remain. Nothing was changed.\n", name, kept)
		}
		return errors.Join(failures...)
	}
	forgotten := false
	if kept == 0 {
		forgotten, err = dropHostState(ctx, db, name, summary)
		if err != nil {
			failures = append(failures, err)
		}
	} else if released > 0 {
		err = recordHostForget(ctx, db, fmt.Sprintf("%s: %d runner leases released, %d kept", name, released, kept))
		if err != nil {
			failures = append(failures, err)
		}
	}
	switch {
	case forgotten:
		fmt.Fprintf(out, "Forgot runner host %s: %s.\n", name, summary)
	case kept > 0:
		fmt.Fprintf(out, "Kept runner host %s while %d leases remain. Run the command again once their jobs end.\n", name, kept)
		failures = append(failures, fmt.Errorf("%d runner leases remain on %s", kept, name))
	}
	return errors.Join(failures...)
}

// forgetLease releases one runner lease on a forgotten host in reconcile's order: the GitHub
// registration goes first, so the runner cannot take a job afterwards, and a runner that GitHub
// reports busy keeps its lease. It returns why it kept the lease, or "" once released.
func forgetLease(ctx context.Context, q *queue, loadAPI func() (*github, error), j job, host string, dryRun bool, now time.Time) (string, error) {
	api, err := loadAPI()
	if err != nil {
		return "GitHub unavailable", err
	}
	outsideInstallation := false
	token, err := api.runnerToken(ctx, j)
	switch {
	case errors.Is(err, errRepositoryOutsideInstallation):
		outsideInstallation = true
	case githubNotFound(err):
	case err != nil:
		return "look up the GitHub runner: " + oneLine(err), nil
	default:
		registration, err := api.findRunner(ctx, j, token)
		if err != nil && !githubNotFound(err) {
			return "look up the GitHub runner: " + oneLine(err), nil
		}
		if registration.Busy {
			return busyRunnerReason, nil
		}
		if registration.ID > 0 && !dryRun {
			err := api.deleteRunner(ctx, j, token, registration.ID)
			if githubRunnerBusy(err) {
				return busyRunnerReason, nil
			}
			if err != nil {
				return "delete the GitHub runner registration: " + oneLine(err), nil
			}
		}
	}
	// Record GitHub's view of the job before the lease goes, as reconcile does for a runner that exited.
	var observed workflowJob
	if j.phase != completed && !outsideInstallation {
		token, err := api.token(ctx, j)
		if err == nil {
			observed, err = api.jobDetails(ctx, j, token)
		}
		outsideInstallation = errors.Is(err, errRepositoryOutsideInstallation)
		if err != nil && !githubNotFound(err) && !outsideInstallation {
			return "read the GitHub job: " + oneLine(err), nil
		}
		if githubNotFound(err) {
			observed.Status = "completed"
		}
	}
	if dryRun {
		return "", nil
	}
	switch observed.Status {
	case "completed":
		err = q.advanceGitHubJob(ctx, j.id, completed, now, observed)
	case "in_progress":
		err = q.advanceGitHubJob(ctx, j.id, inProgress, now, observed)
	}
	if err != nil {
		return "", err
	}
	if outsideInstallation {
		// As reconcile does, a later approval can rediscover the job if it is still queued.
		_, err := q.ExecContext(ctx, `DELETE FROM jobs WHERE job_id = ? AND runner_name = ? AND runner_host = ? AND phase < ?`,
			j.id, j.runnerName, host, completed)
		if err != nil {
			return "", err
		}
	}
	// The release statement of reconcile: a queued job retries on another host, a finished one
	// records its cleanup for usage statistics, and an in-progress one is left to recheckUnleased.
	_, err = q.ExecContext(ctx, `UPDATE jobs SET runner_name = NULL, runner_host = NULL, runner_id = NULL,
        launched_at = NULL, retry_at = ?,
        runner_cleaned_at = CASE WHEN phase = ? THEN max(changed_at, ?) END,
        runner_cleaned_host = CASE WHEN phase = ? THEN runner_host END,
        retry_reason = CASE WHEN phase = ? THEN 'runner became unavailable while the job was queued' ELSE '' END,
        launch_failures = CASE WHEN phase = ? THEN launch_failures + 1 ELSE 0 END
        WHERE job_id = ? AND runner_name = ? AND runner_host = ?`,
		now.Add(launchDelay(j.launchFailures)).Unix(), completed, now.Unix(), completed, queued, queued,
		j.id, j.runnerName, host)
	return "", err
}

// dropHostState deletes the host's docker_hosts row once no lease names it and records the
// change. It checks the configuration again in the same transaction, so a host added back in
// the meantime keeps its row.
func dropHostState(ctx context.Context, db *sql.DB, name, summary string) (bool, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	// Take the write lock first, so the settings and leases read below cannot change before commit.
	if _, err := tx.ExecContext(ctx, "UPDATE docker_hosts SET host = host WHERE host = ?", name); err != nil {
		return false, err
	}
	configured, err := configuredRunnerHosts(ctx, db)
	if err != nil {
		return false, err
	}
	if configured[name] {
		return false, fmt.Errorf("runner host %s was added back to the configuration; its state was kept", name)
	}
	var leased bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM jobs WHERE runner_name IS NOT NULL AND runner_host = ?)", name).Scan(&leased); err != nil {
		return false, err
	}
	if leased {
		return false, fmt.Errorf("a runner lease on %s appeared meanwhile; run the command again", name)
	}
	if _, err := tx.ExecContext(ctx, "DELETE FROM docker_hosts WHERE host = ?", name); err != nil {
		return false, err
	}
	if err := auditHostForget(ctx, tx, name+": "+summary); err != nil {
		return false, err
	}
	return true, tx.Commit()
}

func recordHostForget(ctx context.Context, db *sql.DB, target string) error {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := auditHostForget(ctx, tx, target); err != nil {
		return err
	}
	return tx.Commit()
}

// auditHostForget records host.forget with actor 0, the manager, since no panel user runs the
// command. A queue without the panel tables records nothing.
func auditHostForget(ctx context.Context, tx *sql.Tx, target string) error {
	var panel bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'panel_audit')").Scan(&panel); err != nil || !panel {
		return err
	}
	return auditPanel(ctx, tx, 0, "host.forget", target)
}

// hostForgetCommand parses runquill host forget arguments and returns the exit code.
func hostForgetCommand(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	dryRun := false
	var names []string
	for _, arg := range args {
		switch arg {
		case "--dry-run", "-dry-run":
			dryRun = true
		case "-h", "-help", "--help":
			fmt.Fprintln(stdout, hostForgetUsage)
			return 0
		default:
			names = append(names, arg)
		}
	}
	if len(names) != 1 || strings.HasPrefix(names[0], "-") || names[0] == "" {
		fmt.Fprintln(stderr, hostForgetUsage)
		return 2
	}
	loadAPI := sync.OnceValues(func() (*github, error) {
		cfg, err := loadConfig()
		if err != nil {
			return nil, err
		}
		return cfg.github()
	})
	if err := forgetHost(ctx, stdout, names[0], dryRun, loadAPI, time.Now()); err != nil {
		fmt.Fprintf(stderr, "runquill host forget: %s\n", err)
		return 1
	}
	return 0
}
