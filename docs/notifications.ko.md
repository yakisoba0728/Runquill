# 알림과 인시던트

[Runquill README](../README.ko.md) · [English](notifications.md)

Runquill은 운영 중 생긴 문제를 인시던트로 기록하고 알림 채널로 보냅니다. 채널은 `RUNQUILL_NOTIFY_URL`과, 관리자가 패널의 [**알림** 화면](panel.ko.md#화면-이동)이나 [패널 API](../api/openapi.yaml)로 추가한 Slack, Discord, Telegram, 서명 웹훅 채널입니다. 채널이 하나도 없어도 인시던트는 기록합니다.

## 이벤트와 인시던트

| 인시던트 종류 | 심각도 | 범위 | 이벤트 |
| --- | --- | --- | --- |
| `queue_stalled` | warning | 매니저 전체 | 러너 없이 대기 중인 가장 오래된 작업이 `RUNQUILL_NOTIFY_STALL_AFTER`(기본 `10m`)보다 오래 기다리는 동안 `queue_stalled`, 대기 시간이 기준 아래로 내려가면 `queue_recovered` |
| `host_offline` | critical | `host:이름` | Docker 호스트, 아웃바운드 워커, Kubernetes 백엔드의 상태를 조회하지 못하는 동안 `host_offline`, 다시 조회되면 `host_recovered` |
| `job_failed` | warning | `repo:소유자/이름` | Runquill이 작업을 실패로 기록할 때 `job_failed`. 패널에서 취소한 작업은 알리지 않습니다. |
| `backup_failed` | critical | 매니저 전체 | [예약 백업](backups.ko.md)이나 S3 업로드가 실패하면 `backup_failed`, 이후 실행에서 둘 다 성공하면 `backup_recovered` |
| `github_unreachable` | critical | 매니저 전체 | App 인증 거부나 사용량 제한 대기가 10분 동안 계속되면 `github_unreachable`, 풀리면 `github_recovered` |
| `launch_failing` | warning | `host:이름`, 실패가 여러 호스트에 걸치면 `pool:이름` | 10분 안에 러너 시작이 3번 실패하면 `launch_failing`, 다음 시작이 성공하면 `launch_recovered`. 이미지를 받지 못한 Kubernetes Pod처럼 작업을 맡기 전에 제거된 러너도 실패한 시작이며, 그 작업을 다시 시작한 것은 성공으로 치지 않습니다. 한 작업의 시작이 연달아 3번 실패하면 시도 사이가 10분을 넘어도 알립니다. |
| `job_oom` | info | `pool:이름` | 로컬 Docker 작업이 메모리 한도에 걸리면 `job_oom` |
| `image_pull_failed` | warning | `host:이름 image:참조` | 없는 러너 이미지를 받지 못하면 `image_pull_failed`, 이미지가 준비되면 `image_pull_recovered` |
| `capacity_saturated` | warning | 매니저 전체 | 작업이 기다리는 동안 쓸 수 있는 러너 슬롯의 90%를 15분 동안 쓰면 `capacity_saturated`, 내려가면 `capacity_recovered` |
| `warm_target_unmet` | info | `host:이름` | 유휴 웜 러너가 풀 목표보다 적은 상태가 10분 계속되면 `warm_target_unmet`, 채워지면 `warm_target_met` |
| `github_rate_low` | warning | 매니저 전체 | GitHub 사용량 한도가 10% 미만 남으면 `github_rate_low`, 다시 넘으면 `github_rate_recovered` |
| `auth_failures` | warning | `surface:이름 client:주소` | 인증 제한기가 한 주소를 거부하기 시작하면 `auth_failures` |
| `backup_stale` | warning | 매니저 전체 | 마지막으로 성공한 예약 백업이 예약 주기의 두 배보다 오래되면 `backup_stale`, 다음 백업이 성공하면 `backup_fresh` |
| `cost_budget` | info | `budget:daily` 또는 `budget:monthly` | [러너 비용](operations.ko.md#사용량-비용)이 `daily_budget`이나 `monthly_budget`을 넘으면 UTC 기준 하루나 한 달에 한 번 `cost_budget` |
| `job_conclusion` | info | `repo:소유자/이름` | 고른 저장소에서 GitHub가 작업을 `failure`로 끝내면 `job_conclusion`. 저장소를 고르기 전에는 꺼져 있습니다. |
| `audit` | info | 매니저 전체 | 토큰, 역할, 설정, 비용, 백업 내려받기, 채널, 알림 규칙, 무음을 바꾸면 `audit`. 기본으로 꺼져 있습니다. |
| `manager_started` | info | 매니저 전체 | 매니저가 시작하면 `manager_started` |
| `rule` | 규칙마다 다름 | `rule:ID`와 시계열 범위 | [임계값 규칙](#임계값-규칙)의 `rule_triggered`, `rule_recovered` |

각 이벤트가 언제 생기는지는 [운영](operations.ko.md#알림-보내기)에 있습니다.

문제가 생기면 같은 종류와 범위의 열린 인시던트를 갱신하고, 복구 이벤트가 오면 인시던트를 닫습니다. 닫힌 지 10분 안에 같은 문제가 다시 생기면 같은 인시던트를 다시 열고, `occurrences`를 늘리고, 흔들림(flapping)으로 표시합니다. `job_failed`, `job_oom`, `auth_failures`, `cost_budget`, `job_conclusion`, `audit`, `manager_started`에는 복구 이벤트가 없습니다. 한 시간 동안 다시 생기지 않으면 알림 없이 인시던트를 닫습니다. 닫힌 인시던트는 메모와 함께 90일 동안 보관합니다.

운영자나 관리자는 `POST /api/incidents/{id}/ack`로 열린 인시던트를 확인(ack)하고, `POST /api/incidents/{id}/notes`로 메모를 남길 수 있습니다. 각각 `incident.ack`, `incident.note`로 감사 기록에 남습니다. 확인하면 그 인시던트의 반복 알림이 멈추며, 10분 안에 다시 열려도 마찬가지입니다. 복구 알림은 보냅니다.

`GET /api/incidents`는 인시던트를 최신순으로 보여 주며 `status`, `severity`, `kind`, `scope`, 기간으로 거를 수 있습니다. `GET /api/incidents/{id}`는 메모까지 보여 줍니다. 뷰어와 `fleet:read` 토큰이 둘 다 읽을 수 있으며, 토큰에는 오류 문구 대신 오류 코드가 갑니다. 패널 스냅숏에는 열린 인시던트 수, 가장 높은 심각도, 최근 5건이 담기고, [메트릭](metrics.ko.md)은 `runquill_incidents_open{severity}`를 보고합니다.

## 알림 규칙

인시던트 종류마다 기본 규칙이 있습니다. 보고 여부, 심각도, 받을 채널, 재알림 간격(cooldown), 그리고 일부 종류의 임계값입니다. 저장한 규칙이 없으면 위 표와 `RUNQUILL_NOTIFY_COOLDOWN`, `RUNQUILL_NOTIFY_STALL_AFTER`를 따릅니다. `GET /api/alerts/rules`는 종류마다 지금 적용되는 규칙과 저장한 변경을 보여 주며, 뷰어와 `fleet:read` 토큰이 읽을 수 있습니다. 관리자 세션은 `PUT /api/alerts/rules`로 변경을 저장하며 감사 기록은 `alerts.rules.update`입니다. 저장한 값은 환경 변수보다 우선하고 대기열 백업에 들어갑니다. 패널에서는 **알림** 화면의 **규칙** 탭에서 규칙을 보고, 관리자가 바꿀 수 있습니다. 임계값 규칙은 지난 7일로 미리 볼 수 있습니다.

`PUT`은 저장한 변경 전체를 바꿉니다. `defaults`에서 빠진 종류는 기본 규칙으로 돌아갑니다. `GET`에서 받은 `revision`을 보내면 다른 사람이 먼저 저장했을 때 409로 실패합니다. 한 종류를 바꾸는 예는 다음과 같습니다.

```json
{"revision": 3, "defaults": {"capacity_saturated": {"severity": "critical", "channels": [2],
  "cooldown": "1h", "thresholds": {"ratio": 0.95, "for": "10m"}}}, "rules": [], "maintenance": []}
```

| 설정 | 값 |
| --- | --- |
| `enabled` | `false`면 그 종류를 보고하지 않습니다. 열린 인시던트는 알림 없이 닫힙니다. |
| `severity` | `info`, `warning`, `critical` |
| `channels` | 채널 ID. `RUNQUILL_NOTIFY_URL`은 `0`입니다. 비우면 채널 자체 필터를 통과하는 모든 채널로 보냅니다. |
| `cooldown` | `1m`부터 `168h`까지 |
| `thresholds` | `queue_stalled`는 `after`, `github_unreachable`·`capacity_saturated`·`warm_target_unmet`는 `for`, `launch_failing`은 `count`와 `window`, `capacity_saturated`·`github_rate_low`는 `ratio`, `backup_stale`은 `factor`, `job_conclusion`은 `repositories` |

### 임계값 규칙

같은 문서의 `rules`에 `GET /api/metrics/catalog`의 [시계열](metrics.ko.md)에 대한 임계값 규칙을 50개까지 둘 수 있습니다. 규칙에는 `series`, `pool:gpu` 같은 `scope`(비우면 매니저 전체), 그 시계열이 가진 `agg`, `op`(`>`, `>=`, `<`, `<=`), `threshold`, 조건이 이어져야 하는 시간 `for`(최대 `24h`), `severity`, `channels`, `cooldown`을 적습니다. 1분 시계열은 1분마다, 5분 시계열은 5분마다 최신 점으로 확인하며, 점이 빠지면 시간을 처음부터 다시 셉니다.

조건이 이어지면 종류 `rule`, 범위 `rule:ID`와 시계열 범위, 제목이 규칙 이름인 인시던트를 열고, 조건을 벗어난 첫 점에서 닫습니다. 규칙 ID는 다시 쓰지 않습니다. 규칙의 시계열, 범위, agg, op, 임계값을 바꾸거나 끄거나 지우면 열린 인시던트를 알림 없이 닫습니다.

## 무음과 점검 창

무음(silence)은 끝날 때까지 인시던트 `kind`, `host`, `pool`, `repository`에 맞는 알림을 보내지 않습니다. 빈 필드는 모두와 맞습니다. 맞는 인시던트도 그대로 열리고 갱신되고 닫히며, `silenced_until`이 표시됩니다. `GET /api/silences`는 적용 중인 무음을 보여 주며 뷰어와 `fleet:read` 토큰이 읽을 수 있습니다. `GET /api/silences?ended=true`는 지난 일주일 안에 끝난 무음도 함께 보여 줍니다. 운영자와 관리자는 로그인한 세션에서 `POST /api/silences`로 무음을 추가하고 `DELETE /api/silences/{id}`로 바로 끝냅니다. 감사 기록은 `silence.create`, `silence.delete`입니다. 패널에서는 **알림** 화면의 **무음** 탭에서 같은 일을 합니다. 요청 본문은 다음과 같습니다.

```json
{"kind": "host_offline", "host": "ssh://builder-2", "duration": "2h", "comment": "디스크 교체"}
```

`duration`(`1m`부터 `720h`까지)이나 RFC 3339 시각인 `ends_at`을 주며, 30일 안에 끝나야 합니다. 적용 중인 무음은 100개까지입니다. 대기열 백업에는 적용 중인 무음만 들어가고, 끝난 무음은 일주일 뒤 지웁니다.

점검 창(maintenance window)은 매주 반복합니다. 관리자는 알림 규칙과 함께 `maintenance`에 32개까지 저장합니다. 형식은 [`warm_schedule`](workers.ko.md#시간대별로-웜-러너-수-바꾸기)과 같아서 `name`, `mon-fri` 같은 `days`, `HH:MM` 형식의 `from`과 `to`, `Asia/Seoul` 같은 `timezone`, 그리고 무음과 같은 `kind`, `host`, `pool`, `repository` 조건을 적습니다. `to`가 `from`보다 이르면 다음 날 끝나며, 일광 절약 시간은 시간대를 따릅니다.

## 채널

관리자는 `/api/notify/channels`에 `GET`, `POST`, `PUT`, `DELETE`를 보내 채널을 관리합니다. 감사 기록은 `notify.channel.create`, `notify.channel.update`, `notify.channel.delete`입니다. 이 경로는 로그인한 관리자 세션만 받으며 API 토큰으로는 부를 수 없습니다. 관리자는 패널의 **알림** 화면 **채널** 탭에서 채널을 추가, 편집, 시험 발송, 삭제합니다. 패널을 연 브라우저의 개발자 콘솔에서 같은 요청을 보내면 다음과 같습니다.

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
- `quiet_hours`: `warm_schedule` 형식의 `{"days": "mon-fri", "from": "22:00", "to": "08:00", "timezone": "Asia/Seoul"}`. 이 시간에는 critical만 보내고, 나머지는 다음 일간 요약에 넣습니다. 일간 요약이 없는 채널은 조용한 시간이 끝날 때 한 묶음으로 보냅니다.
- `digest`: `{"at": "09:00", "timezone": "Asia/Seoul"}`이면 그 현지 시각에 [일간 요약](#일간-요약)을 보냅니다.

`RUNQUILL_PANEL_URL`을 설정하면 메시지에 `RUNQUILL_PANEL_URL/#/incidents/ID` 인시던트 링크를 넣습니다. URL은 HTTPS여야 하며 HTTP는 루프백 호스트에만 허용합니다. 다른 호스트로의 리다이렉트와, 메시지를 본문 없는 GET으로 다시 보내게 되는 301, 302, 303 리다이렉트는 따르지 않습니다. 채널은 20개까지 둘 수 있습니다.

`POST /api/notify/channels/{id}/test`는 채널의 필터와 상관없이 시험 메시지를 바로 보내고 응답 코드와 걸린 시간을 돌려줍니다. 감사 기록은 `notify.channel.test`입니다. Telegram은 `POST /api/notify/telegram/chats`에 `{"bot_token": "..."}`이나 `{"channel": ID}`를 보내면 최근 봇에 글을 쓰거나 봇을 추가한 채팅을 보여 주므로 `chat_id`를 고를 수 있습니다. `getUpdates`를 오프셋 없이 한 번만 불러 업데이트를 Telegram에 그대로 두며, Runquill은 어떤 명령에도 답하지 않습니다.

## 전송

채널이 받을 메시지는 대기열 데이터베이스의 발송함(outbox)에 한 줄씩 남으므로 재시작해도 사라지지 않습니다. 채널마다 요청은 한 번에 하나씩 보냅니다. 한 메시지는 요청당 10초 제한으로 최대 세 번 시도합니다. HTTP 429는 `Retry-After` 헤더나 Discord와 Telegram이 본문에 넣는 `retry_after`만큼(최대 한 시간) 기다린 뒤 다시 보내고, 5xx 응답과 네트워크 오류는 1초, 2초 뒤에 다시 보냅니다. 다른 응답은 바로 실패로 처리합니다. 채널마다 대기 중인 메시지는 500개까지 두며, 넘치면 가장 낮은 심각도 중 가장 오래된 것부터 버립니다. 매니저가 종료될 때는 5초 안에 보낼 차례가 오는 메시지를 최대 10초 기다리고, 나머지는 다음 시작 때 보냅니다. 비정상 종료로 끊긴 전송은 재시작 후 같은 `X-Runquill-Delivery`로 다시 보냅니다.

패널 채널은 매니저를 재시작해도 30초에 메시지를 한 번까지만 보냅니다. 첫 이벤트는 바로 보내고, 이어지는 30초 동안의 이벤트는 모아서 목록 하나로 보냅니다. 웹훅 채널은 [`runquill.batch.v1` 문서](#묶음과-일간-요약)로 보냅니다. `RUNQUILL_NOTIFY_URL`은 지금처럼 이벤트마다 하나씩 보냅니다.

문제가 계속되면 채널마다 규칙의 재알림 간격이 지난 뒤 다시 알립니다. 바꾸지 않았으면 `RUNQUILL_NOTIFY_COOLDOWN`(기본 `30m`)입니다. 복구 알림은 그 문제를 받은 채널에만 보냅니다. `GET /api/notify/deliveries`는 최근 30일의 전송 기록을 최신순으로 보여 주며 `channel`, `incident`, `status`로 거를 수 있습니다. `status`에는 상태 하나나 `failed,dropped`처럼 여러 상태를 줄 수 있습니다. 조용한 시간에 보류했다가 한 묶음으로 보낸 메시지와 일간 요약은 인시던트에 연결되지 않습니다. 패널에서는 **알림** 화면의 **전달 기록** 탭에서 봅니다. [메트릭](metrics.ko.md)을 켜면 `runquill_notifications_{sent,failed,dropped}_total{channel}`이 채널별 결과를 셉니다.

### 일간 요약

`digest`를 둔 채널은 매일 그 현지 시각에 지난 하루 동안 끝난 작업 수와 GitHub가 성공으로 끝낸 비율, 대기 p95, 열리고 닫힌 인시던트 수, [단가](operations.ko.md#사용량-비용)를 설정했으면 러너 비용, 대기 p95가 가장 긴 저장소 세 곳, 조용한 시간에 보류한 알림을 받습니다. 하루는 벽시계 기준 이전 요약 시각부터이므로 일광 절약 시간이 시작하거나 끝나는 날에는 23시간이나 25시간입니다. 첫 요약은 `digest`를 설정한 뒤의 요약 시각에 보내며, 재시작해도 두 번 보내지 않습니다.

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

`data`에는 이벤트에 있는 값만 `host`, `repository`, `job`, `job_id`, `reason`, `waiting_seconds`, `threshold_seconds`, `pool`, `subject`, `detail`, `actor`, `unit`, `count`, `rule`로 들어가며, 측정값을 임계값과 비교하는 종류는 `value`와 `limit`도 넣습니다. `title`과 `summary`는 채널의 `locale`을 따릅니다. 시험 메시지는 `event`와 `kind`가 `test`입니다. 요청에는 다음 헤더가 붙습니다.

| 헤더 | 값 |
| --- | --- |
| `X-Runquill-Event` | `host_offline`, `host_recovered` 같은 이벤트 |
| `X-Runquill-Delivery` | 재시도해도 바뀌지 않는 UUID. 중복을 거를 때 씁니다. |
| `X-Runquill-Timestamp` | 서명한 시각(Unix 초) |
| `X-Runquill-Signature` | `sha256=` 뒤에 서명 비밀을 키로 한, 타임스탬프와 `.`과 원본 본문의 HMAC-SHA256 16진수 |

### 묶음과 일간 요약

함께 보내는 이벤트는 `X-Runquill-Event: batch`인 `runquill.batch.v1` 문서 하나로 갑니다. `events`의 각 항목은 자기 `delivery`를 가진 `runquill.event.v1` 문서입니다.

```json
{"schema": "runquill.batch.v1", "delivery": "…", "event": "batch", "severity": "critical", "resolved": false,
 "title": "알림 3건", "occurred_at": "2026-12-01T09:30:00Z", "events": [{"schema": "runquill.event.v1", "…": "…"}]}
```

일간 요약은 `event`와 `kind`가 `digest`인 `runquill.event.v1` 문서이며, `digest` 객체(`from`, `to`, `timezone`, `jobs`, `success_rate`, `wait_p95_seconds`, `incidents_opened`, `incidents_resolved`, `cost`, `currency`, `slow_repositories`, `held`)와 보류한 알림을 담은 `held`가 붙습니다.

### 서명 확인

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

`RUNQUILL_NOTIFY_URL`은 이전과 같이 동작합니다. [운영](operations.ko.md#알림-보내기)에 나온 페이로드를 영어로, `RUNQUILL_NOTIFY_FORMAT` 형식으로 보냅니다. 채널 API에는 종류 `env`인 읽기 전용 채널 `0`으로 나오며, 바꾸려면 환경 변수를 고칩니다. `RUNQUILL_NOTIFY_COOLDOWN`과 `RUNQUILL_NOTIFY_STALL_AFTER`는 패널에서 저장한 [알림 규칙](#알림-규칙)이 바꾸기 전까지 모든 채널에 적용됩니다. 알림 규칙, 무음, 점검 창은 이 채널에도 적용되지만 묶음, 조용한 시간, 일간 요약은 적용되지 않습니다.
