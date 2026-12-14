package app

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// GET /api/alerts/rules shows the rule of every incident kind and the user
// threshold rules; PUT replaces the saved changes. Silences are in
// panel_silences.go.

// Literals, so the panel translates them (TestPanelServerMessagesHaveTranslations).
var (
	errAlertRevision     = errors.New("The alert rules changed since you read them. Reload and try again.")
	errAlertKind         = errors.New("Change default rules only for the incident kinds Runquill reports.")
	errAlertSeverity     = errors.New("Choose info, warning or critical as a rule's severity.")
	errAlertChannels     = errors.New("Choose up to 20 existing notification channels for a rule, with 0 for RUNQUILL_NOTIFY_URL.")
	errAlertCooldown     = errors.New("Enter a cooldown from 1m to 168h, such as 30m.")
	errAlertThreshold    = errors.New("Set only the thresholds a kind reads: after and window from 1m to 24h, for up to 24h, count from 1 to 100, ratio above 0 up to 1, and factor from 1 to 100.")
	errAlertRepositories = errors.New("Choose 1 to 100 repositories as owner/name for job_conclusion.")
	errAlertRules        = errors.New("Keep up to 50 threshold rules.")
	errAlertRuleID       = errors.New("Keep the rule IDs GET /api/alerts/rules returns, once each, and leave the ID out for a new rule.")
	errAlertRuleName     = errors.New("Name each threshold rule with 1 to 100 characters.")
	errAlertRuleSeries   = errors.New("Choose a series, scope and agg for each threshold rule as GET /api/metrics/catalog lists them.")
	errAlertRuleOp       = errors.New("Compare with >, >=, < or <= against a finite threshold.")
	errAlertRuleFor      = errors.New("Enter for as a duration up to 24h, such as 15m.")
)

// alertDefaultView is one kind's rule in force, with the saved changes to it.
type alertDefaultView struct {
	Kind       string          `json:"kind"`
	Enabled    bool            `json:"enabled"`
	Severity   string          `json:"severity"`
	Channels   []int64         `json:"channels"`
	Cooldown   string          `json:"cooldown"`
	Thresholds alertThresholds `json:"thresholds"`
	Override   *alertOverride  `json:"override,omitempty"`
}

// alertRulesResponse is GET and PUT /api/alerts/rules.
type alertRulesResponse struct {
	Revision int64              `json:"revision"`
	Defaults []alertDefaultView `json:"defaults"`
	Rules    []alertUserRule    `json:"rules"`
	MaxRules int                `json:"max_rules"`
	// Maintenance are the weekly maintenance windows.
	Maintenance []alertMaintenance `json:"maintenance"`
}

// alertUserRuleInput is a rule as PUT receives it: no ID for a new rule, and enabled unless false.
type alertUserRuleInput struct {
	ID        int64   `json:"id"`
	Name      string  `json:"name"`
	Enabled   *bool   `json:"enabled"`
	Series    string  `json:"series"`
	Scope     string  `json:"scope"`
	Agg       string  `json:"agg"`
	Op        string  `json:"op"`
	Threshold float64 `json:"threshold"`
	For       string  `json:"for"`
	Severity  string  `json:"severity"`
	Channels  []int64 `json:"channels"`
	Cooldown  string  `json:"cooldown"`
}

// alertRulesRequest is the PUT /api/alerts/rules body. It replaces every
// saved change; revision, when given, must match the saved one.
type alertRulesRequest struct {
	Revision *int64                   `json:"revision"`
	Defaults map[string]alertOverride `json:"defaults"`
	Rules    []alertUserRuleInput     `json:"rules"`
	// Maintenance replaces the maintenance windows.
	Maintenance []alertMaintenance `json:"maintenance"`
}

func registerAlertRoutes(mux *http.ServeMux, a *panelAccess, panel *panelState) {
	mux.HandleFunc("GET /api/alerts/rules", a.require("fleet:read", func(w http.ResponseWriter, r *http.Request, _ panelIdentity) {
		a.alertRules(w, r, panel.notify)
	}))
	mux.HandleFunc("PUT /api/alerts/rules", a.require("admin", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.saveAlertRules(w, r, user, panel)
	}))
}

func (a *panelAccess) alertRules(w http.ResponseWriter, r *http.Request, n *notifier) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	doc, revision, err := loadAlertDocument(ctx, a.db)
	if err != nil {
		http.Error(w, "Could not read the alert rules.", http.StatusServiceUnavailable)
		return
	}
	panelJSON(w, http.StatusOK, alertRulesView(doc, revision, n.config()))
}

func alertRulesView(doc alertDocument, revision int64, cfg notifyConfig) alertRulesResponse {
	set := doc.ruleSet(cfg, revision)
	response := alertRulesResponse{Revision: revision, Rules: doc.Rules, MaxRules: alertMaxRules,
		Defaults: make([]alertDefaultView, 0, len(incidentKindNames)), Maintenance: doc.Maintenance}
	if response.Maintenance == nil {
		response.Maintenance = []alertMaintenance{}
	}
	for _, kind := range alertDefaultKinds() {
		rule := set.kinds[kind]
		view := alertDefaultView{Kind: kind, Enabled: rule.Enabled, Severity: rule.Severity,
			Channels: append([]int64{}, rule.Channels...), Cooldown: alertDuration(rule.Cooldown), Thresholds: thresholdsOf(kind, rule)}
		if override, ok := doc.Defaults[kind]; ok {
			view.Override = &override
		}
		response.Defaults = append(response.Defaults, view)
	}
	return response
}

// alertDefaultKinds are the kinds with a built-in rule: all but user rules.
func alertDefaultKinds() []string {
	return slices.DeleteFunc(slices.Clone(incidentKindNames), func(kind string) bool { return kind == incidentRule })
}

func (a *panelAccess) saveAlertRules(w http.ResponseWriter, r *http.Request, user panelIdentity, panel *panelState) {
	var input alertRulesRequest
	if !decodePanelJSONLimit(w, r, &input, 64<<10) {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 8*time.Second)
	defer cancel()
	n := panel.notify
	current, revision, err := loadAlertDocument(ctx, a.db)
	var channels map[int64]bool
	if err == nil {
		channels, err = alertChannelIDs(ctx, a.db)
	}
	if err != nil {
		http.Error(w, "Could not read the alert rules.", http.StatusServiceUnavailable)
		return
	}
	if input.Revision != nil && *input.Revision != revision {
		http.Error(w, "The alert rules changed since you read them. Reload and try again.", http.StatusConflict)
		return
	}
	next, err := input.document(current, channels, panel.metricDefinitions())
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	data, err := json.Marshal(next)
	if err != nil {
		http.Error(w, "Could not save the alert rules.", http.StatusServiceUnavailable)
		return
	}
	err = a.change(ctx, user, "alerts.rules.update", alertAuditSummary(current, next, revision+1), func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `INSERT INTO alert_config (id, revision, document) VALUES (1, ?, ?)
            ON CONFLICT (id) DO UPDATE SET revision = excluded.revision, document = excluded.document
            WHERE alert_config.revision = ?`, revision+1, string(data), revision)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count == 0 {
			return cmp.Or(err, errAlertRevision)
		}
		return nil
	})
	switch {
	case panelPermissionsChanged(w, err):
		return
	case errors.Is(err, errAlertRevision):
		http.Error(w, "The alert rules changed since you read them. Reload and try again.", http.StatusConflict)
		return
	case err != nil:
		http.Error(w, "Could not save the alert rules.", http.StatusServiceUnavailable)
		return
	}
	if err := n.reloadAlertRules(ctx); err != nil {
		http.Error(w, "Could not read the alert rules.", http.StatusServiceUnavailable)
		return
	}
	panelJSON(w, http.StatusOK, alertRulesView(next, revision+1, n.config()))
}

// alertChannelIDs lists the channels a rule may name: the panel's and 0 for RUNQUILL_NOTIFY_URL.
func alertChannelIDs(ctx context.Context, db *sql.DB) (map[int64]bool, error) {
	ids := map[int64]bool{0: true}
	rows, err := db.QueryContext(ctx, "SELECT id FROM notify_channels")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids[id] = true
	}
	return ids, rows.Err()
}

// document checks the request and returns the document to save. Rules keep
// their IDs; new rules are numbered after every ID used before.
func (in alertRulesRequest) document(current alertDocument, channels map[int64]bool, catalog []metricDef) (alertDocument, error) {
	next := alertDocument{Rules: []alertUserRule{}, NextID: current.NextID}
	for kind, override := range in.Defaults {
		if !slices.Contains(alertDefaultKinds(), kind) {
			return next, errAlertKind
		}
		normalized, err := override.normalize(kind, channels)
		if err != nil {
			return next, err
		}
		if next.Defaults == nil {
			next.Defaults = make(map[string]alertOverride)
		}
		next.Defaults[kind] = normalized
	}
	if len(in.Rules) > alertMaxRules {
		return next, errAlertRules
	}
	known := make(map[int64]bool, len(current.Rules))
	for _, rule := range current.Rules {
		known[rule.ID] = true
	}
	for _, input := range in.Rules {
		rule, err := input.normalize(channels, catalog)
		if err != nil {
			return next, err
		}
		switch {
		case input.ID == 0:
			rule.ID = next.NextID
			next.NextID++
		case !known[input.ID]:
			return next, errAlertRuleID
		default:
			delete(known, input.ID)
			rule.ID = input.ID
		}
		next.Rules = append(next.Rules, rule)
	}
	maintenance, err := normalizeMaintenance(in.Maintenance)
	if err != nil {
		return next, err
	}
	if len(maintenance) > 0 {
		next.Maintenance = maintenance
	}
	return next, nil
}

func normalizeAlertChannels(ids []int64, channels map[int64]bool) ([]int64, error) {
	if len(ids) > alertMaxChannels {
		return nil, errAlertChannels
	}
	out := slices.Clone(ids)
	slices.Sort(out)
	out = slices.Compact(out)
	for _, id := range out {
		if !channels[id] {
			return nil, errAlertChannels
		}
	}
	return out, nil
}

// normalize checks an override of kind's rule.
func (o alertOverride) normalize(kind string, channels map[int64]bool) (alertOverride, error) {
	out := alertOverride{Enabled: o.Enabled, Cooldown: strings.TrimSpace(o.Cooldown)}
	if o.Severity != "" && !slices.Contains(notifySeverities, o.Severity) {
		return out, errAlertSeverity
	}
	out.Severity = o.Severity
	var err error
	if out.Channels, err = normalizeAlertChannels(o.Channels, channels); err != nil {
		return out, err
	}
	if len(out.Channels) == 0 {
		out.Channels = nil
	}
	if out.Cooldown != "" {
		d, ok := alertParseDuration(out.Cooldown, alertMinCooldown, alertMaxCooldown)
		if !ok {
			return out, errAlertCooldown
		}
		out.Cooldown = alertDuration(d)
	}
	t, allowed := o.Thresholds, alertThresholdNames[kind]
	set := map[string]bool{alertThresholdAfter: t.After != "", alertThresholdFor: t.For != "", alertThresholdWindow: t.Window != "",
		alertThresholdCount: t.Count != nil, alertThresholdRatio: t.Ratio != nil, alertThresholdFactor: t.Factor != nil,
		alertThresholdRepositories: t.Repositories != nil}
	for name, present := range set {
		if present && !slices.Contains(allowed, name) {
			return out, errAlertThreshold
		}
	}
	duration := func(raw string, low time.Duration) (string, error) {
		if raw == "" {
			return "", nil
		}
		d, ok := alertParseDuration(raw, low, alertMaxFor)
		if !ok {
			return "", errAlertThreshold
		}
		return alertDuration(d), nil
	}
	if out.Thresholds.After, err = duration(t.After, time.Minute); err != nil {
		return out, err
	}
	if out.Thresholds.For, err = duration(t.For, 0); err != nil {
		return out, err
	}
	if out.Thresholds.Window, err = duration(t.Window, time.Minute); err != nil {
		return out, err
	}
	if t.Count != nil && (*t.Count < 1 || *t.Count > 100) || t.Ratio != nil && (!finite(*t.Ratio) || *t.Ratio <= 0 || *t.Ratio > 1) ||
		t.Factor != nil && (!finite(*t.Factor) || *t.Factor < 1 || *t.Factor > 100) {
		return out, errAlertThreshold
	}
	out.Thresholds.Count, out.Thresholds.Ratio, out.Thresholds.Factor = t.Count, t.Ratio, t.Factor
	if t.Repositories != nil {
		repositories := make([]string, 0, len(t.Repositories))
		for _, name := range t.Repositories {
			name = strings.ToLower(strings.TrimSpace(name))
			if !repositoryName.MatchString(name) {
				return out, errAlertRepositories
			}
			repositories = append(repositories, name)
		}
		slices.Sort(repositories)
		out.Thresholds.Repositories = slices.Compact(repositories)
		if len(out.Thresholds.Repositories) > alertMaxRepositories {
			return out, errAlertRepositories
		}
	}
	// job_conclusion reports only chosen repositories, so turning it on needs one.
	if kind == incidentJobConclusion && out.Enabled != nil && *out.Enabled && len(out.Thresholds.Repositories) == 0 {
		return out, errAlertRepositories
	}
	return out, nil
}

// normalize checks a user rule against the series catalog.
func (in alertUserRuleInput) normalize(channels map[int64]bool, catalog []metricDef) (alertUserRule, error) {
	rule := alertUserRule{Name: strings.TrimSpace(in.Name), Enabled: in.Enabled == nil || *in.Enabled, Series: in.Series,
		Scope: in.Scope, Agg: in.Agg, Op: in.Op, Threshold: in.Threshold, Severity: in.Severity}
	if n := utf8.RuneCountInString(rule.Name); n == 0 || n > alertMaxNameRunes || strings.ContainsFunc(rule.Name, isControlRune) {
		return rule, errAlertRuleName
	}
	def := metricDefinition(catalog, in.Series)
	kind, value, scoped := strings.Cut(in.Scope, ":")
	if def == nil || !slices.Contains(def.aggs, in.Agg) || !slices.Contains(def.scopes, kind) ||
		in.Scope != "" && (!scoped || value == "" || len(in.Scope) > metricMaxScope || strings.ContainsFunc(value, isControlRune) ||
			strings.ContainsRune(value, ' ')) {
		return rule, errAlertRuleSeries
	}
	if !slices.Contains([]string{">", ">=", "<", "<="}, in.Op) || !finite(in.Threshold) {
		return rule, errAlertRuleOp
	}
	d, ok := alertParseDuration(in.For, 0, alertMaxFor)
	if in.For == "" {
		d, ok = 0, true
	}
	if !ok {
		return rule, errAlertRuleFor
	}
	rule.For = alertDuration(d)
	if rule.Severity == "" {
		rule.Severity = severityWarning
	}
	if !slices.Contains(notifySeverities, rule.Severity) {
		return rule, errAlertSeverity
	}
	var err error
	if rule.Channels, err = normalizeAlertChannels(in.Channels, channels); err != nil {
		return rule, err
	}
	if in.Cooldown != "" {
		cooldown, ok := alertParseDuration(in.Cooldown, alertMinCooldown, alertMaxCooldown)
		if !ok {
			return rule, errAlertCooldown
		}
		rule.Cooldown = alertDuration(cooldown)
	}
	return rule, nil
}

func isControlRune(r rune) bool { return r < ' ' || r == 0x7f }

// alertAuditSummary describes a rule change for the audit trail.
func alertAuditSummary(before, after alertDocument, revision int64) string {
	changed := 0
	for _, kind := range alertDefaultKinds() {
		old, hadOld := before.Defaults[kind]
		next, hasNext := after.Defaults[kind]
		a, _ := json.Marshal(old)
		b, _ := json.Marshal(next)
		if hadOld != hasNext || string(a) != string(b) {
			changed++
		}
	}
	return fmt.Sprintf("revision %d: %d default rules changed, %d threshold rules, %d maintenance windows", revision, changed, len(after.Rules), len(after.Maintenance))
}
