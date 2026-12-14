package app

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
)

func TestPanelSilencesHoldBackNotificationsNotIncidents(t *testing.T) {
	clock := newNotifyTestTime()
	f, n, _, _ := newNotifyPanelFixture(t, notifyConfig{now: clock.Now})
	srv, _ := notifyTestServer(t, nil)
	channel := addNotifyChannel(t, f.q.DB, notifyKindWebhook, notifyChannelSettings{URL: srv.URL + "/hook"},
		map[string]string{notifySecretSigningSecret: "0123456789abcdef0123"})
	if err := n.reloadChannels(t.Context()); err != nil {
		t.Fatal(err)
	}
	write := notifyPanelToken(f, "operator", "jobs:write")

	body := `{"kind":"host_offline","host":"w1","duration":"2h","comment":"swap disks"}`
	for _, who := range []string{"viewer", write} {
		f.expect(f.call("POST", "/api/silences", body, who, true), http.StatusForbidden)
	}
	f.expect(f.call("POST", "/api/silences", `{"host":"w1","duration":"31d"}`, "operator", true), http.StatusBadRequest)
	f.expect(f.call("POST", "/api/silences", `{"kind":"nope","duration":"1h"}`, "operator", true), http.StatusBadRequest)
	rec := f.call("POST", "/api/silences", body, "operator", true)
	f.expect(rec, http.StatusCreated)
	var silence alertSilence
	json.Unmarshal(rec.Body.Bytes(), &silence)
	if want := clock.Now().Add(2 * time.Hour); !silence.EndsAt.Equal(want) || silence.Host != "w1" {
		t.Fatalf("silence %s", rec.Body)
	}
	rec = f.call("GET", "/api/silences", "", "viewer", false)
	f.expect(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"comment":"swap disks"`) {
		t.Fatalf("silences %s", rec.Body)
	}

	// The silenced host's incident opens and shows the silence; the other host is still sent.
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w2"})
	if got := eventsOf(t, f.q.DB, channel); got != "host_offline" {
		t.Fatalf("deliveries %q", got)
	}
	incidents := listIncidents(t, f.q.DB)
	silenced := map[string]bool{}
	for _, incident := range incidents {
		silenced[incident.Scope] = incident.SilencedUntil != nil && incident.SilencedUntil.Equal(silence.EndsAt)
	}
	if len(incidents) != 2 || !silenced["host:w1"] || silenced["host:w2"] {
		t.Fatalf("incidents %+v", incidents)
	}

	// Ending the silence lets the next occurrence through and clears the mark.
	path := fmt.Sprintf("/api/silences/%d", silence.ID)
	f.expect(f.call("DELETE", path, "", "viewer", true), http.StatusForbidden)
	f.expect(f.call("DELETE", path, "", "operator", true), http.StatusNoContent)
	f.expect(f.call("DELETE", path, "", "operator", true), http.StatusNotFound)
	// An ended silence leaves the list in force and stays listed with ended=true.
	rec = f.call("GET", "/api/silences", "", "viewer", false)
	if f.expect(rec, http.StatusOK); strings.TrimSpace(rec.Body.String()) != "[]" {
		t.Fatalf("silences in force after ending %s", rec.Body)
	}
	rec = f.call("GET", "/api/silences?ended=true", "", "viewer", false)
	f.expect(rec, http.StatusOK)
	var ended []alertSilence
	json.Unmarshal(rec.Body.Bytes(), &ended)
	if len(ended) != 1 || ended[0].ID != silence.ID || !ended[0].EndsAt.Equal(clock.Now()) {
		t.Fatalf("ended silences %s", rec.Body)
	}
	for _, incident := range listIncidents(t, f.q.DB) {
		if incident.SilencedUntil != nil {
			t.Fatalf("still silenced: %+v", incident)
		}
	}
	clock.advance(time.Minute)
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
	if got := eventsOf(t, f.q.DB, channel); got != "host_offline,host_offline" {
		t.Fatalf("deliveries after the silence %q", got)
	}
	if got := auditActions(f); !strings.Contains(got, "silence.create kind:host_offline host:w1 until ") ||
		!strings.Contains(got, fmt.Sprintf("silence.delete #%d", silence.ID)) {
		t.Fatalf("audit %s", got)
	}
}

// A maintenance window repeats weekly in its time zone, across midnight and the week's end.
func TestAlertMaintenanceWindow(t *testing.T) {
	f, n, _, _ := newNotifyPanelFixture(t, notifyConfig{})
	bad := `{"maintenance":[{"name":"patch","days":"sun","from":"23:00","to":"02:00","timezone":"Mars/Base"}]}`
	rec := f.call("PUT", "/api/alerts/rules", bad, "admin", true)
	f.expect(rec, http.StatusBadRequest)
	if !strings.Contains(rec.Body.String(), errAlertMaintenance.Error()) {
		t.Fatalf("error %s", rec.Body)
	}
	good := `{"maintenance":[{"name":"patch","days":"sun","from":"23:00","to":"02:00","timezone":"America/New_York","pool":"gpu"}]}`
	f.expect(f.call("PUT", "/api/alerts/rules", good, "admin", true), http.StatusOK)

	york, _ := time.LoadLocation("America/New_York")
	msg := notifyMessage{Kind: incidentLaunchFailing, Scope: "pool:gpu"}
	for _, test := range []struct {
		at   time.Time
		held bool
	}{
		{time.Date(2026, 12, 13, 22, 59, 0, 0, york), false}, // Sunday, before the window
		{time.Date(2026, 12, 13, 23, 0, 0, 0, york), true},
		{time.Date(2026, 12, 14, 1, 59, 0, 0, york), true}, // Monday, the window started Sunday
		{time.Date(2026, 12, 14, 2, 0, 0, 0, york), false},
		{time.Date(2026, 12, 15, 0, 30, 0, 0, york), false}, // Tuesday
	} {
		if until := n.held(msg, test.at); !until.IsZero() != test.held {
			t.Errorf("%s: held until %s", test.at, until)
		}
	}
	if until := n.held(notifyMessage{Kind: incidentLaunchFailing, Scope: "pool:cpu"}, time.Date(2026, 12, 14, 1, 0, 0, 0, york)); !until.IsZero() {
		t.Fatalf("another pool held until %s", until)
	}
	if until := n.held(msg, time.Date(2026, 12, 14, 1, 0, 0, 0, york)); !until.Equal(time.Date(2026, 12, 14, 2, 0, 0, 0, york)) {
		t.Fatalf("held until %s, want the window's end", until)
	}
}
