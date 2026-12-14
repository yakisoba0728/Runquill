package app

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	incidentPageSize  = 50
	incidentPageLimit = 200
	incidentNoteLimit = 2000
)

var (
	errIncidentResolved = errors.New("This incident is already resolved.")
)

func registerIncidentRoutes(mux *http.ServeMux, a *panelAccess, panel *panelState) {
	mux.HandleFunc("GET /api/incidents", a.require("fleet:read", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.incidents(w, r, user.Scope != "")
	}))
	mux.HandleFunc("GET /api/incidents/{id}", a.require("fleet:read", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.incident(w, r, user.Scope != "")
	}))
	mux.HandleFunc("POST /api/incidents/{id}/ack", a.require("operator", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.ackIncident(w, r, user, panel.notify)
	}))
	mux.HandleFunc("POST /api/incidents/{id}/notes", a.require("operator", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.noteIncident(w, r, user)
	}))
}

func parseIncidentFilter(r *http.Request) (incidentFilter, bool) {
	query := r.URL.Query()
	filter := incidentFilter{status: query.Get("status"), severity: query.Get("severity"), kind: query.Get("kind"),
		scope: strings.TrimSpace(query.Get("scope")), before: 1<<63 - 1, limit: incidentPageSize}
	if !slices.Contains([]string{"", "open", "resolved"}, filter.status) ||
		(filter.severity != "" && !slices.Contains(notifySeverities, filter.severity)) ||
		(filter.kind != "" && incidentKinds[filter.kind].severity == "") || len(filter.scope) > 300 {
		return filter, false
	}
	for _, field := range []struct {
		name   string
		target *int64
	}{{"since", &filter.since}, {"until", &filter.until}, {"before", &filter.before}} {
		if raw := query.Get(field.name); raw != "" {
			value, err := strconv.ParseInt(raw, 10, 64)
			if err != nil || value < 0 {
				return filter, false
			}
			*field.target = value
		}
	}
	if raw := query.Get("limit"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			return filter, false
		}
		filter.limit = min(value, incidentPageLimit)
	}
	return filter, true
}

// incidents lists incidents newest first. classified replaces the error text
// they quote with codes, for API tokens.
func (a *panelAccess) incidents(w http.ResponseWriter, r *http.Request, classified bool) {
	filter, ok := parseIncidentFilter(r)
	if !ok {
		http.Error(w, "Use a valid status, severity, kind, scope, time range and page.", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	page, err := readIncidents(ctx, a.db, filter)
	if err != nil {
		http.Error(w, "Could not read incidents.", http.StatusServiceUnavailable)
		return
	}
	if classified {
		for i := range page.Incidents {
			page.Incidents[i].classify()
		}
	}
	panelJSON(w, http.StatusOK, page)
}

func (a *panelAccess) incident(w http.ResponseWriter, r *http.Request, classified bool) {
	id, ok := panelJobID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	detail, err := readIncident(ctx, a.db, id)
	if errors.Is(err, errIncidentMissing) {
		http.Error(w, "This incident does not exist.", http.StatusNotFound)
		return
	}
	if err != nil {
		http.Error(w, "Could not read incidents.", http.StatusServiceUnavailable)
		return
	}
	if classified {
		detail.classify()
	}
	panelJSON(w, http.StatusOK, detail)
}

// ackIncident records who is handling an open incident. Runquill stops
// repeating its notification but still sends the recovery.
func (a *panelAccess) ackIncident(w http.ResponseWriter, r *http.Request, user panelIdentity, n *notifier) {
	id, ok := panelJobID(w, r)
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	var resolved, acked sql.NullInt64
	err := a.db.QueryRowContext(ctx, "SELECT resolved_at, acked_at FROM incidents WHERE id = ?", id).Scan(&resolved, &acked)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		http.Error(w, "This incident does not exist.", http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, "Could not update the incident.", http.StatusServiceUnavailable)
		return
	case resolved.Valid:
		http.Error(w, "This incident is already resolved.", http.StatusConflict)
		return
	case acked.Valid:
		w.WriteHeader(http.StatusNoContent)
		return
	}
	err = a.change(ctx, user, "incident.ack", "#"+strconv.FormatInt(id, 10), func(tx *sql.Tx) error {
		result, err := tx.ExecContext(ctx, `UPDATE incidents SET acked_by = ?, acked_at = ?
            WHERE id = ? AND resolved_at IS NULL AND acked_at IS NULL`, user.GitHubID, time.Now().Unix(), id)
		if err != nil {
			return err
		}
		if changed, _ := result.RowsAffected(); changed == 0 {
			return errIncidentResolved
		}
		return nil
	})
	switch {
	case errors.Is(err, errIncidentResolved):
		http.Error(w, "This incident is already resolved.", http.StatusConflict)
		return
	case err != nil:
		if !panelPermissionsChanged(w, err) {
			http.Error(w, "Could not update the incident.", http.StatusServiceUnavailable)
		}
		return
	}
	if n != nil {
		if err := n.incidents.refresh(ctx); err != nil {
			n.log.Warn("read incident summary", "error", err)
		}
	}
	w.WriteHeader(http.StatusNoContent)
}

// noteIncident adds a note to an incident, open or resolved.
func (a *panelAccess) noteIncident(w http.ResponseWriter, r *http.Request, user panelIdentity) {
	id, ok := panelJobID(w, r)
	if !ok {
		return
	}
	var input struct {
		Body string `json:"body"`
	}
	if !decodePanelJSONLimit(w, r, &input, 16<<10) {
		return
	}
	body := strings.TrimSpace(input.Body)
	if body == "" || utf8.RuneCountInString(body) > incidentNoteLimit || !utf8.ValidString(body) {
		http.Error(w, "Write a note of 1 to 2000 characters.", http.StatusBadRequest)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	note := incidentNote{Author: user.GitHubID, AuthorLogin: user.Login, At: time.Now().UTC().Truncate(time.Second), Body: body}
	err := a.change(ctx, user, "incident.note", "#"+strconv.FormatInt(id, 10), func(tx *sql.Tx) error {
		var exists bool
		if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM incidents WHERE id = ?)", id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errIncidentMissing
		}
		result, err := tx.ExecContext(ctx, "INSERT INTO incident_notes (incident, author, at, body) VALUES (?, ?, ?, ?)",
			id, user.GitHubID, note.At.Unix(), body)
		if err != nil {
			return err
		}
		note.ID, err = result.LastInsertId()
		return err
	})
	switch {
	case errors.Is(err, errIncidentMissing):
		http.Error(w, "This incident does not exist.", http.StatusNotFound)
	case err != nil:
		if !panelPermissionsChanged(w, err) {
			http.Error(w, "Could not update the incident.", http.StatusServiceUnavailable)
		}
	default:
		panelJSON(w, http.StatusCreated, note)
	}
}
