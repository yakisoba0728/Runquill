package app

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestPanelAlertRulesPermissionsAndDefaults(t *testing.T) {
	f, n, _, _ := newNotifyPanelFixture(t, notifyConfig{StallAfter: 4 * time.Minute, Cooldown: 20 * time.Minute})
	read, admin := notifyPanelToken(f, "operator", "fleet:read"), notifyPanelToken(f, "admin", "fleet:read")

	// Anyone who can read the fleet reads the rules; with nothing saved they follow RUNQUILL_NOTIFY_*.
	for _, who := range []string{"viewer", read} {
		rec := f.call("GET", "/api/alerts/rules", "", who, false)
		f.expect(rec, http.StatusOK)
		var rules alertRulesResponse
		json.Unmarshal(rec.Body.Bytes(), &rules)
		if rules.Revision != 0 || len(rules.Rules) != 0 || rules.MaxRules != 50 || len(rules.Defaults) != len(incidentKindNames)-1 {
			t.Fatalf("rules %s", rec.Body)
		}
		for _, rule := range rules.Defaults {
			switch {
			case rule.Cooldown != "20m" || rule.Override != nil || len(rule.Channels) != 0:
				t.Errorf("%s: %+v", rule.Kind, rule)
			case rule.Kind == incidentQueueStalled && rule.Thresholds.After != "4m":
				t.Errorf("queue_stalled after %q", rule.Thresholds.After)
			case rule.Kind == incidentLaunchFailing && (*rule.Thresholds.Count != 3 || rule.Thresholds.Window != "10m"):
				t.Errorf("launch_failing %+v", rule.Thresholds)
			case (rule.Kind == incidentJobConclusion || rule.Kind == incidentAudit) == rule.Enabled:
				t.Errorf("%s enabled %v", rule.Kind, rule.Enabled)
			}
		}
	}
	f.expect(f.call("GET", "/api/alerts/rules", "", "", false), http.StatusUnauthorized)

	// Only an administrator's session saves them.
	body := `{"defaults":{"queue_stalled":{"severity":"critical","thresholds":{"after":"15m"}}},"rules":[]}`
	for _, who := range []string{"viewer", "operator", read, admin} {
		f.expect(f.call("PUT", "/api/alerts/rules", body, who, true), http.StatusForbidden)
	}
	f.expect(f.call("PUT", "/api/alerts/rules", body, "admin", false), http.StatusForbidden) // no Origin
	rec := f.call("PUT", "/api/alerts/rules", body, "admin", true)
	f.expect(rec, http.StatusOK)
	if got := n.StallAfter(); got != 15*time.Minute {
		t.Fatalf("StallAfter %s, want the saved value over RUNQUILL_NOTIFY_STALL_AFTER", got)
	}
	if rule := n.rule(incidentQueueStalled); rule.Severity != severityCritical || rule.Cooldown != 20*time.Minute {
		t.Fatalf("queue_stalled rule %+v", rule)
	}
	if got := auditActions(f); !strings.Contains(got, "alerts.rules.update revision 1: 1 default rules changed, 0 threshold rules") {
		t.Fatalf("audit %s", got)
	}
	// Saving the same revision again fails once it moved on.
	f.expect(f.call("PUT", "/api/alerts/rules", `{"revision":0,"rules":[]}`, "admin", true), http.StatusConflict)
	f.expect(f.call("PUT", "/api/alerts/rules", `{"revision":1,"rules":[]}`, "admin", true), http.StatusOK)
	if got := n.StallAfter(); got != 4*time.Minute {
		t.Fatalf("StallAfter %s after the change was removed", got)
	}
}

func TestPanelAlertRulesValidate(t *testing.T) {
	f, n, _, _ := newNotifyPanelFixture(t, notifyConfig{})
	channel := addNotifyChannel(t, f.q.DB, notifyKindWebhook, notifyChannelSettings{URL: "https://hooks.example.com/x"},
		map[string]string{notifySecretSigningSecret: "0123456789abcdef0123"})
	rule := func(extra string) string {
		return `{"rules":[{"name":"Slow GPU queue","series":"queue.oldest_wait","scope":"pool:gpu","agg":"max","op":">","threshold":600` + extra + `}]}`
	}
	for _, test := range []struct{ body, want string }{
		{`{"defaults":{"nope":{}}}`, errAlertKind.Error()},
		{`{"defaults":{"rule":{}}}`, errAlertKind.Error()},
		{`{"defaults":{"queue_stalled":{"severity":"loud"}}}`, errAlertSeverity.Error()},
		{`{"defaults":{"queue_stalled":{"thresholds":{"ratio":0.5}}}}`, errAlertThreshold.Error()},
		{`{"defaults":{"queue_stalled":{"thresholds":{"after":"10s"}}}}`, errAlertThreshold.Error()},
		{`{"defaults":{"capacity_saturated":{"thresholds":{"ratio":1.5}}}}`, errAlertThreshold.Error()},
		{`{"defaults":{"launch_failing":{"thresholds":{"count":0}}}}`, errAlertThreshold.Error()},
		{`{"defaults":{"host_offline":{"cooldown":"10s"}}}`, errAlertCooldown.Error()},
		{`{"defaults":{"host_offline":{"channels":[999]}}}`, errAlertChannels.Error()},
		{`{"defaults":{"job_conclusion":{"enabled":true}}}`, errAlertRepositories.Error()},
		{`{"defaults":{"job_conclusion":{"thresholds":{"repositories":["not a repository"]}}}}`, errAlertRepositories.Error()},
		{rule(`,"id":99`), errAlertRuleID.Error()},
		{strings.Replace(rule(""), `"Slow GPU queue"`, `""`, 1), errAlertRuleName.Error()},
		{strings.Replace(rule(""), "queue.oldest_wait", "queue.nothing", 1), errAlertRuleSeries.Error()},
		{strings.Replace(rule(""), `"max"`, `"p95"`, 1), errAlertRuleSeries.Error()},
		{strings.Replace(rule(""), "pool:gpu", "host:a", 1), errAlertRuleSeries.Error()},
		{strings.Replace(rule(""), `">"`, `"=="`, 1), errAlertRuleOp.Error()},
		{rule(`,"for":"25h"`), errAlertRuleFor.Error()},
		{rule(`,"severity":"loud"`), errAlertSeverity.Error()},
		{`{"rules":[` + strings.Repeat(`{"name":"r","series":"queue.ready","agg":"max","op":">","threshold":1},`, 50) +
			`{"name":"r","series":"queue.ready","agg":"max","op":">","threshold":1}]}`, errAlertRules.Error()},
	} {
		rec := f.call("PUT", "/api/alerts/rules", test.body, "admin", true)
		if rec.Code != http.StatusBadRequest || strings.TrimSpace(rec.Body.String()) != test.want {
			t.Errorf("%s: %d %s", test.body, rec.Code, rec.Body)
		}
	}

	// Rules keep their IDs, new rules are numbered after every ID used before, and values are normalized.
	body := `{"defaults":{"job_conclusion":{"enabled":true,"channels":[%d,0,%d],"thresholds":{"repositories":["Owner/App","owner/app"]}}},
        "rules":[` + strings.TrimSuffix(strings.TrimPrefix(rule(`,"for":"900s","channels":[%d],"cooldown":"60m"`), `{"rules":[`), `]}`) + `]}`
	rec := f.call("PUT", "/api/alerts/rules", fmt.Sprintf(body, channel, channel, channel), "admin", true)
	f.expect(rec, http.StatusOK)
	var saved alertRulesResponse
	json.Unmarshal(rec.Body.Bytes(), &saved)
	if len(saved.Rules) != 1 || saved.Rules[0].ID != 1 || saved.Rules[0].For != "15m" || saved.Rules[0].Cooldown != "1h" ||
		!saved.Rules[0].Enabled || saved.Rules[0].Severity != severityWarning || !slices.Equal(saved.Rules[0].Channels, []int64{channel}) {
		t.Fatalf("saved %s", rec.Body)
	}
	conclusion := n.rule(incidentJobConclusion)
	if !conclusion.Enabled || !slices.Equal(conclusion.Repositories, []string{"owner/app"}) || !slices.Equal(conclusion.Channels, []int64{0, channel}) {
		t.Fatalf("job_conclusion rule %+v", conclusion)
	}
	two := `{"rules":[{"id":1,"name":"a","series":"queue.ready","agg":"max","op":">","threshold":1},
        {"name":"b","series":"queue.ready","agg":"max","op":">","threshold":2}]}`
	rec = f.call("PUT", "/api/alerts/rules", two, "admin", true)
	f.expect(rec, http.StatusOK)
	rec = f.call("PUT", "/api/alerts/rules", `{"rules":[{"name":"c","series":"queue.ready","agg":"max","op":">","threshold":3}]}`, "admin", true)
	f.expect(rec, http.StatusOK)
	json.Unmarshal(rec.Body.Bytes(), &saved)
	if len(saved.Rules) != 1 || saved.Rules[0].ID != 3 || saved.Revision != 3 {
		t.Fatalf("rule IDs are reused: %s", rec.Body)
	}
}

func TestAlertRuleRoutesToItsChannels(t *testing.T) {
	db, _ := notifyTestQueue(t)
	srv, _ := notifyTestServer(t, nil)
	clock := newNotifyTestTime()
	slack := addNotifyChannel(t, db, notifyKindSlack, notifyChannelSettings{}, map[string]string{notifySecretWebhookURL: srv.URL + "/slack"})
	webhook := addNotifyChannel(t, db, notifyKindWebhook, notifyChannelSettings{URL: srv.URL + "/hook"},
		map[string]string{notifySecretSigningSecret: "0123456789abcdef0123"})
	n := notifyTestNew(t, notifyConfig{URL: srv.URL, DB: db, now: clock.Now})
	setAlertRule(n, incidentHostOffline, func(r *alertKindRule) { r.Channels = []int64{webhook} })
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
	n.Notify(notifyEvent{Kind: notifyQueueStalled, Waiting: time.Hour, Threshold: time.Minute})
	if env, a, b := eventsOf(t, db, 0), eventsOf(t, db, slack), eventsOf(t, db, webhook); env != "queue_stalled" ||
		a != "queue_stalled" || b != "host_offline,queue_stalled" {
		t.Fatalf("env %q slack %q webhook %q", env, a, b)
	}
}

// alertTestSeries writes one-minute points of a series, as the sampler does.
func alertTestSeries(t *testing.T, db *sql.DB, name, scope string, resolution int64, points map[int64]float64) {
	t.Helper()
	if err := migrateMetricSeries(t.Context(), db); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec("INSERT OR IGNORE INTO metric_series (name, scope) VALUES (?, ?)", name, scope); err != nil {
		t.Fatal(err)
	}
	for ts, value := range points {
		if _, err := db.Exec(`INSERT OR REPLACE INTO metric_points (series, resolution, ts, avg, max, p95, n)
            SELECT id, ?, ?, ?, ?, ?, 1 FROM metric_series WHERE name = ? AND scope = ?`,
			resolution, ts, value, value, value, name, scope); err != nil {
			t.Fatal(err)
		}
	}
}

func TestAlertUserRuleOpensAfterItsDurationAndCloses(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	doc := alertDocument{Rules: []alertUserRule{{ID: 4, Name: "Deep queue", Enabled: true, Series: "queue.ready", Scope: "pool:gpu",
		Agg: "max", Op: ">=", Threshold: 10, For: "3m", Severity: severityCritical}}, NextID: 5}
	n.rules.Store(doc.ruleSet(n.cfg, 1))
	eval := newRuleEvaluator(db, n, func() []metricDef { return metricBuiltins })
	step := func(value float64) {
		t.Helper()
		ts := clock.Now().Unix() - 60
		alertTestSeries(t, db, "queue.ready", "pool:gpu", metricMinute, map[int64]float64{ts: value})
		if err := eval.evaluate(t.Context(), clock.Now()); err != nil {
			t.Fatal(err)
		}
		clock.advance(time.Minute)
	}
	step(12)
	step(15)
	if got := incidentStates(t, db); got != "" {
		t.Fatalf("incident after two minutes: %q", got)
	}
	// Evaluating again without a new point changes nothing.
	if err := eval.evaluate(t.Context(), clock.Now().Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	step(10)
	incidents := listIncidents(t, db)
	if len(incidents) != 1 || incidents[0].Kind != incidentRule || incidents[0].Scope != "rule:4 pool:gpu" ||
		incidents[0].Title != "Deep queue" || incidents[0].Severity != severityCritical || incidents[0].Detail.Rule != 4 ||
		*incidents[0].Detail.Value != 10 || *incidents[0].Detail.Limit != 10 || incidents[0].Detail.Reason != "max >= 10" {
		t.Fatalf("incidents %+v", incidents)
	}
	step(9)
	if got := incidentStates(t, db); got != "rule rule:4 pool:gpu resolved" {
		t.Fatalf("incidents %q", got)
	}
	// A gap in the series starts the duration over.
	step(20)
	step(20)
	clock.advance(time.Minute) // no point for this minute
	step(20)
	step(20)
	if got := incidentStates(t, db); got != "rule rule:4 pool:gpu resolved" {
		t.Fatalf("incident across a gap: %q", got)
	}
	step(20)
	if got := incidentStates(t, db); got != "rule rule:4 pool:gpu open" {
		t.Fatalf("incidents %q", got)
	}
	if got := eventsOf(t, db, 0); got != "rule_triggered,rule_recovered,rule_triggered" {
		t.Fatalf("sent %s", got)
	}
}

func TestAlertUserRuleChangesAndRemovalCloseQuietly(t *testing.T) {
	n, db, clock := alertTestNotifier(t)
	rule := alertUserRule{ID: 1, Name: "Slow waits", Enabled: true, Series: "latency.scheduler_wait", Agg: "p95", Op: ">",
		Threshold: 60, For: "0s", Severity: severityWarning}
	n.rules.Store(alertDocument{Rules: []alertUserRule{rule}, NextID: 2}.ruleSet(n.cfg, 1))
	eval := newRuleEvaluator(db, n, func() []metricDef { return metricBuiltins })
	// Latency series are evaluated on five-minute points.
	at := clock.Now().Unix()/300*300 - 300
	alertTestSeries(t, db, "latency.scheduler_wait", "", metricFive, map[int64]float64{at: 90})
	if err := eval.evaluate(t.Context(), clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := incidentStates(t, db); got != "rule rule:1 open" {
		t.Fatalf("incidents %q", got)
	}

	// A restarted evaluator resumes the open incident.
	eval = newRuleEvaluator(db, n, func() []metricDef { return metricBuiltins })
	if err := eval.evaluate(t.Context(), clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := incidentStates(t, db); got != "rule rule:1 open" {
		t.Fatalf("incidents after a restart %q", got)
	}
	// A changed threshold starts over: the incident closes without a message.
	rule.Threshold = 120
	n.rules.Store(alertDocument{Rules: []alertUserRule{rule}, NextID: 2}.ruleSet(n.cfg, 2))
	if err := eval.evaluate(t.Context(), clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := incidentStates(t, db); got != "rule rule:1 resolved" {
		t.Fatalf("incidents after a change %q", got)
	}
	rule.Threshold = 60
	n.rules.Store(alertDocument{Rules: []alertUserRule{rule}, NextID: 2}.ruleSet(n.cfg, 3))
	if err := eval.evaluate(t.Context(), clock.Now()); err != nil {
		t.Fatal(err)
	}
	n.rules.Store(alertDocument{Rules: []alertUserRule{}, NextID: 2}.ruleSet(n.cfg, 4))
	if err := eval.evaluate(t.Context(), clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := incidentStates(t, db); got != "rule rule:1 resolved" {
		t.Fatalf("incidents after removal %q", got)
	}
	if got := eventsOf(t, db, 0); got != "rule_triggered,rule_triggered" {
		t.Fatalf("sent %s", got)
	}
}

func TestAlertRuleSetFromSavedDocument(t *testing.T) {
	cfg := notifyConfig{Cooldown: 30 * time.Minute, StallAfter: 10 * time.Minute}
	cfg.normalize()
	off, count, ratio := false, 5, 0.5
	doc := alertDocument{Defaults: map[string]alertOverride{
		incidentHostOffline:       {Enabled: &off},
		incidentLaunchFailing:     {Cooldown: "2h", Thresholds: alertThresholds{Count: &count, Window: "30m"}},
		incidentCapacitySaturated: {Channels: []int64{3}, Thresholds: alertThresholds{Ratio: &ratio, For: "0s"}},
	}}
	set := doc.ruleSet(cfg, 7)
	if set.kinds[incidentHostOffline].Enabled || set.kinds[incidentLaunchFailing].Count != 5 ||
		set.kinds[incidentLaunchFailing].Window != 30*time.Minute || set.kinds[incidentLaunchFailing].Cooldown != 2*time.Hour ||
		set.kinds[incidentCapacitySaturated].Ratio != 0.5 || set.kinds[incidentCapacitySaturated].For != 0 ||
		!set.kinds[incidentCapacitySaturated].sendsTo(3) || set.kinds[incidentCapacitySaturated].sendsTo(0) ||
		set.longest != 2*time.Hour || set.revision != 7 {
		t.Fatalf("rule set %+v", set.kinds)
	}
	if got := alertDuration(90 * time.Minute); got != "1h30m" {
		t.Fatalf("alertDuration %q", got)
	}
}

// Alert settings travel with queue backups, so a restored manager alerts as before.
func TestAlertSettingsInBackups(t *testing.T) {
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
	if _, err := q.Exec(`INSERT INTO alert_config (id, revision, document) VALUES (1, 3, '{"rules":[],"next_id":4}')`); err != nil {
		t.Fatal(err)
	}
	// An ended silence holds nothing back, so the backup leaves it out.
	if _, err := q.Exec(`INSERT INTO alert_silences (host, ends_at, created_by, created_at) VALUES ('w1', 1, 1, 1), ('w2', ?, 1, 1)`,
		time.Now().Add(time.Hour).Unix()); err != nil {
		t.Fatal(err)
	}
	backup := filepath.Join(dir, "backup.sqlite3")
	if err := backupQueue(t.Context(), io.Discard, live, backup); err != nil {
		t.Fatal(err)
	}
	db, err := openQueueDB(backup, "ro")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	doc, revision, err := loadAlertDocument(t.Context(), db)
	if err != nil || revision != 3 || doc.NextID != 4 {
		t.Fatalf("backed up alert settings: revision %d, %+v, %v", revision, doc, err)
	}
	var hosts string
	if err := db.QueryRow("SELECT group_concat(host) FROM alert_silences").Scan(&hosts); err != nil || hosts != "w2" {
		t.Fatalf("backed up silences %q, %v", hosts, err)
	}
}
