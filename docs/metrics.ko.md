# Prometheus 메트릭

[Runquill README](../README.ko.md) · [English](metrics.md)

Runquill은 운영 현황 전체의 집계 메트릭을 전용 HTTP 리스너로 내보낼 수 있습니다. `RUNQUILL_METRICS_ADDR`를 설정하면 켜집니다. 로컬 리스너는 인증 없이 동작합니다. 주소는 IP와 포트를 그대로 적습니다.

```sh
RUNQUILL_METRICS_ADDR=127.0.0.1:9090 ./runquill
curl --fail http://127.0.0.1:9090/metrics
```

매니저를 시작할 때는 평소의 GitHub App과 실행 환경 설정을 그대로 사용합니다. 메트릭 리스너는 패널, 웹훅과 별개로 동작합니다.

루프백이 아닌 주소에 바인딩하려면 `RUNQUILL_METRICS_TOKEN_FILE`이 필요합니다. 이 파일에 전용 무작위 토큰을 넣고, 수집할 때 bearer 토큰으로 보냅니다. 포트는 수집기만 접근할 수 있게 제한하고, 요청이 네트워크를 거친다면 신뢰하는 역프록시에서 TLS를 종료합니다. 토큰을 교체한 뒤에는 매니저를 재시작합니다.

Compose에서는 `compose.yaml` 옆에 토큰 파일을 만듭니다.

```sh
(umask 077; set -C; openssl rand -hex 32 > metrics-token)
```

다음 오버레이를 `compose.metrics.yaml`로 저장합니다. Docker는 이 포트를 호스트의 루프백 인터페이스에 게시합니다.

```yaml
services:
  manager:
    environment:
      RUNQUILL_METRICS_ADDR: 0.0.0.0:9090
      RUNQUILL_METRICS_TOKEN_FILE: /run/secrets/metrics-token
    secrets:
      - metrics-token
    ports:
      - "127.0.0.1:9090:9090"

secrets:
  metrics-token:
    file: ./metrics-token
```

`docker compose -f compose.yaml -f compose.metrics.yaml up -d`로 적용합니다. 이미 쓰고 있는 SSH나 패널 오버레이도 함께 지정합니다. 게시된 이미지로 설치했다면 `--no-build`를 추가합니다.

호스트에서 실행하는 Prometheus의 수집 설정을 구성합니다. Prometheus가 파일 경로를 읽을 수 있어야 합니다.

```yaml
scrape_configs:
  - job_name: runquill
    static_configs:
      - targets: ["127.0.0.1:9090"]
    authorization:
      credentials_file: /path/to/runquill/metrics-token
```

K3s에서는 매니저 설정에 `RUNQUILL_METRICS_ADDR=127.0.0.1:9090`을 추가하고 매니저를 재시작합니다. 같은 Pod의 수집기를 쓰거나, 로컬에서 확인할 때는 `kubectl -n runquill-system port-forward deployment/runquill 9090:9090`을 사용합니다. 루프백이 아닌 주소에서 수집하려면 토큰을 Kubernetes Secret으로 마운트하고 네트워크 접근을 수집기로 제한합니다. 기본 매니페스트의 `runquill-manager` NetworkPolicy는 8080과 8081 포트만 허용하므로 메트릭 포트를 추가하고 허용 출처를 수집기로 지정합니다.

메트릭 값은 운영 현황 전체를 나타냅니다. 샘플에는 저장소, 작업, 러너 식별자가 없습니다. 아래의 탄력적 한도 게이지만 호스트 라벨을, 작업 단계 히스토그램만 풀과 백엔드 라벨을, 알림 카운터만 채널 라벨을 가집니다. `runquill_build_info`는 매니저 버전을, `runquill_jobs_finished_total`은 정해진 [작업 결과](#최신성과-작업-결과) 값을 라벨로 가집니다.

| 게이지 | 의미 |
| --- | --- |
| `runquill_queue_ready_jobs`, `runquill_queue_retry_jobs` | 러너 없이 대기 중인 작업을 재시도 대기 시간이 지났는지에 따라 나눈 수입니다. |
| `runquill_queue_oldest_job_age_seconds` | 러너 없이 대기 중인 가장 오래된 작업의 대기 시간입니다. |
| `runquill_runner_slot_limit`, `runquill_runner_occupied_slots`, `runquill_runner_reserved_slots` | 전체 한도, 사용 중으로 관측한 슬롯, 오프라인 호스트나 호스트가 정해지지 않은 리스를 위해 예약한 슬롯입니다. |
| `runquill_runners_running`, `runquill_hosts_offline` | 실행 중으로 관측한 러너 런타임과, 상태를 읽지 못한 호스트 수입니다. |
| `runquill_fleet_snapshot_timestamp_seconds` | 마지막으로 성공한 측정 시각입니다. 첫 측정이 준비될 때까지 게이지는 나타나지 않습니다. |

카운터 `runquill_runner_starts_total`, `runquill_runner_launch_errors_total`, `runquill_runner_lease_releases_total`, `runquill_scheduler_tick_errors_total`은 매니저를 재시작하면 초기화됩니다. 리스 해제에는 재시도 전 정리가 포함되며, 성공적으로 끝나지 않은 작업이 포함될 수 있습니다.

[알림 채널](notifications.ko.md)을 설정하면 `runquill_notifications_sent_total`, `runquill_notifications_failed_total`, `runquill_notifications_dropped_total`이 각각 전달한 알림, 모든 시도 후에도 전달하지 못한 알림, 채널에 500개가 쌓여 있었거나 매니저가 종료 중이어서 버린 알림을 셉니다. 채널마다 시계열이 따로 있으며, `RUNQUILL_NOTIFY_URL`은 `channel="env"`, 패널에서 추가한 채널은 채널 ID를 라벨로 가집니다. 따라서 `sum()`이 이전 릴리스가 보고하던 합계입니다. 채널이 하나도 없으면 이 카운터는 나타나지 않으며, 역시 매니저를 재시작하면 초기화됩니다.

`runquill_incidents_open{severity="critical"|"warning"|"info"}`는 열린 [인시던트](notifications.ko.md#이벤트와-인시던트) 수를 보고합니다. 알림 채널이 없어도 나타납니다.

[탄력적 한도](elastic-limits.ko.md) 루프는 적용한 결정과 관측만 한 결정을 세는 `runquill_elastic_changes_total{applied="true"|"false"}`, Docker가 거부한 변경을 세는 `runquill_elastic_update_errors_total`을 추가합니다. `RUNQUILL_ELASTIC`이 `observe` 또는 `apply`이면 `runquill_elastic_surplus_cpus`, `runquill_elastic_lent_cpus`, `runquill_elastic_surplus_memory_bytes`, `runquill_elastic_extra_memory_bytes`, `runquill_elastic_held_slots` 게이지가 관리 중인 로컬 호스트마다 `host` 라벨을 붙여 값을 보고합니다. 단, 그 호스트의 풀에 `cpus`나 `memory_mib`가 설정되어 있어야 합니다. 이 카운터들도 매니저를 재시작하면 초기화됩니다.

## 최신성과 작업 결과

`runquill_build_info{version="v0.5.0"} 1`은 실행 중인 매니저의 버전을 보고하며, 소스에서 빌드했다면 `dev`입니다. 업그레이드가 어느 매니저까지 적용됐는지 확인할 때 사용합니다.

| 게이지 | 나타나는 조건 | 의미 |
| --- | --- | --- |
| `runquill_last_webhook_timestamp_seconds` | [패널](panel.ko.md)을 켜고 App이 웹훅을 사용하며 웹훅이 도착했을 때 | 매니저가 웹훅 전달로 받은 워크플로 작업을 마지막으로 기록한 Unix 시각입니다. |
| `runquill_last_poll_timestamp_seconds` | 패널을 켜고 폴링을 사용하며 폴링이 성공했을 때 | 마지막으로 성공한 GitHub 폴링의 Unix 시각입니다. |
| `runquill_backup_last_success_timestamp_seconds` | [예약 백업](backups.ko.md)을 설정했고 백업이 있을 때 | `RUNQUILL_BACKUP_DIR`에 마지막으로 성공한 예약 백업의 Unix 시각입니다. S3 업로드는 포함하지 않습니다. |

각 게이지는 시각을 알게 될 때까지 나타나지 않으므로 `time() - …` 알림이 0과 비교되는 일이 없습니다. 웹훅과 폴링 게이지는 매니저가 시작된 뒤 첫 전달이나 첫 폴링 성공 이후에 나타납니다. 매니저는 이 시각을 패널용으로 기록하므로 `RUNQUILL_PANEL_ADDR`이 없으면 나타나지 않습니다. 백업 게이지는 재시작 후 다음 예약 백업이 성공할 때까지 가장 최근 백업 파일 이름에 담긴 시각을 보고하며, 미래 시각이 담긴 이름은 무시합니다. 첫 백업이 생기기 전에는 나타나지 않습니다.

`runquill_jobs_finished_total{outcome, conclusion}`은 작업이 완료되고 러너 정리가 끝나 [사용량 통계](panel.ko.md#사용량-통계)에 집계되는 시점에 작업마다 한 번 셉니다. `outcome`은 작업 기록과 같이 Runquill이 작업을 포기했거나 패널에서 취소했으면 `failed`, 그 밖에는 `finished`입니다. `conclusion`은 GitHub의 결과로 `success`, `failure`, `cancelled`, `timed_out`, `skipped`, `neutral`, `action_required`, `stale`, `startup_failure` 중 하나이고, Runquill이 포기한 작업처럼 GitHub가 결과를 보고하지 않았으면 `none`, 그 밖의 값이면 `other`입니다. 22개 시계열이 모두 시작할 때부터 0으로 나타나므로 `rate()`와 `increase()`는 재시작 직후의 첫 작업도 셉니다. 카운터는 매니저를 재시작하면 초기화됩니다.

예를 들어 다음 식은 하루 늦어진 일일 백업, 10분 동안 성공하지 못한 폴링, 지난 한 시간 작업 중 20%를 넘는 GitHub 실패를 알립니다.

```promql
time() - runquill_backup_last_success_timestamp_seconds > 2 * 86400
time() - runquill_last_poll_timestamp_seconds > 600
sum(rate(runquill_jobs_finished_total{conclusion=~"failure|timed_out|startup_failure"}[1h]))
  / sum(rate(runquill_jobs_finished_total[1h])) > 0.2
```

시각 규칙은 게이지가 없는 동안 알리지 않습니다. 시작 후 첫 백업이나 첫 폴링이 끝내 성공하지 않는 매니저도 잡으려면 `absent(runquill_backup_last_success_timestamp_seconds)`나 `absent(runquill_last_poll_timestamp_seconds)`를 백업 간격이나 폴링 간격 몇 번보다 긴 `for:` 기간과 함께 추가합니다. 이 규칙은 백업을 예약하거나 폴링하는 매니저에만 추가합니다.

## 작업 단계 히스토그램

다섯 개의 히스토그램이 작업의 지연을 단계별로 나눕니다. 느린 원인이 스케줄러, GitHub, 이미지 받기, 작업 자체 중 어디에 있는지 구분할 수 있습니다. 각 샘플에는 `pool`(작업 라벨의 워커 풀, 풀 선택자가 없으면 `default`, K3s에서는 빈 값)과 `backend`(`docker` 또는 `kubernetes`) 라벨이 붙습니다.

| 히스토그램 | 단계 | 작업 `timing` 필드 |
| --- | --- | --- |
| `runquill_job_scheduler_wait_seconds` | Runquill이 작업을 발견한 시각부터 러너 리스를 잡은 시각까지입니다. 빈 슬롯 대기, 재시도 지연, 저장소별 상한 대기, 그리고 Docker 호스트에서는 러너 이미지를 받을 때까지의 대기가 포함됩니다. | `scheduler_wait_millis` |
| `runquill_job_jit_registration_seconds` | GitHub가 JIT 러너 설정을 만드는 데 걸린 시간입니다. | `jit_registration_millis` |
| `runquill_job_runtime_launch_seconds` | 등록부터 런타임이 컨테이너를 시작하거나(Docker 호스트, 이미 받아 둔 이미지 사용) Pod를 만들 때까지(Kubernetes)입니다. | `runtime_launch_millis` |
| `runquill_job_github_assign_seconds` | 러너 시작부터 GitHub가 작업을 진행 중으로 보고할 때까지입니다. 러너 시작, 연결, 작업 배정이 포함되며, Kubernetes에서는 kubelet이 이미지를 받고 Pod를 시작하는 시간도 포함됩니다. | `launch_to_github_start_seconds` |
| `runquill_job_execution_seconds` | GitHub가 보고한 작업 시작부터 완료까지입니다. | `execution_seconds` |

버킷은 앞의 네 단계가 0.5, 1, 2, 5, 10, 20, 30, 60, 120, 300, 600, 1800, 3600초이고, 실행 단계가 30, 60, 120, 300, 600, 900, 1800, 3600, 7200, 14400, 21600초입니다. 모두 `+Inf`가 붙습니다.

작업은 GitHub가 완료를 보고한 뒤 러너 리스를 해제할 때 한 번 관측하며, 그 작업을 실행한 러너의 시각을 씁니다. 따라서 아직 대기열에 있는 작업은 `runquill_queue_oldest_job_age_seconds`에만 나타납니다. 러너를 받지 못한 작업, 작업이 대기 중일 때 해제된 러너, 시각이 빠진 단계는 관측하지 않습니다. GitHub 배정과 실행 단계는 1초 정밀도인 GitHub 시각을 쓰며, 배정 단계는 이를 매니저 시계와 비교하므로 차이가 음수이면 건너뜁니다. 히스토그램은 매니저를 재시작하면 초기화됩니다. 작업 하나의 같은 단계별 시간은 `GET /api/jobs/{id}`의 `timing` 객체와 `runquill jobs show`에서 볼 수 있습니다.

예를 들어 지난 한 시간 동안 시작 단계별 90번째 백분위수는 다음과 같습니다.

```promql
histogram_quantile(0.9, sum by (le, pool) (rate(runquill_job_runtime_launch_seconds_bucket[1h])))
histogram_quantile(0.9, sum by (le, pool) (rate(runquill_job_scheduler_wait_seconds_bucket[1h])))
```

## 쿼리 예

예를 들어 다음 쿼리는 실행할 수 있는 작업이 있는데 설정한 슬롯이 모두 사용 중이거나 예약된 매니저를 찾습니다. 오래된 값을 찾으려면 `time() - runquill_fleet_snapshot_timestamp_seconds`를 사용합니다.

```promql
runquill_queue_ready_jobs > 0
and (runquill_runner_occupied_slots + runquill_runner_reserved_slots >= runquill_runner_slot_limit)
```

[Prometheus 수집 설정](https://prometheus.io/docs/prometheus/latest/configuration/configuration/)

## Grafana 대시보드와 경보 규칙

저장소에는 Grafana 대시보드 [`deploy/grafana/runquill.json`](../deploy/grafana/runquill.json)과 Prometheus 경보 규칙 예시 [`deploy/prometheus/runquill-rules.yaml`](../deploy/prometheus/runquill-rules.yaml)이 있습니다. 둘 다 이 문서에 나온 메트릭과 라벨만 쓰며, 테스트가 매니저의 `/metrics` 출력과 대조해 확인합니다.

대시보드를 추가하려면 Grafana에서 **Dashboards**, **New**, **Import**를 열고 `runquill.json`을 올린 뒤 매니저를 수집하는 Prometheus 데이터 소스를 고릅니다. UID가 `runquill`로 고정되어 있으므로 새 사본을 **Overwrite**로 가져오면 같은 대시보드가 바뀝니다. [대시보드 프로비저닝](https://grafana.com/docs/grafana/latest/administration/provisioning/#dashboards)으로 파일을 그대로 읽어도 됩니다. 위쪽 변수로 데이터 소스, Prometheus `job`·`instance` 라벨로 구분한 매니저, 작업 단계 패널의 풀, 증가량·실패 비율·백분위수를 계산할 구간을 고릅니다. 행은 대기열, 러너와 슬롯, 호스트, 작업 결과와 단계별 p50·p95, GitHub 웹훅과 폴링의 최신성, 백업, 채널별 알림, 심각도별 열린 인시던트입니다. 게이지가 없는 Grafana 패널은 데이터 없음으로 보입니다. `RUNQUILL_PANEL_ADDR`이 없는 매니저의 웹훅 경과 시간, 예약 백업이 없는 매니저의 백업 경과 시간이 그렇습니다.

규칙을 읽히려면 파일을 Prometheus 설정 옆에 복사하고 `rule_files`에 적은 뒤 Prometheus를 다시 읽힙니다. 먼저 `promtool check rules runquill-rules.yaml`로 검사할 수 있습니다.

```yaml
rule_files:
  - runquill-rules.yaml
```

각 규칙에는 Alertmanager 라우팅에 쓸 `severity: critical` 또는 `severity: warning`이 붙고, 대상의 `instance`와 `job` 라벨이 그대로 남습니다. 임계값은 Runquill 기본값을 따르며, 규칙마다 위의 주석에 근거가 된 설정을 적었습니다. 그 설정을 바꾸면 규칙도 함께 고칩니다.

| 경보 | 심각도 | 조건 |
| --- | --- | --- |
| `RunquillMetricsDown` | critical | `up{job="runquill"}`이 5분 동안 0입니다. 수집 작업 이름이 `runquill`이 아니면 그 이름으로 바꿉니다. |
| `RunquillFleetSampleStale` | critical | 플릿 측정이 2분보다 오래된 상태가 5분 동안 이어집니다. 이때 대기열, 슬롯, 호스트 게이지는 멈춰 있습니다. |
| `RunquillQueueStalled` | warning | 가장 오래 기다린 작업이 기본 `RUNQUILL_NOTIFY_STALL_AFTER`인 10분을 넘겼습니다. 게이지에는 `queue_stalled`가 빼는, 저장소별 러너 상한 때문에 밀린 작업도 들어갑니다. |
| `RunquillHostsOffline` | critical | 호스트가 5분 동안 오프라인입니다. |
| `RunquillSlotsSaturated` | warning | [쿼리 예](#쿼리-예)의 조건이 15분 동안 이어집니다. |
| `RunquillRunnerLaunchErrors` | warning | 10분 안에 러너 시작이 두 번보다 많이 실패한 상태가 5분 동안 이어집니다. |
| `RunquillPollStale` | critical | 10분 동안 폴링이 성공하지 못했습니다. `github_unreachable`이 열리기까지의 시간과 같습니다. |
| `RunquillWebhooksStale` | warning | 최근 30분 안에 작업이 끝났는데도 한 시간 동안 웹훅이 오지 않은 상태가 15분 동안 이어집니다. |
| `RunquillBackupStale` | warning | 가장 최근 예약 백업이 이틀보다 오래됐습니다. 하루 간격 `RUNQUILL_BACKUP_INTERVAL`의 두 배이므로, 간격이 다르면 그 두 배로 바꿉니다. |
| `RunquillNotificationsFailing`, `RunquillNotificationsDropped` | warning | 최근 30분 안에 채널이 알림을 전달하지 못했거나 버렸습니다. |
| `RunquillCriticalIncidentOpen` | critical | critical 인시던트가 열려 있습니다. `RunquillHostsOffline`과 겹치므로 둘 다 호출되면 Alertmanager에서 하나를 억제합니다. |

[최신성](#최신성과-작업-결과)의 식과 같이 폴링, 웹훅, 백업 규칙은 게이지가 없는 동안 알리지 않습니다.

[내장 시계열](#내장-시계열)은 별도의 저장소입니다. Prometheus 없이 동작하고, 매니저 하나만 다루며, 대기열 데이터베이스에 최대 90일을 보관하고, 패널, 메트릭 API, MCP `fleet_trends`에 쓰입니다. Prometheus는 자체 보존 기간만큼 보관하고, 여러 매니저를 함께 보여 주며, Alertmanager로 경보를 보냅니다. 한쪽에만 있는 값도 있습니다. 내장 시계열은 대기열을 풀별로, 러너를 풀과 호스트별로 나누고 웜 러너, 호스트 CPU·메모리 예약, GitHub 요청 한도를 더합니다. `/metrics`는 러너 시작과 시작 오류 카운터, GitHub 결론별 작업, 버린 알림을 더합니다. Grafana는 히스토그램 버킷으로 백분위수를 추정하지만 내장 지연 시간 시리즈는 정확한 값이므로 둘이 다를 수 있습니다.

## 내장 시계열

[패널](panel.ko.md)을 켜 두면 매니저는 Prometheus나 `RUNQUILL_METRICS_ADDR` 없이도 대기열 데이터베이스에 자체 시계열을 기록합니다. 1분마다 스케줄러가 이미 만들어 둔 플릿 스냅샷을 읽어 시리즈마다 점 하나를 저장하고, 이 점들을 5분 단위와 1시간 단위 점으로 롤업합니다. 1분 단위 점은 24시간, 5분 단위 점은 7일, 1시간 단위 점은 90일 동안 보관합니다. 매니저가 멈춰 있었거나 스냅샷이 2분보다 오래된 구간은 0으로 채우지 않고 비워 둡니다. [대기열 백업](backups.ko.md)에는 1시간 단위 점만 들어갑니다.

| 시리즈 | 범위 | 의미 |
| --- | --- | --- |
| `queue.ready`, `queue.retry` | 플릿, 풀 | 러너가 없는 대기 작업 수입니다. 재시도 대기 시간이 지났는지에 따라 나눕니다. |
| `queue.oldest_wait` | 플릿, 풀 | 그 작업 중 가장 오래된 작업이 Runquill에 발견된 뒤 기다린 초입니다. |
| `runners.running`, `runners.warm_idle` | 플릿, 풀, 호스트 | 실행 중으로 확인된 러너 수와 유휴 웜 러너 수입니다. |
| `slots.used`, `slots.limit`, `slots.reserved` | 플릿, 호스트 | 사용 중인 슬롯, 슬롯 한도, 예약된 슬롯입니다. |
| `hosts.offline` | 플릿 | 인벤토리를 읽지 못한 호스트 수입니다. |
| `host.cpu_reserved`, `host.memory_reserved` | 호스트 | **호스트** 화면처럼 러너에 예약된 CPU와 메모리를 호스트 용량에 대한 비율로 나타냅니다. Runquill이 이미 용량을 읽은 로컬 및 `ssh://` Docker 호스트만 기록합니다. |
| `jobs.finished` | 플릿, 풀, 저장소 | 끝난 작업 수입니다. [사용량 통계](panel.ko.md#사용량-통계)가 작업을 집계하는 시점에 셉니다. 저장소 범위는 최근 7일 동안 작업이 가장 많은 저장소 20개이며, 나머지는 `repo:other`로 셉니다. |
| `jobs.finished.success`, `jobs.finished.failure`, `jobs.finished.cancelled`, `jobs.finished.expired` | 플릿, 풀 | 같은 작업을 결과별로 나눈 값입니다. `success`와 `failure`는 GitHub 결론을 따르며, `failure`에는 `timed_out`, `startup_failure`, Runquill이 포기한 작업도 포함됩니다. `cancelled`는 패널이나 GitHub에서 취소된 작업이고, `expired`는 24시간 안에 시작하지 못한 작업입니다. `skipped`처럼 다른 결론을 받은 작업은 `jobs.finished`에만 셉니다. |
| `latency.scheduler_wait`, `latency.github_assign`, `latency.execution` | 플릿, 풀 | 같은 이름의 [작업 단계](#작업-단계-히스토그램)의 p50과 p95입니다. 5분 또는 1시간 구간마다 그 구간에 끝난 작업으로 정확히 계산합니다. 이 시리즈에는 1분 단위 점이 없습니다. |
| `github.rate_remaining` | 플릿 | GitHub 응답의 `X-RateLimit-Remaining`과 `X-RateLimit-Limit` 헤더로 계산한, 1분 동안 가장 낮았던 GitHub REST 요청 한도 잔여 비율입니다. |
| `freshness.webhook`, `freshness.poll` | 플릿 | 마지막 웹훅과 마지막으로 성공한 조회 이후 지난 초입니다. |
| `notify.sent`, `notify.failed` | 채널 | [채널](notifications.ko.md#채널)마다 전달한 알림과, 모든 시도가 실패해 포기한 알림입니다. `channel:env`는 `RUNQUILL_NOTIFY_URL`이고 `channel:ID`는 패널에서 만든 채널입니다. |
| `incidents.open` | 플릿 | 열린 [인시던트](notifications.ko.md#이벤트와-인시던트) 수입니다. |

`GET /api/metrics/catalog`는 모든 시리즈의 단위, 집계 방식, 해상도, 지금까지 기록된 범위를 보여 줍니다. `GET /api/metrics/query`는 점을 반환합니다. `series`를 반복해 시리즈를 최대 20개까지 지정하고, 필요하면 다음 매개변수를 더합니다.

- `scope`: 플릿 전체는 생략하고, 그 밖에는 `pool:NAME`, `host:NAME`, `repo:OWNER/NAME`, `channel:env`, `channel:ID`를 씁니다. `pool:*`, `host:*`, `repo:*`, `channel:*`는 그 종류로 기록된 범위를 모두 반환합니다. `scope=host:a&scope=host:b`처럼 `scope`를 반복하면 모든 시리즈를 여러 범위에서 한 번에 읽습니다. 한 번에 반환하는 시리즈는 모두 합쳐 최대 20개입니다.
- `from`과 `to`: Unix 초 또는 RFC 3339 시각이며, 간격은 90일 이내입니다. 기본값은 최근 6시간입니다.
- `step`: 점 하나가 차지하는 초이며, 해상도의 배수여야 합니다.
- `agg`: `avg`, `min`, `max`, `sum`, `p50`, `p95` 중 하나입니다. 기본값은 시리즈마다 첫 번째 집계 방식입니다.

6시간 이하의 범위는 1분 단위 점을, 7일 이하는 5분 단위 점을, 그보다 긴 범위는 1시간 단위 점을 읽습니다. 응답 하나에는 점이 최대 1500개 들어가며, `step`을 생략하면 Runquill이 이 한도에 맞는 가장 촘촘한 간격을 고릅니다. 각 점은 `[unix_seconds, value]` 형식이고, 데이터가 없는 구간은 `null`입니다. 한 간격이 저장된 점 여러 개에 걸치면 p50과 p95는 작업 수로 가중 평균한 값이므로 추정치로 보세요. 두 경로 모두 `fleet:read` 권한이 필요하므로 뷰어와 `fleet:read` [API 토큰](panel.ko.md#역할과-토큰)으로 읽을 수 있습니다. MCP [`fleet_trends`](mcp.ko.md#도구) 도구는 같은 점을 요약합니다.

```sh
curl --fail -H "Authorization: Bearer $TOKEN" \
  "https://runquill.example.com/api/metrics/query?series=queue.ready&scope=pool:*&agg=max"
```
