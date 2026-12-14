package app

import (
	"context"
	"database/sql"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/yakisoba0728/Runquill/internal/backupseal"
)

const (
	queueArchiveID = 0x52514241 // RQBA
	queueFencedID  = 0x5251464e // RQFN
	queueBackupV1  = 1
)

const queueBackupMetadata = `CREATE TABLE runquill_backup (owner TEXT NOT NULL, app_id TEXT NOT NULL)`
const queueBackupOptionalJobColumns = "jit_requested_ms jit_registered_ms runner_launch_ms launch_failures github_completed_at conclusion workflow_name head_branch"

var (
	errQueueBackupIdentity          = errors.New("queue backup belongs to another GitHub owner or app")
	errBackupVerificationPassphrase = errors.New("could not load the backup passphrase for verification")
	errBackupVerificationWorkspace  = errors.New("could not create a temporary directory beside the backup for verification")
	errPlaintextRestore             = errors.New("refusing to restore an unsealed backup while a backup passphrase is configured. Restore a sealed backup, or pass --allow-plaintext if you trust this file")
	errMislabeledSealedBackup       = errors.New("refusing to restore: the file name ends in .sealed, but the file does not start with the RQSEALED header, so it may be damaged or replaced. --allow-plaintext does not apply to this name. If you trust the file as an unsealed backup, rename it without .sealed and restore it with --allow-plaintext")
)

// backupVerifyPrefix names the private directory that holds an unsealed copy
// during verification. Dot-prefixed directories never match backupFileName.
const backupVerifyPrefix = ".runquill-verify-"

type queueBackupIdentity struct {
	owner, appID string
}

var queueBackupTables = []struct {
	name, columns string
	baseColumns   int
}{
	{"jobs", "sequence job_id repository repository_id installation_id route phase changed_at runner_name runner_id launched_at retry_at " +
		"retry_reason runner_host github_created_at discovered_at provisioned_at github_started_at discovery_source runner_cleaned_at runner_cleaned_host failure", 12},
	{"docker_hosts", "host cordoned untracked_slots", 2},
	{"repository_polls", "installation_id repository_id checked_at full_at active_at last_error", 6},
	{"operation_settings", "id revision policy", 3},
	{"worker_authorities", "host engine token_digest", 3},
	{"metric_series", "id name scope", 3},
	{"metric_points", "series resolution ts avg min max sum p50 p95 n", 10},
	{"incidents", "id kind scope severity title detail opened_at last_seen_at resolved_at occurrences acked_by acked_at silenced_until", 13},
	{"incident_notes", "id incident author at body", 5},
	{"notify_channels", "id name kind enabled settings created_at updated_at", 7},
	{"notify_secrets", "channel name value", 3},
	{"alert_config", "id revision document", 3},
	{"alert_silences", "id kind host pool repository comment ends_at created_by created_at", 9},
}

// queueCopyOmit names the credentials a queue copy leaves out. Unsealed
// backups never hold notification secrets, which are the webhook URLs and
// tokens themselves, and unsealed restores bring back neither kind.
type queueCopyOmit struct {
	workers       bool // worker_authorities
	notifySecrets bool // notify_secrets
}

// queueBackupFilters limits the rows a backup copies from a table. Backups keep only hourly points: a
// restored manager records finer ones again.
var queueBackupFilters = map[string]string{
	"metric_points": "resolution = " + strconv.Itoa(metricHour),
	// Ended silences hold nothing back, so backups leave them out.
	"alert_silences": "ends_at > CAST(strftime('%s', 'now') AS INTEGER)",
}

// queueBackupOptionalTables may be missing from an older queue or archive; the copy then leaves them empty.
var queueBackupOptionalTables = []string{"operation_settings", "worker_authorities", "metric_series", "metric_points",
	"incidents", "incident_notes", "notify_channels", "notify_secrets", "alert_config", "alert_silences"}

func runQueueBackup(ctx context.Context, out io.Writer, command string, args []string) error {
	flags := flag.NewFlagSet("runquill "+command, flag.ExitOnError)
	path := env("RUNQUILL_DB", "runquill.sqlite3")
	passphraseFile := flags.String("passphrase-file", "", "read the backup passphrase from this file instead of RUNQUILL_BACKUP_PASSPHRASE")
	if command == "backup" {
		destination := flags.String("output", "", "write a new private SQLite queue backup")
		seal := flags.Bool("seal", false, "encrypt the backup with the backup passphrase")
		upload := flags.Bool("upload", false, "upload the backup to the configured S3-compatible bucket")
		flags.Parse(args)
		if (*destination == "" && !*upload) || flags.NArg() != 0 || (*passphraseFile != "" && !*seal) {
			return errors.New("usage: runquill backup --output FILE [--seal [--passphrase-file FILE]] or runquill backup --upload [--output FILE] [--seal [--passphrase-file FILE]]")
		}
		if *upload {
			return uploadBackupCommand(ctx, out, path, *destination, *seal, *passphraseFile)
		}
		if !*seal {
			return backupQueue(ctx, out, path, *destination)
		}
		return sealedBackupCommand(ctx, out, path, *destination, *passphraseFile)
	}

	source := flags.String("from", "", "prepare a recovery queue from this backup")
	remote := flags.String("from-s3", "", "prepare a recovery queue from this backup in the configured S3-compatible bucket")
	activate := flags.Bool("activate", false, "lift the recovery fence after stopping the previous fleet and checking its runners")
	allowPlaintext := flags.Bool("allow-plaintext", false, "restore an unsealed backup although a backup passphrase is configured")
	dropWorkers := flags.Bool("drop-worker-credentials", false, "leave out enrolled outbound worker credentials, so every panel-enrolled worker must enroll again")
	flags.Parse(args)
	chosen := 0
	for _, set := range []bool{*source != "", *remote != "", *activate} {
		if set {
			chosen++
		}
	}
	if flags.NArg() != 0 || chosen != 1 || (*activate && (*passphraseFile != "" || *allowPlaintext || *dropWorkers)) {
		return errors.New("usage: runquill restore --from FILE [--passphrase-file FILE] [--allow-plaintext] [--drop-worker-credentials], runquill restore --from-s3 KEY [--passphrase-file FILE] [--allow-plaintext] [--drop-worker-credentials] or runquill restore --activate")
	}
	if *activate {
		return activateQueue(ctx, out, path)
	}
	if *remote != "" {
		return restoreFromS3Command(ctx, out, *remote, path, *passphraseFile, *allowPlaintext, *dropWorkers)
	}
	return restoreQueueFrom(ctx, out, *source, path, *passphraseFile, *allowPlaintext, *dropWorkers)
}

func sealedBackupCommand(ctx context.Context, out io.Writer, source, destination, passphraseFile string) error {
	identity, err := currentQueueBackupIdentity()
	if err != nil {
		return err
	}
	passphrase, err := backupPassphrase(os.Getenv, passphraseFile)
	if err != nil {
		return err
	}
	if err := sealedQueueBackup(ctx, source, destination, identity, passphrase); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Created sealed Runquill queue backup %s.\n", destination)
	return err
}

// backupQueue writes an unsealed backup, without notification secrets.
func backupQueue(ctx context.Context, out io.Writer, source, destination string) error {
	identity, err := currentQueueBackupIdentity()
	if err != nil {
		return err
	}
	if err := publishQueueCopy(ctx, source, destination, identity, queueArchiveID, queueCopyOmit{notifySecrets: true}); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Created Runquill queue backup %s.\n", destination)
	return err
}

func restoreQueue(ctx context.Context, out io.Writer, source, destination string) error {
	return restoreQueueFrom(ctx, out, source, destination, "", false, false)
}

// restoreQueueFrom accepts a plain or sealed backup. A sealed one is fully
// authenticated into a private temporary file before the restore starts.
// A plain one is unauthenticated, so it is refused while a passphrase is
// configured unless allowPlaintext is set, and it never restores worker credentials.
// A sealed one restores them unless dropWorkers is set, and names the workers
// whose credentials came back, because a worker revoked or rotated after the
// backup can authenticate with its old token again.
func restoreQueueFrom(ctx context.Context, out io.Writer, source, destination, passphraseFile string, allowPlaintext, dropWorkers bool) error {
	identity, err := currentQueueBackupIdentity()
	if err != nil {
		return err
	}
	path, err := filepath.Abs(destination)
	if err != nil {
		return err
	}
	lock, err := lockQueue(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	sealed, err := isSealedBackup(source)
	if err != nil {
		return err
	}
	if !sealed && strings.HasSuffix(strings.ToLower(source), ".sealed") {
		return errMislabeledSealedBackup
	}
	if sealed {
		passphrase, err := backupPassphrase(os.Getenv, passphraseFile)
		if err != nil {
			return err
		}
		if len(passphrase) == 0 {
			return backupseal.ErrMissingPassphrase
		}
		if err := checkNewQueuePath(path); err != nil {
			return err
		}
		staging, err := os.MkdirTemp(filepath.Dir(path), ".runquill-unseal-*")
		if err != nil {
			return err
		}
		defer os.RemoveAll(staging)
		plain := filepath.Join(staging, "queue.sqlite3")
		if err := unsealFileTo(ctx, source, plain, passphrase); err != nil {
			return err
		}
		source = plain
	} else if !allowPlaintext && (passphraseFile != "" || os.Getenv("RUNQUILL_BACKUP_PASSPHRASE") != "" || os.Getenv("RUNQUILL_BACKUP_PASSPHRASE_FILE") != "") {
		// Any configured source counts, even an unreadable or empty one, so the check fails closed.
		return errPlaintextRestore
	}
	dropWorkers = dropWorkers || !sealed
	if err := publishQueueCopy(ctx, source, path, identity, queueFencedID, queueCopyOmit{workers: dropWorkers, notifySecrets: !sealed}); err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "Prepared recovery queue %s. Stop the prior manager, check for outstanding runners, then run restore --activate with RUNQUILL_DB set to this queue.\n", path); err != nil {
		return err
	}
	if !sealed {
		if channels, err := restoredNotifyChannels(ctx, path); err != nil {
			return err
		} else if channels > 0 {
			which := "the restored notification channel"
			if channels > 1 {
				which = fmt.Sprintf("each of the %d restored notification channels", channels)
			}
			if _, err := fmt.Fprintf(out, "Notification channel secrets are never in an unsealed backup. After activation, enter the webhook URL, bot token or signing secret again for %s with PUT /api/notify/channels/{id}. A channel without its secret sends nothing.\n", which); err != nil {
				return err
			}
		}
	}
	if dropWorkers {
		reason := "this unsealed backup"
		if sealed {
			reason = "this backup because of --drop-worker-credentials"
		}
		_, err = fmt.Fprintf(out, "Enrolled outbound worker credentials were not restored from %s. After activation, issue a new enrollment code for each panel-enrolled worker, stop that worker, and run the enroll command with its existing token file.\n", reason)
		return err
	}
	hosts, err := restoredWorkerHosts(ctx, path)
	if err != nil || len(hosts) == 0 {
		return err
	}
	_, err = fmt.Fprintf(out, "WARNING: restored enrolled outbound worker credentials for %s as they were at the backup. "+
		"A worker whose credentials you rotated or revoked after this backup can use its old token again. "+
		"After activation, revoke such a worker on Hosts or enroll it again, or restore with --drop-worker-credentials to enroll every worker again.\n",
		strings.Join(hosts, ", "))
	return err
}

// restoredNotifyChannels counts the notification channels a prepared queue holds.
func restoredNotifyChannels(ctx context.Context, path string) (int, error) {
	db, err := openQueueDB(path, "ro")
	if err != nil {
		return 0, err
	}
	defer db.Close()
	var count int
	if err := db.QueryRowContext(ctx, "SELECT count(*) FROM notify_channels").Scan(&count); err != nil {
		return 0, fmt.Errorf("count restored notification channels: %w", err)
	}
	return count, nil
}

// restoredWorkerHosts lists the workers whose credentials a prepared queue holds.
func restoredWorkerHosts(ctx context.Context, path string) ([]string, error) {
	db, err := openQueueDB(path, "ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	rows, err := db.QueryContext(ctx, "SELECT host FROM worker_authorities ORDER BY host")
	if err != nil {
		return nil, fmt.Errorf("list restored worker credentials: %w", err)
	}
	defer rows.Close()
	var hosts []string
	for rows.Next() {
		var host string
		if err := rows.Scan(&host); err != nil {
			return nil, err
		}
		hosts = append(hosts, host)
	}
	return hosts, rows.Err()
}

func publishQueueCopy(ctx context.Context, source, destination string, identity queueBackupIdentity, artifactID int, omit queueCopyOmit) error {
	source, err := filepath.Abs(source)
	if err != nil {
		return err
	}
	destination, err = filepath.Abs(destination)
	if err != nil {
		return err
	}
	if err := validateQueueFile(source); err != nil {
		return err
	}
	if err := checkNewQueuePath(destination); err != nil {
		return err
	}

	parent := filepath.Dir(destination)
	staging, err := os.MkdirTemp(parent, ".runquill-queue-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(staging)
	target := filepath.Join(staging, "queue.sqlite3")
	file, err := os.OpenFile(target, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer file.Close()
	if err := copyQueueFile(ctx, source, target, identity, artifactID, omit); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := checkNewQueuePath(destination); err != nil {
		return err
	}
	// Link publishes a complete snapshot without overwriting another writer's file.
	if err := os.Link(target, destination); err != nil {
		return fmt.Errorf("publish queue file: %w", err)
	}
	dir, err := os.Open(parent)
	if err != nil {
		return fmt.Errorf("published %s but could not open its directory for sync: %w", destination, err)
	}
	defer dir.Close()
	if err := dir.Sync(); err != nil {
		return fmt.Errorf("published %s but could not sync its directory: %w", destination, err)
	}
	return nil
}

func checkNewQueuePath(path string) error {
	// A leftover journal can apply an old database's writes to a newly published file.
	for _, suffix := range []string{"", "-wal", "-shm", "-journal"} {
		if _, err := os.Lstat(path + suffix); !errors.Is(err, os.ErrNotExist) {
			if err == nil {
				return fmt.Errorf("%s already exists. Choose a new database path", path+suffix)
			}
			return err
		}
	}
	return nil
}

func copyQueueFile(ctx context.Context, source, target string, identity queueBackupIdentity, artifactID int, omit queueCopyOmit) error {
	db, err := openQueueDB(target, "rw")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, schema); err != nil {
		return err
	}
	if err := (&queue{DB: db}).migrate(); err != nil {
		return err
	}
	if err := migrateMetricSeries(ctx, db); err != nil {
		return err
	}
	sourceURI := url.URL{Scheme: "file", Path: source, RawQuery: "mode=ro"}
	if _, err := db.ExecContext(ctx, "PRAGMA trusted_schema=OFF"); err != nil {
		return err
	}
	if _, err := db.ExecContext(ctx, "ATTACH DATABASE ? AS source", sourceURI.String()); err != nil {
		return fmt.Errorf("open source queue: %w", err)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var sourceID int
	if err := tx.QueryRowContext(ctx, "PRAGMA source.application_id").Scan(&sourceID); err != nil {
		return err
	}
	if artifactID == queueFencedID {
		if err := validateQueueArchive(ctx, tx, "source", sourceID, identity); err != nil {
			return err
		}
	} else if sourceID != 0 {
		return errors.New("back up an active Runquill queue; this file has another format")
	}

	// Copy a single read snapshot of the allowlisted queue data. Do not copy
	// enrollment codes, sessions, the notification outbox or other credentials.
	for _, table := range queueBackupTables {
		if omit.workers && table.name == "worker_authorities" || omit.notifySecrets && table.name == "notify_secrets" {
			continue
		}
		columns := strings.Fields(table.columns)
		required := table.baseColumns
		if artifactID == queueFencedID {
			required = len(columns)
		}
		if table.name == "jobs" {
			// Earlier version 1 backups have no stage timing columns.
			columns = append(columns, strings.Fields(queueBackupOptionalJobColumns)...)
		}
		if err := copyQueueTable(ctx, tx, table.name, columns, required, artifactID == queueFencedID, queueBackupFilters[table.name]); err != nil {
			return fmt.Errorf("copy queue table %s: %w", table.name, err)
		}
	}
	var foreignOwner bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM jobs
	    WHERE instr(repository, '/') = 0 OR lower(substr(repository, 1, instr(repository, '/') - 1)) <> ?)`, identity.owner).
		Scan(&foreignOwner); err != nil {
		return err
	}
	if foreignOwner {
		return errors.New("queue contains jobs for another account. Check RUNQUILL_DB and RUNQUILL_OWNER")
	}
	if _, err := tx.ExecContext(ctx, queueBackupMetadata); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "INSERT INTO runquill_backup VALUES (?, ?)", identity.owner, identity.appID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, fmt.Sprintf("PRAGMA application_id=%d; PRAGMA user_version=%d", artifactID, queueBackupV1)); err != nil {
		return err
	}
	return tx.Commit()
}

func copyQueueTable(ctx context.Context, tx *sql.Tx, name string, columns []string, required int, fullSchema bool, where string) error {
	var kind string
	err := tx.QueryRowContext(ctx, "SELECT type FROM pragma_table_list(?) WHERE schema='source' AND name=?", name, name).Scan(&kind)
	if errors.Is(err, sql.ErrNoRows) && (slices.Contains(queueBackupOptionalTables, name) || name != "jobs" && !fullSchema) {
		return nil
	}
	if err != nil {
		return err
	}
	if kind != "table" {
		return errors.New("expected a regular SQLite table")
	}
	rows, err := tx.QueryContext(ctx, "SELECT name FROM pragma_table_info(?, 'source')", name)
	if err != nil {
		return err
	}
	defer rows.Close()
	available := make(map[string]bool)
	for rows.Next() {
		var column string
		if err := rows.Scan(&column); err != nil {
			return err
		}
		available[column] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	present := make([]string, 0, len(columns))
	for index, column := range columns {
		if available[column] {
			present = append(present, column)
		} else if index < required {
			return fmt.Errorf("missing queue column %s", column)
		}
	}
	list := strings.Join(present, ",")
	if where != "" {
		where = " WHERE " + where
	}
	_, err = tx.ExecContext(ctx, "INSERT INTO main."+name+" ("+list+") SELECT "+list+" FROM source."+name+where)
	return err
}

// validateQueueArchive checks the archive attached as schema ("source" or "main").
func validateQueueArchive(ctx context.Context, tx *sql.Tx, schema string, sourceID int, identity queueBackupIdentity) error {
	if sourceID != queueArchiveID {
		return errors.New("input is not a Runquill queue backup")
	}
	var format int
	if err := tx.QueryRowContext(ctx, "PRAGMA "+schema+".user_version").Scan(&format); err != nil {
		return err
	}
	if format != queueBackupV1 {
		return fmt.Errorf("unsupported Runquill queue backup version %d", format)
	}
	var check string
	if err := tx.QueryRowContext(ctx, "PRAGMA "+schema+".integrity_check(1)").Scan(&check); err != nil {
		return err
	}
	if check != "ok" {
		return errors.New("queue backup failed the SQLite integrity check")
	}
	return checkQueueBackupIdentity(ctx, tx, schema, identity)
}

// verifyQueueBackup applies the restore checks to a finished backup file.
func verifyQueueBackup(ctx context.Context, path string, identity queueBackupIdentity) error {
	if err := validateQueueFile(path); err != nil {
		return err
	}
	db, err := openQueueDB(path, "ro")
	if err != nil {
		return err
	}
	defer db.Close()
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(ctx, "PRAGMA trusted_schema=OFF"); err != nil {
		return err
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id int
	if err := tx.QueryRowContext(ctx, "PRAGMA main.application_id").Scan(&id); err != nil {
		return fmt.Errorf("verify queue backup: %w", err)
	}
	if err := validateQueueArchive(ctx, tx, "main", id, identity); err != nil {
		return fmt.Errorf("verify queue backup: %w", err)
	}
	return nil
}

func verifyLocalBackup(ctx context.Context, path string) error {
	identity, err := currentQueueBackupIdentity()
	if err != nil {
		return err
	}
	if strings.HasSuffix(path, ".sealed") {
		passphrase, err := backupPassphrase(os.Getenv, "")
		if err != nil || backupseal.CheckPassphrase(passphrase) != nil {
			return errBackupVerificationPassphrase
		}
		// Unseal beside the backup, not in the system temporary directory, which
		// may be a small tmpfs. Without a writable backup directory, fail rather
		// than put plaintext elsewhere.
		removeStaleVerifyDirs(filepath.Dir(path))
		dir, err := os.MkdirTemp(filepath.Dir(path), backupVerifyPrefix+"*")
		if err != nil {
			return fmt.Errorf("%w: %w", errBackupVerificationWorkspace, err)
		}
		defer os.RemoveAll(dir)
		plain := filepath.Join(dir, "queue.sqlite3")
		if err := unsealFileTo(ctx, path, plain, passphrase); err != nil {
			return err
		}
		path = plain
	}
	return verifyQueueBackup(ctx, path, identity)
}

// removeStaleVerifyDirs deletes verification directories an interrupted check
// left. A running check ends within panelBackupTimeout, so younger ones stay.
func removeStaleVerifyDirs(dir string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		if !entry.IsDir() || !strings.HasPrefix(entry.Name(), backupVerifyPrefix) {
			continue
		}
		if info, err := entry.Info(); err == nil && time.Since(info.ModTime()) > 2*panelBackupTimeout {
			os.RemoveAll(filepath.Join(dir, entry.Name()))
		}
	}
}

func currentQueueBackupIdentity() (queueBackupIdentity, error) {
	id := queueBackupIdentity{
		owner: strings.ToLower(strings.TrimSpace(os.Getenv("RUNQUILL_OWNER"))),
		appID: strings.TrimSpace(os.Getenv("RUNQUILL_APP_ID")),
	}
	if !setupLogin.MatchString(id.owner) || id.appID == "" {
		return id, errors.New("set RUNQUILL_OWNER and RUNQUILL_APP_ID to identify the queue's GitHub App")
	}
	return id, nil
}

func checkQueueBackupIdentity(ctx context.Context, tx *sql.Tx, database string, expected queueBackupIdentity) error {
	var owner, appID string
	if err := tx.QueryRowContext(ctx, "SELECT owner,app_id FROM "+database+".runquill_backup").Scan(&owner, &appID); err != nil {
		return fmt.Errorf("read queue backup identity: %w", err)
	}
	if owner != expected.owner || appID != expected.appID {
		return errQueueBackupIdentity
	}
	return nil
}

func validateQueueFile(path string) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() || info.Size() == 0 {
		return fmt.Errorf("expected a SQLite queue file at %s", path)
	}
	return nil
}

func checkQueueReady(path string) error {
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return nil
	} else if err != nil {
		return err
	}
	db, err := openQueueDB(path, "ro")
	if err != nil {
		return err
	}
	defer db.Close()
	var id int
	if err := db.QueryRow("PRAGMA application_id").Scan(&id); err != nil {
		return err
	}
	switch id {
	case 0:
		return nil
	case queueArchiveID:
		return errors.New("restore the Runquill queue backup to a new queue before starting the manager")
	case queueFencedID:
		return errors.New("the restored queue is fenced. Stop the prior manager and check its runners before running restore --activate")
	default:
		return errors.New("the database has an unexpected SQLite application ID")
	}
}

func activateQueue(ctx context.Context, out io.Writer, path string) error {
	identity, err := currentQueueBackupIdentity()
	if err != nil {
		return err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return err
	}
	lock, err := lockQueue(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := validateQueueFile(path); err != nil {
		return err
	}
	db, err := openQueueDB(path, "rw")
	if err != nil {
		return err
	}
	defer db.Close()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var id, format int
	if err := tx.QueryRowContext(ctx, "PRAGMA application_id").Scan(&id); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, "PRAGMA user_version").Scan(&format); err != nil {
		return err
	}
	if id != queueFencedID || format != queueBackupV1 {
		return errors.New("activate a prepared Runquill recovery queue")
	}
	if err := checkQueueBackupIdentity(ctx, tx, "main", identity); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, "DROP TABLE runquill_backup; PRAGMA application_id=0; PRAGMA user_version=0"); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	_, err = fmt.Fprintf(out, "Activated recovery queue %s. Start the manager with this RUNQUILL_DB.\n", path)
	return err
}
