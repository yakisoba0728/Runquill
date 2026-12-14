package app

import (
	"bytes"
	"database/sql"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Notification secrets are the webhook URLs and tokens themselves, so only a
// sealed backup holds them. Delivery records never leave the live queue, so a
// restored manager cannot send old notifications again.
func TestNotifySecretsOnlyInSealedBackups(t *testing.T) {
	ctx := t.Context()
	t.Setenv("RUNQUILL_OWNER", "owner")
	t.Setenv("RUNQUILL_APP_ID", "123")
	t.Setenv("RUNQUILL_BACKUP_PASSPHRASE", "")
	t.Setenv("RUNQUILL_BACKUP_PASSPHRASE_FILE", "")
	dir := t.TempDir()
	live := filepath.Join(dir, "live.sqlite3")
	q, err := openQueue(live)
	if err != nil {
		t.Fatal(err)
	}
	defer q.close()
	const secret = "https://hooks.slack.com/services/T000/B000/backup-secret-value"
	id := addNotifyChannel(t, q.DB, notifyKindSlack, notifyChannelSettings{Locale: notifyLocaleKorean}, map[string]string{notifySecretWebhookURL: secret})
	if _, err := q.Exec(`INSERT INTO incidents (kind, scope, severity, title, detail, opened_at, last_seen_at)
        VALUES ('host_offline', 'host:w1', 'critical', 'Host offline', '{}', 1, 1);
        INSERT INTO incident_notes (incident, author, at, body) VALUES (1, 101, 2, 'rebooting it');
        INSERT INTO notify_deliveries (uuid, channel, event, kind, severity, incident, message, status, next_at, created_at, updated_at)
        VALUES ('u', 1, 'host_offline', 'host_offline', 'critical', 1, '{}', 'pending', 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	count := func(db *sql.DB, table string) int {
		t.Helper()
		var n int
		if err := db.QueryRow("SELECT count(*) FROM " + table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	check := func(path string, secrets int) {
		t.Helper()
		db, err := openQueueDB(path, "ro")
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		for table, want := range map[string]int{"notify_channels": 1, "notify_secrets": secrets, "incidents": 1, "incident_notes": 1, "notify_deliveries": 0} {
			if got := count(db, table); got != want {
				t.Errorf("%s: %s has %d rows, want %d", filepath.Base(path), table, got, want)
			}
		}
	}

	plain := filepath.Join(dir, "plain.sqlite3")
	if err := backupQueue(ctx, io.Discard, live, plain); err != nil {
		t.Fatal(err)
	}
	check(plain, 0)
	if data, err := os.ReadFile(plain); err != nil || bytes.Contains(data, []byte("backup-secret-value")) {
		t.Fatalf("the unsealed backup holds the secret (%v)", err)
	}

	// A scheduled backup without a passphrase leaves the secrets out as well.
	scheduled := filepath.Join(dir, "scheduled")
	os.Mkdir(scheduled, 0o700)
	name, _, err := takeScheduledBackup(ctx, backupScheduleDeps{config: &backupScheduleConfig{dir: scheduled, keep: 2}, database: live}, time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	check(filepath.Join(scheduled, name), 0)

	// Restoring the unsealed backup brings the channel back without its secret.
	var out bytes.Buffer
	restored := filepath.Join(dir, "restored.sqlite3")
	if err := restoreQueueFrom(ctx, &out, plain, restored, "", true, false); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "enter the webhook URL, bot token or signing secret again for the restored notification channel") {
		t.Fatalf("restore output: %s", out.String())
	}
	db, err := openQueueDB(restored, "ro")
	if err != nil {
		t.Fatal(err)
	}
	targets, err := loadNotifyTargets(ctx, db, notifyConfig{}, nil)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	if restoredTarget := targets[id]; restoredTarget.channel != nil || !slices.Equal(restoredTarget.missing, []string{notifySecretWebhookURL}) ||
		restoredTarget.secretState[notifySecretWebhookURL].Set || restoredTarget.settings.Locale != notifyLocaleKorean {
		t.Fatalf("restored channel %+v", restoredTarget)
	}

	// A sealed backup keeps the secrets, and a sealed restore brings them back.
	passFile := filepath.Join(dir, "passphrase")
	os.WriteFile(passFile, []byte(testPassphrase), 0o600)
	sealed := filepath.Join(dir, "backup.sealed")
	if err := sealedBackupCommand(ctx, io.Discard, live, sealed, passFile); err != nil {
		t.Fatal(err)
	}
	if data, err := os.ReadFile(sealed); err != nil || bytes.Contains(data, []byte("backup-secret-value")) {
		t.Fatalf("the sealed backup is readable (%v)", err)
	}
	out.Reset()
	unsealed := filepath.Join(dir, "unsealed.sqlite3")
	if err := restoreQueueFrom(ctx, &out, sealed, unsealed, passFile, false, false); err != nil {
		t.Fatal(err)
	}
	check(unsealed, 1)
	if strings.Contains(out.String(), "Notification channel secrets") {
		t.Fatalf("sealed restore output: %s", out.String())
	}
	db, err = openQueueDB(unsealed, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	targets, err = loadNotifyTargets(ctx, db, notifyConfig{}, nil)
	if err != nil || targets[id].channel == nil || !slices.Contains(targets[id].secrets, secret) {
		t.Fatalf("sealed restore lost the secret: %v", err)
	}

	// A scheduled backup with a passphrase keeps them too.
	sealedScheduled := filepath.Join(dir, "sealed-scheduled")
	os.Mkdir(sealedScheduled, 0o700)
	cfg := &backupScheduleConfig{dir: sealedScheduled, keep: 2, passphrase: []byte(testPassphrase)}
	name, _, err = takeScheduledBackup(ctx, backupScheduleDeps{config: cfg, database: live}, time.Now(), []byte(testPassphrase))
	if err != nil {
		t.Fatal(err)
	}
	opened := filepath.Join(dir, "scheduled-restored.sqlite3")
	if err := restoreQueueFrom(ctx, io.Discard, filepath.Join(sealedScheduled, name), opened, passFile, false, false); err != nil {
		t.Fatal(err)
	}
	check(opened, 1)
}
