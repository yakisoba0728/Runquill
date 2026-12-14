package app

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

// User threshold rules are evaluated against the time series the panel
// records. Each rule reads the latest point of its series at the series'
// finest resolution, so a one-minute series is checked every minute and a
// latency series every five. A rule opens its incident once the condition
// holds over consecutive points for its duration, and closes it on the first
// point that does not meet it; a missing point starts the duration over.
// Every read is one indexed row, so no evaluation holds the database.

const (
	alertEvalEvery = time.Minute
	// alertEvalDelay lets the sampler write the minute's points first.
	alertEvalDelay = 5 * time.Second
	// alertEvalStale ignores a series without a point in this many periods.
	alertEvalStale = 3
)

// ruleState is one user rule between evaluations.
type ruleState struct {
	signature string
	// last is the latest point evaluated, and since the first point of the
	// current run that met the condition (0 without one).
	last, since int64
	open        bool
}

type ruleEvaluator struct {
	db      *sql.DB
	notify  *notifier
	catalog func() []metricDef
	state   map[int64]*ruleState
	seeded  bool
}

func newRuleEvaluator(db *sql.DB, n *notifier, catalog func() []metricDef) *ruleEvaluator {
	return &ruleEvaluator{db: db, notify: n, catalog: catalog, state: make(map[int64]*ruleState)}
}

// run evaluates the rules every minute until ctx ends.
func (e *ruleEvaluator) run(ctx context.Context) {
	if e == nil || e.notify == nil {
		return
	}
	for {
		now := time.Now()
		next := now.Truncate(alertEvalEvery).Add(alertEvalEvery + alertEvalDelay)
		timer := time.NewTimer(next.Sub(now))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case at := <-timer.C:
			if err := e.evaluate(ctx, at); err != nil && ctx.Err() == nil {
				slog.Warn("evaluate alert rules", "error", err)
			}
		}
	}
}

// evaluate checks every rule once at now.
func (e *ruleEvaluator) evaluate(ctx context.Context, now time.Time) error {
	set := e.notify.rules.Load()
	if !e.seeded {
		open, err := e.notify.incidents.openScopes(ctx, incidentRule)
		if err != nil {
			return err
		}
		for scope := range open {
			first, _, _ := strings.Cut(scope, " ")
			id, err := strconv.ParseInt(strings.TrimPrefix(first, "rule:"), 10, 64)
			if err != nil {
				continue
			}
			// An open incident of a rule that still measures the same resumes; one of a changed rule closes below.
			state := &ruleState{open: true}
			if rule, ok := set.userRule(id); ok && rule.Scope == strings.TrimSpace(strings.TrimPrefix(scope, first)) {
				state.signature = rule.signature()
			}
			e.state[id] = state
		}
		e.seeded = true
	}
	catalog := e.catalog()
	present := make(map[int64]bool, len(set.users))
	var events []notifyEvent
	for _, rule := range set.users {
		present[rule.ID] = true
		state := e.state[rule.ID]
		if state != nil && (state.signature != rule.signature() || !rule.Enabled) {
			if state.open {
				events = append(events, e.forget(state, rule.ID, now))
			}
			state = nil
			delete(e.state, rule.ID)
		}
		if !rule.Enabled {
			continue
		}
		if state == nil {
			state = &ruleState{signature: rule.signature()}
			e.state[rule.ID] = state
		}
		def := metricDefinition(catalog, rule.Series)
		if def == nil {
			continue
		}
		resolution := def.finest()
		ts, value, ok, err := readRulePoint(ctx, e.db, rule, resolution, now)
		if err != nil {
			return err
		}
		if !ok {
			state.since = 0
			continue
		}
		if ts == state.last {
			continue
		}
		if state.last != 0 && ts != state.last+resolution {
			state.since = 0
		}
		state.last = ts
		if !rule.met(value) {
			state.since = 0
			if state.open {
				state.open = false
				events = append(events, notifyEvent{Kind: notifyRuleRecovered, Rule: rule.ID, Title: rule.Name,
					Subject: rule.Series, Detail: rule.Scope, Time: now})
			}
			continue
		}
		if state.since == 0 {
			state.since = ts
		}
		held := time.Duration(ts+resolution-state.since) * time.Second
		if held < rule.forDuration {
			continue
		}
		state.open = true
		events = append(events, notifyEvent{Kind: notifyRuleTriggered, Rule: rule.ID, Title: rule.Name, Severity: rule.Severity,
			Subject: rule.Series, Detail: rule.Scope, Reason: rule.condition(), Unit: def.unit, Value: value,
			Limit: rule.Threshold, Waiting: held, Time: now})
	}
	// A rule removed while its incident was open closes it without a message.
	for id, state := range e.state {
		if !present[id] {
			if state.open {
				events = append(events, e.forget(state, id, now))
			}
			delete(e.state, id)
		}
	}
	for _, ev := range events {
		e.notify.Notify(ev)
	}
	return nil
}

// forget closes a rule's open incident without a message. The scope is read
// from the incident, since the rule may be gone or measure something else now.
func (e *ruleEvaluator) forget(state *ruleState, id int64, now time.Time) notifyEvent {
	state.open = false
	ev := notifyEvent{Kind: notifyRuleRecovered, Rule: id, Time: now, forget: true}
	var scope string
	err := e.db.QueryRowContext(context.Background(), "SELECT scope FROM incidents WHERE kind = ? AND resolved_at IS NULL AND (scope = ? OR scope LIKE ?)",
		incidentRule, "rule:"+strconv.FormatInt(id, 10), "rule:"+strconv.FormatInt(id, 10)+" %").Scan(&scope)
	if err == nil {
		_, ev.Detail, _ = strings.Cut(scope, " ")
	}
	return ev
}

// readRulePoint returns the latest recent point of rule's series and its agg value.
func readRulePoint(ctx context.Context, db *sql.DB, rule alertCompiledRule, resolution int64, now time.Time) (int64, float64, bool, error) {
	column, ok := map[string]string{"avg": "p.avg", "min": "p.min", "max": "p.max", "sum": "p.sum", "p50": "p.p50", "p95": "p.p95"}[rule.Agg]
	if !ok {
		return 0, 0, false, nil
	}
	var ts int64
	var value sql.NullFloat64
	err := db.QueryRowContext(ctx, `SELECT p.ts, `+column+` FROM metric_points p JOIN metric_series s ON s.id = p.series
        WHERE s.name = ? AND s.scope = ? AND p.resolution = ? AND p.ts > ? ORDER BY p.ts DESC LIMIT 1`,
		rule.Series, rule.Scope, resolution, now.Unix()-alertEvalStale*resolution).Scan(&ts, &value)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, false, nil
	}
	if err != nil {
		return 0, 0, false, err
	}
	return ts, value.Float64, value.Valid, nil
}
