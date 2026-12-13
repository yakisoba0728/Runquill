package app

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

const workerEnrollmentRoute = "/worker/v1/{name}/enroll"
const workerEnrollmentTTL = 10 * time.Minute

const workerAuthoritySchema = `CREATE TABLE IF NOT EXISTS worker_authorities (
    host TEXT PRIMARY KEY NOT NULL,
    engine TEXT NOT NULL UNIQUE,
    token_digest TEXT NOT NULL UNIQUE
)`

const workerEnrollmentSchema = `CREATE TABLE IF NOT EXISTS worker_enrollment_codes (
    host TEXT PRIMARY KEY NOT NULL,
    code_digest TEXT NOT NULL UNIQUE,
    expires_at INTEGER NOT NULL
)`

type workerEnrollmentCommand struct {
	Command      string    `json:"command"`
	StartCommand string    `json:"start_command"`
	ExpiresAt    time.Time `json:"expires_at"`
}

func workerSecret() string {
	var secret [32]byte
	rand.Read(secret[:])
	return hex.EncodeToString(secret[:])
}

func workerDigest(secret string) string {
	sum := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(sum[:])
}

func (f *workerFleet) loadEnrolledWorkers(ctx context.Context, db *sql.DB) error {
	if _, err := db.ExecContext(ctx, workerEnrollmentSchema); err != nil {
		return fmt.Errorf("initialize worker enrollment: %w", err)
	}
	rows, err := db.QueryContext(ctx, "SELECT host, engine, token_digest FROM worker_authorities")
	if err != nil {
		return err
	}
	engines, digests := map[string]bool{}, map[string]bool{}
	var manual []string
	for name, worker := range f.hosts {
		if authority := worker.authority.Load(); authority != nil {
			manual = append(manual, name)
			engines[authority.Engine], digests[authority.Digest] = true, true
		}
	}
	for rows.Next() {
		var name string
		var authority workerAuthority
		if err := rows.Scan(&name, &authority.Engine, &authority.Digest); err != nil {
			rows.Close()
			return err
		}
		worker := f.hosts[name]
		if worker == nil {
			continue
		}
		if worker.authority.Load() != nil {
			continue
		}
		if !validEngineID(authority.Engine) || !validHex32(authority.Digest) || engines[authority.Engine] || digests[authority.Digest] {
			rows.Close()
			return fmt.Errorf("invalid or conflicting saved credentials for worker %s", name)
		}
		worker.authority.Store(&authority)
		engines[authority.Engine], digests[authority.Digest] = true, true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, name := range manual {
		if _, err := db.ExecContext(ctx, "DELETE FROM worker_enrollment_codes WHERE host = ?", name); err != nil {
			return err
		}
		// An operator who supplies a replacement file credential revokes the old one.
		if _, err := db.ExecContext(ctx, "DELETE FROM worker_authorities WHERE host = ?", name); err != nil {
			return err
		}
	}
	if f.enrollmentURL == "" {
		for name, worker := range f.hosts {
			if worker.authority.Load() == nil {
				return fmt.Errorf("worker %s needs credentials in RUNQUILL_WORKER_AUTH_FILE or a RUNQUILL_WORKER_ENROLLMENT_URL", name)
			}
		}
	}
	return nil
}

func (f *workerFleet) workerAuthority(ctx context.Context, name string) (*workerAuthority, error) {
	if authority := f.hosts[name].authority.Load(); authority != nil || f.db != nil {
		return authority, nil
	}
	// Read-only CLI processes have no attached fleet. Read the live authority from the queue.
	path := env("RUNQUILL_DB", "runquill.sqlite3")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	db, err := openQueueDB(path, "ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	var table bool
	err = db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'worker_authorities')").Scan(&table)
	if err != nil || !table {
		return nil, err
	}
	var authority workerAuthority
	err = db.QueryRowContext(ctx, "SELECT engine, token_digest FROM worker_authorities WHERE host = ?", name).
		Scan(&authority.Engine, &authority.Digest)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &authority, nil
}

var (
	errWorkerFileCredential = errors.New("This worker uses a credential from RUNQUILL_WORKER_AUTH_FILE. Change it in that file.")
	errWorkerNotEnrolled    = errors.New("This worker has no enrolled credentials.")
	errWorkerRevokeInUse    = errors.New("Pause assignments and let the worker finish its jobs before revoking its credentials.")
)

// enrollmentWorker returns the outbound worker named in the request, or answers the request and returns nil.
func enrollmentWorker(w http.ResponseWriter, r *http.Request, ops *operations) (*workerFleet, *remoteWorker, docker) {
	state := ops.current.Load()
	if state == nil {
		http.Error(w, "Worker enrollment is unavailable.", http.StatusConflict)
		return nil, nil, docker{}
	}
	fleet, ok := state.runners.runtime.(*dockerFleet)
	if !ok || fleet.workers == nil || fleet.workers.enrollmentURL == "" {
		http.Error(w, "Worker enrollment is unavailable.", http.StatusConflict)
		return nil, nil, docker{}
	}
	f := fleet.workers
	name := r.PathValue("name")
	worker := f.hosts[name]
	host, err := fleet.host(workerHostPrefix + name)
	if worker == nil || err != nil {
		http.Error(w, "Choose a configured outbound worker.", http.StatusBadRequest)
		return nil, nil, docker{}
	}
	return f, worker, host
}

// registerWorkerCredentialRoutes adds the administrator routes that rotate and revoke panel-enrolled worker tokens.
func registerWorkerCredentialRoutes(mux *http.ServeMux, a *panelAccess, ops *operations) {
	mux.HandleFunc("POST /api/hosts/{name}/credentials/rotate", a.require("admin", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.rotateWorkerCredentials(w, r, user, ops)
	}))
	mux.HandleFunc("DELETE /api/hosts/{name}/credentials", a.require("admin", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.revokeWorkerCredentials(w, r, user, ops)
	}))
}

func (a *panelAccess) createWorkerEnrollment(w http.ResponseWriter, r *http.Request, user panelIdentity, ops *operations) {
	a.issueWorkerEnrollment(w, r, user, ops, false)
}

// rotateWorkerCredentials issues an enrollment code for a worker that already enrolled. The worker keeps its current
// token until it enrolls again with this code from the same Docker engine; that enrollment replaces the token.
func (a *panelAccess) rotateWorkerCredentials(w http.ResponseWriter, r *http.Request, user panelIdentity, ops *operations) {
	a.issueWorkerEnrollment(w, r, user, ops, true)
}

func (a *panelAccess) issueWorkerEnrollment(w http.ResponseWriter, r *http.Request, user panelIdentity, ops *operations, rotate bool) {
	f, worker, host := enrollmentWorker(w, r, ops)
	if f == nil {
		return
	}
	name := host.agentName()
	f.enrollmentMu.Lock()
	defer f.enrollmentMu.Unlock()
	authority := worker.authority.Load()
	action := "worker.enrollment.create"
	switch {
	case rotate && worker.fileCredential:
		http.Error(w, errWorkerFileCredential.Error(), http.StatusConflict)
		return
	case rotate && authority == nil:
		http.Error(w, errWorkerNotEnrolled.Error(), http.StatusConflict)
		return
	case rotate:
		action = "worker.enrollment.rotate"
	case authority != nil:
		http.Error(w, "This worker already has credentials.", http.StatusConflict)
		return
	}
	code := workerSecret()
	expiresAt := time.Now().UTC().Add(workerEnrollmentTTL).Truncate(time.Second)
	ctx := r.Context()
	err := a.change(ctx, user, action, host.label(), func(tx *sql.Tx) error {
		// A rotation must come from the enrolled engine, so the runners it holds stay visible. A first enrollment can
		// bind any engine, so it waits until no runner is reserved on this host.
		if !rotate {
			var active bool
			err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE runner_host = ? AND runner_name IS NOT NULL)
            OR EXISTS(SELECT 1 FROM docker_hosts WHERE host = ? AND untracked_slots > 0)`, host.label(), host.label()).Scan(&active)
			if err != nil {
				return err
			}
			if active {
				return errWorkerInUse
			}
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM worker_enrollment_codes WHERE expires_at <= ?", time.Now().Unix()); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO worker_enrollment_codes(host, code_digest, expires_at) VALUES (?, ?, ?)
            ON CONFLICT(host) DO UPDATE SET code_digest = excluded.code_digest, expires_at = excluded.expires_at`,
			name, workerDigest(code), expiresAt.Unix())
		return err
	})
	switch {
	case errors.Is(err, errPanelUnauthorized):
		http.Error(w, "You do not have access to this operation.", http.StatusForbidden)
	case errors.Is(err, errWorkerInUse):
		http.Error(w, "Restore the credentials for this worker before resolving its reserved runners.", http.StatusConflict)
	case err != nil:
		http.Error(w, "Could not create a worker enrollment code.", http.StatusServiceUnavailable)
	default:
		f.failures.trust(sha256.Sum256([]byte(code)))
		panelJSON(w, http.StatusCreated, workerEnrollmentCommands(f.enrollmentURL, host, code, expiresAt, rotate))
	}
}

func workerEnrollmentCommands(manager string, host docker, code string, expiresAt time.Time, rotate bool) workerEnrollmentCommand {
	name := host.agentName()
	tokenFile := "runquill-" + name + ".token"
	args := func(tokenFile string) string {
		return " --name " + quoteWorkerArg(name) + " --manager " + quoteWorkerArg(manager) + " --token-file " + quoteWorkerArg(tokenFile)
	}
	start := "RUNQUILL_RUNNER_IMAGE=" + quoteWorkerArg(host.image) + " runquill worker" + args(tokenFile)
	// The code reaches the enroll command on standard input. printf is a builtin in POSIX shells, so the code is not in
	// any process's arguments, where another user of the worker could read it and enroll first.
	enroll := func(tokenFile string) string {
		return "printf '%s\\n' " + quoteWorkerArg(code) + " | runquill worker enroll" + args(tokenFile) + " --code-file -"
	}
	if !rotate {
		return workerEnrollmentCommand{
			Command:      enroll(tokenFile) + " && " + start,
			StartCommand: start,
			ExpiresAt:    expiresAt,
		}
	}
	// The running worker keeps its token file locked and its token in memory. Enroll a new token beside it and move
	// it into place; the restart command then starts the worker with the new token.
	next := tokenFile + ".new"
	return workerEnrollmentCommand{
		Command:      enroll(next) + " && mv -f " + quoteWorkerArg(next) + " " + quoteWorkerArg(tokenFile),
		StartCommand: start,
		ExpiresAt:    expiresAt,
	}
}

// revokeWorkerCredentials deletes a panel-enrolled worker's credential binding. Its token stops working at once and
// the slot waits for a new enrollment. Like removing a worker, it is refused while the worker holds runners, so no
// lease is left on an engine the manager can no longer reach.
func (a *panelAccess) revokeWorkerCredentials(w http.ResponseWriter, r *http.Request, user panelIdentity, ops *operations) {
	if state := ops.current.Load(); state != nil {
		// Without an enrollment URL the manager refuses to start with a worker that has no credentials.
		if fleet, ok := state.runners.runtime.(*dockerFleet); ok && fleet.workers != nil && fleet.workers.enrollmentURL == "" {
			http.Error(w, "Set RUNQUILL_WORKER_ENROLLMENT_URL to revoke enrolled worker credentials.", http.StatusConflict)
			return
		}
	}
	f, worker, host := enrollmentWorker(w, r, ops)
	if f == nil {
		return
	}
	f.enrollmentMu.Lock()
	defer f.enrollmentMu.Unlock()
	switch {
	case worker.fileCredential:
		http.Error(w, errWorkerFileCredential.Error(), http.StatusConflict)
		return
	case worker.authority.Load() == nil:
		http.Error(w, errWorkerNotEnrolled.Error(), http.StatusConflict)
		return
	}
	// The scheduler holds the worker list for a whole tick, so no runner can be placed here while the token goes.
	if !ops.topology.TryLock() {
		http.Error(w, "The scheduler is using the current worker list. Try again shortly.", http.StatusConflict)
		return
	}
	defer ops.topology.Unlock()
	worker.mu.Lock()
	busy := worker.pending != nil || (time.Since(worker.seen) < workerPresence && len(worker.snapshot.Containers) > 0)
	worker.mu.Unlock()
	if busy {
		http.Error(w, errWorkerRevokeInUse.Error(), http.StatusConflict)
		return
	}
	name := host.agentName()
	ctx := r.Context()
	err := a.change(ctx, user, "worker.credentials.revoke", host.label(), func(tx *sql.Tx) error {
		var active bool
		err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM jobs WHERE runner_host = ? AND runner_name IS NOT NULL)
            OR EXISTS(SELECT 1 FROM docker_hosts WHERE host = ? AND untracked_slots > 0)`, host.label(), host.label()).Scan(&active)
		if err != nil {
			return err
		}
		if active {
			return errWorkerRevokeInUse
		}
		deleted, err := tx.ExecContext(ctx, "DELETE FROM worker_authorities WHERE host = ?", name)
		if err != nil {
			return err
		}
		if count, err := deleted.RowsAffected(); err != nil || count != 1 {
			return cmp.Or(err, errWorkerNotEnrolled)
		}
		if _, err := tx.ExecContext(ctx, "DELETE FROM worker_enrollment_codes WHERE host = ?", name); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, "DELETE FROM worker_observations WHERE host = ?", name)
		return err
	})
	switch {
	case errors.Is(err, errPanelUnauthorized):
		http.Error(w, "You do not have access to this operation.", http.StatusForbidden)
	case errors.Is(err, errWorkerRevokeInUse), errors.Is(err, errWorkerNotEnrolled):
		http.Error(w, err.Error(), http.StatusConflict)
	case err != nil:
		http.Error(w, "Could not revoke the worker credentials.", http.StatusServiceUnavailable)
	default:
		worker.mu.Lock()
		worker.authority.Store(nil)
		worker.session, worker.seen, worker.snapshot = "", time.Time{}, workerObservation{}
		worker.mu.Unlock()
		worker.wakePoll()
		w.WriteHeader(http.StatusNoContent)
	}
}

func quoteWorkerArg(value string) string {
	return "'" + strings.ReplaceAll(value, "'", `'"'"'`) + "'"
}

func (f *workerFleet) enroll(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if !f.secureRequest(r) {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	name := r.PathValue("name")
	worker := f.hosts[name]
	code, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	var digest [32]byte
	if ok && validHex32(code) {
		digest = sha256.Sum256([]byte(code))
	}
	// An address over the limit is refused before the lookup, unless it
	// presents a code the panel issued recently.
	if wait, refused := f.failures.refused(r, digest); refused {
		tooManyFailures(w, wait)
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	if worker == nil || !ok || !validHex32(code) {
		f.refuseCredentials(w, r, digest)
		return
	}
	if f.db == nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	f.enrollmentMu.Lock()
	defer f.enrollmentMu.Unlock()
	ctx := r.Context()
	codeDigest := hex.EncodeToString(digest[:])
	var valid bool
	if err := f.db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM worker_enrollment_codes
            WHERE host = ? AND code_digest = ? AND expires_at > ?)`, name, codeDigest, time.Now().Unix()).Scan(&valid); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	// A code issued for an enrolled worker rotates its token; a file credential is never replaced from here.
	current := worker.authority.Load()
	if !valid || worker.fileCredential {
		f.refuseCredentials(w, r, digest)
		return
	}
	var request workerAuthority
	if err := decodeWorkerJSON(http.MaxBytesReader(w, r.Body, 1024), &request); err != nil ||
		!validEngineID(request.Engine) || !validHex32(request.Digest) {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	// A rotation keeps the engine, so the manager can still reconcile the runners this worker holds.
	if current != nil && request.Engine != current.Engine {
		w.WriteHeader(http.StatusPreconditionFailed)
		return
	}
	for _, other := range f.hosts {
		authority := other.authority.Load()
		if authority != nil && (authority.Digest == request.Digest || other != worker && authority.Engine == request.Engine) {
			w.WriteHeader(http.StatusConflict)
			return
		}
	}
	hosts := f.configured
	if ops := f.operations; ops != nil {
		ops.topology.RLock()
		defer ops.topology.RUnlock()
		hosts = ops.current.Load().runners.runtime.(*dockerFleet).hosts
	}
	probe, cancel := context.WithTimeout(ctx, dockerHostProbeTimeout)
	defer cancel()
	for _, host := range hosts {
		// The first enrollment already checked the engine of a rotating worker.
		if host.agentName() != "" || current != nil {
			continue
		}
		engine, err := host.engineID(probe)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		if engine == request.Engine {
			w.WriteHeader(http.StatusConflict)
			return
		}
	}
	tx, err := f.db.BeginTx(ctx, nil)
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	defer tx.Rollback()
	deleted, err := tx.ExecContext(ctx, "DELETE FROM worker_enrollment_codes WHERE host = ? AND code_digest = ? AND expires_at > ?",
		name, codeDigest, time.Now().Unix())
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if count, _ := deleted.RowsAffected(); count != 1 {
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	var added sql.Result
	if current == nil {
		added, err = tx.ExecContext(ctx, "INSERT INTO worker_authorities(host, engine, token_digest) VALUES (?, ?, ?) ON CONFLICT DO NOTHING",
			name, request.Engine, request.Digest)
	} else {
		added, err = tx.ExecContext(ctx, "UPDATE OR IGNORE worker_authorities SET token_digest = ? WHERE host = ? AND engine = ? AND token_digest = ?",
			request.Digest, name, current.Engine, current.Digest)
	}
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if count, _ := added.RowsAffected(); count != 1 {
		w.WriteHeader(http.StatusConflict)
		return
	}
	if err := auditWorkerEnrollment(ctx, tx, name, request.Engine, current == nil); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	if err := tx.Commit(); err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	worker.mu.Lock()
	worker.authority.Store(&request)
	if current != nil {
		// The old token no longer polls, so the restarted worker need not wait for its session to expire.
		worker.session = ""
	}
	worker.mu.Unlock()
	worker.wakePoll()
	w.WriteHeader(http.StatusNoContent)
}

// auditWorkerEnrollment records a used enrollment code as worker.enrollment.use, with the worker, its Docker engine and
// whether it was the first enrollment or a token rotation. A worker has no panel user, so the actor is 0. A queue
// without the panel tables, where no code can be issued, records nothing.
func auditWorkerEnrollment(ctx context.Context, tx *sql.Tx, name, engine string, first bool) error {
	var panel bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM sqlite_schema WHERE type = 'table' AND name = 'panel_audit')").Scan(&panel); err != nil || !panel {
		return err
	}
	kind := "rotation"
	if first {
		kind = "first enrollment"
	}
	return auditPanel(ctx, tx, 0, "worker.enrollment.use", "agent://"+name+" engine "+engine+" ("+kind+")")
}
