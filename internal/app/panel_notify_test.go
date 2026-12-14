package app

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// newNotifyPanelFixture is a panel whose notifier keeps its incidents and
// channels in the panel's queue, with logs captured.
func newNotifyPanelFixture(t *testing.T, cfg notifyConfig) (*panelFixture, *notifier, *panelState, func() string) {
	t.Helper()
	f := newPanelFixture(t)
	var mu sync.Mutex
	var logs bytes.Buffer
	cfg.DB = f.q.DB
	cfg.Logger = slog.New(slog.NewTextHandler(&notifyLockedWriter{w: &logs, mu: &mu}, &slog.HandlerOptions{Level: slog.LevelDebug}))
	n := notifyTestNew(t, cfg)
	panel := newPanel(config{})
	panel.notify = n
	n.incidents.listen(panel.setIncidents)
	f.handler = panelHandler(panel, f.access)
	return f, n, panel, func() string { mu.Lock(); defer mu.Unlock(); return logs.String() }
}

func notifyPanelToken(f *panelFixture, who, scope string) string {
	f.t.Helper()
	rec := f.call("POST", "/api/tokens", `{"name":"t","scope":"`+scope+`","days":7}`, who, true)
	f.expect(rec, http.StatusCreated)
	var created struct {
		Secret string `json:"secret"`
	}
	json.Unmarshal(rec.Body.Bytes(), &created)
	return created.Secret
}

func auditActions(f *panelFixture) string {
	f.t.Helper()
	var actions string
	if err := f.q.QueryRow("SELECT coalesce(group_concat(action || ' ' || target, '\n'), '') FROM panel_audit").Scan(&actions); err != nil {
		f.t.Fatal(err)
	}
	return actions
}

func TestPanelIncidentRoutes(t *testing.T) {
	f, n, panel, _ := newNotifyPanelFixture(t, notifyConfig{})
	n.Notify(notifyEvent{Kind: notifyBackupFailed, Reason: "upload: dial tcp 10.0.0.9:443: connect: connection refused"})
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
	read, write := notifyPanelToken(f, "operator", "fleet:read"), notifyPanelToken(f, "operator", "jobs:write")

	// fleet:read lists and reads incidents; a token sees error codes, not error text.
	rec := f.call("GET", "/api/incidents?status=open", "", "viewer", false)
	f.expect(rec, http.StatusOK)
	var page incidentPage
	json.Unmarshal(rec.Body.Bytes(), &page)
	if len(page.Incidents) != 2 || page.Incidents[0].Kind != incidentHostOffline || !strings.Contains(rec.Body.String(), "10.0.0.9") {
		t.Fatalf("viewer list %s", rec.Body)
	}
	rec = f.call("GET", "/api/incidents?kind=backup_failed", "", read, false)
	f.expect(rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "10.0.0.9") || !strings.Contains(rec.Body.String(), `"reason":"host_unreachable"`) {
		t.Fatalf("token list %s", rec.Body)
	}
	backup := page.Incidents[1].ID
	rec = f.call("GET", "/api/incidents/"+strconv.FormatInt(backup, 10), "", read, false)
	f.expect(rec, http.StatusOK)
	if strings.Contains(rec.Body.String(), "10.0.0.9") || !strings.Contains(rec.Body.String(), `"notes":[]`) {
		t.Fatalf("token detail %s", rec.Body)
	}
	f.expect(f.call("GET", "/api/incidents/999", "", "viewer", false), http.StatusNotFound)
	f.expect(f.call("GET", "/api/incidents/x", "", "viewer", false), http.StatusNotFound)
	f.expect(f.call("GET", "/api/incidents?severity=loud", "", "viewer", false), http.StatusBadRequest)
	f.expect(f.call("GET", "/api/incidents?limit=1", "", "viewer", false), http.StatusOK)
	f.expect(f.call("GET", "/api/incidents", "", "", false), http.StatusUnauthorized)

	// Acknowledging needs an operator or administrator session.
	path := "/api/incidents/" + strconv.FormatInt(backup, 10)
	f.expect(f.call("POST", path+"/ack", "", "viewer", true), http.StatusForbidden)
	f.expect(f.call("POST", path+"/ack", "", read, false), http.StatusForbidden)
	f.expect(f.call("POST", path+"/ack", "", write, false), http.StatusForbidden)
	f.expect(f.call("POST", path+"/ack", "", "operator", false), http.StatusForbidden) // no Origin
	f.expect(f.call("POST", path+"/ack", "", "operator", true), http.StatusNoContent)
	f.expect(f.call("POST", path+"/ack", "", "admin", true), http.StatusNoContent) // already acknowledged
	f.expect(f.call("POST", "/api/incidents/999/ack", "", "admin", true), http.StatusNotFound)
	rec = f.call("GET", path, "", "viewer", false)
	if !strings.Contains(rec.Body.String(), `"acked_by":103`) || !strings.Contains(rec.Body.String(), `"acked_login":"fleet-operator"`) {
		t.Fatalf("acknowledged incident %s", rec.Body)
	}
	panel.mu.RLock()
	summary := panel.snapshot.Incidents
	panel.mu.RUnlock()
	if summary == nil || summary.Open != 2 || summary.Severity != severityCritical || !summary.Recent[1].Acked {
		t.Fatalf("snapshot summary %+v", summary)
	}

	// Notes.
	f.expect(f.call("POST", path+"/notes", `{"body":"x"}`, "viewer", true), http.StatusForbidden)
	f.expect(f.call("POST", path+"/notes", `{"body":"x"}`, read, false), http.StatusForbidden)
	f.expect(f.call("POST", path+"/notes", `{"body":"  "}`, "operator", true), http.StatusBadRequest)
	f.expect(f.call("POST", path+"/notes", `{"body":"`+strings.Repeat("가", 2001)+`"}`, "operator", true), http.StatusBadRequest)
	f.expect(f.call("POST", "/api/incidents/999/notes", `{"body":"x"}`, "operator", true), http.StatusNotFound)
	rec = f.call("POST", path+"/notes", `{"body":"Rotated the S3 key."}`, "operator", true)
	f.expect(rec, http.StatusCreated)
	if !strings.Contains(rec.Body.String(), `"author_login":"fleet-operator"`) {
		t.Fatalf("note %s", rec.Body)
	}
	rec = f.call("GET", path, "", "viewer", false)
	if !strings.Contains(rec.Body.String(), "Rotated the S3 key.") {
		t.Fatalf("incident notes %s", rec.Body)
	}

	// A resolved incident cannot be acknowledged.
	n.Notify(notifyEvent{Kind: notifyHostRecovered, Host: "w1"})
	f.expect(f.call("POST", "/api/incidents/"+strconv.FormatInt(page.Incidents[0].ID, 10)+"/ack", "", "operator", true), http.StatusConflict)
	if got := auditActions(f); strings.Count(got, "incident.ack") != 1 || strings.Count(got, "incident.note") != 1 {
		t.Fatalf("audit log:\n%s", got)
	}
}

func TestPanelNotifyChannelsAreAdminOnlyAndKeepSecrets(t *testing.T) {
	const envSecret = "env-hook-secret-0001"
	var received sync.Map
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		received.Store(r.URL.Path, string(body))
		if strings.Contains(r.URL.Path, "broken") {
			http.Error(w, "no_service", http.StatusNotFound)
		}
	}))
	t.Cleanup(receiver.Close)
	slackSecret := receiver.URL + "/services/slack-secret-0002"
	f, n, _, logs := newNotifyPanelFixture(t, notifyConfig{URL: receiver.URL + "/" + envSecret})
	read := notifyPanelToken(f, "admin", "fleet:read")

	for _, who := range []string{"viewer", "operator", read, ""} {
		code := http.StatusForbidden
		if who == "" {
			code = http.StatusUnauthorized
		}
		f.expect(f.call("GET", "/api/notify/channels", "", who, false), code)
		f.expect(f.call("POST", "/api/notify/channels", `{"name":"x","kind":"slack"}`, who, true), code)
		f.expect(f.call("GET", "/api/notify/deliveries", "", who, false), code)
		f.expect(f.call("POST", "/api/notify/channels/0/test", "", who, true), code)
		f.expect(f.call("POST", "/api/notify/telegram/chats", `{"channel":1}`, who, true), code)
	}

	// RUNQUILL_NOTIFY_URL is read-only channel 0.
	rec := f.call("GET", "/api/notify/channels", "", "admin", false)
	f.expect(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"id":0,"name":"RUNQUILL_NOTIFY_URL","kind":"env","enabled":true,"read_only":true`) {
		t.Fatalf("channels %s", rec.Body)
	}
	f.expect(f.call("PUT", "/api/notify/channels/0", `{"name":"x"}`, "admin", true), http.StatusConflict)
	f.expect(f.call("DELETE", "/api/notify/channels/0", "", "admin", true), http.StatusConflict)

	// Invalid channels.
	for body, message := range map[string]string{
		`{"name":"x","kind":"email"}`:                                                                  "Choose slack, discord, telegram or webhook",
		`{"name":"","kind":"slack","webhook_url":"https://hooks.example/a"}`:                           "Enter a channel name",
		`{"name":"x","kind":"slack"}`:                                                                  "Enter the channel's webhook URL or bot token.",
		`{"name":"x","kind":"slack","webhook_url":"http://hooks.example/a"}`:                           "Use an HTTPS URL",
		`{"name":"x","kind":"slack","webhook_url":"https://h.example/a","locale":"fr"}`:                "Choose ko or en",
		`{"name":"x","kind":"slack","webhook_url":"https://h.example/a","bot_token":"1:abc"}`:          "does not apply",
		`{"name":"x","kind":"discord","webhook_url":"https://h.example/a","mention_role":"a"}`:         "Discord thread and role IDs",
		`{"name":"x","kind":"telegram","bot_token":"nope","chat_id":"1"}`:                              "bot token BotFather",
		`{"name":"x","kind":"webhook","url":"https://h.example/a","headers":{"X-Runquill-Event":"x"}}`: "extra headers",
		`{"name":"x","kind":"webhook","url":"https://h.example/a","signing_secret":"short"}`:           "signing secret of 16",
		`{"name":"x","kind":"slack","webhook_url":"https://h.example/a","kinds":["disk_full"]}`:        "Choose event kinds",
	} {
		rec := f.call("POST", "/api/notify/channels", body, "admin", true)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), message) {
			t.Errorf("%s: HTTP %d %s", body, rec.Code, rec.Body)
		}
	}

	// Create: the response shows whether each secret is set and its last four characters.
	rec = f.call("POST", "/api/notify/channels", `{"name":"Ops Slack","kind":"slack","locale":"ko","min_severity":"warning","webhook_url":"`+slackSecret+`"}`, "admin", true)
	f.expect(rec, http.StatusCreated)
	var slack notifyChannelView
	json.Unmarshal(rec.Body.Bytes(), &slack)
	if slack.ID == 0 || slack.Format != notifySlackBlocks || slack.Secrets[notifySecretWebhookURL] != (notifySecretState{Set: true, Last4: "0002"}) || slack.NeedsSecret {
		t.Fatalf("created %s", rec.Body)
	}
	slackPath := "/api/notify/channels/" + strconv.FormatInt(slack.ID, 10)
	rec = f.call("POST", "/api/notify/channels", `{"name":"Signed","kind":"webhook","url":"`+receiver.URL+`/signed","headers":{"Authorization":"Bearer header-secret-0003"}}`, "admin", true)
	f.expect(rec, http.StatusCreated)
	var signed notifyChannelView
	json.Unmarshal(rec.Body.Bytes(), &signed)
	generated := signed.GeneratedSigningSecret
	if len(generated) < 40 || !signed.Secrets[notifySecretSigningSecret].Set || len(signed.HeaderNames) != 1 || signed.HeaderNames[0] != "Authorization" {
		t.Fatalf("signed webhook %s", rec.Body)
	}
	signedPath := "/api/notify/channels/" + strconv.FormatInt(signed.ID, 10)

	// Update: an empty secret keeps the stored one, and the kind cannot change.
	f.expect(f.call("PUT", slackPath, `{"name":"x","kind":"discord"}`, "admin", true), http.StatusBadRequest)
	rec = f.call("PUT", slackPath, `{"name":"Ops Slack 2","locale":"en","format":"text"}`, "admin", true)
	f.expect(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"name":"Ops Slack 2"`) || !strings.Contains(rec.Body.String(), `"last4":"0002"`) ||
		strings.Contains(rec.Body.String(), "generated_signing_secret") {
		t.Fatalf("updated %s", rec.Body)
	}
	f.expect(f.call("PUT", "/api/notify/channels/999", `{"name":"x"}`, "admin", true), http.StatusNotFound)
	rec = f.call("PUT", signedPath, `{"name":"Signed","url":"`+receiver.URL+`/signed","rotate_signing_secret":true}`, "admin", true)
	f.expect(rec, http.StatusOK)
	json.Unmarshal(rec.Body.Bytes(), &signed)
	rotated := signed.GeneratedSigningSecret
	if rotated == "" || rotated == generated || len(signed.HeaderNames) != 1 {
		t.Fatalf("rotated %s", rec.Body)
	}

	// Test sends go out at once, whatever the channel's filters.
	for _, c := range []struct {
		path      string
		delivered bool
	}{{"/api/notify/channels/0/test", true}, {slackPath + "/test", true}, {signedPath + "/test", true}} {
		rec := f.call("POST", c.path, "", "admin", true)
		f.expect(rec, http.StatusOK)
		var result notifyTestResult
		json.Unmarshal(rec.Body.Bytes(), &result)
		if result.Delivered != c.delivered || result.ResponseCode != http.StatusOK || result.Delivery == "" {
			t.Fatalf("%s: %s", c.path, rec.Body)
		}
	}
	if body, _ := received.Load("/signed"); !strings.Contains(body.(string), `"schema":"runquill.event.v1"`) {
		t.Fatalf("signed webhook received %v", body)
	}
	f.expect(f.call("POST", "/api/notify/channels/999/test", "", "admin", true), http.StatusNotFound)
	rec = f.call("POST", "/api/notify/channels", `{"name":"Broken","kind":"discord","webhook_url":"`+receiver.URL+`/broken/discord-secret-0004"}`, "admin", true)
	f.expect(rec, http.StatusCreated)
	var broken notifyChannelView
	json.Unmarshal(rec.Body.Bytes(), &broken)
	rec = f.call("POST", "/api/notify/channels/"+strconv.FormatInt(broken.ID, 10)+"/test", "", "admin", true)
	f.expect(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"delivered":false`) || !strings.Contains(rec.Body.String(), `"response_code":404`) {
		t.Fatalf("broken test %s", rec.Body)
	}

	// Deliveries.
	rec = f.call("GET", "/api/notify/deliveries?channel="+strconv.FormatInt(slack.ID, 10), "", "admin", false)
	f.expect(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"event":"test"`) || strings.Count(rec.Body.String(), `"delivery":`) != 1 {
		t.Fatalf("deliveries %s", rec.Body)
	}
	f.expect(f.call("GET", "/api/notify/deliveries?status=lost", "", "admin", false), http.StatusBadRequest)
	f.expect(f.call("GET", "/api/notify/deliveries?limit=0", "", "admin", false), http.StatusBadRequest)
	// Several statuses at once, and one incident's deliveries.
	rec = f.call("GET", "/api/notify/deliveries?status=failed,dropped", "", "admin", false)
	f.expect(rec, http.StatusOK)
	if strings.Count(rec.Body.String(), `"delivery":`) != 1 || !strings.Contains(rec.Body.String(), `"status":"failed"`) {
		t.Fatalf("failed or dropped deliveries %s", rec.Body)
	}
	f.expect(f.call("GET", "/api/notify/deliveries?status=failed,", "", "admin", false), http.StatusBadRequest)
	if _, err := f.q.Exec(`INSERT INTO notify_deliveries (uuid, channel, event, kind, severity, incident, message, status,
        next_at, created_at, updated_at) VALUES ('incident-7', 0, 'host_offline', 'host_offline', 'critical', 7, '{}', 'sent', 1, 1, 1)`); err != nil {
		t.Fatal(err)
	}
	rec = f.call("GET", "/api/notify/deliveries?incident=7", "", "admin", false)
	f.expect(rec, http.StatusOK)
	if strings.Count(rec.Body.String(), `"delivery":`) != 1 || !strings.Contains(rec.Body.String(), `"incident":7`) {
		t.Fatalf("incident deliveries %s", rec.Body)
	}
	f.expect(f.call("GET", "/api/notify/deliveries?incident=0", "", "admin", false), http.StatusBadRequest)

	// A real event reaches the channels; the deleted channel's pending deliveries are dropped.
	n.Notify(notifyEvent{Kind: notifyHostOffline, Host: "w1"})
	f.expect(f.call("DELETE", slackPath, "", "admin", true), http.StatusNoContent)
	f.expect(f.call("DELETE", slackPath, "", "admin", true), http.StatusNotFound)
	var leftover int
	f.q.QueryRow("SELECT count(*) FROM notify_secrets WHERE channel = ?", slack.ID).Scan(&leftover)
	if leftover != 0 {
		t.Fatalf("%d secrets left after delete", leftover)
	}
	notifyTestClose(t, n)

	// No secret in any response, the audit log or the logs.
	var everything strings.Builder
	for _, path := range []string{"/api/notify/channels", "/api/notify/deliveries", "/api/audit"} {
		rec := f.call("GET", path, "", "admin", false)
		f.expect(rec, http.StatusOK)
		everything.WriteString(rec.Body.String())
	}
	everything.WriteString(auditActions(f))
	everything.WriteString(logs())
	for _, secret := range []string{envSecret, "slack-secret-0002", "header-secret-0003", "discord-secret-0004", generated, rotated} {
		if strings.Contains(everything.String(), secret) {
			t.Errorf("a response, the audit log or the logs hold %q", secret)
		}
	}
	for _, action := range []string{"notify.channel.create", "notify.channel.update", "notify.channel.delete", "notify.channel.test"} {
		if !strings.Contains(auditActions(f), action) {
			t.Errorf("audit log lacks %s", action)
		}
	}
}

func TestPanelNotifyChannelLimit(t *testing.T) {
	f, _, _, _ := newNotifyPanelFixture(t, notifyConfig{})
	for range notifyMaxChannels {
		if _, err := f.q.Exec(`INSERT INTO notify_channels (name, kind, enabled, settings, created_at, updated_at)
            VALUES ('x', 'slack', 0, '{}', 1, 1)`); err != nil {
			t.Fatal(err)
		}
	}
	rec := f.call("POST", "/api/notify/channels", `{"name":"one more","kind":"slack","webhook_url":"https://hooks.example.com/a"}`, "admin", true)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), "keeps up to 20") {
		t.Fatalf("HTTP %d %s", rec.Code, rec.Body)
	}
}

func TestPanelTelegramChatsReadsUpdatesOnce(t *testing.T) {
	const token = "123456:ABCDEFGHIJKLMNOPQRSTUVWXYZ"
	var mu sync.Mutex
	var queries []string
	telegram := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		queries = append(queries, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		switch r.URL.Path {
		case "/bot" + token + "/getUpdates":
			w.Write([]byte(`{"ok":true,"result":[
                {"update_id":1,"message":{"chat":{"id":555,"type":"private","first_name":"Kim","last_name":"Min"},"text":"/start"}},
                {"update_id":2,"my_chat_member":{"chat":{"id":-100123,"type":"supergroup","title":"Ops <alerts>"}}},
                {"update_id":3,"message":{"chat":{"id":-100123,"type":"supergroup","title":"Ops <alerts>"},"message_thread_id":15,"is_topic_message":true,"text":"/runquill delete"}},
                {"update_id":4,"channel_post":{"chat":{"id":-100777,"type":"channel","title":"Announcements","username":"ann"}}}]}`))
		case "/bot" + token + "/sendMessage":
			w.Write([]byte(`{"ok":true,"result":{}}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"ok":false,"error_code":404,"description":"Not Found"}`))
		}
	}))
	t.Cleanup(telegram.Close)
	f, _, _, logs := newNotifyPanelFixture(t, notifyConfig{TelegramAPI: telegram.URL})

	f.expect(f.call("POST", "/api/notify/telegram/chats", `{}`, "admin", true), http.StatusBadRequest)
	f.expect(f.call("POST", "/api/notify/telegram/chats", `{"bot_token":"nope"}`, "admin", true), http.StatusBadRequest)
	rec := f.call("POST", "/api/notify/telegram/chats", `{"bot_token":"`+token+`"}`, "admin", true)
	f.expect(rec, http.StatusOK)
	var chats telegramChatsResponse
	json.Unmarshal(rec.Body.Bytes(), &chats)
	want := []telegramChat{{ID: -100777, Type: "channel", Title: "Announcements"}, {ID: -100123, Type: "supergroup", Title: "Ops <alerts>", ThreadIDs: []int64{15}},
		{ID: 555, Type: "private", Title: "Kim Min"}}
	if len(chats.Chats) != len(want) {
		t.Fatalf("chats %s", rec.Body)
	}
	for i := range want {
		if chats.Chats[i].ID != want[i].ID || chats.Chats[i].Title != want[i].Title || len(chats.Chats[i].ThreadIDs) != len(want[i].ThreadIDs) {
			t.Fatalf("chat %d = %+v, want %+v", i, chats.Chats[i], want[i])
		}
	}

	// A stored channel lends its token, and a bad token is reported without it.
	rec = f.call("POST", "/api/notify/channels", `{"name":"TG","kind":"telegram","bot_token":"`+token+`","chat_id":"-100123","message_thread_id":15}`, "admin", true)
	f.expect(rec, http.StatusCreated)
	var channel notifyChannelView
	json.Unmarshal(rec.Body.Bytes(), &channel)
	f.expect(f.call("POST", "/api/notify/telegram/chats", `{"channel":`+strconv.FormatInt(channel.ID, 10)+`}`, "admin", true), http.StatusOK)
	rec = f.call("POST", "/api/notify/telegram/chats", `{"bot_token":"999:ABCDEFGHIJKLMNOPQRSTUVWXYZ"}`, "admin", true)
	if rec.Code != http.StatusBadGateway || strings.Contains(rec.Body.String(), "999:") {
		t.Fatalf("bad token: HTTP %d %s", rec.Code, rec.Body)
	}
	rec = f.call("POST", "/api/notify/channels/"+strconv.FormatInt(channel.ID, 10)+"/test", "", "admin", true)
	f.expect(rec, http.StatusOK)
	if !strings.Contains(rec.Body.String(), `"delivered":true`) {
		t.Fatalf("telegram test %s", rec.Body)
	}

	mu.Lock()
	defer mu.Unlock()
	for _, q := range queries {
		// getUpdates without an offset leaves the updates with Telegram, and
		// nothing but getUpdates and sendMessage is ever called.
		if strings.Contains(q, "offset") || !strings.Contains(q, "/getUpdates?") && !strings.HasSuffix(q, "/sendMessage?") {
			t.Errorf("called %s", q)
		}
	}
	if strings.Contains(logs(), "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
		t.Fatal("the logs hold the bot token")
	}
	if strings.Contains(auditActions(f), "ABCDEFGHIJKLMNOPQRSTUVWXYZ") {
		t.Fatal("the audit log holds the bot token")
	}
}

func TestPanelNotifyRoutesWithoutNotifier(t *testing.T) {
	f := newPanelFixture(t)
	f.expect(f.call("GET", "/api/notify/channels", "", "admin", false), http.StatusOK)
	f.expect(f.call("POST", "/api/notify/channels/0/test", "", "admin", true), http.StatusServiceUnavailable)
	f.expect(f.call("GET", "/api/incidents", "", "viewer", false), http.StatusOK)
}
