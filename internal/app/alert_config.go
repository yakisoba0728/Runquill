package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"strings"
	"time"
)

// The panel saves alert settings as one JSON document in alert_config: the
// changes to the built-in rule of each kind and the user threshold rules. Saved values win over RUNQUILL_NOTIFY_*;
// a kind without saved changes keeps following them.

const alertSchema = `
CREATE TABLE IF NOT EXISTS alert_config (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    revision INTEGER NOT NULL,
    document TEXT NOT NULL
);`

const (
	// alertMaxRules caps the user threshold rules.
	alertMaxRules = 50
	// alertMaxChannels caps the channels one rule names.
	alertMaxChannels = 20
	// alertMaxRepositories caps job_conclusion's repositories.
	alertMaxRepositories = 100
	alertMinCooldown     = time.Minute
	alertMaxCooldown     = 7 * 24 * time.Hour
	alertMaxFor          = 24 * time.Hour
	alertMaxNameRunes    = 100
)

// alertThresholds are a rule's thresholds as JSON: durations as Go
// durations such as "15m". Only the names alertThresholdNames lists for a kind
// may be set.
type alertThresholds struct {
	After        string   `json:"after,omitempty"`
	For          string   `json:"for,omitempty"`
	Window       string   `json:"window,omitempty"`
	Count        *int     `json:"count,omitempty"`
	Ratio        *float64 `json:"ratio,omitempty"`
	Factor       *float64 `json:"factor,omitempty"`
	Repositories []string `json:"repositories,omitempty"`
}

// alertOverride changes a kind's built-in rule; absent fields keep it.
type alertOverride struct {
	Enabled  *bool  `json:"enabled,omitempty"`
	Severity string `json:"severity,omitempty"`
	// Channels limits the kind to these channels, RUNQUILL_NOTIFY_URL as 0.
	Channels   []int64         `json:"channels,omitempty"`
	Cooldown   string          `json:"cooldown,omitempty"`
	Thresholds alertThresholds `json:"thresholds,omitzero"`
}

// alertUserRule is a threshold rule on one time series.
type alertUserRule struct {
	ID        int64   `json:"id"`
	Name      string  `json:"name"`
	Enabled   bool    `json:"enabled"`
	Series    string  `json:"series"`
	Scope     string  `json:"scope"`
	Agg       string  `json:"agg"`
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
	For       string  `json:"for"`
	Severity  string  `json:"severity"`
	// Channels limits the rule to these channels; empty sends to every channel whose filter passes.
	Channels []int64 `json:"channels"`
	Cooldown string  `json:"cooldown"`
}

// alertDocument is the alert_config document.
type alertDocument struct {
	Defaults map[string]alertOverride `json:"defaults,omitempty"`
	Rules    []alertUserRule          `json:"rules"`
	// Maintenance are weekly windows that hold back notifications.
	Maintenance []alertMaintenance `json:"maintenance,omitempty"`
	// NextID numbers new rules; IDs are never reused, so an incident names one rule.
	NextID int64 `json:"next_id"`
}

// alertDuration writes d as the API does, such as "15m" or "1h30m".
func alertDuration(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// alertParseDuration reads a duration within [low, high].
func alertParseDuration(raw string, low, high time.Duration) (time.Duration, bool) {
	d, err := time.ParseDuration(strings.TrimSpace(raw))
	return d, err == nil && d >= low && d <= high
}

// apply returns rule with the override's changes. The override was validated when it was saved.
func (o alertOverride) apply(rule alertKindRule) alertKindRule {
	if o.Enabled != nil {
		rule.Enabled = *o.Enabled
	}
	if o.Severity != "" {
		rule.Severity = o.Severity
	}
	if len(o.Channels) > 0 {
		rule.Channels = o.Channels
	}
	if d, ok := alertParseDuration(o.Cooldown, alertMinCooldown, alertMaxCooldown); ok {
		rule.Cooldown = d
	}
	t := o.Thresholds
	if d, ok := alertParseDuration(t.After, time.Minute, alertMaxFor); ok {
		rule.After = d
	}
	if d, ok := alertParseDuration(t.For, 0, alertMaxFor); ok && t.For != "" {
		rule.For = d
	}
	if d, ok := alertParseDuration(t.Window, time.Minute, alertMaxFor); ok {
		rule.Window = d
	}
	if t.Count != nil {
		rule.Count = *t.Count
	}
	if t.Ratio != nil {
		rule.Ratio = *t.Ratio
	}
	if t.Factor != nil {
		rule.Factor = *t.Factor
	}
	if t.Repositories != nil {
		rule.Repositories = t.Repositories
	}
	return rule
}

// thresholdsOf writes the thresholds kind reads from rule.
func thresholdsOf(kind string, rule alertKindRule) alertThresholds {
	var t alertThresholds
	for _, name := range alertThresholdNames[kind] {
		switch name {
		case alertThresholdAfter:
			t.After = alertDuration(rule.After)
		case alertThresholdFor:
			t.For = alertDuration(rule.For)
		case alertThresholdWindow:
			t.Window = alertDuration(rule.Window)
		case alertThresholdCount:
			t.Count = &rule.Count
		case alertThresholdRatio:
			t.Ratio = &rule.Ratio
		case alertThresholdFactor:
			t.Factor = &rule.Factor
		case alertThresholdRepositories:
			t.Repositories = append([]string{}, rule.Repositories...)
		}
	}
	return t
}

// alertCompiledRule is a user rule with its durations read.
type alertCompiledRule struct {
	alertUserRule
	forDuration, cooldown time.Duration
}

// signature identifies what the rule measures; a rule whose signature
// changes starts over and its open incident closes.
func (r alertCompiledRule) signature() string {
	data, _ := json.Marshal([]any{r.Series, r.Scope, r.Agg, r.Op, r.Threshold})
	return string(data)
}

// met reports whether value meets the rule's condition.
func (r alertCompiledRule) met(value float64) bool {
	switch r.Op {
	case ">":
		return value > r.Threshold
	case ">=":
		return value >= r.Threshold
	case "<":
		return value < r.Threshold
	case "<=":
		return value <= r.Threshold
	}
	return false
}

// condition writes the rule's condition, such as "p95 > 600".
func (r alertCompiledRule) condition() string {
	return r.Agg + " " + r.Op + " " + alertNumber(r.Threshold)
}

// kindRule is the user rule as the notifier routes its events.
func (r alertCompiledRule) kindRule() alertKindRule {
	return alertKindRule{Enabled: r.Enabled, Severity: r.Severity, Channels: r.Channels, Cooldown: r.cooldown}
}

// ruleSet builds the rules in force from the saved document.
func (doc alertDocument) ruleSet(cfg notifyConfig, revision int64) *alertRuleSet {
	kinds := make(map[string]alertKindRule, len(incidentKindNames))
	for _, kind := range incidentKindNames {
		rule := builtinAlertRule(kind, cfg)
		if override, ok := doc.Defaults[kind]; ok {
			rule = override.apply(rule)
		}
		kinds[kind] = rule
	}
	set := newAlertRuleSet(kinds)
	set.doc, set.revision = doc, revision
	set.maintenance = compileMaintenance(doc.Maintenance)
	for _, rule := range doc.Rules {
		compiled := alertCompiledRule{alertUserRule: rule}
		compiled.forDuration, _ = alertParseDuration(rule.For, 0, alertMaxFor)
		compiled.cooldown = cfg.Cooldown
		if d, ok := alertParseDuration(rule.Cooldown, alertMinCooldown, alertMaxCooldown); ok {
			compiled.cooldown = d
		}
		set.users = append(set.users, compiled)
		set.longest = max(set.longest, compiled.cooldown)
	}
	return set
}

// userRule returns the user rule with id.
func (s *alertRuleSet) userRule(id int64) (alertCompiledRule, bool) {
	for _, rule := range s.users {
		if rule.ID == id {
			return rule, true
		}
	}
	return alertCompiledRule{}, false
}

// loadAlertDocument reads the saved document; a manager without one has revision 0.
func loadAlertDocument(ctx context.Context, q interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}) (alertDocument, int64, error) {
	var doc alertDocument
	var revision int64
	var raw string
	err := q.QueryRowContext(ctx, "SELECT revision, document FROM alert_config WHERE id = 1").Scan(&revision, &raw)
	if errors.Is(err, sql.ErrNoRows) {
		return alertDocument{Rules: []alertUserRule{}, NextID: 1}, 0, nil
	}
	if err != nil {
		return doc, 0, err
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return doc, 0, err
	}
	if doc.Rules == nil {
		doc.Rules = []alertUserRule{}
	}
	doc.NextID = max(doc.NextID, 1)
	return doc, revision, nil
}

// reloadAlertRules reads the saved alert settings again after a change.
func (n *notifier) reloadAlertRules(ctx context.Context) error {
	if n == nil {
		return nil
	}
	doc, revision, err := loadAlertDocument(ctx, n.db)
	if err != nil {
		return err
	}
	n.rules.Store(doc.ruleSet(n.cfg, revision))
	return nil
}

// finite reports whether v is a usable number.
func finite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}
