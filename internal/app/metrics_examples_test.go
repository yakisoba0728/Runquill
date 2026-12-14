package app

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
)

// The Grafana dashboard and Prometheus rules in deploy/ query /metrics. These tests read both files and
// check every runquill_* metric, label and fixed label value they use against a scrape of a manager with
// every metric source enabled, so the examples cannot drift from the exposition.

const (
	exampleDashboardPath = "../../deploy/grafana/runquill.json"
	exampleRulesPath     = "../../deploy/prometheus/runquill-rules.yaml"
)

// prometheusTargetLabels are added by Prometheus to every scraped series.
var prometheusTargetLabels = []string{"instance", "job"}

// exposedMetrics maps each sample name to its labels and the values seen for each label.
type exposedMetrics map[string]map[string]map[string]bool

// scrapeEveryMetric serves /metrics from a manager whose panel, backups, notifier, incidents, elastic
// loop, fleet sample and job stage histograms all have data.
func scrapeEveryMetric(t *testing.T) string {
	t.Helper()
	endpoint, err := openMetrics("127.0.0.1:0", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { endpoint.listener.Close() })
	at := time.Unix(1_800_000_000, 0)
	srv, _ := notifyTestServer(t, nil)
	endpoint.notify = notifyTestNew(t, notifyConfig{URL: srv.URL})
	endpoint.backend = "docker"
	endpoint.panel = &panelState{snapshot: panelSnapshot{Webhook: true, Polling: true, LastWebhook: &at, LastPoll: &at}}
	endpoint.backups = &backupStatus{}
	endpoint.backups.update(func(s *backupSnapshot) { s.LastSuccess = at })
	endpoint.elastic = newElasticState(elasticConfig{Mode: elasticObserve})
	endpoint.elastic.hosts["local"] = elasticHostPlan{Host: "local"}
	endpoint.sample.Store(&fleetMetricSample{at: at.Unix(), ready: 1, retry: 1, oldestAge: 30, limit: 4, occupied: 2, reserved: 1,
		running: 2, offline: 1})
	value := func(v int64) *int64 { return &v }
	endpoint.observeJob("default", &statusJobTiming{SchedulerMillis: value(1500), JITMillis: value(400), RuntimeMillis: value(900),
		GitHubAssignSeconds: value(4), ExecutionSeconds: value(120)})

	rec := httptest.NewRecorder()
	endpoint.server.Handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "http://127.0.0.1/metrics", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("scrape status %d: %s", rec.Code, rec.Body)
	}
	return rec.Body.String()
}

var (
	exposedLabelPattern = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)="((?:[^"\\]|\\.)*)"`)
	metricNamePattern   = regexp.MustCompile(`\brunquill_[A-Za-z0-9_]+`)
	metricSelector      = regexp.MustCompile(`\b(runquill_[A-Za-z0-9_]+)\s*\{([^}]*)\}`)
	labelMatcher        = regexp.MustCompile(`([A-Za-z_][A-Za-z0-9_]*)\s*(=~|!~|!=|=)\s*"((?:[^"\\]|\\.)*)"`)
	groupingClause      = regexp.MustCompile(`\b(?:by|without|on|ignoring|group_left|group_right)\s*\(([^)]*)\)`)
	labelValuesCall     = regexp.MustCompile(`label_values\(\s*(runquill_[A-Za-z0-9_]+)(?:\s*\{[^}]*\})?\s*,\s*([A-Za-z_][A-Za-z0-9_]*)\s*\)`)
	legendLabel         = regexp.MustCompile(`\{\{\s*([A-Za-z_][A-Za-z0-9_]*)\s*\}\}`)
	annotationLabel     = regexp.MustCompile(`\$labels\.([A-Za-z_][A-Za-z0-9_]*)`)
	literalAlternatives = regexp.MustCompile(`^[A-Za-z0-9_.-]+(\|[A-Za-z0-9_.-]+)*$`)
	promDuration        = regexp.MustCompile(`^([0-9]+(ms|s|m|h|d|w|y))+$`)
)

func parseExposition(t *testing.T, text string) exposedMetrics {
	t.Helper()
	metrics := exposedMetrics{}
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		name, rest, _ := strings.Cut(line, " ")
		labels := ""
		if open := strings.IndexByte(line, '{'); open >= 0 && open < len(name) {
			end := strings.LastIndexByte(line, '}')
			if end < open {
				t.Fatalf("malformed sample line %q", line)
			}
			name, labels, rest = line[:open], line[open+1:end], line[end+1:]
		}
		if strings.TrimSpace(rest) == "" {
			t.Fatalf("sample without a value: %q", line)
		}
		if metrics[name] == nil {
			metrics[name] = map[string]map[string]bool{}
		}
		for _, m := range exposedLabelPattern.FindAllStringSubmatch(labels, -1) {
			if metrics[name][m[1]] == nil {
				metrics[name][m[1]] = map[string]bool{}
			}
			metrics[name][m[1]][m[2]] = true
		}
	}
	return metrics
}

// exampleQuery is one PromQL expression from the dashboard or the rules, with the label templates that
// read its result: legend formats in the dashboard, $labels in rule annotations.
type exampleQuery struct {
	where     string
	expr      string
	templates []string
}

// exampleQueryProblems lists the metrics, labels and label values of q that the scrape does not have.
// Prometheus adds instance and job to every series. Grouping and template labels must exist on one of
// the expression's metrics; matchers must exist on the metric they select. A classic histogram has
// samples only under its _bucket, _sum and _count names, so its base name is reported too.
func exampleQueryProblems(exposed exposedMetrics, q exampleQuery) []string {
	var problems []string
	report := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	available := map[string]bool{}
	for _, label := range prometheusTargetLabels {
		available[label] = true
	}
	for _, name := range metricNamePattern.FindAllString(q.expr, -1) {
		labels, ok := exposed[name]
		if !ok {
			report("%s is not exposed by /metrics", name)
			continue
		}
		for label := range labels {
			available[label] = true
		}
	}
	for _, m := range metricSelector.FindAllStringSubmatch(q.expr, -1) {
		labels := exposed[m[1]]
		if labels == nil {
			continue
		}
		for _, matcher := range labelMatcher.FindAllStringSubmatch(m[2], -1) {
			label, op, value := matcher[1], matcher[2], matcher[3]
			if slices.Contains(prometheusTargetLabels, label) {
				continue
			}
			values, ok := labels[label]
			if !ok {
				report("%s has no label %q", m[1], label)
				continue
			}
			if (op == "=" || op == "=~") && literalAlternatives.MatchString(value) {
				for alternative := range strings.SplitSeq(value, "|") {
					if !values[alternative] {
						report("%s{%s} never has the value %q", m[1], label, alternative)
					}
				}
			}
		}
	}
	var used []string
	for _, m := range groupingClause.FindAllStringSubmatch(q.expr, -1) {
		used = append(used, strings.Split(m[1], ",")...)
	}
	for _, m := range labelValuesCall.FindAllStringSubmatch(q.expr, -1) {
		if _, ok := exposed[m[1]][m[2]]; !ok && !slices.Contains(prometheusTargetLabels, m[2]) {
			report("label_values reads %q, which %s does not have", m[2], m[1])
		}
	}
	for _, template := range q.templates {
		for _, m := range legendLabel.FindAllStringSubmatch(template, -1) {
			used = append(used, m[1])
		}
		for _, m := range annotationLabel.FindAllStringSubmatch(template, -1) {
			used = append(used, m[1])
		}
	}
	for _, label := range used {
		if label = strings.TrimSpace(label); label != "" && !available[label] {
			report("label %q is not on any of its metrics", label)
		}
	}
	if err := checkBalanced(q.expr); err != "" {
		report("%s", err)
	}
	return problems
}

func checkExampleQuery(t *testing.T, exposed exposedMetrics, q exampleQuery) {
	t.Helper()
	for _, problem := range exampleQueryProblems(exposed, q) {
		t.Errorf("%s: %s in %s", q.where, problem, q.expr)
	}
}

// checkBalanced catches unbalanced brackets and quotes, the usual damage from editing an expression by hand.
func checkBalanced(expr string) string {
	var stack []rune
	pairs := map[rune]rune{')': '(', '}': '{', ']': '['}
	for i := 0; i < len(expr); i++ {
		switch c := rune(expr[i]); c {
		case '"':
			for i++; i < len(expr) && expr[i] != '"'; i++ {
				if expr[i] == '\\' {
					i++
				}
			}
			if i >= len(expr) {
				return "unterminated string"
			}
		case '(', '{', '[':
			stack = append(stack, c)
		case ')', '}', ']':
			if len(stack) == 0 || stack[len(stack)-1] != pairs[c] {
				return "unbalanced " + string(c)
			}
			stack = stack[:len(stack)-1]
		}
	}
	if len(stack) > 0 {
		return "unclosed " + string(stack[len(stack)-1])
	}
	return ""
}

type grafanaDatasource struct {
	Type string `json:"type"`
	UID  string `json:"uid"`
}

type grafanaPanel struct {
	ID         int                `json:"id"`
	Type       string             `json:"type"`
	Title      string             `json:"title"`
	Datasource *grafanaDatasource `json:"datasource"`
	GridPos    struct {
		H, W, X, Y int
	} `json:"gridPos"`
	Targets []struct {
		Datasource   *grafanaDatasource `json:"datasource"`
		Expr         string             `json:"expr"`
		LegendFormat string             `json:"legendFormat"`
		RefID        string             `json:"refId"`
	} `json:"targets"`
	Panels []grafanaPanel `json:"panels"`
}

type grafanaDashboard struct {
	UID           string         `json:"uid"`
	ID            *int           `json:"id"`
	Title         string         `json:"title"`
	SchemaVersion int            `json:"schemaVersion"`
	Panels        []grafanaPanel `json:"panels"`
	Templating    struct {
		List []struct {
			Name       string             `json:"name"`
			Type       string             `json:"type"`
			Query      json.RawMessage    `json:"query"`
			Definition string             `json:"definition"`
			Datasource *grafanaDatasource `json:"datasource"`
		} `json:"list"`
	} `json:"templating"`
}

func TestGrafanaDashboardUsesExposedMetrics(t *testing.T) {
	data, err := os.ReadFile(exampleDashboardPath)
	if err != nil {
		t.Fatal(err)
	}
	var dashboard grafanaDashboard
	if err := json.Unmarshal(data, &dashboard); err != nil {
		t.Fatalf("%s: %v", exampleDashboardPath, err)
	}
	// A fixed UID lets a second import replace the dashboard, and a null ID lets Grafana assign its own.
	if dashboard.UID != "runquill" || dashboard.ID != nil || dashboard.Title == "" || dashboard.SchemaVersion < 36 {
		t.Errorf("dashboard header: uid %q, id %v, title %q, schemaVersion %d", dashboard.UID, dashboard.ID, dashboard.Title,
			dashboard.SchemaVersion)
	}
	exposed := parseExposition(t, scrapeEveryMetric(t))

	variables := map[string]bool{}
	for _, v := range dashboard.Templating.List {
		variables[v.Name] = true
		switch v.Type {
		case "datasource":
			if v.Name != "datasource" || string(v.Query) != `"prometheus"` {
				t.Errorf("data source variable %q queries %s", v.Name, v.Query)
			}
		case "query":
			var query struct {
				Query string `json:"query"`
			}
			if err := json.Unmarshal(v.Query, &query); err != nil || query.Query == "" || query.Query != v.Definition {
				t.Errorf("variable %s: query %s does not match definition %q", v.Name, v.Query, v.Definition)
			}
			if v.Datasource == nil || *v.Datasource != (grafanaDatasource{"prometheus", "${datasource}"}) {
				t.Errorf("variable %s does not use ${datasource}: %+v", v.Name, v.Datasource)
			}
			checkExampleQuery(t, exposed, exampleQuery{where: "variable " + v.Name, expr: query.Query})
		}
	}
	for _, name := range []string{"datasource", "job", "instance"} {
		if !variables[name] {
			t.Errorf("missing dashboard variable %q", name)
		}
	}

	var panels []grafanaPanel
	for _, p := range dashboard.Panels {
		panels = append(panels, p)
		panels = append(panels, p.Panels...) // the panels of a collapsed row
	}
	ids := map[int]bool{}
	queries := 0
	for i, p := range panels {
		where := "panel " + p.Title
		if p.ID <= 0 || ids[p.ID] {
			t.Errorf("%s: missing or repeated id %d", where, p.ID)
		}
		ids[p.ID] = true
		if g := p.GridPos; g.W <= 0 || g.H <= 0 || g.X < 0 || g.X+g.W > 24 {
			t.Errorf("%s: gridPos %+v outside the 24-column grid", where, g)
		}
		for _, other := range panels[:i] {
			a, b := p.GridPos, other.GridPos
			if a.X < b.X+b.W && b.X < a.X+a.W && a.Y < b.Y+b.H && b.Y < a.Y+a.H {
				t.Errorf("%s overlaps panel %s", where, other.Title)
			}
		}
		if p.Type == "row" {
			continue
		}
		if p.Datasource == nil || *p.Datasource != (grafanaDatasource{"prometheus", "${datasource}"}) || len(p.Targets) == 0 {
			t.Errorf("%s: no targets or not on ${datasource}: %+v", where, p.Datasource)
		}
		refs := map[string]bool{}
		for _, target := range p.Targets {
			if target.Datasource == nil || *target.Datasource != *p.Datasource || target.RefID == "" || refs[target.RefID] {
				t.Errorf("%s: target %q has a missing or repeated refId or another data source", where, target.RefID)
			}
			refs[target.RefID] = true
			// Every selector honours the job and instance variables.
			for _, m := range metricSelector.FindAllStringSubmatch(target.Expr, -1) {
				if !strings.Contains(m[2], `job=~"$job"`) || !strings.Contains(m[2], `instance=~"$instance"`) {
					t.Errorf("%s: %s ignores the job or instance variable: %s", where, m[1], target.Expr)
				}
			}
			if strings.Count(target.Expr, "runquill_") != len(metricSelector.FindAllString(target.Expr, -1)) {
				t.Errorf("%s: a metric has no label selector: %s", where, target.Expr)
			}
			checkExampleQuery(t, exposed, exampleQuery{where: where, expr: target.Expr, templates: []string{target.LegendFormat}})
			queries++
		}
	}
	if queries == 0 {
		t.Fatal("the dashboard has no queries")
	}
}

type prometheusRuleFile struct {
	Groups []struct {
		Name     string `yaml:"name"`
		Interval string `yaml:"interval"`
		Rules    []struct {
			Alert         string            `yaml:"alert"`
			Record        string            `yaml:"record"`
			Expr          string            `yaml:"expr"`
			For           string            `yaml:"for"`
			KeepFiringFor string            `yaml:"keep_firing_for"`
			Labels        map[string]string `yaml:"labels"`
			Annotations   map[string]string `yaml:"annotations"`
		} `yaml:"rules"`
	} `yaml:"groups"`
}

func TestPrometheusRulesUseExposedMetrics(t *testing.T) {
	data, err := os.ReadFile(exampleRulesPath)
	if err != nil {
		t.Fatal(err)
	}
	decoder := yaml.NewDecoder(bytes.NewReader(data))
	decoder.KnownFields(true) // Prometheus refuses unknown fields too
	var file prometheusRuleFile
	if err := decoder.Decode(&file); err != nil {
		t.Fatalf("%s: %v", filepath.Base(exampleRulesPath), err)
	}
	exposed := parseExposition(t, scrapeEveryMetric(t))
	alerts := map[string]bool{}
	for _, group := range file.Groups {
		if group.Name == "" || len(group.Rules) == 0 {
			t.Errorf("group %q is unnamed or empty", group.Name)
		}
		for _, rule := range group.Rules {
			where := "alert " + rule.Alert
			if !strings.HasPrefix(rule.Alert, "Runquill") || rule.Record != "" || alerts[rule.Alert] {
				t.Errorf("%s: alerts must be unique and named Runquill*, with no recording rules", where)
			}
			alerts[rule.Alert] = true
			if !promDuration.MatchString(rule.For) {
				t.Errorf("%s: for %q is not a Prometheus duration", where, rule.For)
			}
			if !slices.Contains([]string{"critical", "warning", "info"}, rule.Labels["severity"]) {
				t.Errorf("%s: severity %q", where, rule.Labels["severity"])
			}
			if strings.TrimSpace(rule.Annotations["summary"]) == "" || strings.TrimSpace(rule.Annotations["description"]) == "" {
				t.Errorf("%s: needs a summary and a description", where)
			}
			if strings.Contains(rule.Expr, "$") || strings.TrimSpace(rule.Expr) == "" {
				t.Errorf("%s: empty or uses a template variable: %s", where, rule.Expr)
			}
			checkExampleQuery(t, exposed, exampleQuery{where: where, expr: rule.Expr,
				templates: []string{rule.Annotations["summary"], rule.Annotations["description"]}})
		}
	}
	if len(alerts) == 0 {
		t.Fatal("no alerting rules")
	}
}

// TestExampleQueryChecks keeps the checks themselves honest: each broken expression must be reported.
func TestExampleQueryChecks(t *testing.T) {
	exposed := parseExposition(t, scrapeEveryMetric(t))
	for _, name := range []string{"runquill_job_execution_seconds_bucket", "runquill_notifications_failed_total",
		"runquill_incidents_open", "runquill_last_webhook_timestamp_seconds", "runquill_backup_last_success_timestamp_seconds",
		"runquill_elastic_held_slots", "runquill_hosts_offline"} {
		if _, ok := exposed[name]; !ok {
			t.Errorf("the scrape lacks %s", name)
		}
	}
	if _, ok := exposed["runquill_job_execution_seconds_bucket"]["le"]; !ok {
		t.Error("histogram buckets lack the le label")
	}
	good := exampleQuery{expr: `histogram_quantile(0.95, sum by (le, pool) (rate(runquill_job_execution_seconds_bucket{job=~"$job", backend="docker"}[1h])))`,
		templates: []string{"{{pool}} {{instance}}"}}
	if problems := exampleQueryProblems(exposed, good); len(problems) > 0 {
		t.Errorf("a valid query was reported: %q", problems)
	}
	for _, q := range []exampleQuery{
		{expr: `runquill_job_execution_seconds`},                                // the histogram has no sample of its own
		{expr: `runquill_queue_ready_job > 0`},                                  // misspelt
		{expr: `runquill_incidents_open{level="critical"}`},                     // unknown label
		{expr: `runquill_incidents_open{severity="fatal"}`},                     // unknown value
		{expr: `sum by (channel) (runquill_incidents_open)`},                    // grouping label from another metric
		{expr: `runquill_incidents_open`, templates: []string{"{{ channel }}"}}, // legend label it lacks
		{expr: `runquill_hosts_offline`, templates: []string{"{{ $labels.host }}"}},
		{expr: `sum(rate(runquill_runner_starts_total[5m])`}, // unbalanced
		{expr: `label_values(runquill_build_info, pool)`},
	} {
		if len(exampleQueryProblems(exposed, q)) == 0 {
			t.Errorf("accepted %q with templates %q", q.expr, q.templates)
		}
	}
}
