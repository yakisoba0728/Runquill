package app

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A digest day runs between two digest times on the wall clock, so it lasts 25 hours when DST ends.
func TestNotifyDigestPeriodFollowsTheWallClock(t *testing.T) {
	d := notifyDigestSettings{At: "09:00", Timezone: "America/New_York"}
	for _, test := range []struct {
		now, from, to time.Time
	}{
		// DST ended at 2026-11-01 02:00 local: 09:00 was 13:00 UTC the day before and 14:00 UTC that day.
		{time.Date(2026, 11, 1, 14, 0, 0, 0, time.UTC), time.Date(2026, 10, 31, 13, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 14, 0, 0, 0, time.UTC)},
		{time.Date(2026, 11, 1, 13, 59, 0, 0, time.UTC), time.Date(2026, 10, 30, 13, 0, 0, 0, time.UTC), time.Date(2026, 10, 31, 13, 0, 0, 0, time.UTC)},
	} {
		from, to, err := d.period(test.now)
		if err != nil || !from.Equal(test.from) || !to.Equal(test.to) {
			t.Errorf("at %s: %s to %s, %v", test.now, from.UTC(), to.UTC(), err)
		}
	}
	if _, _, err := (notifyDigestSettings{At: "25:00"}).compile(); err == nil {
		t.Fatal("accepted 25:00")
	}
}

func TestNotifyDigestSendsOncePerDay(t *testing.T) {
	q := openUsageQueue(t, filepath.Join(t.TempDir(), "queue.sqlite3"))
	if _, err := q.Exec(panelAccessSchema); err != nil {
		t.Fatal(err)
	}
	clock := &notifyTestTime{now: time.Date(2026, 12, 1, 0, 30, 0, 0, time.UTC)} // 09:30 in Seoul
	srv, _ := notifyTestServer(t, nil)
	channel := addNotifyChannel(t, q.DB, notifyKindWebhook, notifyChannelSettings{URL: srv.URL + "/hook",
		QuietHours: &notifyQuietHours{From: "00:00", To: "23:59", Timezone: "Asia/Seoul"},
		Digest:     &notifyDigestSettings{At: "09:00", Timezone: "Asia/Seoul"}},
		map[string]string{notifySecretSigningSecret: "0123456789abcdef0123"})
	n := notifyTestNew(t, notifyConfig{DB: q.DB, now: clock.Now})
	watch, err := newAlertWatch(t.Context(), alertWatchDeps{notify: n, queue: q, now: clock.Now})
	if err != nil {
		t.Fatal(err)
	}
	// The first check only notes the channel; its first digest is the next day's.
	if err := watch.digests(t.Context(), clock.Now()); err != nil {
		t.Fatal(err)
	}
	end := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	insertUsageJob(t, q, usageFinishedJob(1, "acme/app", "w1", end, 10*time.Minute, time.Minute))
	insertUsageJob(t, q, usageFinishedJob(2, "acme/web", "w1", end, time.Minute, time.Minute))
	insertUsageJob(t, q, usageFinishedJob(3, "acme/app", "w1", end.Add(24*time.Hour), time.Hour, time.Minute)) // after the day
	n.Notify(notifyEvent{Kind: notifyQueueStalled, Waiting: time.Hour, Threshold: time.Minute})
	n.housekeep(t.Context(), clock.Now()) // a channel with a digest keeps what it held
	if got := eventsOf(t, q.DB, channel); got != "" {
		t.Fatalf("deliveries before the digest %q", got)
	}

	clock.advance(23*time.Hour + 29*time.Minute) // 08:59 the next day in Seoul
	if err := watch.digests(t.Context(), clock.Now()); err != nil {
		t.Fatal(err)
	}
	if got := eventsOf(t, q.DB, channel); got != "" {
		t.Fatalf("digest before its time: %q", got)
	}
	clock.advance(time.Minute)
	for range 2 {
		if err := watch.digests(t.Context(), clock.Now()); err != nil {
			t.Fatal(err)
		}
	}
	if got := eventsOf(t, q.DB, channel); got != "digest" {
		t.Fatalf("deliveries %q", got)
	}
	var raw string
	q.QueryRow("SELECT CAST(message AS TEXT) FROM notify_deliveries WHERE event = 'digest'").Scan(&raw)
	for _, want := range []string{`"jobs":2`, `"incidents_opened":1`, `"held":1`, `"slow_repositories":[{"repository":"acme/app"`,
		`"kind":"queue_stalled"`} {
		if !strings.Contains(raw, want) {
			t.Errorf("digest lacks %s: %s", want, raw)
		}
	}
	var msg notifyMessage
	if err := json.Unmarshal([]byte(raw), &msg); err != nil {
		t.Fatal(err)
	}
	text := msg.text(notifyLocaleKorean, notifyDetailFull)
	if text.Title != "일간 요약: 2026-12-02 09:00 KST" || !strings.Contains(text.Summary, "작업: 2개") ||
		!strings.Contains(text.Summary, "조용한 시간에 보류한 알림: 1") {
		t.Fatalf("digest text %+v", text)
	}
}
