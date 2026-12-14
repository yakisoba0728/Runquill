# Notifications and incidents

[Runquill README](../README.md) · [한국어](notifications.ko.md)

Runquill records each fleet problem as an incident and sends it to notification channels: `RUNQUILL_NOTIFY_URL`, and the Slack, Discord, Telegram and signed webhook channels an administrator adds through the [panel API](../api/openapi.yaml). Incidents are recorded even with no channel configured.

## Events and incidents

| Incident kind | Severity | Scope | Events |
| --- | --- | --- | --- |
| `queue_stalled` | warning | the manager | `queue_stalled` while the oldest queued job without a runner has waited longer than `RUNQUILL_NOTIFY_STALL_AFTER` (default `10m`), `queue_recovered` once the wait drops below it. |
| `host_offline` | critical | `host:NAME` | `host_offline` while a Docker host, outbound worker or the Kubernetes backend cannot be inventoried, `host_recovered` once it is back. |
| `job_failed` | warning | `repo:OWNER/NAME` | `job_failed` when Runquill marks a job failed. Panel cancellations do not notify. |
| `backup_failed` | critical | the manager | `backup_failed` when a [scheduled backup](backups.md) or its S3 upload fails, `backup_recovered` once a later run succeeds at both. |
| `github_unreachable` | critical | the manager | `github_unreachable` after 10 minutes of refused App authentication or rate-limit waits, `github_recovered` once that clears. |

[Operations](operations.md#send-notifications) explains when each event fires.

A problem updates the open incident of its kind and scope, and its recovery event resolves it. When the problem returns within 10 minutes of being resolved, the same incident reopens, its `occurrences` count goes up, and it is marked as flapping. `job_failed` has no recovery event: its incident resolves after an hour without another failure in the repository, without a notification. Resolved incidents are kept for 90 days, with their notes.

An operator or administrator can acknowledge an open incident with `POST /api/incidents/{id}/ack` and add notes with `POST /api/incidents/{id}/notes`; both are audited as `incident.ack` and `incident.note`. Acknowledging stops the repeats of that incident, also after it reopens within 10 minutes. Its recovery is still sent.

`GET /api/incidents` lists incidents newest first, filtered by `status`, `severity`, `kind`, `scope` and a time range, and `GET /api/incidents/{id}` adds the notes. Viewers and `fleet:read` tokens can read both; a token gets error codes in place of error text. The panel snapshot carries the number of open incidents, the highest severity and the five most recent, and [metrics](metrics.md) report `runquill_incidents_open{severity}`.

## Channels

Channels are managed by administrators with `GET`, `POST`, `PUT` and `DELETE` on `/api/notify/channels`, audited as `notify.channel.create`, `notify.channel.update` and `notify.channel.delete`. These routes take a signed-in administrator session; API tokens cannot call them. Until the panel has a notifications screen, call them from the browser's developer console on the panel, for example:

```js
await fetch("/api/notify/channels", {method: "POST", headers: {"Content-Type": "application/json"},
  body: JSON.stringify({name: "Ops", kind: "slack", locale: "en", min_severity: "warning",
    webhook_url: "https://hooks.slack.com/services/..."})}).then((r) => r.json())
```

| Kind | Secret | Settings | Message |
| --- | --- | --- | --- |
| `slack` | `webhook_url`, an Incoming Webhook URL | `format`: `blocks` (default) or `text` | Block Kit header, fields and a link button, with a `text` fallback. `text` sends only the text. |
| `discord` | `webhook_url`, a channel webhook URL | `thread_id`, `mention_role` | An embed, posted with `?wait=true`. Mentions are disabled except `mention_role`, which is mentioned only when a critical problem starts. |
| `telegram` | `bot_token` from BotFather | `chat_id` (such as `-1001234567890` or `@channel`), `message_thread_id` for a forum topic | `sendMessage` with HTML formatting and link previews off. |
| `webhook` | `signing_secret`, generated if left out; `headers`, up to 10 extra headers | `url` | A [signed `runquill.event.v1` event](#signed-webhooks). |

Every channel also has:

- `locale`: `en` (default) or `ko` for the message text.
- `detail`: `full` (default) or `codes`, which replaces error text with error codes such as `host_unreachable`, as API tokens see them.
- `min_severity`: `info` (default), `warning` or `critical`.
- `kinds`: the incident kinds to send; empty sends all.
- `enabled`: `false` keeps the channel without sending.

When `RUNQUILL_PANEL_URL` is set, messages link to the incident at `RUNQUILL_PANEL_URL/#/incidents/ID`. URLs must use HTTPS, or HTTP to a loopback host. Redirects to another host are refused, and so are 301, 302 and 303 redirects, which would resend the message as a GET without its body. Runquill keeps up to 20 channels.

`POST /api/notify/channels/{id}/test` sends a test message at once, past the channel's filters, and returns the response code and time; it is audited as `notify.channel.test`. For Telegram, `POST /api/notify/telegram/chats` with `{"bot_token": "..."}` or `{"channel": ID}` lists the chats that recently wrote to the bot or added it, to pick a `chat_id`. It calls `getUpdates` once without an offset, so the updates stay with Telegram, and Runquill answers no command.

## Delivery

Each message a channel receives becomes a row in the queue database's outbox, which survives a restart. A channel gets one request at a time. A delivery gets up to three attempts with a 10-second timeout. HTTP 429 is retried after the `Retry-After` header or the `retry_after` value Discord and Telegram put in the body, up to an hour; 5xx responses and network errors are retried after 1 second, then 2 seconds. Other responses fail at once. A channel keeps up to 500 waiting deliveries; beyond that, the oldest of the lowest severity is dropped. On shutdown, the manager waits up to 10 seconds for deliveries due within 5 seconds and leaves the rest for its next start. A delivery interrupted by a crash is sent again after the restart, with the same `X-Runquill-Delivery`.

A problem that persists is repeated on each channel after `RUNQUILL_NOTIFY_COOLDOWN` (default `30m`). A recovery is sent only to channels that received its problem. `GET /api/notify/deliveries` lists the delivery history of the last 30 days, newest first, by `channel` and `status`. With [metrics](metrics.md), `runquill_notifications_{sent,failed,dropped}_total{channel}` count the results per channel.

## Secrets

Webhook URLs, bot tokens, signing secrets and extra header values are secrets. The API accepts them but never returns them: a channel shows whether each is set and, for longer values, its last four characters. An empty secret in `PUT` keeps the stored one. Runquill never writes them to logs, errors or the audit log.

Secrets are stored apart from the channel settings. A [sealed backup](backups.md) includes them. An unsealed backup leaves them out, and the delivery history is never backed up, so a restore cannot send old notifications again. After restoring an unsealed backup, each channel shows `needs_secret` and sends nothing until its secret is entered again with `PUT /api/notify/channels/{id}`.

## Signed webhooks

A `webhook` channel posts JSON like this:

```json
{
  "schema": "runquill.event.v1",
  "delivery": "6f1c2a52-0b9e-4c55-9d1e-8a3f5f0c7b11",
  "event": "host_offline",
  "kind": "host_offline",
  "severity": "critical",
  "resolved": false,
  "scope": "host:builder-1",
  "title": "Host offline: builder-1",
  "summary": "Runquill cannot read this host's runner inventory. Its runner slots stay reserved until it answers again.",
  "occurred_at": "2026-12-01T09:30:00Z",
  "url": "https://runquill.example.com/#/incidents/7",
  "incident": {"id": 7, "occurrences": 2, "flapping": true, "opened_at": "2026-12-01T09:27:00Z"},
  "data": {"host": "builder-1"}
}
```

`data` holds `host`, `repository`, `job`, `job_id`, `reason`, `waiting_seconds` and `threshold_seconds` when the event has them. `title` and `summary` follow the channel's `locale`. A test message has `event` and `kind` set to `test`. The request carries these headers:

| Header | Value |
| --- | --- |
| `X-Runquill-Event` | The event, such as `host_offline` or `host_recovered`. |
| `X-Runquill-Delivery` | A UUID that stays the same across retries. Use it to ignore duplicates. |
| `X-Runquill-Timestamp` | Unix seconds when the request was signed. |
| `X-Runquill-Signature` | `sha256=` and the hex HMAC-SHA256 of the timestamp, a `.` and the raw body, keyed with the signing secret. |

Check the signature over the raw body before parsing it, compare in constant time, and refuse timestamps more than five minutes away.

Go:

<!-- verify: go -->
```go
func verifyRunquill(secret string, header http.Header, body []byte, now time.Time) bool {
	timestamp := header.Get("X-Runquill-Timestamp")
	sent, err := strconv.ParseInt(timestamp, 10, 64)
	if err != nil || now.Sub(time.Unix(sent, 0)).Abs() > 5*time.Minute {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(timestamp + "."))
	mac.Write(body)
	want := "sha256=" + hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(want), []byte(header.Get("X-Runquill-Signature")))
}
```

Python:

<!-- verify: python -->
```python
import hashlib
import hmac
import time


def verify_runquill(secret: bytes, headers, body: bytes, now=None) -> bool:
    timestamp = headers.get("X-Runquill-Timestamp", "")
    if not timestamp.isdigit() or abs((now or time.time()) - int(timestamp)) > 300:
        return False
    digest = hmac.new(secret, timestamp.encode() + b"." + body, hashlib.sha256).hexdigest()
    return hmac.compare_digest(("sha256=" + digest).encode(), headers.get("X-Runquill-Signature", "").encode())
```

Node.js, where `headers` has lowercase names as in `req.headers`:

<!-- verify: node -->
```js
const crypto = require("node:crypto");

function verifyRunquill(secret, headers, body, now = Date.now()) {
  const timestamp = headers["x-runquill-timestamp"] ?? "";
  if (!/^\d+$/.test(timestamp) || Math.abs(now / 1000 - Number(timestamp)) > 300) return false;
  const digest = crypto.createHmac("sha256", secret).update(`${timestamp}.`).update(body).digest("hex");
  const expected = Buffer.from(`sha256=${digest}`);
  const given = Buffer.from(headers["x-runquill-signature"] ?? "");
  return given.length === expected.length && crypto.timingSafeEqual(given, expected);
}
```

## RUNQUILL_NOTIFY_URL

`RUNQUILL_NOTIFY_URL` keeps working as before: it posts the payload [Operations](operations.md#send-notifications) describes, in English, in the `RUNQUILL_NOTIFY_FORMAT` format. The channel API lists it as read-only channel `0` of kind `env`; change it through the environment. `RUNQUILL_NOTIFY_COOLDOWN` and `RUNQUILL_NOTIFY_STALL_AFTER` apply to every channel.
