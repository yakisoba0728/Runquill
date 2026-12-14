package app

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"time"
)

// Incidents record when a problem opened and closed. A problem event updates
// the open incident of its kind and scope or opens one; its recovery event
// closes it. A problem that returns within incidentReopenWindow reopens the
// same incident and counts another occurrence (flapping). One-shot kinds,
// such as job_failed, have no recovery event and close after
// incidentEventQuiet without a new occurrence.

const incidentSchema = `
CREATE TABLE IF NOT EXISTS incidents (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    kind TEXT NOT NULL,
    scope TEXT NOT NULL DEFAULT '',
    severity TEXT NOT NULL CHECK (severity IN ('critical', 'warning', 'info')),
    title TEXT NOT NULL,
    detail TEXT NOT NULL DEFAULT '{}',
    opened_at INTEGER NOT NULL,
    last_seen_at INTEGER NOT NULL,
    resolved_at INTEGER,
    occurrences INTEGER NOT NULL DEFAULT 1,
    acked_by INTEGER,
    acked_at INTEGER,
    silenced_until INTEGER
);
CREATE INDEX IF NOT EXISTS incidents_open ON incidents(kind, scope) WHERE resolved_at IS NULL;
CREATE INDEX IF NOT EXISTS incidents_resolved ON incidents(kind, scope, resolved_at);
CREATE TABLE IF NOT EXISTS incident_notes (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    incident INTEGER NOT NULL,
    author INTEGER NOT NULL,
    at INTEGER NOT NULL,
    body TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS incident_notes_incident ON incident_notes(incident, id);
`

const (
	// incidentReopenWindow is how soon after it resolved a returning problem reopens its incident.
	incidentReopenWindow = 10 * time.Minute
	// incidentEventQuiet closes a one-shot incident without a new occurrence.
	incidentEventQuiet = time.Hour
	// incidentRetention keeps resolved incidents and their notes.
	incidentRetention = 90 * 24 * time.Hour
	// incidentTouchEvery spaces the last-seen updates of a persisting problem.
	incidentTouchEvery = time.Minute
	// incidentRecent is how many open incidents the snapshot lists.
	incidentRecent = 5
)

// incidentRef is what an event did to its incident.
type incidentRef struct {
	ID          int64
	Acked       bool
	Opened      bool
	Reopened    bool
	Resolved    bool
	Occurrences int
	OpenedAt    time.Time
}

// incidentDetail is the incidents.detail JSON: the latest values of the problem.
type incidentDetail struct {
	Event            string `json:"event,omitempty"`
	Host             string `json:"host,omitempty"`
	Repository       string `json:"repository,omitempty"`
	Job              string `json:"job,omitempty"`
	JobID            int64  `json:"job_id,omitempty"`
	Reason           string `json:"reason,omitempty"`
	WaitingSeconds   int64  `json:"waiting_seconds,omitempty"`
	ThresholdSeconds int64  `json:"threshold_seconds,omitempty"`
	Pool             string `json:"pool,omitempty"`
	Subject          string `json:"subject,omitempty"`
	Detail           string `json:"detail,omitempty"`
	Actor            string `json:"actor,omitempty"`
	Unit             string `json:"unit,omitempty"`
	// Value and Limit are set together, for the kinds that measure a value against a threshold.
	Value *float64 `json:"value,omitempty"`
	Limit *float64 `json:"limit,omitempty"`
	Count int      `json:"count,omitempty"`
	Rule  int64    `json:"rule,omitempty"`
}

func incidentDetailOf(msg notifyMessage) string {
	detail := incidentDetail{Event: string(msg.Event), Host: msg.Host, Repository: msg.Repository, Job: msg.Job,
		JobID: msg.JobID, Reason: msg.Reason, WaitingSeconds: int64(msg.Waiting / time.Second),
		ThresholdSeconds: int64(msg.Threshold / time.Second), Pool: msg.Pool, Subject: msg.Subject, Detail: msg.Detail,
		Actor: msg.Actor, Unit: msg.Unit, Count: msg.Count, Rule: msg.Rule}
	if msg.event().measured() {
		detail.Value, detail.Limit = &msg.Value, &msg.Limit
	}
	data, _ := json.Marshal(detail)
	return string(data)
}

// incidentSummary is the snapshot's view of the open incidents.
type incidentSummary struct {
	Open int `json:"open"`
	// Severity is the highest severity of an open incident.
	Severity string          `json:"severity,omitempty"`
	Recent   []incidentBrief `json:"recent"`
	counts   [3]int          // by severityRank
}

type incidentBrief struct {
	ID          int64     `json:"id"`
	Kind        string    `json:"kind"`
	Scope       string    `json:"scope"`
	Severity    string    `json:"severity"`
	Title       string    `json:"title"`
	OpenedAt    time.Time `json:"opened_at"`
	LastSeenAt  time.Time `json:"last_seen_at"`
	Occurrences int       `json:"occurrences"`
	Acked       bool      `json:"acked"`
}

// incidentTracker writes incidents for the notifier and keeps the summary
// the panel snapshot and /metrics show.
type incidentTracker struct {
	db  *sql.DB
	log *slog.Logger

	mu       sync.Mutex
	summary  incidentSummary
	listener func(incidentSummary)
}

func newIncidentTracker(db *sql.DB, log *slog.Logger) *incidentTracker {
	return &incidentTracker{db: db, log: log, summary: incidentSummary{Recent: []incidentBrief{}}}
}

// observe applies a message to its incident.
func (t *incidentTracker) observe(ctx context.Context, msg notifyMessage, now time.Time) (incidentRef, error) {
	kind, known := incidentKinds[msg.Kind]
	if t == nil || !known {
		return incidentRef{}, nil
	}
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return incidentRef{}, err
	}
	defer tx.Rollback()
	var ref incidentRef
	var opened, lastSeen int64
	var acked sql.NullInt64
	err = tx.QueryRowContext(ctx, `SELECT id, opened_at, last_seen_at, occurrences, acked_at FROM incidents
        WHERE kind = ? AND scope = ? AND resolved_at IS NULL ORDER BY id DESC LIMIT 1`, msg.Kind, msg.Scope).
		Scan(&ref.ID, &opened, &lastSeen, &ref.Occurrences, &acked)
	found := err == nil
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return incidentRef{}, err
	}
	changed := true
	switch {
	case msg.Resolved && !found:
		return incidentRef{}, nil
	case msg.Resolved:
		_, err = tx.ExecContext(ctx, "UPDATE incidents SET resolved_at = ?, last_seen_at = ? WHERE id = ?", now.Unix(), now.Unix(), ref.ID)
		ref.Resolved = true
	case found:
		changed = false
		if kind.oneShot || now.Unix()-lastSeen >= int64(incidentTouchEvery/time.Second) {
			_, err = tx.ExecContext(ctx, "UPDATE incidents SET last_seen_at = ?, detail = ? WHERE id = ?",
				now.Unix(), incidentDetailOf(msg), ref.ID)
		}
	default:
		err = tx.QueryRowContext(ctx, `SELECT id, opened_at, occurrences, acked_at FROM incidents
            WHERE kind = ? AND scope = ? AND resolved_at >= ? ORDER BY resolved_at DESC, id DESC LIMIT 1`,
			msg.Kind, msg.Scope, now.Add(-incidentReopenWindow).Unix()).Scan(&ref.ID, &opened, &ref.Occurrences, &acked)
		switch {
		case err == nil:
			ref.Occurrences++
			ref.Reopened = true
			_, err = tx.ExecContext(ctx, `UPDATE incidents SET resolved_at = NULL, last_seen_at = ?, occurrences = ?, detail = ?
                WHERE id = ?`, now.Unix(), ref.Occurrences, incidentDetailOf(msg), ref.ID)
		case errors.Is(err, sql.ErrNoRows):
			var result sql.Result
			result, err = tx.ExecContext(ctx, `INSERT INTO incidents (kind, scope, severity, title, detail, opened_at, last_seen_at)
                VALUES (?, ?, ?, ?, ?, ?, ?)`, msg.Kind, msg.Scope, msg.Severity, cmp.Or(msg.Title, kind.title), incidentDetailOf(msg), now.Unix(), now.Unix())
			if err == nil {
				ref.ID, err = result.LastInsertId()
			}
			ref.Occurrences, ref.Opened, opened = 1, true, now.Unix()
		}
	}
	if err != nil {
		return incidentRef{}, err
	}
	if err := tx.Commit(); err != nil {
		return incidentRef{}, err
	}
	ref.Acked, ref.OpenedAt = acked.Valid, time.Unix(opened, 0).UTC()
	if changed {
		if err := t.refresh(ctx); err != nil {
			t.log.Warn("read incident summary", "error", err)
		}
	}
	return ref, nil
}

// refresh reads the open incidents again and passes the summary to the listener.
func (t *incidentTracker) refresh(ctx context.Context) error {
	if t == nil {
		return nil
	}
	summary := incidentSummary{Recent: []incidentBrief{}}
	rows, err := t.db.QueryContext(ctx, "SELECT severity, count(*) FROM incidents WHERE resolved_at IS NULL GROUP BY severity")
	if err != nil {
		return err
	}
	for rows.Next() {
		var severity string
		var count int
		if err := rows.Scan(&severity, &count); err != nil {
			rows.Close()
			return err
		}
		summary.counts[severityRank(severity)] += count
		summary.Open += count
		if summary.Severity == "" || severityRank(severity) > severityRank(summary.Severity) {
			summary.Severity = severity
		}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	rows, err = t.db.QueryContext(ctx, `SELECT id, kind, scope, severity, title, opened_at, last_seen_at, occurrences, acked_at IS NOT NULL
        FROM incidents WHERE resolved_at IS NULL ORDER BY opened_at DESC, id DESC LIMIT ?`, incidentRecent)
	if err != nil {
		return err
	}
	for rows.Next() {
		var b incidentBrief
		var opened, seen int64
		if err := rows.Scan(&b.ID, &b.Kind, &b.Scope, &b.Severity, &b.Title, &opened, &seen, &b.Occurrences, &b.Acked); err != nil {
			rows.Close()
			return err
		}
		b.OpenedAt, b.LastSeenAt = time.Unix(opened, 0).UTC(), time.Unix(seen, 0).UTC()
		summary.Recent = append(summary.Recent, b)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	t.mu.Lock()
	t.summary = summary
	listener := t.listener
	t.mu.Unlock()
	if listener != nil {
		listener(summary)
	}
	return nil
}

// listen passes the current summary to listener now and after every change.
func (t *incidentTracker) listen(listener func(incidentSummary)) {
	if t == nil {
		return
	}
	t.mu.Lock()
	t.listener = listener
	summary := t.summary
	t.mu.Unlock()
	listener(summary)
}

func (t *incidentTracker) current() incidentSummary {
	if t == nil {
		return incidentSummary{Recent: []incidentBrief{}}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.summary
}

// maintain closes quiet one-shot incidents and deletes resolved incidents
// older than the retention, with their notes.
func (t *incidentTracker) maintain(ctx context.Context, now time.Time) error {
	if t == nil {
		return nil
	}
	var oneShot []any
	for name, kind := range incidentKinds {
		if kind.oneShot {
			oneShot = append(oneShot, name)
		}
	}
	result, err := t.db.ExecContext(ctx, `UPDATE incidents SET resolved_at = ? WHERE resolved_at IS NULL AND last_seen_at < ?
        AND kind IN (`+strings.TrimSuffix(strings.Repeat("?,", len(oneShot)), ",")+`)`,
		append([]any{now.Unix(), now.Add(-incidentEventQuiet).Unix()}, oneShot...)...)
	if err != nil {
		return err
	}
	closed, _ := result.RowsAffected()
	cutoff := now.Add(-incidentRetention).Unix()
	for {
		pruned, err := t.pruneBatch(ctx, cutoff)
		if err != nil {
			return err
		}
		if pruned < notifyPruneBatch {
			break
		}
	}
	if closed > 0 {
		return t.refresh(ctx)
	}
	return nil
}

func (t *incidentTracker) pruneBatch(ctx context.Context, cutoff int64) (int64, error) {
	tx, err := t.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	const batch = "SELECT id FROM incidents WHERE resolved_at < ? ORDER BY id LIMIT ?"
	if _, err := tx.ExecContext(ctx, "DELETE FROM incident_notes WHERE incident IN ("+batch+")", cutoff, notifyPruneBatch); err != nil {
		return 0, err
	}
	result, err := tx.ExecContext(ctx, "DELETE FROM incidents WHERE id IN ("+batch+")", cutoff, notifyPruneBatch)
	if err != nil {
		return 0, err
	}
	pruned, err := result.RowsAffected()
	if err != nil {
		return 0, err
	}
	return pruned, tx.Commit()
}

// fleetState rebuilds the scheduler's alert state from the open incidents.
func (t *incidentTracker) fleetState(ctx context.Context) (notifyFleetState, error) {
	state := notifyFleetState{Offline: make(map[string]bool)}
	if t == nil {
		return state, nil
	}
	rows, err := t.db.QueryContext(ctx, "SELECT kind, scope FROM incidents WHERE resolved_at IS NULL AND kind IN (?, ?)",
		incidentQueueStalled, incidentHostOffline)
	if err != nil {
		return state, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, scope string
		if err := rows.Scan(&kind, &scope); err != nil {
			return state, err
		}
		if kind == incidentQueueStalled {
			state.Stalled = true
		} else if host, ok := strings.CutPrefix(scope, "host:"); ok {
			state.Offline[host] = true
		}
	}
	return state, rows.Err()
}

func (t *incidentTracker) isOpen(ctx context.Context, kind, scope string) (bool, error) {
	if t == nil {
		return false, nil
	}
	var open bool
	err := t.db.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM incidents WHERE kind = ? AND scope = ? AND resolved_at IS NULL)",
		kind, scope).Scan(&open)
	return open, err
}

func (t *incidentTracker) writePrometheus(w io.Writer) {
	summary := t.current()
	fmt.Fprint(w, "# HELP runquill_incidents_open Open incidents by severity.\n# TYPE runquill_incidents_open gauge\n")
	for _, severity := range []string{severityCritical, severityWarning, severityInfo} {
		fmt.Fprintf(w, "runquill_incidents_open{severity=\"%s\"} %d\n", severity, summary.counts[severityRank(severity)])
	}
}

// incidentView is one incident in GET /api/incidents.
type incidentView struct {
	ID            int64          `json:"id"`
	Kind          string         `json:"kind"`
	Scope         string         `json:"scope"`
	Severity      string         `json:"severity"`
	Title         string         `json:"title"`
	Status        string         `json:"status"`
	Detail        incidentDetail `json:"detail"`
	OpenedAt      time.Time      `json:"opened_at"`
	LastSeenAt    time.Time      `json:"last_seen_at"`
	ResolvedAt    *time.Time     `json:"resolved_at,omitempty"`
	Occurrences   int            `json:"occurrences"`
	Flapping      bool           `json:"flapping"`
	AckedBy       int64          `json:"acked_by,omitempty"`
	AckedLogin    string         `json:"acked_login,omitempty"`
	AckedAt       *time.Time     `json:"acked_at,omitempty"`
	SilencedUntil *time.Time     `json:"silenced_until,omitempty"`
}

type incidentPage struct {
	Incidents []incidentView `json:"incidents"`
	// Next is the cursor for the following (older) page, or zero on the last page.
	Next int64 `json:"next,omitempty"`
}

type incidentNote struct {
	ID          int64     `json:"id"`
	Author      int64     `json:"author"`
	AuthorLogin string    `json:"author_login,omitempty"`
	At          time.Time `json:"at"`
	Body        string    `json:"body"`
}

// incidentDetailResponse is GET /api/incidents/{id}: the incident, its notes
// oldest first, and the metric series that show its problem.
type incidentDetailResponse struct {
	incidentView
	Notes  []incidentNote `json:"notes"`
	Series []string       `json:"series"`
}

type incidentFilter struct {
	status, severity, kind, scope string
	since, until, before          int64
	limit                         int
}

const incidentColumns = `i.id, i.kind, i.scope, i.severity, i.title, i.detail, i.opened_at, i.last_seen_at, i.resolved_at,
    i.occurrences, coalesce(i.acked_by, 0), coalesce(u.login, ''), i.acked_at, i.silenced_until`

func scanIncident(scan func(...any) error) (incidentView, error) {
	var v incidentView
	var detail string
	var opened, seen int64
	var resolved, acked, silenced sql.NullInt64
	if err := scan(&v.ID, &v.Kind, &v.Scope, &v.Severity, &v.Title, &detail, &opened, &seen, &resolved, &v.Occurrences,
		&v.AckedBy, &v.AckedLogin, &acked, &silenced); err != nil {
		return v, err
	}
	json.Unmarshal([]byte(detail), &v.Detail)
	v.OpenedAt, v.LastSeenAt = time.Unix(opened, 0).UTC(), time.Unix(seen, 0).UTC()
	v.Status, v.Flapping = "open", v.Occurrences > 1
	at := func(value sql.NullInt64) *time.Time {
		if !value.Valid {
			return nil
		}
		t := time.Unix(value.Int64, 0).UTC()
		return &t
	}
	if resolved.Valid {
		v.Status = "resolved"
	}
	v.ResolvedAt, v.AckedAt, v.SilencedUntil = at(resolved), at(acked), at(silenced)
	return v, nil
}

// readIncidents pages incidents newest first by ID.
func readIncidents(ctx context.Context, db *sql.DB, filter incidentFilter) (incidentPage, error) {
	page := incidentPage{Incidents: []incidentView{}}
	until := filter.until
	if until == 0 {
		until = 1<<63 - 1
	}
	rows, err := db.QueryContext(ctx, `SELECT `+incidentColumns+`
        FROM incidents i LEFT JOIN panel_users u ON u.github_id = i.acked_by
        WHERE i.id < ?
        AND (? = '' OR (? = 'open' AND i.resolved_at IS NULL) OR (? = 'resolved' AND i.resolved_at IS NOT NULL))
        AND (? = '' OR i.severity = ?) AND (? = '' OR i.kind = ?) AND (? = '' OR i.scope = ?)
        AND coalesce(i.resolved_at, ?) >= ? AND i.opened_at <= ?
        ORDER BY i.id DESC LIMIT ?`,
		filter.before, filter.status, filter.status, filter.status, filter.severity, filter.severity, filter.kind, filter.kind,
		filter.scope, filter.scope, until, filter.since, until, filter.limit+1)
	if err != nil {
		return page, err
	}
	defer rows.Close()
	for rows.Next() {
		v, err := scanIncident(rows.Scan)
		if err != nil {
			return page, err
		}
		page.Incidents = append(page.Incidents, v)
	}
	if err := rows.Err(); err != nil {
		return page, err
	}
	if len(page.Incidents) > filter.limit {
		page.Incidents = page.Incidents[:filter.limit]
		page.Next = page.Incidents[len(page.Incidents)-1].ID
	}
	return page, nil
}

var errIncidentMissing = errors.New("incident not found")

func readIncident(ctx context.Context, db *sql.DB, id int64) (incidentDetailResponse, error) {
	var response incidentDetailResponse
	view, err := scanIncident(db.QueryRowContext(ctx, `SELECT `+incidentColumns+`
        FROM incidents i LEFT JOIN panel_users u ON u.github_id = i.acked_by WHERE i.id = ?`, id).Scan)
	if errors.Is(err, sql.ErrNoRows) {
		return response, errIncidentMissing
	}
	if err != nil {
		return response, err
	}
	response.incidentView = view
	response.Notes = []incidentNote{}
	response.Series = append([]string{}, incidentKinds[view.Kind].series...)
	rows, err := db.QueryContext(ctx, `SELECT n.id, n.author, coalesce(u.login, ''), n.at, n.body FROM incident_notes n
        LEFT JOIN panel_users u ON u.github_id = n.author WHERE n.incident = ? ORDER BY n.id`, id)
	if err != nil {
		return response, err
	}
	defer rows.Close()
	for rows.Next() {
		var note incidentNote
		var at int64
		if err := rows.Scan(&note.ID, &note.Author, &note.AuthorLogin, &at, &note.Body); err != nil {
			return response, err
		}
		note.At = time.Unix(at, 0).UTC()
		response.Notes = append(response.Notes, note)
	}
	return response, rows.Err()
}

// classify replaces the error text an incident quotes with a code, for API tokens.
func (v *incidentView) classify() {
	v.Detail.Reason = notifyReasonCode(notifyKind(v.Detail.Event), v.Detail.Reason)
}
