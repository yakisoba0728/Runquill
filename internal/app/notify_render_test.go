package app

import (
	"bytes"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden files under testdata")

// notifyGoldenMessages are a flapping critical incident, its recovery, a
// one-shot failure whose reason holds raw error text and markup, a measured
// problem, a batch of the first three, and a daily digest.
func notifyGoldenMessages() []notifyMessage {
	at := time.Date(2026, 12, 1, 9, 30, 0, 0, time.UTC)
	offline := newNotifyMessage(notifyEvent{Kind: notifyHostOffline, Host: "builder-1", Time: at})
	offline.attach(incidentRef{ID: 7, Occurrences: 2, OpenedAt: at.Add(-3 * time.Minute)}, "https://runquill.example.com")
	offline.Delivery = "6f1c2a52-0b9e-4c55-9d1e-8a3f5f0c7b11"
	recovered := newNotifyMessage(notifyEvent{Kind: notifyHostRecovered, Host: "builder-1", Time: at.Add(25 * time.Minute)})
	recovered.attach(incidentRef{ID: 7, Occurrences: 2, OpenedAt: at.Add(-3 * time.Minute), Resolved: true}, "https://runquill.example.com")
	recovered.Delivery = "0d5e7f8a-1b2c-4d3e-8f4a-5b6c7d8e9f00"
	failed := newNotifyMessage(notifyEvent{Kind: notifyJobFailed, Repository: "acme/app", Job: "build & test <linux>", JobID: 42,
		Reason: `not started within 24 hours; last error: docker: Error response from daemon: pull access denied for "ghcr.io/acme/runner" <img>`,
		Time:   at.Add(time.Hour)})
	failed.attach(incidentRef{ID: 8, Occurrences: 1, OpenedAt: at.Add(time.Hour), Opened: true}, "")
	failed.Delivery = "a9b8c7d6-e5f4-4a3b-9c2d-1e0f9a8b7c6d"
	saturated := newNotifyMessage(notifyEvent{Kind: notifyCapacitySaturated, Value: 0.95, Limit: 0.9, Count: 12,
		Waiting: 20 * time.Minute, Time: at.Add(2 * time.Hour)})
	saturated.attach(incidentRef{ID: 9, Occurrences: 1, OpenedAt: at.Add(2 * time.Hour), Opened: true}, "https://runquill.example.com")
	saturated.Delivery = "3c4d5e6f-7a8b-4c9d-8e0f-1a2b3c4d5e6f"
	rate, cost := 0.975, 12.5
	digest := notifyMessage{Event: notifyDigestKind, Kind: string(notifyDigestKind), Severity: severityInfo, Time: at.Add(3 * time.Hour),
		Delivery: "5e6f7a8b-9c0d-4e1f-8a2b-3c4d5e6f7a8b", Batch: []notifyMessage{saturated},
		Digest: &notifyDigest{From: at.Add(-21 * time.Hour), To: at.Add(3 * time.Hour), Timezone: "Asia/Seoul", Jobs: 120,
			SuccessRate: &rate, WaitP95Seconds: 130, IncidentsOpened: 3, IncidentsResolved: 2, Cost: &cost, Currency: "USD", Held: 1,
			SlowRepositories: []notifyDigestRepository{{Repository: "acme/app", Jobs: 80, WaitP95Seconds: 300}}}}
	return []notifyMessage{offline, recovered, failed, saturated, newBatchMessage([]notifyMessage{offline, failed, recovered}), digest}
}

// renderNotifyGolden writes each request a channel renders: method, URL,
// headers and the indented body.
func renderNotifyGolden(t *testing.T, out *bytes.Buffer, channel notifyChannel, locale string, msgs []notifyMessage) {
	t.Helper()
	for _, msg := range msgs {
		req, err := channel.Render(msg, locale)
		if err != nil {
			t.Fatalf("%s render %s: %v", channel.Kind(), msg.Event, err)
		}
		fmt.Fprintf(out, "%s %s\n", req.Method, req.URL)
		for _, name := range slices.Sorted(func(yield func(string) bool) {
			for name := range req.Header {
				if !yield(name) {
					return
				}
			}
		}) {
			fmt.Fprintf(out, "%s: %s\n", name, req.Header.Get(name))
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			t.Fatal(err)
		}
		var indented bytes.Buffer
		if err := json.Indent(&indented, body, "", "  "); err != nil {
			t.Fatalf("%s body is not JSON: %s", channel.Kind(), body)
		}
		out.WriteString("\n" + indented.String() + "\n\n")
	}
}

func TestNotifyChannelsRenderGolden(t *testing.T) {
	now := func() time.Time { return time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC) }
	msgs := notifyGoldenMessages()
	for _, locale := range []string{notifyLocaleEnglish, notifyLocaleKorean} {
		for _, detail := range []string{notifyDetailFull, notifyDetailCodes} {
			channels := map[string][]notifyChannel{
				"slack": {&slackChannel{url: "https://hooks.slack.com/services/T000/B000/slack-secret", format: notifySlackBlocks, detail: detail},
					&slackChannel{url: "https://hooks.slack.com/services/T000/B000/slack-secret", format: notifyFormatText, detail: detail}},
				"discord": {&discordChannel{url: "https://discord.com/api/webhooks/123/discord-secret", threadID: "998877665544332211",
					mentionRole: "112233445566778899", detail: detail}},
				"telegram": {&telegramChannel{api: "https://api.telegram.org", token: "123456:ABCDEFGHIJKLMNOPQRSTUVWXYZ",
					chatID: "-1001234567890", threadID: 15, detail: detail}},
				"webhook": {&webhookChannel{url: "https://hooks.example.com/runquill", secret: "0123456789abcdef0123",
					headers: map[string]string{"X-Team": "ci"}, detail: detail, now: now}},
			}
			for kind, list := range channels {
				t.Run(kind+"."+locale+"."+detail, func(t *testing.T) {
					var out bytes.Buffer
					for _, channel := range list {
						if err := channel.Validate(); err != nil {
							t.Fatalf("Validate: %v", err)
						}
						renderNotifyGolden(t, &out, channel, locale, msgs)
					}
					path := filepath.Join("testdata", "notify", kind+"."+locale+"."+detail+".golden")
					if *updateGolden {
						if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
							t.Fatal(err)
						}
						if err := os.WriteFile(path, out.Bytes(), 0o644); err != nil {
							t.Fatal(err)
						}
					}
					want, err := os.ReadFile(path)
					if err != nil {
						t.Fatalf("%v; run go test -run TestNotifyChannelsRenderGolden -update", err)
					}
					if !bytes.Equal(out.Bytes(), want) {
						t.Errorf("%s differs from the rendering; run go test -run TestNotifyChannelsRenderGolden -update and review the diff.\n%s", path, out.String())
					}
					// codes leaves out the error text; full keeps it.
					text := out.String()
					if hasRaw := strings.Contains(text, "pull access denied"); hasRaw != (detail == notifyDetailFull) {
						t.Errorf("detail %s: raw error text present = %v", detail, hasRaw)
					}
				})
			}
		}
	}
}

func TestNotifyRenderEscapesMarkup(t *testing.T) {
	msg := notifyGoldenMessages()[2]
	msg.Repository, msg.Job = "acme/app", "<@everyone> *bold* @here"
	cases := []struct {
		channel notifyChannel
		bad     []string
	}{
		{&slackChannel{url: "https://hooks.slack.com/x", format: notifySlackBlocks, detail: notifyDetailFull}, []string{"<@everyone>", "<img>"}},
		{&discordChannel{url: "https://discord.com/api/webhooks/1/x", detail: notifyDetailFull}, []string{"*bold*"}},
		{&telegramChannel{api: "https://api.telegram.org", token: "123456:ABCDEFGHIJKLMNOPQRSTUVWXYZ", chatID: "1", detail: notifyDetailFull},
			[]string{"<@everyone>", "<img>"}},
	}
	for _, c := range cases {
		req, err := c.channel.Render(msg, notifyLocaleEnglish)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(req.Body)
		var decoded any
		if err := json.Unmarshal(body, &decoded); err != nil {
			t.Fatal(err)
		}
		flat, _ := json.Marshal(decoded)
		text := strings.NewReplacer(`<`, "<", `>`, ">", `&`, "&").Replace(string(flat))
		for _, bad := range c.bad {
			if strings.Contains(text, bad) {
				t.Errorf("%s left %q unescaped: %s", c.channel.Kind(), bad, text)
			}
		}
	}
	// Discord never pings anyone but the configured role, and the role only
	// for a new critical problem.
	discord := &discordChannel{url: "https://discord.com/api/webhooks/1/x", mentionRole: "42", detail: notifyDetailFull}
	for _, m := range notifyGoldenMessages() {
		req, err := discord.Render(m, notifyLocaleEnglish)
		if err != nil {
			t.Fatal(err)
		}
		var body struct {
			Content  string `json:"content"`
			Mentions struct {
				Parse []string `json:"parse"`
				Roles []string `json:"roles"`
			} `json:"allowed_mentions"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		mention := m.Severity == severityCritical && !m.Resolved
		if body.Mentions.Parse == nil || len(body.Mentions.Parse) != 0 || (len(body.Mentions.Roles) == 1) != mention ||
			strings.Contains(body.Content, "<@&42>") != mention {
			t.Errorf("%s: allowed_mentions %+v, content %q", m.Event, body.Mentions, body.Content)
		}
		if !strings.Contains(req.URL.RawQuery, "wait=true") {
			t.Errorf("Discord URL lacks wait=true: %s", req.URL)
		}
	}
}

func TestNotifyClassifyRetryAfter(t *testing.T) {
	response := func(code int, header http.Header, body string) *http.Response {
		if header == nil {
			header = http.Header{}
		}
		return &http.Response{StatusCode: code, Header: header, Body: io.NopCloser(strings.NewReader(body))}
	}
	discord := &discordChannel{url: "https://discord.com/api/webhooks/1/x"}
	telegram := &telegramChannel{api: "https://api.telegram.org", token: "123456:ABCDEFGHIJKLMNOPQRSTUVWXYZ", chatID: "1"}
	slack := &slackChannel{url: "https://hooks.slack.com/x"}
	webhook := &webhookChannel{url: "https://hooks.example.com/x", secret: "0123456789abcdef", now: time.Now}
	for _, c := range []struct {
		name    string
		channel notifyChannel
		resp    *http.Response
		retry   bool
		after   time.Duration
		failed  bool
	}{
		{"slack 200", slack, response(200, nil, "ok"), false, 0, false},
		{"slack 429 header", slack, response(429, http.Header{"Retry-After": {"7"}}, ""), true, 7 * time.Second, true},
		{"slack 400 code", slack, response(400, nil, "invalid_payload"), false, 0, true},
		{"discord 429 body", discord, response(429, nil, `{"retry_after": 1.5, "global": false}`), true, 1500 * time.Millisecond, true},
		{"discord 404", discord, response(404, nil, `{"message": "Unknown Webhook", "code": 10015}`), false, 0, true},
		{"discord 502", discord, response(502, nil, ""), true, 0, true},
		{"telegram 429", telegram, response(429, nil, `{"ok":false,"error_code":429,"description":"Too Many Requests: retry after 3","parameters":{"retry_after":3}}`), true, 3 * time.Second, true},
		{"telegram 400", telegram, response(400, nil, `{"ok":false,"error_code":400,"description":"Bad Request: chat not found"}`), false, 0, true},
		{"telegram 200 not ok", telegram, response(200, nil, `{"ok":false,"description":"x"}`), false, 0, true},
		{"webhook 204", webhook, response(204, nil, ""), false, 0, false},
		{"webhook 503 date", webhook, response(503, http.Header{"Retry-After": {time.Now().Add(time.Hour + time.Minute).UTC().Format(http.TimeFormat)}}, ""), true, time.Hour, true},
	} {
		retry, after, err := c.channel.Classify(c.resp)
		if retry != c.retry || (err != nil) != c.failed || (c.after > 0 && (after < c.after-time.Second || after > c.after)) || (c.after == 0 && after != 0) {
			t.Errorf("%s: retry=%v after=%v err=%v", c.name, retry, after, err)
		}
	}
}
