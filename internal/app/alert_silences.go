package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"strings"
	"time"
)

// Silences and maintenance windows stop notifications, not incidents: a
// matching problem still opens and updates its incident, which shows until
// when it is silenced. A silence names a scope and an end time; a maintenance
// window repeats every week like a pool's warm_schedule. An empty matcher
// matches everything.

const alertSilenceSchema = `
CREATE TABLE IF NOT EXISTS alert_silences (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL DEFAULT '',
    host TEXT NOT NULL DEFAULT '',
    pool TEXT NOT NULL DEFAULT '',
    repository TEXT NOT NULL DEFAULT '',
    comment TEXT NOT NULL DEFAULT '',
    ends_at INTEGER NOT NULL,
    created_by INTEGER NOT NULL,
    created_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS alert_silences_ends ON alert_silences(ends_at);`

const (
	alertMaxSilences       = 100
	alertMaxSilence        = 30 * 24 * time.Hour
	alertMaxMaintenance    = 32
	alertSilenceRetention  = 7 * 24 * time.Hour
	alertMaxSilenceComment = 500
)

// alertMatcher picks the messages a silence or maintenance window holds back.
type alertMatcher struct {
	Kind       string `json:"kind"`
	Host       string `json:"host"`
	Pool       string `json:"pool"`
	Repository string `json:"repository"`
}

// matches reports whether msg falls in the matcher's scope. The host, pool and
// repository come from the message or its incident scope.
func (m alertMatcher) matches(msg notifyMessage) bool {
	if m.Kind != "" && m.Kind != msg.Kind {
		return false
	}
	parts := map[string]string{"host": msg.Host, "pool": msg.Pool, "repo": msg.Repository}
	for _, part := range strings.Fields(msg.Scope) {
		if kind, value, ok := strings.Cut(part, ":"); ok && parts[kind] == "" {
			parts[kind] = value
		}
	}
	return (m.Host == "" || m.Host == parts["host"]) && (m.Pool == "" || m.Pool == parts["pool"]) &&
		(m.Repository == "" || strings.EqualFold(m.Repository, parts["repo"]))
}

// alertSilence is a silence as the API shows it.
type alertSilence struct {
	ID int64 `json:"id"`
	alertMatcher
	Comment   string    `json:"comment"`
	EndsAt    time.Time `json:"ends_at"`
	CreatedBy int64     `json:"created_by"`
	CreatedAt time.Time `json:"created_at"`
}

// alertMaintenance is a weekly maintenance window, in the warm_schedule format.
type alertMaintenance struct {
	Name     string `json:"name"`
	Days     string `json:"days,omitempty"`
	From     string `json:"from"`
	To       string `json:"to"`
	Timezone string `json:"timezone,omitempty"`
	alertMatcher
}

// compiledMaintenance is a maintenance window with its schedule read.
type compiledMaintenance struct {
	alertMaintenance
	schedule *warmSchedule
}

// compile reads the window with the warm_schedule parser: one window that is open whenever it "warms".
func (m alertMaintenance) compile() (*warmSchedule, error) {
	return compileWarmSchedule(workerPool{WarmTimezone: m.Timezone,
		WarmSchedule: []warmScheduleRule{{Days: m.Days, From: m.From, To: m.To, Warm: 1}}})
}

func compileMaintenance(windows []alertMaintenance) []compiledMaintenance {
	out := make([]compiledMaintenance, 0, len(windows))
	for _, window := range windows {
		if schedule, err := window.compile(); err == nil && schedule != nil {
			out = append(out, compiledMaintenance{window, schedule})
		}
	}
	return out
}

// held reports until when msg is held back at now: the latest end of a silence
// or maintenance window that matches it, or zero when none does.
func (n *notifier) held(msg notifyMessage, now time.Time) time.Time {
	var until time.Time
	for _, silence := range *n.silences.Load() {
		if silence.EndsAt.After(now) && silence.matches(msg) && silence.EndsAt.After(until) {
			until = silence.EndsAt
		}
	}
	for _, window := range n.rules.Load().maintenance {
		if _, open := window.schedule.target(now); open && window.matches(msg) {
			// The window ends at its next minute outside it; incidents show the window's end coarsely.
			end := now.Truncate(time.Minute)
			for i := 0; i < minutesPerDay; i++ {
				if _, open := window.schedule.target(end); !open {
					break
				}
				end = end.Add(time.Minute)
			}
			if end.After(until) {
				until = end
			}
		}
	}
	return until
}

// loadSilences reads the silences in force at now.
func loadSilences(ctx context.Context, db *sql.DB, now time.Time) ([]alertSilence, error) {
	rows, err := db.QueryContext(ctx, `SELECT id, kind, host, pool, repository, comment, ends_at, created_by, created_at
        FROM alert_silences WHERE ends_at > ? ORDER BY id DESC`, now.Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	silences := []alertSilence{}
	for rows.Next() {
		var s alertSilence
		var ends, created int64
		if err := rows.Scan(&s.ID, &s.Kind, &s.Host, &s.Pool, &s.Repository, &s.Comment, &ends, &s.CreatedBy, &created); err != nil {
			return nil, err
		}
		s.EndsAt, s.CreatedAt = time.Unix(ends, 0).UTC(), time.Unix(created, 0).UTC()
		silences = append(silences, s)
	}
	return silences, rows.Err()
}

// silencesChanged reads the silences again and marks the open incidents
// they and the maintenance windows hold back.
func (n *notifier) silencesChanged(ctx context.Context) {
	if n == nil {
		return
	}
	now := n.cfg.now()
	silences, err := loadSilences(ctx, n.db, now)
	if err != nil {
		n.log.Warn("read silences", "error", err)
		return
	}
	n.silences.Store(&silences)
	if err := n.markSilenced(ctx, now); err != nil {
		n.log.Warn("mark silenced incidents", "error", err)
	}
}

// markSilenced sets silenced_until on every open incident from the silences and windows in force.
func (n *notifier) markSilenced(ctx context.Context, now time.Time) error {
	rows, err := n.db.QueryContext(ctx, `SELECT id, kind, scope, detail, coalesce(silenced_until, 0) FROM incidents WHERE resolved_at IS NULL`)
	if err != nil {
		return err
	}
	type change struct {
		id    int64
		until any
	}
	var changes []change
	for rows.Next() {
		var id, was int64
		var kind, scope, raw string
		if err := rows.Scan(&id, &kind, &scope, &raw, &was); err != nil {
			rows.Close()
			return err
		}
		var detail incidentDetail
		_ = json.Unmarshal([]byte(raw), &detail)
		msg := notifyMessage{Kind: kind, Scope: scope, Host: detail.Host, Pool: detail.Pool, Repository: detail.Repository}
		var until any
		if held := n.held(msg, now); !held.IsZero() {
			until = held.Unix()
		}
		if until != nil && until.(int64) != was || until == nil && was != 0 {
			changes = append(changes, change{id, until})
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, c := range changes {
		if _, err := n.db.ExecContext(ctx, "UPDATE incidents SET silenced_until = ? WHERE id = ?", c.until, c.id); err != nil {
			return err
		}
	}
	return nil
}

// pruneSilences deletes silences that ended more than a week ago.
func (n *notifier) pruneSilences(ctx context.Context, now time.Time) error {
	_, err := n.db.ExecContext(ctx, "DELETE FROM alert_silences WHERE ends_at < ?", now.Add(-alertSilenceRetention).Unix())
	return err
}
