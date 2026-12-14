package app

import (
	"strings"
	"testing"
	"time"
)

// A panel channel sends the first event at once and the rest of its batch
// window as one message; RUNQUILL_NOTIFY_URL keeps one message per event.
func TestNotifyBatchesEventsOfOneWindow(t *testing.T) {
	db, _ := notifyTestQueue(t)
	env, envSink := notifyTestServer(t, nil)
	srv, sink := notifyTestServer(t, nil)
	addNotifyChannel(t, db, notifyKindWebhook, notifyChannelSettings{URL: srv.URL + "/hook"},
		map[string]string{notifySecretSigningSecret: "0123456789abcdef0123"})
	n := notifyTestNew(t, notifyConfig{URL: env.URL, DB: db, BatchWindow: 1500 * time.Millisecond}) // wide enough for three Notify calls on a loaded race build
	for _, host := range []string{"w1", "w2", "w3"} {
		n.Notify(notifyEvent{Kind: notifyHostOffline, Host: host})
	}
	waitFor(t, "two webhook messages", func() bool { return sink.requests.Load() == 2 })
	waitFor(t, "three env messages", func() bool { return envSink.requests.Load() == 3 })
	sink.mu.Lock()
	first, second := sink.bodies[0], sink.bodies[1]
	sink.mu.Unlock()
	events, _ := second["events"].([]any)
	if first["kind"] != incidentHostOffline || second["schema"] != notifyWebhookBatchSchema || second["event"] != "batch" ||
		len(events) != 2 {
		t.Fatalf("webhook bodies %v then %v", first, second)
	}
	if got := eventsOf(t, db, 1); got != "host_offline,host_offline,host_offline" {
		t.Fatalf("deliveries %q", got)
	}
}

// The batch time survives a restart: an event right after it waits for the
// end of the window the last message opened instead of going out at once.
func TestNotifyBatchWindowSurvivesARestart(t *testing.T) {
	db, _ := notifyTestQueue(t)
	srv, sink := notifyTestServer(t, nil)
	channel := addNotifyChannel(t, db, notifyKindWebhook, notifyChannelSettings{URL: srv.URL + "/hook"},
		map[string]string{notifySecretSigningSecret: "0123456789abcdef0123"})
	const window = time.Minute
	first := notifyTestNew(t, notifyConfig{DB: db, BatchWindow: window})
	first.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
	waitFor(t, "the first message", func() bool { return sink.requests.Load() == 1 })
	notifyTestClose(t, first)

	second := notifyTestNew(t, notifyConfig{DB: db, BatchWindow: window})
	second.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w2"})
	var created, due int64
	if err := db.QueryRow("SELECT created_at, next_at FROM notify_deliveries WHERE channel = ? ORDER BY id DESC LIMIT 1",
		channel).Scan(&created, &due); err != nil {
		t.Fatal(err)
	}
	if wait := time.Duration(due-created) * time.Millisecond; wait < window-10*time.Second {
		t.Fatalf("the event after the restart is due in %s, want the rest of the %s window", wait, window)
	}
	notifyTestClose(t, second)
	if got := sink.requests.Load(); got != 1 {
		t.Fatalf("%d messages, want the second to wait for its batch", got)
	}
}

// During quiet hours only critical messages go out; the rest wait for the end
// of the quiet hours on a channel without a digest.
func TestNotifyQuietHoursHoldAllButCritical(t *testing.T) {
	db, _ := notifyTestQueue(t)
	clock := newNotifyTestTime() // 09:00 UTC
	srv, _ := notifyTestServer(t, nil)
	channel := addNotifyChannel(t, db, notifyKindWebhook,
		notifyChannelSettings{URL: srv.URL + "/hook", QuietHours: &notifyQuietHours{From: "22:00", To: "09:30", Timezone: "UTC"}},
		map[string]string{notifySecretSigningSecret: "0123456789abcdef0123"})
	n := notifyTestNew(t, notifyConfig{DB: db, now: clock.Now})
	n.Notify(notifyEvent{Kind: notifyQueueStalled, Waiting: time.Hour, Threshold: time.Minute})
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
	if got := eventsOf(t, db, channel); got != "host_offline" {
		t.Fatalf("deliveries in quiet hours %q", got)
	}
	n.housekeep(t.Context(), clock.Now())
	if got := eventsOf(t, db, channel); got != "host_offline" {
		t.Fatalf("held messages sent before the quiet hours ended: %q", got)
	}
	clock.advance(30 * time.Minute)
	n.housekeep(t.Context(), clock.Now())
	var got string
	db.QueryRow("SELECT group_concat(event) FROM (SELECT event FROM notify_deliveries WHERE channel = ? ORDER BY id)", channel).Scan(&got)
	if got != "host_offline,batch" {
		t.Fatalf("deliveries after the quiet hours %q", got)
	}
	var message string
	db.QueryRow("SELECT CAST(message AS TEXT) FROM notify_deliveries WHERE event = 'batch'").Scan(&message)
	if !strings.Contains(message, `"kind":"queue_stalled"`) {
		t.Fatalf("batch %s", message)
	}
	var held int
	if db.QueryRow("SELECT count(*) FROM notify_held").Scan(&held); held != 0 {
		t.Fatalf("%d messages still held", held)
	}
}
