package app

import (
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

type notifyTestTime struct {
	mu  sync.Mutex
	now time.Time
}

func newNotifyTestTime() *notifyTestTime {
	return &notifyTestTime{now: time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)}
}

func (c *notifyTestTime) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *notifyTestTime) advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func listIncidents(t *testing.T, db *sql.DB) []incidentView {
	t.Helper()
	page, err := readIncidents(t.Context(), db, incidentFilter{before: 1<<63 - 1, limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	return page.Incidents
}

func TestIncidentLifecycleWithAck(t *testing.T) {
	srv, sink := notifyTestServer(t, nil)
	db, _ := notifyTestQueue(t)
	clock := newNotifyTestTime()
	n := notifyTestNew(t, notifyConfig{URL: srv.URL, DB: db, now: clock.Now})
	t0 := clock.Now()
	offline := notifyEvent{Kind: notifyHostOffline, Host: "w1"}
	recovered := notifyEvent{Kind: notifyHostRecovered, Host: "w1"}

	n.Notify(offline) // opens #1 and notifies
	clock.advance(5 * time.Minute)
	n.Notify(offline) // inside the cooldown
	got := listIncidents(t, db)
	if len(got) != 1 || got[0].Status != "open" || got[0].Scope != "host:w1" || got[0].Severity != severityCritical ||
		!got[0].LastSeenAt.Equal(t0.Add(5*time.Minute)) || got[0].Occurrences != 1 {
		t.Fatalf("after the repeat: %+v", got)
	}
	id := got[0].ID
	if _, err := db.Exec("UPDATE incidents SET acked_by = 101, acked_at = ? WHERE id = ?", clock.Now().Unix(), id); err != nil {
		t.Fatal(err)
	}
	clock.advance(35 * time.Minute)
	n.Notify(offline) // the cooldown has passed, but the incident is acknowledged
	clock.advance(time.Minute)
	n.Notify(recovered) // the recovery is still sent
	clock.advance(4 * time.Minute)
	n.Notify(offline) // back within 10 minutes: the same acknowledged incident reopens
	got = listIncidents(t, db)
	if len(got) != 1 || got[0].ID != id || got[0].Status != "open" || got[0].Occurrences != 2 || !got[0].Flapping || got[0].AckedAt == nil {
		t.Fatalf("after the reopen: %+v", got)
	}
	clock.advance(time.Minute)
	n.Notify(recovered) // the channel never heard of the reopen
	clock.advance(15 * time.Minute)
	n.Notify(offline) // long after: a new incident
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w2"})
	notifyTestClose(t, n)

	if kinds, want := sink.kinds(), []string{"host_offline", "host_recovered", "host_offline", "host_offline"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("sent %v, want %v", kinds, want)
	}
	got = listIncidents(t, db)
	if len(got) != 3 || got[2].ID != id || got[2].Status != "resolved" || got[1].Scope != "host:w1" || got[1].Occurrences != 1 ||
		got[0].Scope != "host:w2" {
		t.Fatalf("incidents %+v", got)
	}
	if got[2].ResolvedAt == nil || !got[2].ResolvedAt.Equal(t0.Add(46*time.Minute)) {
		t.Fatalf("resolved at %v", got[2].ResolvedAt)
	}
}

func TestIncidentReopenNotifiesAsFlapping(t *testing.T) {
	var mu sync.Mutex
	var bodies []notifyWebhookEvent
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		var ev notifyWebhookEvent
		data, _ := io.ReadAll(r.Body)
		json.Unmarshal(data, &ev)
		mu.Lock()
		bodies = append(bodies, ev)
		mu.Unlock()
	}))
	t.Cleanup(srv.Close)
	db, _ := notifyTestQueue(t)
	addNotifyChannel(t, db, notifyKindWebhook, notifyChannelSettings{URL: srv.URL}, map[string]string{notifySecretSigningSecret: "0123456789abcdef0123"})
	clock := newNotifyTestTime()
	n := notifyTestNew(t, notifyConfig{DB: db, now: clock.Now, PanelURL: "https://panel.example.com"})
	n.Notify(notifyEvent{Kind: notifyQueueStalled, Waiting: time.Hour, Threshold: 30 * time.Minute})
	clock.advance(2 * time.Minute)
	n.Notify(notifyEvent{Kind: notifyQueueRecovered})
	clock.advance(3 * time.Minute)
	n.Notify(notifyEvent{Kind: notifyQueueStalled, Waiting: time.Hour, Threshold: 30 * time.Minute})
	clock.advance(time.Minute)
	n.Notify(notifyEvent{Kind: notifyQueueRecovered})
	notifyTestClose(t, n)
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 4 {
		t.Fatalf("got %d deliveries", len(bodies))
	}
	for i, want := range []struct {
		resolved    bool
		occurrences int
	}{{false, 1}, {true, 1}, {false, 2}, {true, 2}} {
		b := bodies[i]
		if b.Resolved != want.resolved || b.Incident == nil || b.Incident.Occurrences != want.occurrences ||
			b.Incident.Flapping != (want.occurrences > 1) || b.Incident.ID != bodies[0].Incident.ID ||
			b.URL != "https://panel.example.com/#/incidents/1" {
			t.Errorf("delivery %d: %+v %+v", i, b, b.Incident)
		}
	}
}

func TestIncidentOneShotResolvesWhenQuietAndExpires(t *testing.T) {
	srv, sink := notifyTestServer(t, nil)
	db, _ := notifyTestQueue(t)
	clock := newNotifyTestTime()
	n := notifyTestNew(t, notifyConfig{URL: srv.URL, DB: db, now: clock.Now})
	n.Notify(notifyEvent{Kind: notifyJobFailed, Repository: "acme/app", JobID: 1, Reason: "runner exited"})
	clock.advance(10 * time.Minute)
	n.Notify(notifyEvent{Kind: notifyJobFailed, Repository: "acme/app", JobID: 2, Reason: "runner exited"})
	got := listIncidents(t, db)
	if len(got) != 1 || got[0].Kind != incidentJobFailed || got[0].Scope != "repo:acme/app" || got[0].Detail.JobID != 2 {
		t.Fatalf("incidents %+v", got)
	}
	if err := n.incidents.maintain(t.Context(), clock.Now().Add(59*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := listIncidents(t, db); got[0].Status != "open" {
		t.Fatal("resolved a one-shot incident before an hour of quiet")
	}
	if err := n.incidents.maintain(t.Context(), clock.Now().Add(61*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if got := listIncidents(t, db); got[0].Status != "resolved" {
		t.Fatalf("one-shot incident still %s", got[0].Status)
	}
	if _, err := db.Exec("INSERT INTO incident_notes (incident, author, at, body) VALUES (?, 101, 1, 'looked at it')", got[0].ID); err != nil {
		t.Fatal(err)
	}
	notifyTestClose(t, n)
	if sink.requests.Load() != 2 {
		t.Fatalf("sent %d, want the two failures and no recovery", sink.requests.Load())
	}

	// Resolved incidents are kept for 90 days, with their notes.
	tracker := newIncidentTracker(db, n.log)
	if err := tracker.maintain(t.Context(), clock.Now().Add(89*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if len(listIncidents(t, db)) != 1 {
		t.Fatal("deleted an incident before 90 days")
	}
	if err := tracker.maintain(t.Context(), clock.Now().Add(91*24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	var incidents, notes int
	db.QueryRow("SELECT (SELECT count(*) FROM incidents), (SELECT count(*) FROM incident_notes)").Scan(&incidents, &notes)
	if incidents != 0 || notes != 0 {
		t.Fatalf("after 91 days: %d incidents, %d notes", incidents, notes)
	}
}

func TestIncidentSummaryReachesListenerAndMetrics(t *testing.T) {
	db, _ := notifyTestQueue(t)
	clock := newNotifyTestTime()
	n := notifyTestNew(t, notifyConfig{DB: db, now: clock.Now})
	var mu sync.Mutex
	var latest *incidentSummary
	n.incidents.listen(func(s incidentSummary) { mu.Lock(); latest = &s; mu.Unlock() })
	if latest == nil || latest.Open != 0 || latest.Recent == nil {
		t.Fatalf("initial summary %+v", latest)
	}
	for i, host := range []string{"a", "b", "c", "d", "e", "f"} {
		clock.advance(time.Duration(i+1) * time.Minute)
		n.Notify(notifyEvent{Kind: notifyHostOffline, Host: host})
	}
	n.Notify(notifyEvent{Kind: notifyQueueStalled, Waiting: time.Hour, Threshold: time.Minute})
	n.Notify(notifyEvent{Kind: notifyHostRecovered, Host: "a"})
	mu.Lock()
	summary := *latest
	mu.Unlock()
	if summary.Open != 6 || summary.Severity != severityCritical || len(summary.Recent) != incidentRecent ||
		summary.Recent[0].Kind != incidentQueueStalled || summary.Recent[1].Scope != "host:f" {
		t.Fatalf("summary %+v", summary)
	}
	var metrics strings.Builder
	n.writePrometheus(&metrics)
	for _, line := range []string{`runquill_incidents_open{severity="critical"} 5`, `runquill_incidents_open{severity="warning"} 1`,
		`runquill_incidents_open{severity="info"} 0`} {
		if !strings.Contains(metrics.String(), line+"\n") {
			t.Errorf("missing %s in\n%s", line, metrics.String())
		}
	}
	if strings.Contains(metrics.String(), "runquill_notifications_") {
		t.Errorf("notification counters without a channel:\n%s", metrics.String())
	}
	var deliveries int
	db.QueryRow("SELECT count(*) FROM notify_deliveries").Scan(&deliveries)
	if deliveries != 0 {
		t.Fatalf("%d deliveries without a channel", deliveries)
	}
}

func TestFleetAlertsResumeOpenIncidentsAfterRestart(t *testing.T) {
	srv, sink := notifyTestServer(t, nil)
	db, _ := notifyTestQueue(t)
	n := notifyTestNew(t, notifyConfig{URL: srv.URL, DB: db})
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "gone"})
	n.Notify(notifyEvent{Kind: notifyQueueStalled, Waiting: time.Hour, Threshold: time.Minute})
	notifyTestClose(t, n)

	// After a restart, the scheduler sees w1 back, the queue empty and "gone" removed.
	restarted := notifyTestNew(t, notifyConfig{URL: srv.URL, DB: db})
	alerts := &fleetAlerts{notifier: restarted}
	q := &queue{DB: db}
	online := hostCapacity{dockerHostSnapshot: dockerHostSnapshot{Name: "w1", Containers: map[string]string{}}}
	if err := alerts.observe(t.Context(), q, fleetObservation{hosts: []hostCapacity{online}, limit: 1, now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	notifyTestClose(t, restarted)
	if kinds, want := sink.kinds(), []string{"host_offline", "host_offline", "queue_stalled", "queue_recovered", "host_recovered"}; !reflect.DeepEqual(kinds, want) {
		t.Fatalf("sent %v, want %v", kinds, want)
	}
	for _, incident := range listIncidents(t, db) {
		if incident.Status != "resolved" {
			t.Errorf("incident %s %s still open", incident.Kind, incident.Scope)
		}
	}
}
