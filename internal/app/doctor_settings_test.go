package app

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type doctorReports map[string]error

func (r doctorReports) report(name string, err error) { r[name] = err }

func TestDoctorChecksSettingsThatStopTheManager(t *testing.T) {
	for _, name := range []string{"RUNQUILL_BACKUP_INTERVAL", "RUNQUILL_BACKUP_DIR", "RUNQUILL_BACKUP_KEEP", "RUNQUILL_BACKUP_PASSPHRASE",
		"RUNQUILL_BACKUP_PASSPHRASE_FILE", "RUNQUILL_BACKUP_S3_ENDPOINT", "RUNQUILL_BACKUP_S3_BUCKET", "RUNQUILL_NOTIFY_URL",
		"RUNQUILL_NOTIFY_FORMAT", "RUNQUILL_NOTIFY_COOLDOWN", "RUNQUILL_NOTIFY_STALL_AFTER", "RUNQUILL_ELASTIC", "RUNQUILL_JOB_RESOURCES",
		"RUNQUILL_METRICS_ADDR", "RUNQUILL_METRICS_TOKEN_FILE"} {
		t.Setenv(name, "")
	}
	reports := doctorReports{}
	checkManagerSettings(t.Context(), reports.report, func(string) {})
	if len(reports) != 0 {
		t.Fatalf("unset settings reported: %v", reports)
	}

	backups := filepath.Join(t.TempDir(), "backups")
	for _, test := range []struct {
		check, failing string
		set            map[string]string
		fix            map[string]string
	}{
		{"scheduled backups (RUNQUILL_BACKUP_*)", "at least 1m",
			map[string]string{"RUNQUILL_BACKUP_INTERVAL": "30s", "RUNQUILL_BACKUP_DIR": backups},
			map[string]string{"RUNQUILL_BACKUP_INTERVAL": "24h"}},
		{"scheduled backups (RUNQUILL_BACKUP_*)", "RUNQUILL_BACKUP_S3_BUCKET",
			map[string]string{"RUNQUILL_BACKUP_INTERVAL": "24h", "RUNQUILL_BACKUP_DIR": backups, "RUNQUILL_BACKUP_S3_ENDPOINT": "https://s3.invalid"},
			map[string]string{"RUNQUILL_BACKUP_S3_ENDPOINT": ""}},
		{"notifications (RUNQUILL_NOTIFY_*)", "must use https",
			map[string]string{"RUNQUILL_NOTIFY_URL": "http://hooks.invalid/secret-path"},
			map[string]string{"RUNQUILL_NOTIFY_URL": "https://hooks.invalid/secret-path"}},
		{"elastic limits (RUNQUILL_ELASTIC*)", "off, observe or apply",
			map[string]string{"RUNQUILL_ELASTIC": "sometimes"},
			map[string]string{"RUNQUILL_ELASTIC": "observe"}},
		{"metrics listener (RUNQUILL_METRICS_*)", "RUNQUILL_METRICS_TOKEN_FILE is required",
			map[string]string{"RUNQUILL_METRICS_ADDR": "0.0.0.0:9090"},
			map[string]string{"RUNQUILL_METRICS_ADDR": "127.0.0.1:9090"}},
	} {
		t.Run(test.check+" "+test.failing, func(t *testing.T) {
			for name, value := range test.set {
				t.Setenv(name, value)
			}
			reports := doctorReports{}
			checkManagerSettings(t.Context(), reports.report, func(string) {})
			if err, ok := reports[test.check]; !ok || err == nil || !strings.Contains(err.Error(), test.failing) {
				t.Fatalf("got %v, want %q to fail with %q", reports, test.check, test.failing)
			}
			if strings.Contains(reports[test.check].Error(), "secret-path") {
				t.Fatal("doctor exposed the notification URL")
			}
			for name, value := range test.fix {
				t.Setenv(name, value)
			}
			reports = doctorReports{}
			checkManagerSettings(t.Context(), reports.report, func(string) {})
			if err, ok := reports[test.check]; !ok || err != nil || len(reports) != 1 {
				t.Fatalf("got %v, want only %q to pass", reports, test.check)
			}
		})
	}
}

func TestDoctorDoesNotCreateTheBackupDirectory(t *testing.T) {
	for _, name := range []string{"RUNQUILL_BACKUP_KEEP", "RUNQUILL_BACKUP_PASSPHRASE", "RUNQUILL_BACKUP_PASSPHRASE_FILE",
		"RUNQUILL_BACKUP_S3_ENDPOINT", "RUNQUILL_BACKUP_S3_BUCKET"} {
		t.Setenv(name, "")
	}
	dir := filepath.Join(t.TempDir(), "backups")
	t.Setenv("RUNQUILL_BACKUP_DIR", dir)
	for _, test := range []struct {
		interval string
		pass     bool
	}{{"24h", true}, {"30s", false}} {
		t.Setenv("RUNQUILL_BACKUP_INTERVAL", test.interval)
		reports := doctorReports{}
		var infos []string
		checkBackupSettings(reports.report, func(line string) { infos = append(infos, line) })
		if err, ok := reports["scheduled backups (RUNQUILL_BACKUP_*)"]; !ok || (err == nil) != test.pass {
			t.Fatalf("interval %s: %v", test.interval, reports)
		}
		if want := test.pass; want != (len(infos) == 1 && strings.Contains(infos[0], dir+" does not exist yet")) {
			t.Fatalf("interval %s: notes %v", test.interval, infos)
		}
		if _, err := os.Stat(dir); err == nil {
			t.Fatal("doctor created RUNQUILL_BACKUP_DIR")
		}
	}
	// An existing directory is checked in place and needs no note.
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("RUNQUILL_BACKUP_INTERVAL", "24h")
	reports := doctorReports{}
	checkBackupSettings(reports.report, func(line string) { t.Errorf("unexpected note %q", line) })
	if err, ok := reports["scheduled backups (RUNQUILL_BACKUP_*)"]; !ok || err != nil {
		t.Fatalf("existing directory: %v", reports)
	}
}

func TestDoctorChecksQueueIntegrity(t *testing.T) {
	path := filepath.Join(t.TempDir(), "queue.sqlite3")
	t.Setenv("RUNQUILL_DB", path)
	reports := doctorReports{}
	checkQueueIntegrity(t.Context(), reports.report)
	if len(reports) != 0 {
		t.Fatalf("a missing queue was checked: %v", reports)
	}
	q, err := openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	q.close()
	checkQueueIntegrity(t.Context(), reports.report)
	if err, ok := reports["queue database integrity"]; !ok || err != nil {
		t.Fatalf("intact queue: %v", reports)
	}

	data, err := os.ReadFile(path)
	if err != nil || len(data) < 3*4096 {
		t.Fatalf("queue database of %d bytes: %v", len(data), err)
	}
	copy(data[4096:], bytes.Repeat([]byte{0xa5}, 2*4096)) // overwrite table pages, keep the header
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	reports = doctorReports{}
	checkQueueIntegrity(t.Context(), reports.report)
	if err := reports["queue database integrity"]; err == nil {
		t.Fatalf("damaged queue passed: %v", reports)
	}
}
