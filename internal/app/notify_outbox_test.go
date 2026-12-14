package app

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// notifyTestQueue opens a queue database for a notifier that outlives one test step.
func notifyTestQueue(t *testing.T) (*sql.DB, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "queue.sqlite3")
	q, err := openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	// Incident reads name the members who acknowledged them.
	if _, err := q.Exec(panelAccessSchema); err != nil {
		t.Fatal(err)
	}
	return q.DB, path
}

// addNotifyChannel stores a panel channel the way the panel API does.
func addNotifyChannel(t *testing.T, db *sql.DB, kind string, settings notifyChannelSettings, secrets map[string]string) int64 {
	t.Helper()
	if err := settings.validate(kind); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(settings)
	result, err := db.Exec(`INSERT INTO notify_channels (name, kind, enabled, settings, created_at, updated_at)
        VALUES (?, ?, 1, ?, 1, 1)`, kind+" channel", kind, string(data))
	if err != nil {
		t.Fatal(err)
	}
	id, _ := result.LastInsertId()
	for name, value := range secrets {
		if _, err := db.Exec("INSERT INTO notify_secrets (channel, name, value) VALUES (?, ?, ?)", id, name, value); err != nil {
			t.Fatal(err)
		}
	}
	return id
}

type notifyDeliveryState struct {
	status, uuid, errText string
	attempts, code        int
}

func readDeliveries(t *testing.T, db *sql.DB, channel int64) []notifyDeliveryState {
	t.Helper()
	rows, err := db.Query(`SELECT status, uuid, error, attempts, coalesce(response_code, 0) FROM notify_deliveries
        WHERE channel = ? ORDER BY id`, channel)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []notifyDeliveryState
	for rows.Next() {
		var d notifyDeliveryState
		if err := rows.Scan(&d.status, &d.uuid, &d.errText, &d.attempts, &d.code); err != nil {
			t.Fatal(err)
		}
		out = append(out, d)
	}
	return out
}

func TestNotifyOutboxHonorsRetryAfter(t *testing.T) {
	var mu sync.Mutex
	var times []time.Time
	header := func(w http.ResponseWriter) {
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
	}
	body := func(w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusTooManyRequests)
		w.Write([]byte(`{"message":"You are being rate limited.","retry_after":0.4,"global":false}`))
	}
	for _, c := range []struct {
		name  string
		limit func(http.ResponseWriter)
		kind  string
		wait  time.Duration
	}{{"header", header, notifyKindSlack, time.Second}, {"discord body", body, notifyKindDiscord, 400 * time.Millisecond}} {
		t.Run(c.name, func(t *testing.T) {
			times = nil
			srv, sink := notifyTestServer(t, func(s *notifyTestSink, w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				times = append(times, time.Now())
				mu.Unlock()
				if s.requests.Load() == 1 {
					c.limit(w)
				}
			})
			db, _ := notifyTestQueue(t)
			id := addNotifyChannel(t, db, c.kind, notifyChannelSettings{}, map[string]string{notifySecretWebhookURL: srv.URL + "/hook"})
			n := notifyTestNew(t, notifyConfig{DB: db, Attempts: 3})
			n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
			notifyTestClose(t, n)
			if sink.requests.Load() != 2 || n.Sent() != 1 {
				t.Fatalf("requests=%d sent=%d", sink.requests.Load(), n.Sent())
			}
			if gap := times[1].Sub(times[0]); gap < c.wait-50*time.Millisecond {
				t.Fatalf("retried after %v, want at least %v", gap, c.wait)
			}
			if d := readDeliveries(t, db, id); len(d) != 1 || d[0].status != deliverySent || d[0].attempts != 2 {
				t.Fatalf("deliveries %+v", d)
			}
		})
	}
}

func TestNotifyOutboxBacksOffThenFails(t *testing.T) {
	var mu sync.Mutex
	var times []time.Time
	srv, sink := notifyTestServer(t, func(_ *notifyTestSink, w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		times = append(times, time.Now())
		mu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
	})
	db, _ := notifyTestQueue(t)
	id := addNotifyChannel(t, db, notifyKindWebhook, notifyChannelSettings{URL: srv.URL + "/hook"},
		map[string]string{notifySecretSigningSecret: "0123456789abcdef0123"})
	n := notifyTestNew(t, notifyConfig{DB: db, Attempts: 3, Backoff: 60 * time.Millisecond})
	n.Notify(notifyEvent{Kind: notifyQueueStalled, Waiting: time.Hour, Threshold: time.Minute})
	notifyTestClose(t, n)
	if sink.requests.Load() != 3 || n.Failed() != 1 || n.Sent() != 0 {
		t.Fatalf("requests=%d failed=%d sent=%d", sink.requests.Load(), n.Failed(), n.Sent())
	}
	if first, second := times[1].Sub(times[0]), times[2].Sub(times[1]); first < 55*time.Millisecond || second < 115*time.Millisecond {
		t.Fatalf("backoff %v then %v, want about 60ms then 120ms", first, second)
	}
	d := readDeliveries(t, db, id)
	if len(d) != 1 || d[0].status != deliveryFailed || d[0].attempts != 3 || d[0].code != http.StatusBadGateway {
		t.Fatalf("deliveries %+v", d)
	}

	// A refused request is not retried.
	refusing, refused := notifyTestServer(t, func(_ *notifyTestSink, w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "invalid_token", http.StatusForbidden)
	})
	db2, _ := notifyTestQueue(t)
	addNotifyChannel(t, db2, notifyKindSlack, notifyChannelSettings{}, map[string]string{notifySecretWebhookURL: refusing.URL})
	n2 := notifyTestNew(t, notifyConfig{DB: db2, Attempts: 3})
	n2.Notify(notifyEvent{Kind: notifyQueueStalled, Waiting: time.Hour, Threshold: time.Minute})
	notifyTestClose(t, n2)
	if refused.requests.Load() != 1 || n2.Failed() != 1 {
		t.Fatalf("refused: requests=%d failed=%d", refused.requests.Load(), n2.Failed())
	}
}

func TestNotifyOutboxRefusesRedirects(t *testing.T) {
	other, otherSink := notifyTestServer(t, nil)
	for _, c := range []struct {
		code   int
		target func(*http.Request) string
	}{
		{http.StatusMovedPermanently, func(r *http.Request) string { return "/elsewhere" }},
		{http.StatusFound, func(r *http.Request) string { return "/elsewhere" }},
		{http.StatusSeeOther, func(r *http.Request) string { return "/elsewhere" }},
		{http.StatusTemporaryRedirect, func(r *http.Request) string { return other.URL + "/hook" }},
	} {
		var redirected atomic.Int64
		srv, _ := notifyTestServer(t, func(_ *notifyTestSink, w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/elsewhere" {
				redirected.Add(1)
				return
			}
			http.Redirect(w, r, c.target(r), c.code)
		})
		db, _ := notifyTestQueue(t)
		id := addNotifyChannel(t, db, notifyKindDiscord, notifyChannelSettings{}, map[string]string{notifySecretWebhookURL: srv.URL + "/hook"})
		n := notifyTestNew(t, notifyConfig{DB: db, Attempts: 3})
		n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
		notifyTestClose(t, n)
		d := readDeliveries(t, db, id)
		if len(d) != 1 || d[0].status != deliveryFailed || d[0].attempts != 1 || !strings.Contains(d[0].errText, "redirect") {
			t.Fatalf("HTTP %d: deliveries %+v", c.code, d)
		}
		if redirected.Load() != 0 {
			t.Fatalf("HTTP %d: followed the redirect", c.code)
		}
	}
	if otherSink.requests.Load() != 0 {
		t.Fatal("followed a redirect to another host")
	}
}

func TestNotifyOutboxResumesAfterRestart(t *testing.T) {
	var accept atomic.Bool
	started := make(chan struct{}, 4)
	var mu sync.Mutex
	var deliveries []string
	srv, _ := notifyTestServer(t, func(_ *notifyTestSink, w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		deliveries = append(deliveries, r.Header.Get("X-Runquill-Delivery"))
		mu.Unlock()
		if accept.Load() {
			return
		}
		started <- struct{}{}
		<-r.Context().Done()
	})
	db, _ := notifyTestQueue(t)
	id := addNotifyChannel(t, db, notifyKindWebhook, notifyChannelSettings{URL: srv.URL + "/hook"},
		map[string]string{notifySecretSigningSecret: "0123456789abcdef0123"})
	first := notifyTestNew(t, notifyConfig{DB: db})
	first.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
	<-started
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := first.Close(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Close = %v", err)
	}
	if d := readDeliveries(t, db, id); len(d) != 1 || d[0].status != deliveryPending || d[0].attempts != 0 {
		t.Fatalf("after an interrupted shutdown: %+v", d)
	}

	// A crash can also leave a row marked as sending.
	if _, err := db.Exec("UPDATE notify_deliveries SET status = 'sending'"); err != nil {
		t.Fatal(err)
	}
	accept.Store(true)
	second := notifyTestNew(t, notifyConfig{DB: db})
	notifyTestClose(t, second)
	d := readDeliveries(t, db, id)
	if len(d) != 1 || d[0].status != deliverySent || second.Sent() != 1 {
		t.Fatalf("after the restart: %+v sent=%d", d, second.Sent())
	}
	mu.Lock()
	seen := append([]string(nil), deliveries...)
	mu.Unlock()
	if len(seen) != 2 || seen[0] != seen[1] || seen[0] != d[0].uuid {
		t.Fatalf("X-Runquill-Delivery %v, want the stored %s twice", seen, d[0].uuid)
	}

	// The open incident keeps its cooldown across the restart: no repeat, and the recovery is sent.
	third := notifyTestNew(t, notifyConfig{DB: db})
	third.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
	third.Notify(notifyEvent{Kind: notifyHostRecovered, Host: "w1"})
	notifyTestClose(t, third)
	if d := readDeliveries(t, db, id); len(d) != 2 || !strings.Contains(eventsOf(t, db, id), "host_recovered") {
		t.Fatalf("after a second restart: %+v %s", d, eventsOf(t, db, id))
	}
}

func eventsOf(t *testing.T, db *sql.DB, channel int64) string {
	t.Helper()
	var events string
	if err := db.QueryRow("SELECT coalesce(group_concat(event, ','), '') FROM notify_deliveries WHERE channel = ? ORDER BY id",
		channel).Scan(&events); err != nil {
		t.Fatal(err)
	}
	return events
}

func TestNotifyOutboxDropsTheLeastSevereWhenFull(t *testing.T) {
	release := make(chan struct{})
	started := make(chan struct{}, 10)
	srv, sink := notifyTestServer(t, func(_ *notifyTestSink, _ http.ResponseWriter, _ *http.Request) {
		started <- struct{}{}
		<-release
	})
	db, _ := notifyTestQueue(t)
	id := addNotifyChannel(t, db, notifyKindSlack, notifyChannelSettings{Format: notifyFormatText},
		map[string]string{notifySecretWebhookURL: srv.URL})
	n := notifyTestNew(t, notifyConfig{DB: db, QueueSize: 2})
	n.Notify(notifyEvent{Kind: notifyJobFailed, Repository: "acme/app", JobID: 1})
	<-started
	n.Notify(notifyEvent{Kind: notifyJobFailed, Repository: "acme/app", JobID: 2}) // warning, dropped first
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "h1"})                     // critical
	n.Notify(notifyEvent{Kind: notifyJobFailed, Repository: "acme/app", JobID: 3}) // warning, dropped next
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "h2"})                     // critical
	if n.Dropped() != 2 {
		t.Fatalf("dropped = %d", n.Dropped())
	}
	close(release)
	notifyTestClose(t, n)
	var sent []string
	for _, b := range sink.bodies {
		sent = append(sent, b["text"].(string))
	}
	if len(sent) != 3 || !strings.Contains(sent[0], "(1)") || !strings.Contains(sent[1], "h1") || !strings.Contains(sent[2], "h2") {
		t.Fatalf("sent %q", sent)
	}
	var dropped int
	db.QueryRow("SELECT count(*) FROM notify_deliveries WHERE channel = ? AND status = 'dropped'", id).Scan(&dropped)
	if dropped != 2 {
		t.Fatalf("dropped rows = %d", dropped)
	}
}

func TestNotifyOutboxPrunesOldDeliveries(t *testing.T) {
	db, _ := notifyTestQueue(t)
	n := notifyTestNew(t, notifyConfig{DB: db})
	now := time.Now()
	old, recent := now.Add(-31*24*time.Hour).UnixMilli(), now.Add(-29*24*time.Hour).UnixMilli()
	for _, row := range []struct {
		status string
		at     int64
	}{{"sent", old}, {"failed", old}, {"dropped", old}, {"pending", old}, {"sent", recent}} {
		if _, err := db.Exec(`INSERT INTO notify_deliveries (uuid, channel, event, kind, severity, message, status, next_at,
            created_at, updated_at) VALUES ('u', 5, 'host_offline', 'host_offline', 'critical', '{}', ?, ?, ?, ?)`,
			row.status, row.at, row.at, row.at); err != nil {
			t.Fatal(err)
		}
	}
	pruned, err := n.pruneDeliveries(t.Context(), now)
	if err != nil || pruned != 3 {
		t.Fatalf("pruned %d, %v", pruned, err)
	}
	var left string
	db.QueryRow("SELECT group_concat(status, ',') FROM notify_deliveries").Scan(&left)
	if left != "pending,sent" {
		t.Fatalf("left %q", left)
	}
}

func TestNotifyChannelFiltersAndCooldownsArePerChannel(t *testing.T) {
	all, allSink := notifyTestServer(t, nil)
	critical, criticalSink := notifyTestServer(t, nil)
	jobs, jobsSink := notifyTestServer(t, nil)
	off, offSink := notifyTestServer(t, nil)
	db, _ := notifyTestQueue(t)
	addNotifyChannel(t, db, notifyKindSlack, notifyChannelSettings{Format: notifyFormatText}, map[string]string{notifySecretWebhookURL: all.URL})
	addNotifyChannel(t, db, notifyKindSlack, notifyChannelSettings{Format: notifyFormatText, MinSeverity: severityCritical},
		map[string]string{notifySecretWebhookURL: critical.URL})
	addNotifyChannel(t, db, notifyKindSlack, notifyChannelSettings{Format: notifyFormatText, Kinds: []string{incidentJobFailed}},
		map[string]string{notifySecretWebhookURL: jobs.URL})
	disabled := addNotifyChannel(t, db, notifyKindSlack, notifyChannelSettings{}, map[string]string{notifySecretWebhookURL: off.URL})
	if _, err := db.Exec("UPDATE notify_channels SET enabled = 0 WHERE id = ?", disabled); err != nil {
		t.Fatal(err)
	}
	// A channel restored without its secret sends nothing.
	addNotifyChannel(t, db, notifyKindTelegram, notifyChannelSettings{ChatID: "-100123"}, nil)
	n := notifyTestNew(t, notifyConfig{DB: db})
	n.Notify(notifyEvent{Kind: notifyJobFailed, Repository: "acme/app", JobID: 1})
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"}) // cooldown
	n.Notify(notifyEvent{Kind: notifyHostRecovered, Host: "w1"})
	notifyTestClose(t, n)
	for _, c := range []struct {
		name string
		sink *notifyTestSink
		want int64
	}{{"all", allSink, 3}, {"critical", criticalSink, 2}, {"jobs", jobsSink, 1}, {"disabled", offSink, 0}} {
		if got := c.sink.requests.Load(); got != c.want {
			t.Errorf("%s channel got %d requests, want %d", c.name, got, c.want)
		}
	}
	if n.Sent() != 6 || n.Failed() != 0 || n.Dropped() != 0 {
		t.Fatalf("sent=%d failed=%d dropped=%d", n.Sent(), n.Failed(), n.Dropped())
	}
}

func TestNotifyTestSendSkipsFiltersAndRecordsIt(t *testing.T) {
	srv, sink := notifyTestServer(t, func(_ *notifyTestSink, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusAccepted)
	})
	db, _ := notifyTestQueue(t)
	id := addNotifyChannel(t, db, notifyKindWebhook, notifyChannelSettings{URL: srv.URL, MinSeverity: severityCritical},
		map[string]string{notifySecretSigningSecret: "0123456789abcdef0123"})
	n := notifyTestNew(t, notifyConfig{DB: db})
	target := n.target(id)
	msg := notifyTestMessage(time.Now())
	msg.Delivery = newDeliveryID()
	result := n.send(t.Context(), target, msg)
	n.recordTest(t.Context(), id, msg, result)
	if result.err != nil || result.code != http.StatusAccepted || sink.requests.Load() != 1 {
		t.Fatalf("result %+v requests %d", result, sink.requests.Load())
	}
	page, err := readNotifyDeliveries(t.Context(), db, notifyDeliveryFilter{channel: id, before: 1<<63 - 1, limit: 10})
	if err != nil || len(page.Deliveries) != 1 || page.Deliveries[0].Event != notifyTestKind || page.Deliveries[0].Delivery != msg.Delivery {
		t.Fatalf("deliveries %+v, %v", page, err)
	}
}

// The webhook signature covers the timestamp and the exact body.
func TestNotifyWebhookSignature(t *testing.T) {
	var got *http.Request
	var body []byte
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got = r.Clone(context.Background())
		body = make([]byte, r.ContentLength)
		r.Body.Read(body)
	}))
	t.Cleanup(srv.Close)
	channel := &webhookChannel{url: srv.URL, secret: "0123456789abcdef0123", now: time.Now}
	req, err := channel.Render(notifyGoldenMessages()[0], notifyLocaleEnglish)
	if err != nil {
		t.Fatal(err)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	ts := got.Header.Get("X-Runquill-Timestamp")
	if want := notifyWebhookSignature("0123456789abcdef0123", ts, body); got.Header.Get("X-Runquill-Signature") != want {
		t.Fatalf("signature %q, want %q", got.Header.Get("X-Runquill-Signature"), want)
	}
	if notifyWebhookSignature("0123456789abcdef0123", ts, append(body, ' ')) == got.Header.Get("X-Runquill-Signature") {
		t.Fatal("signature does not cover the body")
	}
}
