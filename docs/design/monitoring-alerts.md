# 모니터링과 알림 설계

상태: 기획 초안(2026-12-14). 전체 계획은 [console.md](console.md), 화면은 [panel-v3.md](panel-v3.md)에 있습니다. 이 문서에서 `app/`은 `internal/app/`입니다.

## 1. 지금 있는 것

| 영역 | 현재 | 위치 |
| --- | --- | --- |
| 알림 | `RUNQUILL_NOTIFY_URL` 하나, 형식 `slack`·`text`. 메모리 큐 64개, 시도 3번, 쿨다운 `RUNQUILL_NOTIFY_COOLDOWN`. | `app/notify.go` |
| 알림 이벤트 | `queue_stalled`/`recovered`, `host_offline`/`recovered`, `job_failed`, `backup_failed`/`recovered`, `github_unreachable`/`recovered` | `app/notify.go`, `app/scheduler.go`(`s.alerts.observe`) |
| Prometheus | 대기열, 슬롯, 러너, 오프라인 호스트, 신선도, 백업 시각, 작업 단계 히스토그램, 작업 결과, 알림 카운터 | `app/metrics.go`, [metrics.md](../metrics.md) |
| 패널 | 스냅샷의 현재 값, 사용량 일별 집계(`usage_daily`), 서버 자원, 탄력 한도 결정 기록 | `app/panel*.go`, `app/usage.go` |
| 작업 기록 | 7일 동안 작업 행과 단계별 시간(`timing`)을 보관 | `app/queue.go` |

빠진 것은 네 가지입니다.

- 시간축 데이터가 없습니다.
- 문제가 열리고 닫힌 기록(인시던트)이 없습니다.
- 채널을 여러 개 두거나 라우팅할 수 없습니다. 패널에서 설정할 수도 없습니다.
- 테스트 전송과 전달 기록이 없습니다.

## 2. 시계열

### 2.1 수집

- 샘플러는 매니저 안의 고루틴 하나입니다. 60초마다 스케줄러가 이미 만든 함대 상태(`fleetMetrics.capture`와 같은 입력)를 읽어 점을 기록합니다. 따로 조회를 하지 않습니다.
- 그 1분의 점들은 트랜잭션 하나로 씁니다. SQLite 연결이 하나뿐이어서입니다.
- 지연 시간 분포(대기, 등록, 실행)는 롤업할 때 계산합니다. 그 구간에 끝난 작업 행의 `timing`으로 정확한 p50과 p95를 냅니다. 1분 해상도에는 두지 않습니다.
- 매니저가 멈췄던 구간은 비워 둡니다. 차트는 끊긴 선으로 보여 줍니다.

### 2.2 시리즈

| 이름 | 단위 | 범위 | 원천 | 집계 |
| --- | --- | --- | --- | --- |
| `queue.ready`, `queue.retry` | 작업 | 함대, 풀 | 스냅샷 | 평균·최대 |
| `queue.oldest_wait` | 초 | 함대, 풀 | 스냅샷 | 최대 |
| `runners.running`, `runners.warm_idle` | 러너 | 함대, 풀, 호스트 | 스냅샷 | 평균·최대 |
| `slots.used`, `slots.limit`, `slots.reserved` | 슬롯 | 함대, 호스트 | 스냅샷 | 평균·최대 |
| `hosts.offline` | 호스트 | 함대 | 스냅샷 | 최대 |
| `host.cpu_reserved`, `host.memory_reserved` | 비율 | 호스트 | 서버 자원 | 평균·최대 |
| `jobs.finished` | 작업 | 함대, 풀, 저장소 상위 20개 | 작업 행 | 합, 결과별(성공·실패·취소·만료) |
| `latency.scheduler_wait`, `latency.github_assign`, `latency.execution` | 초 | 함대, 풀 | 작업 행 `timing` | p50, p95 (5분·1시간만) |
| `github.rate_remaining` | 비율 | 함대 | GitHub 응답 헤더 | 최소 |
| `freshness.webhook`, `freshness.poll` | 초 | 함대 | 마지막 수신 시각 | 최대 |
| `notify.sent`, `notify.failed` | 건 | 채널 | 전달 기록 | 합 |
| `incidents.open` | 건 | 함대 | 인시던트 | 최대 |

시리즈 하나는 이름과 범위의 쌍으로 정해집니다. 예를 들어 `queue.ready{pool=gpu}`입니다. 범위 라벨은 호스트, 풀, 저장소처럼 스냅샷에 이미 나오는 이름만 씁니다. 저장소는 작업 수 상위 20개만 따로 기록하고, 나머지는 `other`로 합칩니다.

`github.rate_remaining`을 만들려면 `app/github.go`가 `X-RateLimit-Remaining`과 `X-RateLimit-Limit`을 기록해야 합니다. 지금은 남은 값이 `0`인지만 확인합니다.

### 2.3 저장

```sql
CREATE TABLE metric_series (
  id INTEGER PRIMARY KEY,
  name TEXT NOT NULL,
  scope TEXT NOT NULL DEFAULT '',          -- '', 'pool:gpu', 'host:ssh://a', 'repo:owner/name'
  UNIQUE (name, scope)
);
CREATE TABLE metric_points (
  series INTEGER NOT NULL REFERENCES metric_series(id),
  resolution INTEGER NOT NULL,             -- 60, 300, 3600
  ts INTEGER NOT NULL,                     -- 구간 시작(Unix 초), resolution의 배수
  avg REAL, min REAL, max REAL, sum REAL, p50 REAL, p95 REAL, n INTEGER,
  PRIMARY KEY (series, resolution, ts)
) WITHOUT ROWID;
```

크기를 어림해 봅니다. 시리즈 약 100개를 기준으로 하면 행 수는 다음과 같습니다.

- 1분 24시간: 14.4만 행
- 5분 7일: 20만 행
- 1시간 90일: 21.6만 행

합쳐서 약 56만 행이고, 20~30MB입니다.

### 2.4 롤업

- 5분마다 직전 5분의 1분 점을 5분 점으로 합칩니다. 지연 시간 p50·p95는 작업 행에서 계산합니다.
- 매시 정각에는 직전 1시간을 1시간 점으로 합칩니다.
- 롤업과 보존 삭제는 500행 단위로 나눠 실행합니다. 그래야 `/healthz`와 패널 읽기가 오래 기다리지 않습니다.

### 2.5 보존과 백업

- 보존 기간은 1분 24시간, 5분 7일, 1시간 90일입니다. 상수로 두고 설정으로 열지 않습니다.
- 백업 사본에는 1시간 점만 남깁니다. 1분·5분 점은 사본을 만든 뒤 그 사본에서 지웁니다. 복구한 매니저는 그 뒤부터 다시 쌓습니다.

### 2.6 API

- `GET /api/metrics/catalog`는 시리즈 이름, 단위, 범위 목록, 집계 종류를 돌려줍니다. 권한은 `fleet:read`입니다.
- `GET /api/metrics/query`의 매개변수는 `series`, `scope`, `from`, `to`, `step`, `agg`입니다.
  - 권한은 `fleet:read`입니다.
  - 해상도는 범위를 보고 고릅니다: 6시간 이하는 1분, 7일 이하는 5분, 그보다 길면 1시간.
  - 응답은 최대 1500점입니다.
  - 여러 시리즈를 한 번에 요청할 수 있습니다(`series`를 반복).
- API 토큰으로 조회해도 값은 숫자뿐이므로 분류할 것이 없습니다. 범위 라벨에는 스냅샷이 이미 보여 주는 이름만 들어갑니다.
- MCP 도구 `fleet_trends`는 범위 안의 요약(최소, 최대, 마지막 값, 추세)과 내려받기용 점 수를 돌려줍니다.

### 2.7 Prometheus

`/metrics`는 그대로 둡니다. 다음 둘을 추가합니다.

- `runquill_incidents_open{severity}`
- `runquill_notifications_*`의 채널별 `channel` 라벨. 기존 이름의 합계는 유지합니다.

`deploy/grafana/runquill.json`(대시보드)과 `deploy/prometheus/runquill-rules.yaml`(경보 규칙 예시)도 추가합니다.

## 3. 인시던트

### 3.1 모델

```sql
CREATE TABLE incidents (
  id INTEGER PRIMARY KEY,
  kind TEXT NOT NULL,            -- 감지 항목 이름(§4)
  scope TEXT NOT NULL DEFAULT '',
  severity TEXT NOT NULL,        -- critical, warning, info
  title TEXT NOT NULL,
  detail TEXT NOT NULL DEFAULT '{}',   -- JSON: 마지막 값, 임계값, 이유
  opened_at INTEGER NOT NULL,
  last_seen_at INTEGER NOT NULL,
  resolved_at INTEGER,
  occurrences INTEGER NOT NULL DEFAULT 1,
  acked_by INTEGER, acked_at INTEGER,
  silenced_until INTEGER
);
CREATE INDEX incidents_open ON incidents(kind, scope) WHERE resolved_at IS NULL;
```

메모는 `incident_notes(incident, author, at, body)`에 둡니다.

### 3.2 생애

- 문제 이벤트가 오면 같은 `(kind, scope)`의 열린 인시던트를 찾습니다. 있으면 그것을 갱신하고, 없으면 새로 엽니다.
- 복구 이벤트가 오면 닫습니다.
- 닫힌 지 10분 안에 같은 문제가 다시 생기면 같은 인시던트를 다시 엽니다. `occurrences`가 늘어나고, 흔들림(flapping)으로 표시합니다.
- 확인(ack)하면 같은 인시던트의 반복 알림이 멈춥니다. 복구 알림은 보냅니다.
- 무음은 정한 시각까지 알림을 보내지 않습니다. 인시던트 기록은 계속 남습니다.
- 보존 기간은 90일입니다.

### 3.3 API

| 경로 | 권한 | 내용 |
| --- | --- | --- |
| `GET /api/incidents` | `fleet:read` | 상태, 심각도, 종류, 범위, 기간으로 걸러 봅니다. 최신순이고 페이지를 나눕니다. |
| `GET /api/incidents/{id}` | `fleet:read` | 상세, 메모, 관련 시리즈 이름 |
| `POST /api/incidents/{id}/ack` | Operator 이상 | 확인합니다. 감사 기록은 `incident.ack` |
| `POST /api/incidents/{id}/notes` | Operator 이상 | 메모를 남깁니다. 감사 기록은 `incident.note` |
| `POST /api/silences`, `DELETE /api/silences/{id}` | Operator 이상 | 범위(종류, 호스트, 풀, 저장소)와 끝나는 시각. 감사 기록은 `silence.create`, `silence.delete` |

스냅샷에는 열린 인시던트의 요약(개수, 가장 높은 심각도, 최근 5개)을 넣습니다. 그러면 셸의 표시가 실시간으로 바뀝니다.

## 4. 감지 항목

| 종류 | 기본 심각도 | 조건 | 원천 | 상태 |
| --- | --- | --- | --- | --- |
| `queue_stalled` | warning | 가장 오래 기다린 작업이 `stall_after`(기본 10분)를 넘김 | `app/scheduler.go` | 있음 |
| `host_offline` | critical | 호스트, 워커, K3s 인벤토리 실패 | 〃 | 있음 |
| `job_failed` | warning | 24시간 동안 시작하지 못함, 저장소 자격 상실, 포크 거부 | 〃 | 있음 |
| `backup_failed` | critical | 예약 백업 또는 S3 업로드 실패 | `app/backup_schedule.go` | 있음 |
| `github_unreachable` | critical | 10분 동안 인증 거부 또는 rate limit 대기 | `app/github.go` | 있음 |
| `launch_failing` | warning | 한 호스트나 풀에서 10분 안에 러너 시작이 3번 연속 실패 | `launch_failures` | 새로 |
| `job_oom` | info | 작업이 메모리 한도를 넘어 종료됨. 풀별로 묶음 | `app/job_resources.go`(`oom_killed`) | 새로 |
| `image_pull_failed` | warning | 러너 이미지를 받지 못함 | `app/image_pull.go` | 새로 |
| `capacity_saturated` | warning | 작업이 기다리는데 슬롯 사용률이 90% 이상인 상태가 15분 지속 | 시계열 | 새로 |
| `warm_target_unmet` | info | 웜 러너가 목표보다 적은 상태가 10분 지속 | `app/warm*.go` | 새로 |
| `github_rate_low` | warning | 남은 요청이 10% 미만 | `app/github.go` | 새로 |
| `auth_failures` | warning | 인증 실패 제한(#87)에 걸린 주소가 생김. 범위는 surface와 주소 | `app/auth_failures.go` | 새로 |
| `backup_stale` | warning | 마지막 성공한 백업이 예약 간격의 2배보다 오래됨 | 백업 상태 | 새로 |
| `cost_budget` | info | 일간 또는 월간 비용이 예산을 넘음. 예산은 비용 단가 옆에 설정 | `app/usage_cost.go`(#83) | 새로 |
| `job_conclusion` | info | GitHub 결론이 `failure`인 작업. **기본은 꺼짐.** 저장소를 골라 켭니다. | 작업 결론 | 새로 |
| `audit` | info | 토큰 생성·폐기, 역할 변경, 설정 변경, 백업 내려받기. **기본은 꺼짐.** | `app/panel_access.go`(감사 기록 쓰기) | 새로 |
| `manager_started` | info | 매니저 시작과 버전 | 시작 경로 | 새로 |

기존 이벤트 이름과 페이로드 필드는 바꾸지 않습니다. 이미 수신기를 만든 사용자가 있기 때문입니다.

## 5. 알림 규칙

### 5.1 기본 규칙

§4의 종류마다 규칙이 하나씩 있습니다. 관리자는 다음을 바꿀 수 있습니다.

- 켜기·끄기
- 심각도
- 받을 채널
- 임계값(대기 시간, 지속 시간, 비율)
- 쿨다운

설정이 없으면 지금 동작과 같습니다. 즉 `RUNQUILL_NOTIFY_*` 값을 따르고, 모든 채널로 보냅니다.

### 5.2 사용자 규칙

시계열 하나에 대한 임계값 규칙입니다.

```json
{ "name": "GPU 풀 대기 p95", "series": "latency.scheduler_wait", "scope": "pool:gpu", "agg": "p95",
  "op": ">", "threshold": 600, "for": "15m", "severity": "warning", "channels": [2, 3], "cooldown": "1h" }
```

- 평가는 롤업 주기(5분)마다 합니다. 1분 시리즈는 1분마다 평가합니다.
- 조건을 `for` 동안 계속 만족하면 인시던트를 엽니다.
- 조건이 풀리면 닫습니다.
- 규칙은 최대 50개입니다.

### 5.3 라우팅, 무음, 조용한 시간

- **채널 필터.** 채널마다 최소 심각도와 종류 필터를 둡니다. 예를 들어 Telegram은 critical만, Discord는 전부 받게 할 수 있습니다.
- **무음.** 범위와 끝나는 시각을 정합니다(§3.3).
- **정기 점검 창.** 웜 일정과 같은 형식(`days`, `from`, `to`, `timezone`)으로 매주 반복합니다. 웜 일정의 구문 분석과 검증을 다시 씁니다(`app/warm_schedule.go`).
- **조용한 시간.** 채널마다 둡니다. 그 시간에는 critical만 보내고, 나머지는 다음 요약에 넣습니다.
- **묶음.** 같은 채널로 30초 안에 생긴 이벤트는 한 메시지로 보냅니다. 예: "호스트 5대 오프라인".

### 5.4 일간 요약

채널마다 켭니다. 정한 시각과 시간대에 지난 24시간을 요약해 보냅니다.

- 작업 수와 성공률
- 대기 시간 p95
- 열린 인시던트와 닫힌 인시던트
- 비용(단가가 있을 때)
- 오래 기다린 저장소 상위 3개

## 6. 알림 채널

### 6.1 공통

```go
type notifyChannel interface {
    Kind() string                                           // slack, discord, telegram, webhook
    Validate() error
    Render(msg notifyMessage, locale string) (*http.Request, error)
    Classify(resp *http.Response) (retry bool, after time.Duration, err error)
}
```

- `notifyMessage`는 채널과 무관한 메시지입니다. 종류, 심각도, 제목, 요약, 범위, 지속 시간, 패널 링크, 필드 목록, 묶인 이벤트를 담습니다.
- 패널 링크는 `RUNQUILL_PANEL_URL`이 있을 때만 붙습니다. 예: `…/#/incidents/42`.
- 채널마다 언어(`ko`, `en`)와 자세히 보기 수준을 둡니다.
  - `full`: 오류 원문을 씁니다.
  - `codes`: API 토큰 스냅샷처럼 `host_unreachable` 같은 코드만 씁니다.
  - 공개 Discord 서버처럼 여러 사람이 보는 채널에는 `codes`를 권합니다.
- **보낼 편지함(outbox).** 전달은 DB의 `notify_deliveries`를 거칩니다. 매니저가 다시 시작해도 남은 전달을 이어서 보냅니다.
  - 시도는 최대 3번입니다.
  - 429는 `Retry-After`나 본문의 `retry_after`를 따릅니다.
  - 5xx와 네트워크 오류는 지수적으로 간격을 늘려 다시 보냅니다.
  - 30일 뒤에 지웁니다.
  - 채널마다 대기 중인 전달은 최대 500건입니다. 넘치면 가장 오래된 info부터 버립니다.
- 주소 규칙은 지금과 같습니다. HTTPS 또는 루프백 HTTP만 받고, 다른 호스트로의 리다이렉트와 301·302·303은 거부합니다.

### 6.2 종류별

| 종류 | 설정 | 보내는 방법 |
| --- | --- | --- |
| Slack | 웹훅 URL(비밀) | Incoming Webhook. Block Kit의 머리글, 필드, 링크 버튼을 쓰고 `text` 대체 문구를 넣습니다. 링크 버튼은 URL을 여는 버튼이라 상호작용 엔드포인트가 필요 없습니다. 기존 `text` 형식도 남깁니다. |
| Discord | 웹훅 URL(비밀), 스레드 ID(선택), critical 때 멘션할 역할 ID(선택) | `POST {url}?wait=true`. embed에 심각도별 색, 제목, 설명, 필드, `timestamp`, 패널 `url`을 넣습니다. `allowed_mentions`는 비우고, 역할을 정한 경우에만 그 역할을 허용합니다. 429는 `retry_after`를 따릅니다. |
| Telegram | 봇 토큰(비밀), `chat_id`, `message_thread_id`(선택) | `POST https://api.telegram.org/bot{token}/sendMessage`, `parse_mode=HTML`(본문은 이스케이프), `link_preview_options.is_disabled`. 그룹별 전송 한도 때문에 §5.3 묶음을 거칩니다. 패널의 **대화 찾기**는 `getUpdates`를 한 번 불러, 봇이 받은 최근 대화를 보여 줍니다. `chat_id`를 고르는 데 쓰고, 명령을 받지는 않습니다. |
| 웹훅 | URL, 서명 비밀(자동 생성, 비밀), 추가 헤더(선택, 비밀) | `runquill.event.v1` JSON. 헤더 `X-Runquill-Event`, `X-Runquill-Delivery`(UUID), `X-Runquill-Timestamp`, `X-Runquill-Signature: sha256=HMAC(secret, timestamp + "." + body)`. 문서에 검증 예제(Go, Python, Node)를 넣습니다. |
| 환경 변수 | `RUNQUILL_NOTIFY_URL`, `RUNQUILL_NOTIFY_FORMAT` | 지금 그대로 동작합니다. 패널에는 읽기 전용 채널 "환경 변수"로 보입니다. |

### 6.3 메시지 예

```text
🔴 [critical] 호스트 오프라인: ssh://build-2
인벤토리를 3분째 읽지 못했습니다. 실행 중이던 러너 2개는 다시 연결될 때까지 유지합니다.
범위: 호스트 ssh://build-2 · 풀 default
패널에서 보기: https://panel.example.com/#/incidents/42
```

### 6.4 비밀 저장

- 비밀은 `notify_secrets(channel, name, value)`에 따로 둡니다. 채널 설정과 비밀을 나눕니다.
- API는 비밀을 쓰기 전용으로 다룹니다. 응답에는 설정 여부와 마지막 4자만 나옵니다(예: `…a1f3`). 로그와 감사 기록에는 남기지 않습니다.
- 봉인하지 않은 백업 사본에서는 `notify_secrets`를 지웁니다. 봉인한 백업에는 넣습니다. 워커 인증 정보와 같은 규칙입니다. 복구한 뒤 비밀이 빠진 채널은 "비밀 다시 입력 필요"로 표시합니다.
- 따로 암호화하지는 않습니다. App 개인 키와 웹훅 시크릿도 같은 볼륨에 평문 파일로 있어서, 매니저 키로 암호화해도 막아 주는 경우가 없습니다.

### 6.5 API

| 경로 | 권한 | 감사 기록 |
| --- | --- | --- |
| `GET /api/notify/channels`, `POST`, `PUT /{id}`, `DELETE /{id}` | Admin | `notify.channel.create`, `.update`, `.delete` |
| `POST /api/notify/channels/{id}/test` | Admin | `notify.channel.test` |
| `POST /api/notify/telegram/chats` (대화 찾기) | Admin | — |
| `GET /api/notify/deliveries` | Admin | — |
| `GET /api/alerts/rules`, `PUT /api/alerts/rules` | 읽기 Viewer, 쓰기 Admin | `alerts.rules.update` |
| `GET /api/silences` | Viewer | — |

새 서버 문구는 v2 `ko.server.json`(v3도 같은 파일)에 번역을 넣습니다. OpenAPI에는 401, 403, 429를 포함해 모든 경로를 적습니다.

## 7. 호환성

- `RUNQUILL_NOTIFY_URL`, `RUNQUILL_NOTIFY_FORMAT`, `RUNQUILL_NOTIFY_COOLDOWN`, `RUNQUILL_NOTIFY_STALL_AFTER`는 그대로 동작합니다. 패널에서 기본 규칙을 바꾸면 패널 설정이 이깁니다. 저장한 설정이 `RUNQUILL_*` 기본값을 이기는 기존 규칙과 같습니다.
- 기존 `slack`·`text` 페이로드의 필드 이름과 이벤트 이름은 그대로입니다.
- `runquill_notifications_*` 지표의 이름은 그대로 두고 `channel` 라벨을 더합니다.
- 업그레이드할 때 새 테이블은 기존 마이그레이션 경로로 만듭니다. 되돌리기(다운그레이드)는 지원하지 않는다고 문서에 적습니다. v0.7.1이 모르는 테이블은 무시되므로 데이터가 깨지지는 않습니다.

## 8. 테스트

- 채널별 렌더링 골든 파일(ko·en, `full`·`codes`)
- `httptest` 수신기로 재시도, 429 `retry_after`, 리다이렉트 거부, 매니저 재시작 뒤 outbox 이어 보내기
- 웹훅 서명 검증 예제가 실제로 통과하는지
- 가짜 시계로 규칙 평가, `for` 지속, 흔들림 재열기, 무음, 조용한 시간, 묶음, 요약 시각(시간대와 일광 절약 시간)
- 샘플러와 롤업의 정확성(p50·p95를 작업 행에서 계산), 보존 삭제, 백업 사본의 1분·5분 점 제거
- 권한, OpenAPI 완전성, 번역 계약 테스트
- `BenchmarkHealthzUnderLoad`에 샘플러와 롤업을 넣어 `/healthz` p99가 나빠지지 않는지
