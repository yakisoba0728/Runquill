# 알림과 인시던트

[Runquill README](../README.ko.md) · [English](notifications.md)

Runquill은 운영 중 생긴 문제를 인시던트로 기록하고 알림 채널로 보냅니다. 채널은 `RUNQUILL_NOTIFY_URL`과, 관리자가 [패널 API](../api/openapi.yaml)로 추가한 Slack, Discord, Telegram, 서명 웹훅 채널입니다. 채널이 하나도 없어도 인시던트는 기록합니다.

## 이벤트와 인시던트

| 인시던트 종류 | 심각도 | 범위 | 이벤트 |
| --- | --- | --- | --- |
| `queue_stalled` | warning | 매니저 전체 | 러너 없이 대기 중인 가장 오래된 작업이 `RUNQUILL_NOTIFY_STALL_AFTER`(기본 `10m`)보다 오래 기다리는 동안 `queue_stalled`, 대기 시간이 기준 아래로 내려가면 `queue_recovered` |
| `host_offline` | critical | `host:이름` | Docker 호스트, 아웃바운드 워커, Kubernetes 백엔드의 상태를 조회하지 못하는 동안 `host_offline`, 다시 조회되면 `host_recovered` |
| `job_failed` | warning | `repo:소유자/이름` | Runquill이 작업을 실패로 기록할 때 `job_failed`. 패널에서 취소한 작업은 알리지 않습니다. |
| `backup_failed` | critical | 매니저 전체 | [예약 백업](backups.ko.md)이나 S3 업로드가 실패하면 `backup_failed`, 이후 실행에서 둘 다 성공하면 `backup_recovered` |
| `github_unreachable` | critical | 매니저 전체 | App 인증 거부나 사용량 제한 대기가 10분 동안 계속되면 `github_unreachable`, 풀리면 `github_recovered` |

각 이벤트가 언제 생기는지는 [운영](operations.ko.md#알림-보내기)에 있습니다.

문제가 생기면 같은 종류와 범위의 열린 인시던트를 갱신하고, 복구 이벤트가 오면 인시던트를 닫습니다. 닫힌 지 10분 안에 같은 문제가 다시 생기면 같은 인시던트를 다시 열고, `occurrences`를 늘리고, 흔들림(flapping)으로 표시합니다. `job_failed`에는 복구 이벤트가 없습니다. 그 저장소에서 한 시간 동안 다른 실패가 없으면 알림 없이 인시던트를 닫습니다. 닫힌 인시던트는 메모와 함께 90일 동안 보관합니다.

운영자나 관리자는 `POST /api/incidents/{id}/ack`로 열린 인시던트를 확인(ack)하고, `POST /api/incidents/{id}/notes`로 메모를 남길 수 있습니다. 각각 `incident.ack`, `incident.note`로 감사 기록에 남습니다. 확인하면 그 인시던트의 반복 알림이 멈추며, 10분 안에 다시 열려도 마찬가지입니다. 복구 알림은 보냅니다.

`GET /api/incidents`는 인시던트를 최신순으로 보여 주며 `status`, `severity`, `kind`, `scope`, 기간으로 거를 수 있습니다. `GET /api/incidents/{id}`는 메모까지 보여 줍니다. 뷰어와 `fleet:read` 토큰이 둘 다 읽을 수 있으며, 토큰에는 오류 문구 대신 오류 코드가 갑니다. 패널 스냅숏에는 열린 인시던트 수, 가장 높은 심각도, 최근 5건이 담기고, [메트릭](metrics.ko.md)은 `runquill_incidents_open{severity}`를 보고합니다.

## 채널

관리자는 `/api/notify/channels`에 `GET`, `POST`, `PUT`, `DELETE`를 보내 채널을 관리합니다. 감사 기록은 `notify.channel.create`, `notify.channel.update`, `notify.channel.delete`입니다. 이 경로는 로그인한 관리자 세션만 받으며 API 토큰으로는 부를 수 없습니다. 패널에 알림 화면이 생기기 전까지는 패널을 연 브라우저의 개발자 콘솔에서 부릅니다. 예를 들면 다음과 같습니다.

```js
await fetch("/api/notify/channels", {method: "POST", headers: {"Content-Type": "application/json"},
  body: JSON.stringify({name: "Ops", kind: "slack", locale: "ko", min_severity: "warning",
    webhook_url: "https://hooks.slack.com/services/..."})}).then((r) => r.json())
```

| 종류 | 비밀 | 설정 | 메시지 |
| --- | --- | --- | --- |
| `slack` | `webhook_url`: Incoming Webhook URL | `format`: `blocks`(기본) 또는 `text` | Block Kit 머리글, 필드, 링크 버튼과 `text` 대체 문구. `text`는 문구만 보냅니다. |
| `discord` | `webhook_url`: 채널 웹훅 URL | `thread_id`, `mention_role` | `?wait=true`로 올리는 임베드. 멘션은 모두 끄고, `mention_role`만 critical 문제가 시작될 때 멘션합니다. |
| `telegram` | BotFather가 준 `bot_token` | `chat_id`(`-1001234567890`이나 `@channel` 형식), 포럼 토픽이면 `message_thread_id` | HTML 서식을 쓰고 링크 미리보기를 끈 `sendMessage` |
| `webhook` | `signing_secret`(비우면 생성), `headers`(추가 헤더 10개까지) | `url` | [서명한 `runquill.event.v1` 이벤트](#서명-웹훅) |

모든 채널에는 다음 설정도 있습니다.

- `locale`: 메시지 언어. `en`(기본) 또는 `ko`
- `detail`: `full`(기본) 또는 `codes`. `codes`는 API 토큰이 받는 것처럼 오류 문구를 `host_unreachable` 같은 오류 코드로 바꿉니다.
- `min_severity`: `info`(기본), `warning`, `critical`
- `kinds`: 보낼 인시던트 종류. 비우면 모두 보냅니다.
- `enabled`: `false`면 채널을 남겨 두고 보내지 않습니다.

`RUNQUILL_PANEL_URL`을 설정하면 메시지에 `RUNQUILL_PANEL_URL/#/incidents/ID` 인시던트 링크를 넣습니다. URL은 HTTPS여야 하며 HTTP는 루프백 호스트에만 허용합니다. 다른 호스트로의 리다이렉트와, 메시지를 본문 없는 GET으로 다시 보내게 되는 301, 302, 303 리다이렉트는 따르지 않습니다. 채널은 20개까지 둘 수 있습니다.

`POST /api/notify/channels/{id}/test`는 채널의 필터와 상관없이 시험 메시지를 바로 보내고 응답 코드와 걸린 시간을 돌려줍니다. 감사 기록은 `notify.channel.test`입니다. Telegram은 `POST /api/notify/telegram/chats`에 `{"bot_token": "..."}`이나 `{"channel": ID}`를 보내면 최근 봇에 글을 쓰거나 봇을 추가한 채팅을 보여 주므로 `chat_id`를 고를 수 있습니다. `getUpdates`를 오프셋 없이 한 번만 불러 업데이트를 Telegram에 그대로 두며, Runquill은 어떤 명령에도 답하지 않습니다.

## 전송

채널이 받을 메시지는 대기열 데이터베이스의 발송함(outbox)에 한 줄씩 남으므로 재시작해도 사라지지 않습니다. 채널마다 요청은 한 번에 하나씩 보냅니다. 한 메시지는 요청당 10초 제한으로 최대 세 번 시도합니다. HTTP 429는 `Retry-After` 헤더나 Discord와 Telegram이 본문에 넣는 `retry_after`만큼(최대 한 시간) 기다린 뒤 다시 보내고, 5xx 응답과 네트워크 오류는 1초, 2초 뒤에 다시 보냅니다. 다른 응답은 바로 실패로 처리합니다. 채널마다 대기 중인 메시지는 500개까지 두며, 넘치면 가장 낮은 심각도 중 가장 오래된 것부터 버립니다. 매니저가 종료될 때는 5초 안에 보낼 차례가 오는 메시지를 최대 10초 기다리고, 나머지는 다음 시작 때 보냅니다. 비정상 종료로 끊긴 전송은 재시작 후 같은 `X-Runquill-Delivery`로 다시 보냅니다.

문제가 계속되면 채널마다 `RUNQUILL_NOTIFY_COOLDOWN`(기본 `30m`)이 지난 뒤 다시 알립니다. 복구 알림은 그 문제를 받은 채널에만 보냅니다. `GET /api/notify/deliveries`는 최근 30일의 전송 기록을 최신순으로 보여 주며 `channel`과 `status`로 거를 수 있습니다. [메트릭](metrics.ko.md)을 켜면 `runquill_notifications_{sent,failed,dropped}_total{channel}`이 채널별 결과를 셉니다.

## 비밀

웹훅 URL, 봇 토큰, 서명 비밀, 추가 헤더 값은 비밀입니다. API는 비밀을 받기만 하고 돌려주지 않습니다. 채널에는 각 비밀이 설정되었는지와, 충분히 긴 값이면 마지막 네 글자만 보입니다. `PUT`에서 비밀을 비우면 저장된 값을 그대로 둡니다. Runquill은 비밀을 로그, 오류, 감사 기록에 남기지 않습니다.

비밀은 채널 설정과 따로 저장합니다. [봉인한 백업](backups.ko.md)에는 들어가고, 봉인하지 않은 백업에서는 빠집니다. 전송 기록은 백업하지 않으므로 복원해도 지난 알림을 다시 보내지 않습니다. 봉인하지 않은 백업을 복원하면 각 채널에 `needs_secret`이 표시되고, `PUT /api/notify/channels/{id}`로 비밀을 다시 입력할 때까지 보내지 않습니다.

## 서명 웹훅

`webhook` 채널은 다음과 같은 JSON을 보냅니다.

```json
{
  "schema": "runquill.event.v1",
  "delivery": "6f1c2a52-0b9e-4c55-9d1e-8a3f5f0c7b11",
  "event": "host_offline",
  "kind": "host_offline",
  "severity": "critical",
  "resolved": false,
  "scope": "host:builder-1",
  "title": "호스트 오프라인: builder-1",
  "summary": "이 호스트의 러너 목록을 읽지 못했습니다. 다시 응답할 때까지 러너 슬롯을 그대로 잡아 둡니다.",
  "occurred_at": "2026-12-01T09:30:00Z",
  "url": "https://runquill.example.com/#/incidents/7",
  "incident": {"id": 7, "occurrences": 2, "flapping": true, "opened_at": "2026-12-01T09:27:00Z"},
  "data": {"host": "builder-1"}
}
```

`data`에는 이벤트에 있는 값만 `host`, `repository`, `job`, `job_id`, `reason`, `waiting_seconds`, `threshold_seconds`로 들어갑니다. `title`과 `summary`는 채널의 `locale`을 따릅니다. 시험 메시지는 `event`와 `kind`가 `test`입니다. 요청에는 다음 헤더가 붙습니다.

| 헤더 | 값 |
| --- | --- |
| `X-Runquill-Event` | `host_offline`, `host_recovered` 같은 이벤트 |
| `X-Runquill-Delivery` | 재시도해도 바뀌지 않는 UUID. 중복을 거를 때 씁니다. |
| `X-Runquill-Timestamp` | 서명한 시각(Unix 초) |
| `X-Runquill-Signature` | `sha256=` 뒤에 서명 비밀을 키로 한, 타임스탬프와 `.`과 원본 본문의 HMAC-SHA256 16진수 |

본문을 파싱하기 전에 원본 본문으로 서명을 확인하고, 상수 시간으로 비교하고, 5분보다 차이 나는 타임스탬프는 거부하세요.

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

Node.js(`req.headers`처럼 `headers`의 이름이 소문자일 때):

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

`RUNQUILL_NOTIFY_URL`은 이전과 같이 동작합니다. [운영](operations.ko.md#알림-보내기)에 나온 페이로드를 영어로, `RUNQUILL_NOTIFY_FORMAT` 형식으로 보냅니다. 채널 API에는 종류 `env`인 읽기 전용 채널 `0`으로 나오며, 바꾸려면 환경 변수를 고칩니다. `RUNQUILL_NOTIFY_COOLDOWN`과 `RUNQUILL_NOTIFY_STALL_AFTER`는 모든 채널에 적용됩니다.
