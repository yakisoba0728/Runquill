package app

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

// GET /api/silences lists the silences in force, and with ended=true also those
// that ended in the last week; operators add and end them. Ending one sets its
// end to now, so it stays listed until pruneSilences deletes it a week later.
// Maintenance windows are saved with the alert rules (PUT /api/alerts/rules).

// Literals, so the panel translates them (TestPanelServerMessagesHaveTranslations).
var (
	errSilenceScope       = errors.New("Limit a silence or maintenance window to a reported incident kind, a host, a pool or an owner/name repository.")
	errSilenceEnd         = errors.New("End a silence within 30 days, with ends_at as an RFC 3339 time or duration as a length such as 2h.")
	errSilenceComment     = errors.New("Keep a silence comment to 500 characters.")
	errSilenceLimit       = errors.New("Keep up to 100 silences in force. End one first.")
	errSilenceMissing     = errors.New("This silence does not exist.")
	errAlertMaintenance   = errors.New("Give each maintenance window a name, days such as mon-fri, from and to as HH:MM, and an IANA time zone such as Asia/Seoul.")
	errAlertMaintenanceNo = errors.New("Keep up to 32 maintenance windows.")
)

// alertSilenceRequest is the POST /api/silences body: ends_at or duration.
type alertSilenceRequest struct {
	alertMatcher
	Comment  string    `json:"comment"`
	EndsAt   time.Time `json:"ends_at"`
	Duration string    `json:"duration"`
}

func registerSilenceRoutes(mux *http.ServeMux, a *panelAccess, panel *panelState) {
	mux.HandleFunc("GET /api/silences", a.require("fleet:read", func(w http.ResponseWriter, r *http.Request, _ panelIdentity) {
		a.silences(w, r, panel.notify)
	}))
	mux.HandleFunc("POST /api/silences", a.require("operator", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.createSilence(w, r, user, panel.notify)
	}))
	mux.HandleFunc("DELETE /api/silences/{id}", a.require("operator", func(w http.ResponseWriter, r *http.Request, user panelIdentity) {
		a.deleteSilence(w, r, user, panel.notify)
	}))
}

func (a *panelAccess) silences(w http.ResponseWriter, r *http.Request, n *notifier) {
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	after := n.config().now()
	if r.URL.Query().Get("ended") == "true" {
		after = after.Add(-alertSilenceRetention)
	}
	silences, err := loadSilences(ctx, a.db, after)
	if err != nil {
		http.Error(w, "Could not read silences.", http.StatusServiceUnavailable)
		return
	}
	panelJSON(w, http.StatusOK, silences)
}

func (a *panelAccess) createSilence(w http.ResponseWriter, r *http.Request, user panelIdentity, n *notifier) {
	var input alertSilenceRequest
	if !decodePanelJSONLimit(w, r, &input, 8<<10) {
		return
	}
	now := n.config().now()
	silence, err := input.silence(now)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	silence.CreatedBy, silence.CreatedAt = user.GitHubID, now.UTC().Truncate(time.Second)
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	err = a.change(ctx, user, "silence.create", silence.describe(), func(tx *sql.Tx) error {
		var active int
		if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM alert_silences WHERE ends_at > ?", now.Unix()).Scan(&active); err != nil {
			return err
		}
		if active >= alertMaxSilences {
			return errSilenceLimit
		}
		result, err := tx.ExecContext(ctx, `INSERT INTO alert_silences (kind, host, pool, repository, comment, ends_at, created_by, created_at)
            VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, silence.Kind, silence.Host, silence.Pool, silence.Repository, silence.Comment,
			silence.EndsAt.Unix(), silence.CreatedBy, silence.CreatedAt.Unix())
		if err != nil {
			return err
		}
		silence.ID, err = result.LastInsertId()
		return err
	})
	switch {
	case panelPermissionsChanged(w, err):
		return
	case errors.Is(err, errSilenceLimit):
		http.Error(w, errSilenceLimit.Error(), http.StatusConflict)
		return
	case err != nil:
		http.Error(w, "Could not save the silence.", http.StatusServiceUnavailable)
		return
	}
	n.silencesChanged(ctx)
	panelJSON(w, http.StatusCreated, silence)
}

func (a *panelAccess) deleteSilence(w http.ResponseWriter, r *http.Request, user panelIdentity, n *notifier) {
	id, ok := panelJobID(w, r)
	if !ok {
		return
	}
	now := n.config().now().Unix()
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	err := a.change(ctx, user, "silence.delete", fmt.Sprintf("#%d", id), func(tx *sql.Tx) error {
		// An ended silence is kept, listed with ended=true, until it is pruned.
		result, err := tx.ExecContext(ctx, "UPDATE alert_silences SET ends_at = ? WHERE id = ? AND ends_at > ?", now, id, now)
		if err != nil {
			return err
		}
		if count, err := result.RowsAffected(); err != nil || count == 0 {
			if err != nil {
				return err
			}
			return errSilenceMissing
		}
		return nil
	})
	switch {
	case panelPermissionsChanged(w, err):
		return
	case errors.Is(err, errSilenceMissing):
		http.Error(w, errSilenceMissing.Error(), http.StatusNotFound)
		return
	case err != nil:
		http.Error(w, "Could not end the silence.", http.StatusServiceUnavailable)
		return
	}
	n.silencesChanged(ctx)
	w.WriteHeader(http.StatusNoContent)
}

// silence checks the request at now.
func (in alertSilenceRequest) silence(now time.Time) (alertSilence, error) {
	matcher, err := in.alertMatcher.normalize()
	if err != nil {
		return alertSilence{}, err
	}
	s := alertSilence{alertMatcher: matcher, Comment: strings.TrimSpace(in.Comment)}
	if utf8.RuneCountInString(s.Comment) > alertMaxSilenceComment || strings.ContainsFunc(s.Comment, func(r rune) bool { return r == 0 }) {
		return s, errSilenceComment
	}
	switch {
	case in.Duration != "" && in.EndsAt.IsZero():
		d, ok := alertParseDuration(in.Duration, time.Minute, alertMaxSilence)
		if !ok {
			return s, errSilenceEnd
		}
		s.EndsAt = now.Add(d)
	case in.Duration == "" && !in.EndsAt.IsZero():
		s.EndsAt = in.EndsAt
	default:
		return s, errSilenceEnd
	}
	s.EndsAt = s.EndsAt.UTC().Truncate(time.Second)
	if !s.EndsAt.After(now) || s.EndsAt.Sub(now) > alertMaxSilence {
		return s, errSilenceEnd
	}
	return s, nil
}

// normalize checks a matcher: a reported kind, a host or pool name, an owner/name repository.
func (m alertMatcher) normalize() (alertMatcher, error) {
	out := alertMatcher{Kind: strings.TrimSpace(m.Kind), Host: strings.TrimSpace(m.Host), Pool: strings.TrimSpace(m.Pool),
		Repository: strings.ToLower(strings.TrimSpace(m.Repository))}
	if out.Kind != "" && !slices.Contains(incidentKindNames, out.Kind) || out.Repository != "" && !repositoryName.MatchString(out.Repository) {
		return out, errSilenceScope
	}
	for _, name := range []string{out.Host, out.Pool} {
		if len(name) > 100 || strings.ContainsFunc(name, func(r rune) bool { return isControlRune(r) || r == ' ' }) {
			return out, errSilenceScope
		}
	}
	return out, nil
}

// describe names the silence's scope for the audit trail.
func (s alertSilence) describe() string {
	var parts []string
	for _, part := range [][2]string{{"kind", s.Kind}, {"host", s.Host}, {"pool", s.Pool}, {"repo", s.Repository}} {
		if part[1] != "" {
			parts = append(parts, part[0]+":"+part[1])
		}
	}
	if len(parts) == 0 {
		parts = append(parts, "all")
	}
	return strings.Join(parts, " ") + " until " + s.EndsAt.Format(time.RFC3339)
}

// normalizeMaintenance checks the maintenance windows saved with the alert rules.
func normalizeMaintenance(windows []alertMaintenance) ([]alertMaintenance, error) {
	if len(windows) > alertMaxMaintenance {
		return nil, errAlertMaintenanceNo
	}
	out := make([]alertMaintenance, 0, len(windows))
	for _, window := range windows {
		matcher, err := window.alertMatcher.normalize()
		if err != nil {
			return nil, err
		}
		window.alertMatcher = matcher
		window.Name, window.Days = strings.TrimSpace(window.Name), strings.TrimSpace(window.Days)
		window.From, window.To, window.Timezone = strings.TrimSpace(window.From), strings.TrimSpace(window.To), strings.TrimSpace(window.Timezone)
		if n := utf8.RuneCountInString(window.Name); n == 0 || n > alertMaxNameRunes || strings.ContainsFunc(window.Name, isControlRune) {
			return nil, errAlertMaintenance
		}
		if schedule, err := window.compile(); err != nil || schedule == nil {
			return nil, errAlertMaintenance
		}
		out = append(out, window)
	}
	return out, nil
}
