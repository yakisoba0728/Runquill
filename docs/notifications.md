# Notifications and incidents

[Runquill README](../README.md) · [한국어](notifications.ko.md)

Runquill records each fleet problem as an incident and sends it to notification channels: `RUNQUILL_NOTIFY_URL`, and the Slack, Discord, Telegram and signed webhook channels an administrator adds on the panel's [**Alerts** screen](panel.md#navigation) or through the [panel API](../api/openapi.yaml). Incidents are recorded even with no channel configured.

## Events and incidents

| Incident kind | Severity | Scope | Events |
| --- | --- | --- | --- |
| `queue_stalled` | warning | the manager | `queue_stalled` while the oldest queued job without a runner has waited longer than `RUNQUILL_NOTIFY_STALL_AFTER` (default `10m`), `queue_recovered` once the wait drops below it. |
| `host_offline` | critical | `host:NAME` | `host_offline` while a Docker host, outbound worker or the Kubernetes backend cannot be inventoried, `host_recovered` once it is back. |
| `job_failed` | warning | `repo:OWNER/NAME` | `job_failed` when Runquill marks a job failed. Panel cancellations do not notify. |
| `backup_failed` | critical | the manager | `backup_failed` when a [scheduled backup](backups.md) or its S3 upload fails, `backup_recovered` once a later run succeeds at both. |
| `github_unreachable` | critical | the manager | `github_unreachable` after 10 minutes of refused App authentication or rate-limit waits, `github_recovered` once that clears. |
| `launch_failing` | warning | `host:NAME`, or `pool:NAME` when the failures span hosts | `launch_failing` after 3 failed runner launches in 10 minutes, `launch_recovered` after the next successful launch. A runner removed before it took its job, such as a Kubernetes Pod that could not pull its image, is a failed launch, and the next start of that job is not a successful one. The third failed launch in a row of one job opens the incident even when its attempts span more than 10 minutes. |
| `job_oom` | info | `pool:NAME` | `job_oom` when a local Docker job hits its memory limit. |
| `image_pull_failed` | warning | `host:NAME image:REF` | `image_pull_failed` when the manager cannot pull a missing runner image, `image_pull_recovered` once the image is present. |
| `capacity_saturated` | warning | the manager | `capacity_saturated` after 15 minutes with 90% of usable runner slots in use while jobs wait, `capacity_recovered` once below. |
| `warm_target_unmet` | info | `host:NAME` | `warm_target_unmet` after 10 minutes with fewer idle warm runners than the pool's target allows, `warm_target_met` once reached. |
| `github_rate_low` | warning | the manager | `github_rate_low` while under 10% of a GitHub rate limit remains, `github_rate_recovered` once above. |
| `auth_failures` | warning | `surface:NAME client:ADDRESS` | `auth_failures` when an authentication limiter starts refusing an address. |
| `backup_stale` | warning | the manager | `backup_stale` when the last successful scheduled backup is older than twice the schedule's interval, `backup_fresh` after the next one. |
| `cost_budget` | info | `budget:daily` or `budget:monthly` | `cost_budget` once per UTC day or month when the [runner cost](operations.md#usage-costs) passes `daily_budget` or `monthly_budget`. |
| `job_conclusion` | info | `repo:OWNER/NAME` | `job_conclusion` when GitHub concludes a job as `failure` in a chosen repository. Off until repositories are chosen. |
| `audit` | info | the manager | `audit` after token, role, settings, cost, backup download, channel, alert rule and silence changes. Off by default. |
| `manager_started` | info | the manager | `manager_started` when the manager starts. |
| `rule` | per rule | `rule:ID` and the series scope | `rule_triggered` and `rule_recovered` from [threshold rules](#threshold-rules). |

[Operations](operations.md#send-notifications) explains when each event fires.

A problem updates the open incident of its kind and scope, and its recovery event resolves it. When the problem returns within 10 minutes of being resolved, the same incident reopens, its `occurrences` count goes up, and it is marked as flapping. `job_failed`, `job_oom`, `auth_failures`, `cost_budget`, `job_conclusion`, `audit` and `manager_started` have no recovery event: their incidents resolve after an hour without another occurrence, without a notification. Resolved incidents are kept for 90 days, with their notes.

An operator or administrator can acknowledge an open incident with `POST /api/incidents/{id}/ack` and add notes with `POST /api/incidents/{id}/notes`; both are audited as `incident.ack` and `incident.note`. Acknowledging stops the repeats of that incident, also after it reopens within 10 minutes. Its recovery is still sent.

`GET /api/incidents` lists incidents newest first, filtered by `status`, `severity`, `kind`, `scope` and a time range, and `GET /api/incidents/{id}` adds the notes. Viewers and `fleet:read` tokens can read both; a token gets error codes in place of error text. The panel snapshot carries the number of open incidents, the highest severity and the five most recent, and [metrics](metrics.md) report `runquill_incidents_open{severity}`.

## Alert rules

Every incident kind has a default rule: whether it is reported, its severity, the channels that receive it, its cooldown and, for some kinds, its thresholds. Without saved rules, the defaults follow the table above, `RUNQUILL_NOTIFY_COOLDOWN` and `RUNQUILL_NOTIFY_STALL_AFTER`. `GET /api/alerts/rules` shows the rule in force for every kind and the saved changes; viewers and `fleet:read` tokens can read it. An administrator's session saves changes with `PUT /api/alerts/rules`, audited as `alerts.rules.update`. Saved values win over the environment and are included in queue backups. On the panel, the **Alerts** screen's **Rules** tab shows the rules and lets administrators change them, with a 7-day preview of each threshold rule.

`PUT` replaces every saved change: a kind left out of `defaults` returns to its default rule. Send the `revision` from `GET` to fail with 409 when someone else saved first. A change to one kind looks like this:

```json
{"revision": 3, "defaults": {"capacity_saturated": {"severity": "critical", "channels": [2],
  "cooldown": "1h", "thresholds": {"ratio": 0.95, "for": "10m"}}}, "rules": [], "maintenance": []}
```

| Setting | Values |
| --- | --- |
| `enabled` | `false` stops the kind. Its open incident still resolves, without a message. |
| `severity` | `info`, `warning` or `critical`. |
| `channels` | Channel IDs, `0` for `RUNQUILL_NOTIFY_URL`. Empty sends to every channel whose own filters pass. |
| `cooldown` | `1m` to `168h`. |
| `thresholds` | `after` for `queue_stalled`; `for` for `github_unreachable`, `capacity_saturated` and `warm_target_unmet`; `count` and `window` for `launch_failing`; `ratio` for `capacity_saturated` and `github_rate_low`; `factor` for `backup_stale`; `repositories` for `job_conclusion`. |

### Threshold rules

`rules` in the same document adds up to 50 threshold rules on the [time series](metrics.md) of `GET /api/metrics/catalog`. A rule names a `series`, a `scope` such as `pool:gpu` (empty for the whole manager), an `agg` the series has, an `op` (`>`, `>=`, `<` or `<=`), a `threshold`, how long the condition must hold (`for`, up to `24h`), a `severity`, `channels` and a `cooldown`. One-minute series are checked every minute and five-minute series every five minutes, from the latest point; a missing point starts the duration over.

A rule that holds opens an incident of kind `rule` with scope `rule:ID` and the series scope, titled with the rule's name, and the first point that no longer holds resolves it. Rule IDs are never reused. Changing a rule's series, scope, agg, op or threshold, turning it off, or removing it resolves its open incident without a message.

## Silences and maintenance windows

A silence holds back notifications for an incident `kind`, a `host`, a `pool` and a `repository` until it ends; empty fields match everything. Matching incidents still open, update and resolve, and show `silenced_until`. `GET /api/silences` lists the silences in force for viewers and `fleet:read` tokens, and `GET /api/silences?ended=true` adds those that ended in the last week. Operators and administrators add one with `POST /api/silences` and end it at once with `DELETE /api/silences/{id}`, from a signed-in session, audited as `silence.create` and `silence.delete`. The **Alerts** screen's **Silences** tab does the same on the panel. The request body looks like this:

```json
{"kind": "host_offline", "host": "ssh://builder-2", "duration": "2h", "comment": "Disk replacement"}
```

Give `duration` (`1m` to `720h`) or `ends_at` as an RFC 3339 time, at most 30 days ahead. Up to 100 silences can be in force. Queue backups include the silences in force; ended silences are deleted after a week.

Maintenance windows repeat every week. Administrators save up to 32 in `maintenance` with the alert rules, in the [`warm_schedule` format](workers.md#change-warm-runners-by-time-of-day): `name`, `days` such as `mon-fri`, `from` and `to` as `HH:MM`, a `timezone` such as `Asia/Seoul`, and the same `kind`, `host`, `pool` and `repository` matchers as a silence. A window whose `to` is before its `from` ends the next day, and daylight saving time follows the time zone.

## Channels

Channels are managed by administrators with `GET`, `POST`, `PUT` and `DELETE` on `/api/notify/channels`, audited as `notify.channel.create`, `notify.channel.update` and `notify.channel.delete`. These routes take a signed-in administrator session; API tokens cannot call them. Administrators add, edit, test and remove channels on the panel's **Alerts** screen, under **Channels**. The same request from the browser's developer console on the panel looks like this:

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
- `quiet_hours`: `{"days": "mon-fri", "from": "22:00", "to": "08:00", "timezone": "Asia/Seoul"}` in the `warm_schedule` format. Only critical messages are sent during them; the others are held for the next daily digest, or sent as one batch when the quiet hours end on a channel without a digest.
- `digest`: `{"at": "09:00", "timezone": "Asia/Seoul"}` sends a [daily digest](#daily-digest) at that local time.

When `RUNQUILL_PANEL_URL` is set, messages link to the incident at `RUNQUILL_PANEL_URL/#/incidents/ID`. URLs must use HTTPS, or HTTP to a loopback host. Redirects to another host are refused, and so are 301, 302 and 303 redirects, which would resend the message as a GET without its body. Runquill keeps up to 20 channels.

`POST /api/notify/channels/{id}/test` sends a test message at once, past the channel's filters, and returns the response code and time; it is audited as `notify.channel.test`. For Telegram, `POST /api/notify/telegram/chats` with `{"bot_token": "..."}` or `{"channel": ID}` lists the chats that recently wrote to the bot or added it, to pick a `chat_id`. It calls `getUpdates` once without an offset, so the updates stay with Telegram, and Runquill answers no command.

## Delivery

Each message a channel receives becomes a row in the queue database's outbox, which survives a restart. A channel gets one request at a time. A delivery gets up to three attempts with a 10-second timeout. HTTP 429 is retried after the `Retry-After` header or the `retry_after` value Discord and Telegram put in the body, up to an hour; 5xx responses and network errors are retried after 1 second, then 2 seconds. Other responses fail at once. A channel keeps up to 500 waiting deliveries; beyond that, the oldest of the lowest severity is dropped. On shutdown, the manager waits up to 10 seconds for deliveries due within 5 seconds and leaves the rest for its next start. A delivery interrupted by a crash is sent again after the restart, with the same `X-Runquill-Delivery`.

A panel channel sends at most one message every 30 seconds, also across a manager restart. The first event goes out at once, and the events of the next 30 seconds go out together as one message that lists them; a webhook channel sends them as a [`runquill.batch.v1` document](#batches-and-digests). `RUNQUILL_NOTIFY_URL` still sends one message per event.

A problem that persists is repeated on each channel after its rule's cooldown, `RUNQUILL_NOTIFY_COOLDOWN` (default `30m`) unless changed. A recovery is sent only to channels that received its problem. `GET /api/notify/deliveries` lists the delivery history of the last 30 days, newest first, by `channel`, `incident` and `status`, one status or several such as `failed,dropped`. Messages that quiet hours held and later sent as one batch, and digests, name no incident. The **Alerts** screen shows the history under **Delivery log**. With [metrics](metrics.md), `runquill_notifications_{sent,failed,dropped}_total{channel}` count the results per channel.

### Daily digest

A channel with `digest` receives, at that local time each day, the last day's finished jobs and the share GitHub concluded as successful, the p95 wait, the incidents opened and resolved, the runner cost when [rates](operations.md#usage-costs) are set, the three repositories with the longest p95 wait, and the messages its quiet hours held back. The day runs from the previous digest time on the wall clock, so it lasts 23 or 25 hours when daylight saving time starts or ends. A channel's first digest is the one after its digest is set, and a restart never sends one twice.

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

`data` holds `host`, `repository`, `job`, `job_id`, `reason`, `waiting_seconds`, `threshold_seconds`, `pool`, `subject`, `detail`, `actor`, `unit`, `count` and `rule` when the event has them, and `value` with `limit` for kinds that compare a measurement with a threshold. `title` and `summary` follow the channel's `locale`. A test message has `event` and `kind` set to `test`. The request carries these headers:

| Header | Value |
| --- | --- |
| `X-Runquill-Event` | The event, such as `host_offline` or `host_recovered`. |
| `X-Runquill-Delivery` | A UUID that stays the same across retries. Use it to ignore duplicates. |
| `X-Runquill-Timestamp` | Unix seconds when the request was signed. |
| `X-Runquill-Signature` | `sha256=` and the hex HMAC-SHA256 of the timestamp, a `.` and the raw body, keyed with the signing secret. |

### Batches and digests

Events sent together are one `runquill.batch.v1` document with `X-Runquill-Event: batch`. Each item of `events` is a `runquill.event.v1` document with its own `delivery`:

```json
{"schema": "runquill.batch.v1", "delivery": "…", "event": "batch", "severity": "critical", "resolved": false,
 "title": "3 notifications", "occurred_at": "2026-12-01T09:30:00Z", "events": [{"schema": "runquill.event.v1", "…": "…"}]}
```

A daily digest is a `runquill.event.v1` document with `event` and `kind` set to `digest`, a `digest` object (`from`, `to`, `timezone`, `jobs`, `success_rate`, `wait_p95_seconds`, `incidents_opened`, `incidents_resolved`, `cost`, `currency`, `slow_repositories`, `held`), and the held messages in `held`.

### Verify the signature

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

`RUNQUILL_NOTIFY_URL` keeps working as before: it posts the payload [Operations](operations.md#send-notifications) describes, in English, in the `RUNQUILL_NOTIFY_FORMAT` format. The channel API lists it as read-only channel `0` of kind `env`; change it through the environment. `RUNQUILL_NOTIFY_COOLDOWN` and `RUNQUILL_NOTIFY_STALL_AFTER` apply to every channel until [alert rules](#alert-rules) saved in the panel change them. Alert rules, silences and maintenance windows apply to it too; batching, quiet hours and digests do not.
