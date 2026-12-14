# 작업 수신 방식 검토: runner scale set API

상태: 검토 끝, 권고는 **보류**(2026-12-14). 이슈 #119(#108에서 분리). 이 문서에서 `app/`은 `internal/app/`입니다. 외부 소스는 2026-12-14에 받은 ARC `7010989`(master)와 `actions/scaleset` `a7e9c70`(main, 마지막 태그 v0.5.0)을 읽었습니다. 근거를 찾지 못한 내용은 **추정**이라고 적었고, [§8](#8-확인하지-못한-것)에 모았습니다.

## 1. 결론

**보류합니다.** 지금의 웹훅·폴러·작업별 JIT 경로를 유일한 운영 경로로 둡니다. 코드는 바꾸지 않습니다.

- **수신부만 바꿔 끼울 수 없습니다.** scale set API는 scale set의 이름이나 라벨과 일치한 작업만 알려 줍니다. 그 작업은 그 scale set의 러너에만 배정됩니다. Runquill의 라벨은 작업마다 다른 `runquill-RUN-ATTEMPT-SUFFIX`라서 고정 라벨인 scale set과 일치하지 않습니다. 도입하려면 작업 수신, 러너 등록, 리스, 워크플로 라벨 규칙을 모두 바꿔야 하고, 두 번째 아키텍처를 운영하는 것과 같습니다.
- **러너를 시작할 때 작업을 모릅니다.** scale set에서는 GitHub가 배정된 작업을 그 scale set의 아무 유휴 러너에게나 줍니다. 저장소별 캐시 볼륨, `cache_writes: default_branch`, `pool__`·`os__` 선택자, 저장소별 러너 상한, 작업별 크기 선택(#117)은 모두 "이 러너가 어느 작업을 받을지 안다"는 전제 위에 있습니다([§4.2](#42-라벨-모델)).
- **API가 공개 계약이 아닙니다.** 엔드포인트는 REST API 레퍼런스에 없고, Actions 서비스의 `_apis/runtime/runnerscalesets`(`api-version=6.0-preview`)입니다. 공식 Go 클라이언트 `actions/scaleset`은 공개 미리보기이고, 약 9개월 동안 v0.1.0에서 v0.5.0까지 옵션을 지우는 변경이 있었습니다. v0.5.0은 Go 1.27.3을 요구합니다. Runquill은 Go 1.26.12입니다([§3.3](#33-지원-상태와-변경-위험)).
- **지금 경로로 이미 얻는 것이 많습니다.** 웹훅 지연은 비슷하고, 놓친 웹훅은 30초 폴링과 대조로 복구합니다. scale set만의 이점은 고정 라벨의 쉬운 워크플로, acquire 단계로 fork 작업을 막는 더 강한 보장, 들어오는 연결 없이 웹훅 수준의 지연입니다([§4](#4-비교)). 이 이점들이 위 비용보다 크다는 근거는 아직 없습니다.

다시 검토할 조건과 그때의 출발점은 [§6](#6-권고와-다시-검토할-조건)에 있습니다.

## 2. 지금 경로

| 단계 | 동작 | 위치 |
| --- | --- | --- |
| 수신 | GitHub App 웹훅 `workflow_job`. 서명을 확인하고 라벨이 정확히 하나이며 `runquill-RUN_ID-`로 시작하는 작업만 받습니다. | `app/webhook.go`(`queueJob`) |
| 놓친 작업 복구 | 기본 30초(`RUNQUILL_POLL_INTERVAL`)마다 설치 저장소의 `queued`·`in_progress` 실행과 작업을 ETag로 훑습니다. 회차마다 저장소의 4분의 1은 `requested`·`waiting`·`pending`도 봅니다. | `app/poller.go` |
| 저장과 중복 제거 | `jobs.job_id UNIQUE`(GitHub workflow job ID)로 upsert합니다. 웹훅과 폴러가 같은 작업을 보고해도 한 행입니다. 단계는 앞으로만 갑니다. | `app/queue.go`(`record`) |
| 배치 | 스케줄러가 2초마다 돕니다. 공정 순서, 풀, 호스트 슬롯, 저장소별 상한을 적용합니다. | `app/scheduler.go`, `app/manager.go` |
| 등록 전 확인 | 설치 범위, 저장소 자격, 작업 상태, 풀 허용 저장소. 공개 저장소는 fork 실행 거부, 승인 정책, 대기 중인 fork 실행 확인을 더합니다. | `app/scheduler.go`(`launch`), `app/github_org.go` |
| 등록 | 리스(`runner_name`)를 먼저 잡고 REST `generate-jitconfig`를 부릅니다. 라벨은 그 작업의 라벨 하나, 러너 이름은 `runquill-JOB_ID-NONCE`입니다. | `app/github.go`(`provision`) |
| 대조 | 러너가 5분 안에 작업을 받지 않으면 GitHub의 작업 상태와 러너 등록(`busy`)을 확인하고, 등록을 지운 뒤 컨테이너를 지우고 리스를 풉니다. 받지 못한 작업은 늘어나는 지연으로 다시 시도합니다. | `app/scheduler.go`(`reconcile`, `recheckUnleased`) |

라벨은 작업마다 고유하므로 GitHub는 그 작업을 위해 만든 러너에 그 작업을 줍니다. 그래서 러너를 시작하기 전에 저장소, 브랜치, 풀, OS를 알고 그에 맞게 준비합니다. 같은 라벨을 쓰는 재실행이나 인덱스 없는 matrix 작업이 러너를 가져가는 경우는 대조에서 처리합니다.

## 3. runner scale set API

### 3.1 구성 요소

| 요소 | 내용 |
| --- | --- |
| scale set | 저장소, 조직, 엔터프라이즈 중 한 곳에 등록하는 러너 묶음입니다. 이름이 기본 라벨이고, 라벨을 여러 개 줄 수 있습니다. 이름은 러너 그룹 안에서 고유합니다. |
| 메시지 세션 | scale set 하나에 세션을 열고 메시지 큐를 long polling합니다. 메시지가 있으면 바로, 없으면 약 50초 뒤 202로 돌아옵니다. |
| 메시지 | `JobAvailable`, `JobAssigned`, `JobStarted`, `JobCompleted`. 응답 하나에 최대 50개이고, 항상 최신 `statistics`(`TotalAssignedJobs` 등)가 붙습니다. |
| 확인(ack) | 처리한 메시지는 `DeleteMessage`로 지웁니다. 지우지 않은 메시지는 다음 poll에 다시 옵니다. |
| acquire | `JobAvailable` 중 원하는 작업의 `runnerRequestId`를 `AcquireJobs`로 넘깁니다. 넘기지 않은 작업은 scale set에 배정되지 않습니다. |
| JIT 설정 | `generatejitconfig`는 scale set ID만 받습니다. 작업이나 라벨을 지정하지 않습니다. 러너는 scale set에 배정된 아무 작업이나 받습니다. |

메시지에는 `runnerRequestId`, `ownerName`, `repositoryName`, `jobId`(문자열), `jobWorkflowRef`, `jobDisplayName`, `workflowRunId`, `eventName`, `requestLabels`, 각 단계 시각이 있습니다([`types.go`](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/types.go)).

### 3.2 흐름

```text
GitHub Actions 서비스                        scale set 클라이언트(ARC 리스너 등)
  작업 대기(라벨 일치) ── JobAvailable ──▶  AcquireJobs(원하는 runnerRequestId)
  scale set에 배정    ── JobAssigned  ──▶  statistics.TotalAssignedJobs만큼 러너 유지
                                           GenerateJitRunnerConfig(scaleSetID) → 러너 시작
  유휴 러너에 배정     ── JobStarted   ──▶  (러너 이름으로 바쁜 러너 표시)
  끝                  ── JobCompleted ──▶  러너는 일회용이므로 사라짐
```

- ARC 리스너는 받은 `JobAvailable`을 전부 acquire하고, 러너 수를 `min(minRunners + TotalAssignedJobs, maxRunners)`로 맞춥니다. `JobStarted`는 그 러너를 지우지 않도록 표시하는 데만 씁니다([`scaler.go`](https://github.com/actions/actions-runner-controller/blob/7010989b8077c18245a907a78489cc18bc7df189/cmd/ghalistener/scaler/scaler.go)).
- 클라이언트 README는 개별 메시지 수로 규모를 정하지 말고 `statistics`를 쓰라고 합니다. 응답이 50개에서 잘리고, 같은 작업이 재배정되며 `JobAssigned`와 `JobCompleted(canceled)`를 최대 3번 반복할 수 있어서입니다([README](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/README.md#job-reassignment)).
- 배정된 작업을 아무 러너도 받지 않으면 24시간 뒤 배정이 풀립니다([ARC 개념](https://docs.github.com/en/actions/concepts/runners/actions-runner-controller)).

### 3.3 지원 상태와 변경 위험

| 항목 | 상태 | 출처 |
| --- | --- | --- |
| API 문서 | REST API 레퍼런스의 자체 호스팅 러너 항목에는 scale set, 메시지 세션, acquire 엔드포인트가 없습니다. JIT는 저장소·조직용 `generate-jitconfig`만 있습니다. | [REST: self-hosted runners](https://docs.github.com/en/rest/actions/self-hosted-runners) |
| 실제 엔드포인트 | 등록 토큰(REST) → `POST /actions/runner-registration`(`RemoteAuth`) → Actions 서비스 URL과 관리 토큰 → `_apis/runtime/runnerscalesets`, `api-version=6.0-preview` | [`client.go`](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/client.go) |
| 공식 클라이언트 | `github.com/actions/scaleset`. 2026-02-05에 공개 미리보기로 발표했습니다. "API는 안정적이지만 인터페이스와 예제는 바뀔 수 있다"고 적혀 있습니다. ARC를 대체하지 않으며, ARC가 scale set API의 참조 구현이라고 합니다. | [changelog 2026-02-05](https://github.blog/changelog/2026-02-05-github-actions-early-february-2026-updates/), [README](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/README.md), [pkg.go.dev](https://pkg.go.dev/github.com/actions/scaleset) |
| ARC와의 관계 | ARC master는 `actions/scaleset v0.5.0`을 직접 씁니다. 리스너가 이 라이브러리 위에 있습니다. GitHub는 Autoscaling Runner Sets 판 ARC의 최신 버전만 지원합니다. | ARC `go.mod`, [Support for ARC](https://docs.github.com/en/actions/concepts/runners/support-for-arc) |
| 클라이언트 변경 속도 | 태그 커밋 날짜 기준 v0.1.0(2026-02-05), v0.2.0(02-18), v0.3.0(04-14), v0.4.0(05-05), v0.5.0(10-23). README에는 지워진 옵션(`WithRetryableHTTPClint`, `WithTimeout`, `WithProxy` 등)의 대체표가 있습니다. | [README: Migrating from the transport options](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/README.md#migrating-from-the-transport-options) |
| Go 버전 | v0.4.0은 `go 1.25.3`, v0.5.0은 `go 1.27.3`을 요구합니다. Runquill의 `go.mod`는 `go 1.26.12`입니다. | 각 태그의 `go.mod` |
| GitHub 권장 | 자동 확장은 일회용 러너로 하라고 권합니다. `workflow_job` 웹훅 기반 자동 확장은 "웹훅 전달의 적시성에 기대므로 지연과 신뢰성 문제가 생길 수 있다"고 합니다. Kubernetes가 있으면 ARC를 권합니다. | [Autoscaling with self-hosted runners](https://docs.github.com/en/actions/hosting-your-own-runners/managing-self-hosted-runners/autoscaling-with-self-hosted-runners) |

변경 위험은 두 층입니다. 서버 API는 공개 계약이 아니어서 GitHub가 ARC와 클라이언트만 맞춰 바꿀 수 있습니다. 클라이언트를 쓰면 서버 변경은 흡수되지만, 클라이언트의 Go API와 최소 Go 버전을 따라가야 합니다. 클라이언트를 쓰지 않고 직접 구현하면 문서 없는 API를 소스로만 추적해야 합니다.

## 4. 비교

| 항목 | 지금(웹훅·폴러·작업별 JIT) | scale set API |
| --- | --- | --- |
| 지원 | 공개 REST API와 웹훅 | 문서 없는 Actions 서비스 API, 공개 미리보기 클라이언트 |
| 연결 | 웹훅은 들어오는 HTTPS, 폴링은 나가는 연결만 | 나가는 long polling만 |
| 워크플로 라벨 | 작업마다 고유한 식(`format(...)`), matrix는 `strategy.job-index` | 고정 이름이나 라벨(`runs-on: runquill`) |
| 러너와 작업 | 1:1, 러너를 시작하기 전에 작업을 앎 | scale set 안에서 아무 러너나 아무 작업 |
| 작업 식별 | REST workflow job ID | `runnerRequestId`, `jobId`(문자열, REST ID와의 관계 미확인) |
| 놓친 이벤트 | 폴링과 대조로 복구 | 서버 큐와 ack, 재연결하면 `statistics`로 현재 상태를 받음 |
| fork 방어 | 등록 전 검사, 남는 경쟁 조건이 있음 | acquire하지 않은 작업은 배정되지 않음 |
| 범위 | 저장소 또는 조직 러너 그룹 | 저장소, 조직, 엔터프라이즈(엔터프라이즈는 App 불가) |
| GHES | REST JIT를 지원하는 버전 | ARC는 3.9 이상, 라벨 여러 개는 3.18 이상과 기능 플래그 |

### 4.1 인증과 권한

| 범위 | scale set 권한 | Runquill 지금 |
| --- | --- | --- |
| 저장소 | App 저장소 권한 Administration 읽기·쓰기, Metadata 읽기 | Actions 읽기, Administration 읽기·쓰기. 같은 App으로 됩니다. |
| 조직 | App 조직 권한 Self-hosted runners 읽기·쓰기, Metadata 읽기 | 러너 그룹 모드가 이미 Self-hosted runners 읽기·쓰기를 요구합니다. |
| 엔터프라이즈 | GitHub App 불가, 클래식 PAT 필요 | 지원하지 않습니다. |

출처: [Authenticating to the GitHub API](https://docs.github.com/en/actions/tutorials/use-actions-runner-controller/authenticate-to-the-api), [Deploying runner scale sets](https://docs.github.com/en/actions/tutorials/use-actions-runner-controller/deploy-runner-scale-sets).

- 권한은 새로 늘지 않습니다. 다만 공개 저장소의 fork 검사와 작업 상태 확인은 계속 REST로 해야 하므로 Actions 읽기 권한도 그대로 필요합니다.
- 토큰 경로가 하나 늘어납니다. 설치 토큰으로 등록 토큰을 받고, 그것을 Actions 서비스 관리 토큰으로 바꿉니다. 클라이언트가 만료 전에 갱신합니다. 관리 토큰과 세션의 메시지 큐 토큰은 로그와 오류에 나오지 않게 해야 합니다. 클라이언트도 응답 본문에 토큰과 JIT 설정이 들어갈 수 있다고 경고합니다.
- 개인 계정에는 계정 단위 러너가 없습니다. 그래서 개인 계정 설치와, 러너 그룹 없이 저장소마다 러너를 등록하는 기본 설정은 저장소마다 scale set과 세션이 하나씩 필요합니다([§4.7](#47-운영-비용)).

### 4.2 라벨 모델

scale set은 이름이나 라벨로 `runs-on`과 일치합니다. 라벨 여러 개는 2026-02-05 changelog에서 클라이언트에 먼저 들어왔고, ARC는 0.14.0(2026년 3월 예정)부터라고 발표했습니다. 일치 규칙은 일반 자체 호스팅 러너처럼 작업의 라벨이 모두 있어야 하는 것으로 보이지만, scale set에 대해 명시한 문서는 찾지 못했습니다(**추정**). [Using ARC in a workflow](https://docs.github.com/en/actions/how-tos/manage-runners/use-actions-runner-controller/use-arc-in-a-workflow)

Runquill 기능 중 "러너를 시작하기 전에 작업을 안다"에 기대는 것과, scale set에서의 대안은 다음과 같습니다.

| 기능 | 지금 | scale set에서 |
| --- | --- | --- |
| 작업별 라벨 규칙 | `runquill-RUN-ATTEMPT-SUFFIX`, 작업마다 다른 접미사, matrix는 `strategy.job-index` | 필요 없습니다. 고정 라벨 하나면 되고 matrix도 그대로 씁니다. 대신 지금 워크플로는 모두 고쳐야 합니다. |
| 풀 선택 `pool__NAME__` | 라벨 안에서 고릅니다. | 풀마다 scale set이 따로 있어야 합니다. |
| OS 선택 `os__NAME__` | 라벨 안에서 고릅니다. | 풀 × OS 조합마다 scale set이 있어야 합니다. |
| 풀의 `repositories` 허용 목록 | 등록 전에 확인합니다. | acquire 전에 `repositoryName`으로 거를 수 있습니다. |
| 저장소별 캐시 볼륨(`cache: true`) | 그 저장소의 볼륨을 붙여 시작합니다. | 러너가 다른 저장소의 작업을 받을 수 있어 안전하지 않습니다. 저장소 범위 scale set에서만 유지됩니다. |
| `cache_writes: default_branch` | 실행의 브랜치와 이벤트를 보고 빈 캐시를 줄지 정합니다. | 같은 저장소 안에서도 러너와 작업이 바뀔 수 있습니다. 신뢰 등급마다 scale set을 나누고 acquire에서 `eventName`과 `jobWorkflowRef`로 걸러야 합니다. |
| 저장소별 러너 상한 | 배치할 때 셉니다. | acquire를 미루는 것으로만 할 수 있습니다. 미룬 작업이 다시 `JobAvailable`로 오는지는 확인하지 못했습니다(**추정**). |
| 작업별 크기(#117, 진행 중) | 작업을 보고 크기를 고릅니다. | 크기마다 scale set을 둬야 합니다. |
| 웜 러너 | 컨테이너를 먼저 띄우고, 배정 뒤 JIT 설정을 넣습니다. | `minRunners`처럼 등록까지 마친 유휴 러너를 둘 수 있어 더 단순합니다. |
| 패널의 작업 ↔ 러너 | 리스를 잡을 때 정해집니다. | `JobStarted`에서야 러너 이름으로 알 수 있습니다. |

고정 라벨은 사용자에게 분명한 이점입니다. 하지만 위 표의 대안을 모두 쓰면 scale set 수가 저장소 × 풀 × OS × 신뢰 등급으로 늘어납니다. 기능 몇 개(저장소별 캐시, 작업별 크기)는 저장소 범위가 아니면 지킬 수 없습니다.

작업마다 scale set을 만들어 지금 라벨을 그대로 쓰는 방법도 생각했습니다. 그러나 작업을 알려면 웹훅이나 폴링이 여전히 필요하고, scale set 생성과 세션 열기가 작업마다 늘어나 얻는 것이 없어 버렸습니다.

### 4.3 공개 저장소와 fork 정책

지금은 작업별 라벨을 예측할 수 있고 러너에 `self-hosted`, `Linux`, `X64`/`ARM64` 기본 라벨도 붙어서, fork 작업이 러너를 가져갈 수 있습니다. 그래서 등록 전에 fork 실행 거부, `all_external_contributors` 승인 정책 확인, 대기 중인 fork 실행 확인을 합니다. 검사와 러너가 작업을 받는 사이의 경쟁, 나중에 생기는 fork 작업은 남는 위험으로 문서에 적혀 있습니다([workflows.md](../workflows.md#how-runquill-keeps-fork-runs-off-your-runners)). 실행 하나에 승인 읽기 1번과 실행 목록 5번이 듭니다.

scale set에서는 acquire가 관문입니다. 클라이언트가 acquire한 작업만 scale set에 배정되므로, acquire 전에 `workflowRunId`로 실행을 읽어 fork 실행이면 acquire하지 않으면 됩니다([`listener.go`](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/listener/listener.go) 주석). 이렇게 하면 지금 남은 경쟁 조건이 구조적으로 사라지는 것으로 보입니다. 다만 다음은 확인하지 못했습니다(**추정**).

- scale set 러너에도 `self-hosted` 같은 기본 라벨이 붙는지, 그런 라벨만 요청한 작업이 scale set으로 가는지. ARC 문서는 scale set 이름과 `scaleSetLabels`로만 고르는 방법을 설명합니다.
- acquire하지 않은 작업이 얼마나 대기하는지. 24시간 배정 해제와 같은지, 다른 scale set으로 넘어가는지.

이 관문은 공개 저장소를 받는 배포에서 가장 큰 이점입니다. 그래도 공개 저장소 지원 자체가 선택 기능(`RUNQUILL_ALLOW_PUBLIC_REPOSITORIES`)이어서, 이것만으로 두 번째 아키텍처를 정당화하기는 어렵습니다. 도입하더라도 승인 정책 검사는 심층 방어로 유지합니다.

### 4.4 큐 의미

| 항목 | 지금 | scale set |
| --- | --- | --- |
| 중복 제거 | `job_id UNIQUE` upsert. 웹훅과 폴러가 같은 작업을 봐도 한 행입니다. | 메시지는 `messageId`, 작업은 `runnerRequestId`로 구분합니다. ack하지 않은 메시지는 다시 오고, 재배정은 같은 작업의 메시지를 반복합니다. 처리는 멱등이어야 합니다. 재배정 때 `runnerRequestId`가 그대로인지는 확인하지 못했습니다(**추정**). |
| 작업 ID | REST workflow job ID. 패널 링크, 단계 시각, 결론, 사용량이 이 키를 씁니다. | 메시지에 REST ID가 없습니다. `jobId`는 문자열이고 테스트에는 `"job-1"` 같은 값만 있습니다. Actions 서비스 내부 GUID로 보입니다(**추정**). `JobStarted` 뒤 `workflowRunId`의 작업 목록에서 `runner_name`으로 찾을 수 있습니다. 시작 전에는 REST ID로 확정할 수 없습니다. |
| 재시도 | 작업마다 `retry_at`, 실패 횟수에 따라 늘어나는 지연, 패널에 이유. 24시간 뒤 실패 처리 | GitHub가 재배정합니다. 클라이언트는 러너 수만 맞춥니다. 실패 이유가 작업이 아니라 scale set이나 러너에 붙습니다. |
| 지연 | [§4.5](#45-지연) | [§4.5](#45-지연) |
| 놓친 이벤트 | 30초 폴링, 대조의 `jobDetails`, `recheckUnleased` | 서버에 큐가 있습니다. 매니저가 다시 시작해도 세션을 열면 `statistics`를 받고, ack하지 않은 메시지를 다시 받습니다. 다만 응답이 50개에서 잘리므로 패널의 작업별 기록은 REST 보완이 필요합니다. |
| 리스 대조 | 작업마다 리스(`runner_name`). 5분 안에 작업을 받지 않은 러너는 등록을 지우고 리스를 풀며 실패로 셉니다. | 리스가 러너 단위가 됩니다. 유휴 러너는 실패가 아니라 용량입니다. 바쁜 러너는 `JobStarted`로 알고, 지울 때 `JobStillRunning` 오류를 처리합니다. 지금의 "받지 못한 러너 = 실행 실패" 의미와 알림(`launch_failing`)을 다시 정의해야 합니다. |

### 4.5 지연

측정하지 않았습니다. 구조로 어림하면 다음과 같습니다.

| 경로 | 작업 대기 → 러너 시작 |
| --- | --- |
| 웹훅 | 웹훅 전달(보통 수 초, 보장 없음) + 스케줄러 주기 최대 2초 + 등록 전 REST 확인(공개 저장소는 승인 정책 1번과 실행 목록 5번이 더 듦) + REST JIT + 컨테이너 시작 |
| 폴링만 | 위에서 웹훅 대신 최대 30초 + 실행·작업 목록 조회 |
| scale set | long poll이 바로 반환 + acquire + Actions 서비스 JIT + 컨테이너 시작. 등록까지 마친 유휴 러너가 있으면 GitHub가 바로 배정합니다. |

웹훅을 받을 수 있는 배포에서는 차이가 작습니다. 차이가 큰 곳은 들어오는 연결을 열 수 없어 폴링만 쓰는 배포입니다. 그런 배포는 `RUNQUILL_POLL_INTERVAL`을 줄이는 것으로 일부 메울 수 있습니다. REST 사용량은 줄어들 것으로 보입니다. Actions 서비스 호출이 REST rate limit에 들어가는지는 확인하지 못했습니다(**추정**). 클라이언트는 이 호출에도 429와 `Retry-After`를 처리합니다.

GitHub는 할당된 작업을 60초 안에 러너가 가져가지 않으면 다시 대기열에 넣는다고 설명합니다([Autoscaling with self-hosted runners](https://docs.github.com/en/actions/hosting-your-own-runners/managing-self-hosted-runners/autoscaling-with-self-hosted-runners)). K3s에서 이미지를 처음 받느라 시작이 늦으면 scale set에서도 재배정이 반복됩니다. 규모를 `statistics`로 맞추면 동작은 맞지만 메시지가 늘어납니다.

### 4.6 GHES와 사설 저장소 정책

- ARC는 GHES 3.9 이상에서 지원합니다([Support for ARC](https://docs.github.com/en/actions/concepts/runners/support-for-arc)).
- scale set 라벨 여러 개는 GHES 3.18 이상에서 기능 플래그 `DistributedTask.AllowRunnerScaleSetCustomLabels`가 켜져 있어야 합니다. 3.18~3.20은 기본으로 꺼져 있고 3.21부터 켜져 있습니다. 꺼져 있으면 추가 라벨은 조용히 버려지고 이름만 라벨이 됩니다([README: GHES](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/README.md#github-enterprise-server)). 풀·OS를 라벨로 나누려면 이 플래그가 필요하고, 없으면 scale set 이름으로 나눠야 합니다.
- 클라이언트는 웹 URL에서 API 주소를 만듭니다. `github.com`은 `api.github.com`, `*.ghe.com`은 `api.HOST`, 그 밖은 `HOST/api/v3`입니다([`config.go`](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/config.go)). 따로 지정하는 옵션이 없어서, Runquill의 `RUNQUILL_GITHUB_API_URL`(다른 API 주소)은 그대로 쓸 수 없습니다. 사용자 HTTP 전송 계층에서 주소를 바꾸는 우회는 가능해 보입니다(**추정**).
- Runquill의 GHES 지원은 아직 실제 인스턴스가 아니라 로컬 대역으로만 시험했습니다([install.md](../install.md#use-github-enterprise-server)). 문서 없는 API를 GHES 여러 버전에서 확인하는 비용이 더해집니다.
- 사설 저장소 전용 정책은 유지할 수 있습니다. 저장소 범위 scale set은 받아들이는 저장소에만 만들고, 조직 범위는 공개 저장소를 막은 러너 그룹에 둡니다. 메시지에는 저장소 공개 여부가 없으므로 acquire 전에 지금처럼 REST로 저장소 자격(`eligible`)을 확인합니다.

### 4.7 운영 비용

- **scale set 생명주기.** 만들기, 라벨 갱신, 지우기를 Runquill이 맡아야 합니다. scale set은 저장소나 조직의 러너 설정 화면에 보입니다. Runquill을 지우거나 이전 버전으로 되돌리면 남은 scale set을 따로 치워야 합니다.
- **세션 수.** scale set마다 long poll 연결 하나입니다. 개인 계정의 "All repositories" 설치에서는 저장소 수 × 풀 × OS만큼 연결이 생기고, 저장소가 늘면 scale set도 만들어야 합니다.
- **세션 하나.** 클라이언트는 409를 `ConflictError`로 분류합니다. 같은 scale set에 두 번째 세션을 열면 거부되는 것으로 보입니다(**추정**, 공식 문서 없음). 서비스를 다시 만들 때는 종료하면서 세션을 닫아야 하고, 닫지 못한 세션이 만료될 때까지 새 매니저가 기다릴 수 있습니다.
- **의존성.** 클라이언트 v0.5.0을 쓰려면 Go를 1.27.3 이상으로 올려야 합니다. 직접 구현하면 문서 없는 API를 소스로 따라가야 합니다.

## 5. 함께 쓰기와 이전

- **함께 쓰기는 가능합니다.** GitHub는 라벨로 경로를 고르므로, 한 저장소나 조직에 작업별 JIT 러너와 scale set을 같이 둘 수 있습니다. `runquill-RUN-…` 라벨은 지금 경로로, 고정 라벨은 scale set 경로로 갑니다. 기존 워크플로는 바꾸지 않아도 됩니다. 한 매니저가 두 수신기를 같이 돌리는 형태가 됩니다.
- **수신부만 바꾸는 이전은 없습니다.** [§1](#1-결론)과 같은 이유로, 기존 워크플로를 scale set으로 옮기려면 `runs-on`을 고정 라벨로 바꿔야 합니다. 패널의 **Migrate** 화면이 `runs-on`만 바꾸므로 같은 방식으로 도울 수 있습니다.
- **큐 업그레이드.** 기존 `jobs` 표와 리스는 그대로 두고 표를 더합니다. 예: `scale_sets`(범위, ID, 이름, 라벨, 풀, OS, 러너 그룹), `scale_set_runners`(이름, scale set, 러너 ID, 호스트, 상태, `runnerRequestId`). scale set 작업은 REST ID를 찾은 뒤에 `jobs`에 넣어 중복 제거 키를 지킵니다. 이전 버전(v1.1.0 등)은 모르는 표를 무시하므로 데이터는 깨지지 않지만, 되돌린 매니저는 남은 scale set과 등록된 러너를 치우지 못합니다. 되돌리기 전 정리 명령이 필요합니다.
- **백업.** scale set 표는 백업에 넣어도 됩니다. 이름으로 다시 찾을 수 있으므로 빠져도 복구됩니다. 세션과 메시지 큐 토큰은 넣지 않습니다.
- **K3s.** Kubernetes에서 고정 라벨이 필요한 팀은 지금도 ARC를 Runquill 옆에 둘 수 있습니다. 라벨이 겹치지 않으면 서로 간섭하지 않습니다.

## 6. 권고와 다시 검토할 조건

### 6.1 권고

**보류.** 지금 경로를 유지하고 코드를 바꾸지 않습니다. 부분 도입(실험 수신기)도 지금은 하지 않습니다. 이유는 [§1](#1-결론)과 같습니다. 특히 작업별 준비(캐시, 크기, 풀·OS)를 지키려면 scale set이 저장소 × 풀 × OS로 늘어나고, 문서 없는 미리보기 API와 Go 버전 상향을 함께 떠안아야 합니다.

### 6.2 다시 검토할 조건

다음 중 하나가 생기면 다시 봅니다.

1. scale set API가 REST 레퍼런스에 문서화되거나, `actions/scaleset`이 미리보기를 벗어납니다.
2. Runquill이 다른 이유로 Go 1.27 이상으로 올라갑니다.
3. 고정 라벨 요구가 반복해서 들어옵니다. 예: 워크플로 식이 어렵다는 피드백, 재사용 워크플로에서 Runquill 라벨을 쓰고 싶다는 요청.
4. 공개 저장소 사용자가 늘어나 fork 경쟁 조건을 구조적으로 막을 필요가 커집니다.
5. GitHub가 웹훅 기반 자동 확장이나 REST `generate-jitconfig`를 줄이거나 바꾼다고 발표합니다.

### 6.3 다시 검토할 때의 출발점

**S0 스파이크(병합하지 않음).** 별도 모듈과 비공개 시험 저장소, github.com, Docker 호스트 하나로 [§8](#8-확인하지-못한-것)의 질문에 답합니다.

- `jobId`와 REST workflow job ID의 관계
- 재배정 때 `runnerRequestId`가 유지되는지
- 기본 라벨 일치 여부
- acquire하지 않은 작업의 행방
- 두 번째 세션의 409
- rate limit 소비
- 지연: 같은 워크플로 50번을 웹훅, 폴링, scale set으로 돌려 대기 → 시작 p50·p95를 비교합니다.

S0의 답이 좋으면 다음 모양으로 부분 도입을 설계합니다.

| 단계 | 내용 |
| --- | --- |
| S1 실험 수신기 | `RUNQUILL_EXPERIMENTAL_SCALE_SETS`로 켭니다. 조직 러너 그룹 모드만, 사설 저장소만, 캐시 없는 풀마다 scale set 하나(라벨 `runquill-POOL`). 수신 → acquire 전 자격 확인 → `statistics`로 러너 수 유지 → `JobStarted`에서 REST ID를 찾아 `jobs`에 기록. 처리를 DB에 커밋한 뒤에 ack합니다. |
| S2 대조와 표시 | 러너 단위 리스와 대조, 종료할 때 세션 닫기, scale set 정리 명령, `runquill status`·`doctor`·패널 표시, 영어·한국어 문서. |
| S3 공개 저장소 | acquire 전에 fork 실행과 승인 정책을 확인합니다. 저장소 범위 scale set으로 넓힙니다. |

시험 방법은 다음과 같습니다.

- `httptest`로 Actions 서비스를 흉내 냅니다. 등록 토큰 교환, 세션 생성·갱신·409, 202 빈 응답, 메시지 묶음, acquire, JIT를 다룹니다.
- 같은 메시지를 다시 받을 때의 멱등성을 시험합니다. 재배정(`JobAssigned` → `JobCompleted(canceled)` 반복), 50개에서 잘린 응답, 매니저 재시작 뒤 `statistics`로 이어 가기를 포함합니다.
- ack 순서를 시험합니다. DB 커밋 전에 실패하면 ack하지 않아 다시 받아야 합니다.
- 두 수신기를 같이 돌릴 때 `jobs.job_id` 중복이 생기지 않는지 확인합니다.
- 비공개 시험 저장소에서 통합 시험을 합니다. 실제 토큰과 JIT 설정은 로그와 출력에 남기지 않습니다.

## 7. 지금 바꾸지 않는 것

- 웹훅, 폴러, 작업별 라벨 규칙, `jobs` 스키마, 리스 대조, 공개 저장소 검사.
- 문서. 이 검토는 사용자에게 보이는 동작을 바꾸지 않으므로 영어·한국어 안내서는 그대로 둡니다.

## 8. 확인하지 못한 것

아래는 공식 문서나 소스에서 근거를 찾지 못해 추정으로 남긴 것입니다.

1. 메시지의 `jobId`가 REST workflow job ID와 같은 값인지. 문자열 형식으로 보아 내부 GUID로 추정합니다.
2. 재배정 때 `runnerRequestId`가 바뀌는지.
3. scale set 러너에 `self-hosted`, `Linux`, `X64` 기본 라벨이 붙는지, 그런 라벨만 요청한 작업이 scale set에 배정되는지.
4. scale set의 라벨 일치가 일반 러너처럼 "작업의 라벨이 모두 있어야 함"인지.
5. acquire하지 않은 `JobAvailable` 작업이 얼마나 남는지, 다시 알림이 오는지, 다른 scale set으로 넘어가는지.
6. 같은 scale set에 두 번째 세션을 열면 409로 거부되는지, 닫지 않은 세션은 언제 만료되는지.
7. Actions 서비스 호출이 REST rate limit에 들어가는지.
8. ARC 0.14.0 다중 라벨 changelog 항목의 원문. 2026-02-05 changelog의 예고만 확인했습니다.
9. 실제 지연. 세 경로 모두 측정하지 않았습니다.

## 9. 출처

- GitHub changelog: [GitHub Actions: Early February 2026 updates](https://github.blog/changelog/2026-02-05-github-actions-early-february-2026-updates/)
- GitHub Docs: [Actions Runner Controller](https://docs.github.com/en/actions/concepts/runners/actions-runner-controller), [Support for ARC](https://docs.github.com/en/actions/concepts/runners/support-for-arc), [Authenticating to the GitHub API](https://docs.github.com/en/actions/tutorials/use-actions-runner-controller/authenticate-to-the-api), [Deploying runner scale sets](https://docs.github.com/en/actions/tutorials/use-actions-runner-controller/deploy-runner-scale-sets), [Using ARC in a workflow](https://docs.github.com/en/actions/how-tos/manage-runners/use-actions-runner-controller/use-arc-in-a-workflow), [Using self-hosted runners in a workflow](https://docs.github.com/en/actions/how-tos/manage-runners/self-hosted-runners/use-in-a-workflow), [Autoscaling with self-hosted runners](https://docs.github.com/en/actions/hosting-your-own-runners/managing-self-hosted-runners/autoscaling-with-self-hosted-runners), [REST: self-hosted runners](https://docs.github.com/en/rest/actions/self-hosted-runners)
- `actions/scaleset` `a7e9c70`: [README](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/README.md), [`client.go`](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/client.go), [`session_client.go`](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/session_client.go), [`types.go`](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/types.go), [`config.go`](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/config.go), [`listener/listener.go`](https://github.com/actions/scaleset/blob/a7e9c70a89781341d40d212a16111335165af37d/listener/listener.go), [`examples/dockerscaleset`](https://github.com/actions/scaleset/tree/a7e9c70a89781341d40d212a16111335165af37d/examples/dockerscaleset), [pkg.go.dev](https://pkg.go.dev/github.com/actions/scaleset)
- `actions/actions-runner-controller` `7010989`: [`cmd/ghalistener/scaler/scaler.go`](https://github.com/actions/actions-runner-controller/blob/7010989b8077c18245a907a78489cc18bc7df189/cmd/ghalistener/scaler/scaler.go), [`go.mod`](https://github.com/actions/actions-runner-controller/blob/7010989b8077c18245a907a78489cc18bc7df189/go.mod), [`docs/gha-runner-scale-set-controller/README.md`](https://github.com/actions/actions-runner-controller/blob/7010989b8077c18245a907a78489cc18bc7df189/docs/gha-runner-scale-set-controller/README.md)
- Runquill: `app/webhook.go`, `app/poller.go`, `app/queue.go`, `app/scheduler.go`, `app/github.go`, `app/github_org.go`, `app/warm.go`, `internal/route/selectors.go`, [workflows.md](../workflows.md), [install.md](../install.md)
