package app

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

func scrapeMetrics(m *fleetMetrics) string {
	var out strings.Builder
	m.writePrometheus(&out)
	return out.String()
}

func TestMetricsReportFreshnessAndBuildInfo(t *testing.T) {
	without := scrapeMetrics(&fleetMetrics{})
	for _, absent := range []string{"runquill_last_webhook_", "runquill_last_poll_", "runquill_backup_last_success_"} {
		if strings.Contains(without, absent) {
			t.Errorf("%s reported without its source:\n%s", absent, without)
		}
	}
	if !strings.Contains(without, "\nrunquill_build_info{version=\""+version+"\"} 1\n") {
		t.Errorf("missing build info:\n%s", without)
	}

	webhookAt := time.Unix(1_800_000_000, 0)
	panel := &panelState{snapshot: panelSnapshot{Webhook: true, Polling: true, LastWebhook: &webhookAt}}
	dir := t.TempDir()
	// A backup taken before a restart stands in until the next scheduled one succeeds.
	if err := os.WriteFile(filepath.Join(dir, backupObjectName(time.Unix(1_799_990_000, 0), true)), nil, 0600); err != nil {
		t.Fatal(err)
	}
	status := &backupStatus{}
	m := &fleetMetrics{panel: panel, backups: status, backupDir: dir}
	got := scrapeMetrics(m)
	for _, line := range []string{"runquill_last_webhook_timestamp_seconds 1800000000", "runquill_last_poll_timestamp_seconds 0",
		"runquill_backup_last_success_timestamp_seconds 1799990000", "# TYPE runquill_backup_last_success_timestamp_seconds gauge"} {
		if !strings.Contains(got, "\n"+line+"\n") {
			t.Errorf("missing %q in:\n%s", line, got)
		}
	}
	pollAt := time.Unix(1_800_000_050, 0)
	panel.markPoll(pollAt, true)
	status.update(func(s *backupSnapshot) { s.LastSuccess = time.Unix(1_800_000_100, 0) })
	got = scrapeMetrics(m)
	for _, line := range []string{"runquill_last_poll_timestamp_seconds 1800000050", "runquill_backup_last_success_timestamp_seconds 1800000100"} {
		if !strings.Contains(got, "\n"+line+"\n") {
			t.Errorf("missing %q in:\n%s", line, got)
		}
	}

	// Scheduled backups without any backup yet, and a panel without webhooks or polling.
	got = scrapeMetrics(&fleetMetrics{panel: &panelState{}, backups: &backupStatus{}, backupDir: t.TempDir()})
	if !strings.Contains(got, "\nrunquill_backup_last_success_timestamp_seconds 0\n") ||
		strings.Contains(got, "runquill_last_webhook_") || strings.Contains(got, "runquill_last_poll_") {
		t.Errorf("unexpected freshness metrics:\n%s", got)
	}
}

func TestMetricsCountFinishedJobsOnce(t *testing.T) {
	q := openUsageQueue(t, filepath.Join(t.TempDir(), "queue.sqlite3"))
	t.Cleanup(q.close)
	m := &fleetMetrics{}
	q.outcomes = &m.outcomes
	insert := func(id int64, conclusion, failure string) {
		j := usageFinishedJob(id, "owner/app", "h1", usageNow.Add(-time.Hour), time.Minute, time.Minute)
		j.failure = failure
		insertUsageJob(t, q, j)
		if _, err := q.Exec(`UPDATE jobs SET conclusion = nullif(?, '') WHERE job_id = ?`, conclusion, id); err != nil {
			t.Fatal(err)
		}
	}
	insert(1, "success", "")
	insert(2, "success", "")
	insert(3, "failure", "")
	insert(4, "", "not started within 24 hours")
	insert(5, "something_new", "")
	for range 2 {
		if err := rollupUsage(t.Context(), q, nil, usageNow); err != nil {
			t.Fatal(err)
		}
	}
	got := scrapeMetrics(m)
	want := "# TYPE runquill_jobs_finished_total counter\n" +
		"runquill_jobs_finished_total{outcome=\"failed\",conclusion=\"none\"} 1\n" +
		"runquill_jobs_finished_total{outcome=\"finished\",conclusion=\"failure\"} 1\n" +
		"runquill_jobs_finished_total{outcome=\"finished\",conclusion=\"other\"} 1\n" +
		"runquill_jobs_finished_total{outcome=\"finished\",conclusion=\"success\"} 2\n"
	if !strings.Contains(got, want) {
		t.Fatalf("job outcomes, want\n%s\nin:\n%s", want, got)
	}
}

// TestMetricsDocumented keeps docs/metrics.md and its Korean translation in step with the metric families
// a fully configured manager exposes.
func TestMetricsDocumented(t *testing.T) {
	n := notifyTestNew(t, notifyConfig{URL: "https://notify.invalid/hook"})
	m := &fleetMetrics{notify: n, elastic: newElasticState(elasticConfig{}), backend: "docker",
		panel: &panelState{snapshot: panelSnapshot{Webhook: true, Polling: true}}, backups: &backupStatus{}, backupDir: t.TempDir()}
	m.sample.Store(&fleetMetricSample{})
	seconds := int64(1)
	m.observeJob("default", &statusJobTiming{SchedulerMillis: &seconds, JITMillis: &seconds, RuntimeMillis: &seconds,
		GitHubAssignSeconds: &seconds, ExecutionSeconds: &seconds})
	var emitted []string
	for _, match := range regexp.MustCompile(`(?m)^# TYPE (runquill_\w+) `).FindAllStringSubmatch(scrapeMetrics(m), -1) {
		emitted = append(emitted, match[1])
	}
	for _, doc := range []string{"metrics.md", "metrics.ko.md"} {
		data, err := os.ReadFile(filepath.Join("..", "..", "docs", doc))
		if err != nil {
			t.Fatal(err)
		}
		var documented []string
		for _, name := range regexp.MustCompile(`runquill_\w+`).FindAllString(string(data), -1) {
			if strings.HasSuffix(name, "_") { // a prefix such as runquill_notifications_*
				continue
			}
			for _, suffix := range []string{"_bucket", "_sum", "_count"} {
				if trimmed, ok := strings.CutSuffix(name, suffix); ok && slices.Contains(emitted, trimmed) {
					name = trimmed
				}
			}
			documented = append(documented, name)
		}
		for _, name := range emitted {
			if !slices.Contains(documented, name) {
				t.Errorf("%s does not document %s", doc, name)
			}
		}
		for _, name := range documented {
			if !slices.Contains(emitted, name) {
				t.Errorf("%s documents %s, which is not exposed", doc, name)
			}
		}
	}
}
