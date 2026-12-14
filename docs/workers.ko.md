# Docker 워커와 풀

[Runquill README](../README.ko.md) · [English](workers.md)

## Docker 작업 서버 추가

매니저 한 대가 사용할 Docker 엔진을 `.env`에 나열합니다. 각 서버는 Linux의 rootful Docker, cgroup v2, Docker 소켓에 접근할 수 있는 SSH 계정이 필요합니다. `RUNQUILL_RUNNER_IMAGE`에 해당하는 이미지는 매니저가 이 연결로 각 서버에 받습니다. 전용 SSH 키를 쓰고, `known_hosts`를 채울 때 서버의 호스트 키를 확인합니다.

```dotenv
RUNQUILL_DOCKER_HOSTS=local,ssh://builder@worker.example.com
RUNQUILL_MAX_RUNNERS=3
RUNQUILL_DOCKER_HOST_LIMITS=local=2,ssh://builder@worker.example.com=1
RUNQUILL_SSH_DIR=/path/to/runquill-ssh
```

지정한 디렉터리에 전용 SSH 키, `known_hosts`, SSH `config`를 넣습니다. `config`에는 `IdentityFile /root/.ssh/id_ed25519`처럼 컨테이너 안의 키 경로와 `BatchMode yes`, `StrictHostKeyChecking yes`를 설정합니다.

`.env`의 `COMPOSE_FILE` 줄에서 이미 나열된 파일 뒤에 SSH 오버레이를 추가합니다. 그러면 [업그레이드](operations.ko.md#업그레이드)를 포함한 모든 일반 `docker compose` 명령이 이 오버레이를 계속 씁니다. 이 줄이 없는 설치에서는 [Runquill 운영](operations.ko.md)에 설명한 대로 추가합니다. 예를 들어 패널을 쓴다면 `COMPOSE_FILE=compose.yaml:compose.panel.yaml:compose.ssh.yaml`입니다. 매니저를 소스에서 빌드한다면 `--no-build`를 뺍니다.

```sh
docker compose up -d --no-build
docker compose exec manager runquill doctor
```

매니저는 배정 가능한 서버 중 사용 중인 슬롯이 가장 적은 곳에 새 러너를 배치합니다. `RUNQUILL_MAX_RUNNERS`는 1부터 1000 사이의 전체 한도이고(더 큰 값은 경고와 함께 1000으로 낮춥니다), `RUNQUILL_DOCKER_HOST_LIMITS`는 서버별 한도입니다. 서버별 설정에서는 `RUNQUILL_DOCKER_HOSTS`에 적은 서버 이름을 그대로 씁니다.

서버 연결이 끊기면 해당 서버의 러너 리스와 마지막으로 확인한 미추적 러너 슬롯을 전체 한도에 반영합니다. 정상 서버는 남는 슬롯으로 작업을 계속 받습니다. 연결한 적이 없는 서버의 슬롯은 서버별 한도만큼 예약하며, 서버별 한도가 없으면 전체 한도만큼 예약합니다.

정비 전 `cordon`을 실행하면 해당 서버의 새 작업 배정이 멈추고 기존 작업은 계속 실행됩니다. `status`에서 서버 연결 상태, 정비 상태, 슬롯 사용량을 확인할 수 있습니다. 서버를 목록에서 빼기 전에는 해당 서버의 슬롯이 모두 비었는지 확인하세요. 새 작업을 다시 받으려면 `uncordon`을 실행합니다. 정비 상태는 대기열 볼륨에 저장되므로 매니저를 재시작해도 유지됩니다.

```sh
docker compose exec manager runquill host cordon ssh://builder@worker.example.com
docker compose exec manager runquill status
docker compose exec manager runquill host uncordon ssh://builder@worker.example.com
```

### 제거한 워커 정리하기

스케줄러는 자신이 운영하는 호스트의 리스만 확인합니다. 서버가 고장 나는 등의 이유로 러너가 슬롯을 차지한 채 워커를 `RUNQUILL_DOCKER_HOSTS`나 **설정**에서 빼면, 그 호스트의 러너 리스와 마지막으로 확인한 미추적 슬롯이 계속 `RUNQUILL_MAX_RUNNERS`에 포함됩니다. `runquill doctor`는 이런 호스트를 경고하고 정리 명령을 알려 줍니다.

```sh
docker compose exec manager runquill host forget --dry-run ssh://builder@old.example.com
docker compose exec manager runquill host forget ssh://builder@old.example.com
```

- 현재 설정(`status`가 보여 주는 것처럼 저장된 설정 우선)에 없는 호스트만 받습니다. 먼저 설정에서 호스트를 빼세요.
- 리스마다 먼저 러너의 GitHub 등록을 삭제해 러너가 더 이상 작업을 받지 못하게 하고, GitHub의 작업 상태를 기록한 뒤 리스를 해제합니다. 대기 중이던 작업은 다른 호스트에서 다시 시도됩니다. GitHub가 busy로 보고하는 러너는 리스를 유지하고 명령은 종료 코드 1로 끝납니다. 그 작업이 끝난 뒤 다시 실행하세요.
- 호스트를 가리키는 리스가 남지 않으면 미추적 슬롯과 cordon을 포함한 호스트 저장 상태를 삭제하고, 패널 감사 기록에 매니저를 행위자로 `host.forget`을 남깁니다.
- `--dry-run`은 GitHub에 러너 상태를 물어보고 아무것도 바꾸지 않은 채 할 일을 출력합니다.
- `host cordon`처럼 매니저 옆에서 실행합니다. 같은 대기열 데이터베이스를 쓰므로 매니저를 멈출 필요가 없습니다. 연결할 수 없는 서버에서 아직 실행 중인 컨테이너는 지우지 않으므로 그 서버에서 정리하세요.

NAT 뒤에 있는 워커는 HTTPS로 매니저에 연결하는 [아웃바운드 워커](outbound-workers.ko.md)로 추가합니다.

## 워커 풀로 작업 분리

`.env`에 `RUNQUILL_WORKER_POOLS` JSON 객체를 설정하면 워커 풀을 사용합니다. 키는 풀 이름이고, `hosts`에는 `RUNQUILL_DOCKER_HOSTS`에 적은 이름을 그대로 사용합니다. 호스트는 풀 하나에 속하고, 목록에 없는 호스트는 `default` 풀에 속합니다. 풀 설정은 `default`에도 적용할 수 있습니다.

```dotenv
RUNQUILL_WORKER_POOLS='{"build":{"hosts":["ssh://builder@worker.example.com"],"repositories":["you/project"],"cpus":4,"memory_mib":8192}}'
```

`repositories`에 입력한 저장소만 해당 풀을 사용합니다. 필드를 생략하면 조건을 충족하는 모든 저장소가 접근할 수 있고, 빈 목록을 설정하면 어느 저장소도 접근할 수 없습니다. `cpus`와 `memory_mib`는 새 러너 컨테이너에 적용되는 Docker 자원 한도이며, 생략하면 Docker 기본값을 사용합니다. `cpus`는 `1.5`나 `0.25`처럼 소수점 아래 두 자리까지 쓸 수 있습니다. 패널은 그보다 정밀한 값을 받지 않습니다. `RUNQUILL_WORKER_POOLS`의 값이나 이전 버전이 저장한 값이 더 정밀하면 매니저가 시작할 때 경고와 함께 올림하며, 호스트의 CPU 수가 풀의 `cpus`보다 적으면 Docker가 그 러너를 시작하지 않으므로 `runquill doctor`가 그 호스트를 실패로 보고합니다. `pids_limit`는 러너가 쓸 수 있는 프로세스 ID 수를 제한해, 한 작업의 포크 폭탄이 호스트의 프로세스 ID를 모두 쓰지 못하게 합니다. 이 값을 설정하지 않은 풀에도 기본값 `16384`가 적용됩니다. 스레드도 하나씩 세며, Docker-in-Docker에서는 내부 Docker 데몬, containerd, 모든 작업 컨테이너와 서비스 컨테이너가 러너의 한도를 함께 씁니다. 한도에 닿은 작업은 `fork: Resource temporarily unavailable`이나 `pthread_create failed` 같은 오류로 실패하며, Runquill은 원인을 따로 표시하지 않습니다. 브라우저를 여러 개 띄우거나 Bazel, Gradle, JVM 서비스를 쓰는 등 병렬성이 높은 빌드라면 `1`부터 `4194304` 사이의 더 큰 값으로 올리거나, `-1`로 엔진 기본값(보통 무제한)을 그대로 두세요. 아웃바운드 워커는 업그레이드한 뒤부터 기본값을 적용합니다. K3s는 워커 풀을 쓰지 않아 러너별 프로세스 한도를 두지 않으므로 kubelet의 `podPidsLimit`을 사용하세요. 선택 항목인 `image`로 풀마다 다른 Runquill 호환 이미지를 지정할 수 있습니다. 매니저가 풀의 각 호스트에 이 이미지를 받습니다. 레지스트리에 없는 이미지라면 해당 호스트에서 직접 빌드합니다. 전체 동시 실행 한도와 서버별 슬롯 한도도 적용됩니다.

작업 라벨의 접미사에 풀 이름을 지정합니다. 풀 접두사가 없는 작업은 `default`를 사용합니다. 매트릭스 빌드라면 작업별 라벨을 구분하는 `strategy.job-index`도 포함합니다.

```yaml
runs-on: ${{ format('runquill-{0}-{1}-pool__build__compile-{2}', github.run_id, github.run_attempt, strategy.job-index) }}
```

대기 작업은 요청한 풀의 슬롯을 사용하며, 한 풀의 슬롯이 다 차도 다른 풀에서 작업을 시작할 수 있습니다. 서로 다른 신뢰 수준의 작업을 운영할 때는 전용 워커를 배치하고 해당 풀에 접근할 저장소를 제한하세요.

라벨에 설정되지 않은 풀을 지정했거나 풀이 허용하지 않는 저장소라면 작업은 `worker pool "build" is not configured` 같은 재시도 이유와 함께 대기합니다. 패널의 **설정**에서 풀을 고치면 매니저를 재시작하지 않아도 이후 스케줄링에서 작업이 시작됩니다. 실패로 기록되는 경우는 24시간 기한이 지났을 때뿐입니다.

풀에는 다음 열한 가지 선택 항목도 쓸 수 있습니다.

```dotenv
RUNQUILL_WORKER_POOLS='{"lint":{"hosts":["local"],"privileged":false,"cache":true,"cache_writes":"default_branch","max_per_repository":2,"images":["ubuntu22.04"]}}'
```

- `privileged`의 기본값은 `true`이며, 러너마다 자체 Docker 데몬을 실행합니다. 런타임이 `sysbox-runc`일 때를 제외하고 `--privileged`를 붙입니다. `false`로 설정하면 러너를 UID 1001로 실행하고 모든 capability를 제거하며 `no-new-privileges`를 적용합니다. 이 풀의 작업은 `docker`, 서비스 컨테이너, 작업 컨테이너, `sudo`를 사용할 수 없습니다. 이런 풀에 사용자 지정 `image`를 쓰려면 `/home/runner`를 소유한 UID 1001 러너 사용자가 이미지에 있어야 합니다.
- `cache: true`는 `runquill-cache-<저장소 ID>`라는 Docker 볼륨을 `/home/runner/.cache`에 마운트합니다. 같은 호스트의 같은 저장소 작업은 패키지와 빌드 도구 캐시를 공유하며, 러너가 이 볼륨으로 옮기는 npm, Go 모듈, NuGet, Bun 캐시도 여기에 포함됩니다. `RUNNER_TOOL_CACHE` 경로인 `/home/runner/.cache/tools`에는 저장소, 이미지 ID, 플랫폼별 볼륨을 따로 마운트하므로 `actions/setup-*`가 받은 도구는 같은 이미지를 쓰는 작업에서 재사용합니다. 각 호스트는 자체 볼륨을 유지합니다. 로컬과 SSH 호스트에서는 매니저가 30일 동안 러너가 쓰지 않은 볼륨을 삭제합니다. 목록은 `docker volume ls -f label=io.runquill.cache=1`로 확인합니다. [도구 캐시와 정리](runner-images.ko.md#도구-캐시) · [Docker 빌드 레이어 캐시](workflows.ko.md#다음-작업에서-docker-빌드-레이어-재사용)
- `cache_writes`는 `cache: true`나 `docker_store: true` 풀에서 공유 캐시 볼륨과 Docker 저장소를 쓸 작업을 정합니다. `all`은 모든 작업이 읽고 쓰게 합니다. `default_branch`는 기본 브랜치 실행에만 이를 주고, 나머지 작업은 빈 캐시와 빈 Docker 저장소로 시작합니다. 생략하면 비공개 저장소는 `all`, 공개 저장소는 `default_branch`를 씁니다. [공유 캐시 보호](#공유-캐시-보호)
- `docker_store`, `docker_store_volumes`, `docker_store_max_gb`는 Docker-in-Docker 러너의 이미지와 빌드 캐시를 같은 호스트의 같은 저장소 작업 사이에 유지합니다. `docker_store`의 기본값은 `false`입니다. [작업 간 Docker 이미지 유지](#작업-간-docker-이미지-유지)
- `runtime`은 실험 기능입니다. `sysbox-runc`로 설정하면 풀의 러너를 Sysbox에서 시작하므로 Docker-in-Docker가 `--privileged` 없이 실행됩니다. 생략하면 엔진의 기본 런타임을 씁니다. [특권 없이 Docker-in-Docker 실행](#특권-없이-docker-in-docker-실행)
- `egress`는 실험 기능입니다. `{"allow":["registry.npmjs.org","*.docker.io"]}`처럼 설정하면 Docker 워커에 있는 풀의 러너가 프록시를 거쳐 그 호스트와 GitHub에만 접속합니다. 생략하면 기본 네트워크를 씁니다. [러너 외부 접속 제한](#러너-외부-접속-제한)
- `max_per_repository`는 해당 풀에서 저장소 하나가 사용할 수 있는 러너 수를 제한하며, 그 풀에서는 `RUNQUILL_MAX_PER_REPOSITORY`보다 우선합니다. 둘 다 없으면 저장소 하나가 빈 슬롯을 모두 쓸 수 있습니다.
- `images`는 풀의 작업이 `os__NAME__`으로 고를 수 있는 [러너 OS](workflows.ko.md#러너-os-선택) 이름 목록입니다. 생략하면 모든 이름을 허용합니다.
- `sizes`는 풀의 작업이 `size__NAME__`으로 고를 수 있는 [러너 크기](#작업마다-더-크거나-작은-러너-쓰기)와 각 크기의 `cpus`, `memory_mib`입니다.

`privileged: false`, `cache: true`, `cache_writes`, `runtime`, `egress`, `docker_store` 중 하나를 설정한 풀의 [아웃바운드 워커](outbound-workers.ko.md)는 매니저와 같은 Runquill 릴리스를 실행해야 합니다. 이전 버전 에이전트는 이 설정이 담긴 러너 작업을 거부하므로 매니저와 함께 워커도 업그레이드하세요. [`keep_failed_minutes`와 `keep_failed_max`](#실패한-러너를-디버깅용으로-남겨-두기)는 업그레이드가 필요 없습니다. 러너를 남길지는 매니저가 정하며 이 값을 워커에 보내지 않습니다.

관리자 패널의 풀 편집기에서 Docker-in-Docker, 공유 캐시, Docker 이미지 유지와 저장소 수·크기 한도, 실험 기능인 컨테이너 런타임과 외부 접속 허용 목록, 허용할 러너 OS 이름, [러너 크기](#작업마다-더-크거나-작은-러너-쓰기), `warm`, `warm_max_idle_minutes`, `warm_schedule`, `warm_timezone`, `keep_failed_minutes`, `keep_failed_max`를 설정할 수 있습니다. 저장할 때 `cache_writes`와 `max_per_repository` 값은 유지됩니다. 패널에서 설정을 한 번 저장하면 그 값이 `RUNQUILL_WORKER_POOLS`보다 우선합니다.

### 공유 캐시 보호

`cache_writes`가 `all`이면 한 호스트에서 실행되는 저장소의 모든 작업이 같은 캐시 볼륨에 씁니다. 그러면 풀 리퀘스트 작업이 바꿔 둔 패키지나 도구를 나중에 기본 브랜치 작업이 실행할 수 있습니다. `"cache_writes":"default_branch"`이면 워크플로 실행이 다음 조건을 모두 만족할 때만 작업이 저장소의 공유 캐시 볼륨을 마운트합니다.

- 이벤트가 `push`, `schedule`, `workflow_dispatch` 중 하나입니다.
- 실행의 head 브랜치가 저장소의 기본 브랜치입니다.
- 실행의 head 저장소가 그 저장소 자신입니다.

나머지 작업은 대신 `/home/runner/.cache`에 빈 익명 볼륨을 받으며, 캐시 변수와 `RUNNER_TOOL_CACHE`는 같게 설정됩니다. [`docker_store`](#작업-간-docker-이미지-유지) 풀에서는 Docker 저장소 대신 빈 Docker 데이터 루트를 받습니다. `pull_request`, `pull_request_target`, `merge_group`, `issue_comment`, `workflow_run`, 다른 브랜치로의 push가 여기에 해당합니다. 도구는 평소처럼 이 볼륨에 쓰고, 엔진이 러너와 함께 볼륨을 지우므로 여기에 쓴 내용은 다른 작업에 남지 않습니다. 이 작업은 공유 캐시를 읽지도 않습니다. 읽기 전용 마운트를 쓰지 않은 이유는 npm, Go, `actions/setup-*`가 캐시에 쓰지 못하면 실패하고, 특권 러너는 읽기 전용 마운트를 쓰기 가능으로 다시 마운트할 수 있기 때문입니다.

Runquill은 러너를 등록하기 직전에 판단합니다. 이벤트, head 브랜치, head 저장소는 GitHub 워크플로 실행 API에서, 기본 브랜치는 저장소 API에서 설치 토큰으로 읽습니다. 작업이 실행하는 어떤 코드도 이 값을 바꿀 수 없습니다. GitHub는 러너가 가진 레이블만 요청한 저장소의 대기 중인 작업이면 어느 것에나 러너를 주므로, 기본 브랜치 실행이면 Runquill은 저장소의 끝나지 않은 워크플로 실행과 그 작업도 조회합니다. 러너에는 작업 레이블 외에도 GitHub가 모든 self-hosted 러너에 붙이는 `self-hosted`, `Linux`, 그리고 `X64` 또는 `ARM64` 레이블이 있습니다. 캐시에 쓸 수 없는 실행에 `runs-on: self-hosted`나 같은 Runquill 레이블처럼 레이블이 대소문자 구분 없이 모두 이 안에 드는 미완료 작업이 있으면 그 작업은 대신 빈 캐시를 받습니다. 풀의 실행마다 실행 조회 한 번이 들고, 기본 브랜치 실행이면 실행 목록 조회 다섯 번과 캐시에 쓸 수 없는 미완료 실행마다 작업 목록 조회가 더 듭니다. 조회에 실패하면 작업은 기다렸다가 다시 시도합니다.

- 검사와 러너가 작업을 받는 사이 몇 초 동안 같은 레이블이나 이 기본 레이블만 요청한 작업은 여전히 공유 캐시를 받을 수 있습니다.
- GitHub는 실행의 head 브랜치가 브랜치인지 태그인지 알려 주지 않습니다. 쓰기 권한이 있는 사람이 기본 브랜치와 이름이 같은 태그를 푸시하면 기본 브랜치로 취급됩니다. 태그 룰셋으로 그런 태그를 막으세요.
- `--privileged`로 시작한 러너의 작업은 호스트의 공유 볼륨에 접근할 수 있습니다. 악의적인 작업까지 막아야 한다면 `privileged: false`를 쓰세요.
- 아웃바운드 워커는 이 릴리스가 필요합니다. 이전 버전 에이전트는 작업을 거부하고, 작업은 워커를 업그레이드할 때까지 다시 시도합니다.

### 작업 간 Docker 이미지 유지

Docker-in-Docker 러너는 빈 데이터 루트로 자체 `dockerd`를 시작하므로, 작업마다 이미지를 다시 받고 레이어를 다시 빌드합니다. 풀에 `docker_store`를 설정하면 그 데이터 루트인 `/var/lib/docker`를 호스트의 볼륨에 유지합니다. 작업이 받거나 빌드한 이미지와 빌드 캐시를 같은 호스트에서 실행되는 같은 저장소의 다음 작업이 그대로 씁니다.

```dotenv
RUNQUILL_WORKER_POOLS='{"build":{"hosts":["ssh://builder@worker.example.com"],"docker_store":true,"docker_store_volumes":2,"docker_store_max_gb":20,"cache_writes":"default_branch"}}'
```

- `docker_store`로 기능을 켭니다. 기본값은 `false`이며, 설정하지 않은 풀은 이전과 같이 동작합니다.
- `docker_store_volumes`는 저장소 하나가 호스트마다 가질 수 있는 Docker 저장소 수이며 1부터 32까지입니다. 기본값은 2입니다. 각 저장소는 `runquill-docker-<저장소 ID>-<번호>`라는 Docker 볼륨입니다.
- `docker_store_max_gb`는 Docker 저장소 하나의 크기 한도(GB)이며 1부터 100000까지입니다. 기본값은 20입니다. 이미지와 빌드 캐시가 한도를 넘은 저장소에서 러너가 시작하면 먼저 저장소를 비우므로, 그 작업은 빈 저장소로 시작합니다. 크기는 `docker system df`가 보고하는 값이며, 같은 레이어를 이미지와 빌드 캐시로 두 번 셀 수 있습니다.
- 로컬과 SSH 호스트에서는 매니저가 7일 동안 러너가 쓰지 않은 Docker 저장소를 삭제합니다. [정리](runner-images.ko.md#사용하지-않는-이미지와-캐시-볼륨-정리)
- 패널의 풀 편집기에서 **작업 간 Docker 이미지 유지**를 선택하고 **저장소·호스트당 Docker 저장소 수**와 **Docker 저장소 크기 한도(GB)**를 정합니다.

Docker 저장소를 빌려주는 방식은 다음과 같습니다.

- `dockerd`는 데이터 루트를 혼자 써야 하므로 Docker 저장소는 한 번에 러너 하나에만 속합니다. 저장소를 마운트한 러너 컨테이너가 생성부터 삭제까지, 실행 중이든 종료됐든 [디버깅용으로 남겨 뒀든](#실패한-러너를-디버깅용으로-남겨-두기) 저장소를 붙잡습니다. 러너는 작업이 끝나고 잠시 뒤에 삭제되므로, 앞 작업이 끝난 직후 시작한 작업은 다른 저장소를 받을 수 있습니다. Runquill은 러너를 시작하기 전에 어느 볼륨을 컨테이너가 마운트하고 있는지 엔진에 물으므로, 매니저가 재시작되거나 러너가 비정상 종료돼도 저장소 하나를 두 러너에 주지 않습니다. 한 호스트에서 저장소를 고르는 동안 다른 시작은 기다립니다.
- 러너는 저장소의 Docker 저장소 중 어떤 컨테이너도 마운트하지 않은 첫 번째 것을 씁니다. 모두 사용 중이면 `docker_store`가 없을 때처럼 빈 데이터 루트로 시작하고, 거기에 쓴 내용은 남지 않습니다.
- [`cache_writes`](#공유-캐시-보호)에 따라 공유 캐시에 쓸 수 없는 실행의 작업도 빈 데이터 루트로 시작합니다. Docker 저장소와 캐시 볼륨은 같은 판단을 따르며, `cache_writes`가 없으면 공개 저장소는 `default_branch`를 씁니다.
- Docker 저장소에는 이미지와 빌드 캐시가 남습니다. 러너가 저장소에서 시작하면 이전 작업이 남긴 컨테이너, 네트워크, 볼륨을 지웁니다.

요구 사항과 제한:

- Docker-in-Docker를 실행하는 풀, 즉 특권 러너나 `sysbox-runc` 런타임 러너만 Docker 저장소를 쓸 수 있습니다. 매니저는 `docker_store`를 `privileged: false`, `warm`이나 `warm_schedule`과 함께 설정하는 것과, `RUNQUILL_CONTAINER_ENGINE=podman`인 로컬·SSH 호스트에서 쓰는 것을 거부합니다. rootless 엔진에서는 러너가 Docker-in-Docker 없이, Docker 저장소 없이 시작합니다. K3s는 워커 풀을 쓰지 않으므로 Docker 저장소도 없습니다.
- 내부 `dockerd`는 Docker 저장소에서 모든 이미지 레이어를 통째로 복사하는 `vfs` 대신 볼륨에서 동작하는 `overlay2` 스토리지 드라이버를 씁니다. 호스트에서 `dockerd`가 `overlay2`로 시작하지 못하면 작업은 빈 데이터 루트로 시작하고 저장소의 내용은 그대로 남습니다.
- 이 릴리스의 러너 이미지가 필요합니다. 매니저는 `io.runquill.docker-store=1` 레이블이 있는 이미지에만 Docker 저장소를 마운트하고, 이전 사용자 지정 이미지 같은 다른 이미지는 빈 데이터 루트로 시작하며 로그에 경고를 남깁니다. Runquill 러너 이미지를 `FROM`으로 빌드한 사용자 지정 이미지는 레이블과 엔트리포인트를 그대로 물려받습니다.
- 이런 풀의 아웃바운드 `agent://` 워커는 이 릴리스를 실행해야 합니다. 이전 버전 에이전트는 작업을 거부하고, 작업은 워커를 업그레이드할 때까지 다시 시도합니다. Docker 저장소를 쓸 수 없는 작업에는 저장소 설정이 담기지 않으므로 이전 버전 에이전트도 그 작업은 실행합니다. Podman을 쓰는 에이전트는 Docker 저장소 없이 러너를 시작합니다. 매니저는 아웃바운드 워커의 쓰지 않는 Docker 저장소를 지우지 않습니다. 워커에서 `docker volume ls -f label=io.runquill.cache=1`로 확인하고 `docker volume rm`으로 지우세요.
- 호스트마다 저장소 하나에 최대 `docker_store_volumes` × `docker_store_max_gb`만큼 디스크를 잡아 두세요. Docker 저장소는 `runquill doctor`와 **호스트** 화면에서 캐시 볼륨에 포함해 셉니다.

> [!WARNING]
> Docker 저장소에는 작업이 쓴 내용이 그대로 남습니다. `cache_writes: all`이면 풀 리퀘스트 작업이 남긴 이미지나 빌드 캐시 항목을 나중에 기본 브랜치 작업이 쓸 수 있습니다. 예를 들어 기본 브랜치 빌드가 받는 이름으로 다른 베이스 이미지에 태그를 붙여 둘 수 있습니다. `docker_store` 풀에는 `"cache_writes":"default_branch"`를 설정해 기본 브랜치의 push, schedule, 수동 실행만 Docker 저장소를 쓰게 하세요. 공개 저장소는 기본으로 이렇게 동작합니다. 특권 러너는 호스트의 다른 볼륨, 다른 저장소의 Docker 저장소에도 접근할 수 있으므로 서로 신뢰하지 않는 저장소는 다른 호스트에 두세요.

한 호스트에서 실제 Docker로 확인한 내용은 다음과 같습니다. 같은 저장소의 러너 두 개를 차례로 실행했을 때 두 번째 작업이 첫 작업이 빌드한 이미지를 찾았고 첫 작업의 컨테이너는 남아 있지 않았습니다. 첫 러너의 컨테이너가 유일한 저장소를 붙잡고 있는 동안 시작한 러너는 빈 데이터 루트를 받았습니다. 크기 한도를 넘은 저장소는 비워졌습니다. 엔진을 Docker-in-Docker로 띄운 아웃바운드 워커에서도 확인했습니다. 앞 작업이 빌드한 이미지를 다음 작업이 찾았고 앞 작업의 컨테이너, 볼륨, 네트워크는 남아 있지 않았습니다. 디버깅용으로 남긴 실패 러너가 저장소 하나를 붙잡고 있는 동안 다음 작업은 다른 저장소에서 실행됐습니다. Sysbox 호스트, SSH 호스트, 실제 작업에서 오래 쓴 저장소는 아직 확인하지 않았습니다.

### 특권 없이 Docker-in-Docker 실행

**실험 기능입니다.** 풀에 `"runtime":"sysbox-runc"`를 설정하면 러너를 `--runtime sysbox-runc`로 시작합니다. Docker-in-Docker 러너는 `--privileged` 없이 시작하면서도 자체 Docker 데몬을 실행합니다. Sysbox는 컨테이너마다 별도의 사용자 네임스페이스를 주므로, 러너 안의 root는 호스트의 root가 아닙니다. [Sysbox](https://github.com/nestybox/sysbox)

```dotenv
RUNQUILL_WORKER_POOLS='{"build":{"hosts":["ssh://builder@worker.example.com"],"runtime":"sysbox-runc"}}'
```

패널에서는 풀 편집기의 **컨테이너 런타임**에서 `sysbox-runc`를 고릅니다.

Runquill 테스트는 테스트용 엔진으로 엔진 인수, 설정 검사, 미리 띄운 러너를 확인합니다. Sysbox 러너는 아직 실제 Sysbox 호스트에서 실행해 보지 않았으므로, Sysbox에서의 Docker 빌드, 서비스 컨테이너, 공유 캐시는 검증되지 않았습니다. 풀을 실제로 쓰기 전에 아래 절차로 호스트에서 확인하세요.

풀의 각 호스트를 다음과 같이 준비합니다.

- Docker를 snap이 아닌 방식으로 설치하고 rootful로 실행합니다. Sysbox는 rootless Docker와 Podman에서 쓸 수 없습니다.
- Sysbox를 설치하고 `systemctl status sysbox`로 실행 중인지 확인합니다. Sysbox는 Ubuntu와 Debian 패키지를 제공하고 amd64와 arm64를 지원하며, 커널 5.12 이상이나 그보다 오래된 커널에서는 `shiftfs`가 필요합니다. [Sysbox 설치 및 호스트 요구 사항](https://github.com/nestybox/sysbox/blob/master/docs/user-guide/install-package.md)
- `docker info --format '{{json .Runtimes}}'`의 목록에 `sysbox-runc`가 있는지 확인합니다.

Runquill은 확인할 수 있는 범위에서 다음을 검사합니다.

- 패널에서 `sysbox-runc` 풀을 저장하면 런타임이 새로 적용되는 `local`·`ssh://` 호스트를 확인합니다. rootless이거나 Podman을 쓰거나 `sysbox-runc`가 목록에 없거나 연결할 수 없는 호스트가 있으면 저장하지 않고 이유를 보여 줍니다.
- `RUNQUILL_CONTAINER_ENGINE=podman`이면 매니저는 자기 호스트에 `sysbox-runc`를 설정하는 것을 거부합니다.
- rootless 호스트는 **호스트** 화면에 이유가 표시되며 이 풀의 작업을 받지 않습니다.
- `runquill doctor`는 이런 풀의 local·SSH 호스트마다 `experimental runtime sysbox-runc` 항목을 보고합니다.
- 아웃바운드 `agent://` 워커는 러너를 시작할 때 자기 엔진을 확인하고 Podman과 rootless Docker를 거부합니다. 이 릴리스보다 오래된 에이전트는 작업을 거부합니다. 두 경우 모두 작업을 다시 시도합니다.
- 나중에 호스트에서 Sysbox를 제거하면 그 호스트의 러너 시작은 엔진 오류로 실패하고 작업을 다시 시도합니다.

호스트를 직접 확인하려면 러너 이미지를 Sysbox로 시작해 Runquill과 같은 방식으로 Docker 데몬을 띄우고, 그 안에서 이미지를 빌드하고 실행합니다.

```sh
docker run --rm --runtime=sysbox-runc --entrypoint bash runquill-runner:local -c '
  dockerd --storage-driver=vfs >/tmp/dockerd.log 2>&1 &
  for i in $(seq 60); do docker info >/dev/null 2>&1 && break; sleep 1; done
  printf "FROM busybox\nRUN echo built\n" | docker build -t sysbox-check - &&
  docker run --rm sysbox-check echo ok'
```

`runquill-runner:local`은 사용하는 러너 이미지로 바꿉니다. Docker-in-Docker가 동작하면 `ok`가 출력됩니다. 그다음 이 풀에서 `docker build`와 서비스 컨테이너를 쓰는 워크플로를 실행하고, `cache: true`라면 두 번째 실행이 캐시를 재사용하는지 확인합니다.

- `privileged: false`이면 일반 러너를 Sysbox에서 실행합니다.
- 내부 Docker 데몬은 계속 `RUNQUILL_REGISTRY_MIRROR`를 받으며 `vfs` 스토리지 드라이버를 씁니다. [Docker 저장소](#작업-간-docker-이미지-유지)에서는 `overlay2`를 쓰며, Sysbox에서는 검증되지 않았습니다.
- Runquill은 `sysbox-runc`만 받습니다. 다른 런타임은 Docker-in-Docker에 여전히 `--privileged`가 필요하기 때문입니다.
- 미리 띄운 러너도 풀의 런타임을 쓰며, 런타임을 바꾸면 새로 띄웁니다. K3s는 워커 풀을 쓰지 않습니다.

### 작업마다 더 크거나 작은 러너 쓰기

`sizes`로 풀 안에 러너 크기를 정의하면, 작업이 풀을 따로 만들지 않고도 자원을 더 많이 또는 더 적게 요청할 수 있습니다. 크기마다 `cpus`나 `memory_mib`, 또는 둘 다를 설정합니다. 크기에서 생략하거나 `0`으로 둔 필드는 풀의 값을 따릅니다.

```dotenv
RUNQUILL_WORKER_POOLS='{"build":{"hosts":["ssh://builder@worker.example.com"],"cpus":2,"memory_mib":4096,"sizes":{"large":{"cpus":8,"memory_mib":16384},"small":{"cpus":1}}}}'
```

작업은 라벨에서 `pool__`, `os__` 선택자 뒤에 `size__NAME__`을 넣어 크기를 고릅니다. 크기를 고르지 않은 작업은 지금처럼 풀의 한도로 실행됩니다. [러너 크기 선택](workflows.ko.md#러너-크기-선택)

```yaml
runs-on: ${{ format('runquill-{0}-{1}-pool__build__size__large__compile', github.run_id, github.run_attempt) }}
```

- 크기 이름은 영문 소문자, 숫자, 하이픈으로 1~32자이며, 풀 하나에 크기를 16개까지 둘 수 있습니다. `cpus`는 풀과 같은 규칙을 따르며 소수점 아래 두 자리까지 씁니다.
- 풀에 없는 크기를 지정한 작업은 `worker pool "build" has no runner size "large"` 같은 재시도 사유와 함께 대기합니다. **설정**에서 크기를 추가하면 다음 패스에서 시작합니다.
- 러너는 크기와 상관없이 슬롯 하나를 차지합니다. 슬롯 한도는 크기를 따지지 않으므로 가장 큰 크기도 풀의 각 호스트가 감당할 수 있는 범위로 두세요. 호스트의 CPU 수가 크기의 `cpus`보다 적으면 풀의 값과 마찬가지로 `runquill doctor`가 그 호스트를 실패로 보고합니다.
- 크기는 CPU와 메모리 한도만 바꿉니다. 풀의 이미지, Docker-in-Docker 방식, 캐시, 런타임, 프로세스 한도는 그대로 적용됩니다.
- 풀과 한도가 다른 크기를 고른 작업은 새로 시작하면서 미리 띄운 러너 하나를 정리해 슬롯을 비웁니다. 미리 띄운 러너는 풀의 한도로 시작합니다.
- 크기를 고른 러너에는 `io.runquill.size`, `io.runquill.cpus`, `io.runquill.memory_mib` 라벨이 붙습니다. [탄력적 한도](elastic-limits.ko.md)는 이 값을 러너의 보장량으로 쓰고, **호스트** 화면은 이 값을 호스트의 예약 CPU와 메모리로 셉니다.
- 아웃바운드 워커는 업그레이드할 필요가 없습니다. 러너 작업은 크기의 한도를 풀 한도와 같은 필드에 담아 보냅니다.
- `RUNQUILL_WORKER_POOLS`가 없을 때와 워커 풀을 쓰지 않는 K3s에서는 `size__NAME__`이 아무것도 고르지 않고, 작업은 평소 한도로 실행됩니다. `runquill workflow check`는 풀에 없는 크기를 경고합니다.
- 패널의 **사용량** 화면은 리소스 적정성을 풀과 크기별로 묶어 보여 주며, 관리자는 제안을 그 크기에 바로 적용할 수 있습니다. [리소스 적정성](panel.ko.md#리소스-적정성)

### 러너 외부 접속 제한

**실험 기능입니다.** 풀에 `egress`를 설정하면 그 풀의 러너는 목록에 적은 호스트와 러너에 필요한 GitHub 엔드포인트에만 접속할 수 있습니다. 설정하지 않은 풀은 엔진의 기본 네트워크를 그대로 씁니다.

```dotenv
RUNQUILL_WORKER_POOLS='{"build":{"hosts":["local"],"egress":{"allow":["registry.npmjs.org","*.docker.io","*.docker.com"]}}}'
```

패널에서는 풀 편집기에서 **러너 외부 접속 제한**을 켜고 **외부 접속 허용 목록**에 한 줄에 호스트 하나씩 적습니다.

- 항목은 `registry.npmjs.org` 같은 호스트 이름, `*.docker.io` 같은 와일드카드, 또는 IP 주소입니다. 와일드카드는 모든 하위 도메인과 일치하지만 그 이름 자체와는 일치하지 않습니다. `*.example.com`은 `a.example.com`과 `a.b.example.com`에 맞고 `example.com`에는 맞지 않습니다. 항목에는 포트를 적지 않으며, 허용한 호스트는 모든 포트로 접속할 수 있습니다. 풀마다 128개까지 적을 수 있습니다. 빈 목록이면 러너는 GitHub에만 접속합니다.
- Runquill은 GitHub의 [self-hosted 러너가 접속하는 도메인](https://docs.github.com/en/actions/reference/runners/self-hosted-runners#accessible-domains-by-function) 중 러너 자신에게 필요한 것을 더합니다. `github.com`, `api.github.com`, `*.actions.githubusercontent.com`, `codeload.github.com`, 작업 요약·로그·아티팩트·캐시용 `*.blob.core.windows.net`, 러너 업데이트용 `objects.githubusercontent.com`, `objects-origin.githubusercontent.com`, `github-releases.githubusercontent.com`, `github-registry-files.githubusercontent.com`입니다. 작업이 쓴다면 GitHub Packages에는 `ghcr.io`, `*.pkg.github.com`, `pkg-containers.githubusercontent.com`을, Git LFS에는 `github-cloud.githubusercontent.com`과 `github-cloud.s3.amazonaws.com`을, 릴리스 파일 다운로드에는 `release-assets.githubusercontent.com`을 추가하세요. Docker Hub에는 `*.docker.io`, `*.docker.com`과 함께, 이미지 레이어를 내려주는 저장소도 필요합니다. 이 저장소는 워커가 있는 지역에 따라 `docker-images-prod.s3.dualstack.us-east-1.amazonaws.com`이나 `*.r2.cloudflarestorage.com` 아래의 호스트처럼 달라집니다. 이런 도메인 아래의 다른 버킷도 업로드를 받으므로 와일드카드 대신 `egress denied`에 나온 정확한 호스트를 추가하거나, [Docker Hub 미러](runner-images.ko.md#docker-hub-미러)를 거쳐 받으세요.
- [GitHub Enterprise Server](install.ko.md#github-enterprise-server-사용)에서는 대신 `RUNQUILL_GITHUB_URL`의 호스트와 그 하위 도메인, API 호스트를 더합니다. 인스턴스가 쓰는 Actions 저장소를 추가하고, GitHub Connect로 GitHub.com의 액션을 쓴다면 `github.com`, `api.github.com`, `codeload.github.com`도 추가하세요. [GHES 러너 요구 사항](https://docs.github.com/en/enterprise-server@latest/actions/reference/runners/self-hosted-runners)
- [Docker Hub 미러](runner-images.ko.md#docker-hub-미러)의 호스트도 더하므로 내부 Docker 데몬은 계속 미러를 거쳐 이미지를 받습니다.

Runquill은 풀의 각 워커에 외부 경로가 없는 내부 Docker 네트워크 `runquill-egress-POOL`을 만들고, 이 네트워크와 기본 브리지에 함께 연결한 프록시 컨테이너 `runquill-egress-POOL-HASH`를 띄웁니다. 러너는 내부 네트워크에만 연결되어 외부 이름을 조회할 수 없으며, Actions 러너가 읽는 `HTTP_PROXY`, `HTTPS_PROXY`, `NO_PROXY=localhost,127.0.0.1,::1`을 소문자 이름으로도 받습니다. [러너의 프록시 변수](https://docs.github.com/en/actions/hosting-your-own-runners/managing-self-hosted-runners/using-a-proxy-server-with-self-hosted-runners) 프록시는 매니저 이미지의 `runquill egress-proxy`를 권한 없는 사용자와 읽기 전용 파일 시스템으로 실행합니다. 허용한 호스트로 가는 HTTPS는 터널로, 일반 HTTP는 전달하고, 나머지는 설명과 함께 `403`으로 거절합니다. 허용한 이름이라도 루프백과 링크 로컬 주소로는 연결하지 않으므로 작업이 이 프록시로 클라우드 메타데이터 서비스에 접속할 수 없습니다.

- Docker-in-Docker에서는 내부 Docker 데몬이 프록시를 거쳐 이미지를 받고 빌드하며, 러너 이미지가 러너의 Docker CLI 설정에 프록시를 적어 두므로 작업 컨테이너, 서비스 컨테이너, `docker run` 컨테이너도 프록시 변수를 받습니다. 이전 릴리스의 러너 이미지에서는 이 컨테이너들이 변수를 받지 못해 외부로 나갈 수 없습니다. `http://search:9200`처럼 서비스 컨테이너를 이름과 HTTP로 부르는 작업은 그 이름을 `env`의 `no_proxy`와 `NO_PROXY`에 추가해야 합니다.
- SSH, `git://`, 데이터베이스 클라이언트, `ping`처럼 프록시 변수를 쓰지 않는 도구는 외부에 연결할 수 없습니다. 허용한 호스트는 여전히 작업이 보내는 데이터를 받을 수 있고, `*.blob.core.windows.net` 아래의 어느 저장소 계정도 마찬가지입니다. 허용 목록은 작업이 어디에 연결하는지를 제한할 뿐, 거기로 무엇을 보내는지는 제한하지 않습니다.
- Runquill은 워커에서 풀의 첫 러너를 시작할 때 네트워크와 프록시를 만들고 이후에는 재사용합니다. 프록시는 엔진과 함께 다시 시작합니다. 멈췄거나 네트워크에서 떨어진 프록시는 새로 띄웁니다. 허용 목록이나 프록시 이미지를 바꾸면 새 러너는 새 프록시를 쓰고, 미리 띄운 러너는 교체합니다. `local`과 `ssh://` 호스트에서는 매니저가 시작할 때와 10분마다, 현재 설정의 것이 아니면서 어느 러너도 쓰지 않는 프록시와, 더는 `egress`를 설정하지 않은 풀의 네트워크를 러너가 모두 끝난 뒤 지웁니다. 아웃바운드 워커는 러너 작업을 처리한 뒤 같은 정리를 합니다. 프록시에는 `io.runquill.egress=proxy`, 네트워크에는 `io.runquill.egress=network` 레이블이 붙습니다.
- 프록시 이미지는 `RUNQUILL_EGRESS_PROXY_IMAGE`, 없으면 Compose가 시작한 `RUNQUILL_MANAGER_IMAGE`, 그것도 없으면 이 릴리스의 매니저 이미지입니다. 매니저는 러너 이미지와 함께 `local`과 `ssh://` 호스트에 이 이미지를 받습니다. 소스로 빌드한 `runquill-manager:local`이라면 SSH 워커에는 직접 빌드하거나 옮겨 두세요. [아웃바운드 워커](outbound-workers.ko.md)에는 워커 릴리스의 매니저 이미지를 받아 두거나 `runquill worker`에 `RUNQUILL_EGRESS_PROXY_IMAGE`를 설정합니다.
- 프록시는 거절할 때마다 풀, 클라이언트, 메서드, 호스트, 포트와 함께 `egress denied`를 기록합니다. `docker logs runquill-egress-POOL-HASH`로 확인합니다. `runquill doctor`는 풀의 허용 목록 크기를 보여 주고, local·SSH 호스트마다 이미지와 프록시를 확인하며, 최근 24시간 동안 가장 많이 거절된 호스트를 경고로 알립니다. 풀을 실험 기능으로도 보고하며, 매니저는 시작할 때와 패널이 이런 풀을 저장한 뒤 경고를 기록합니다.
- K3s는 워커 풀을 쓰지 않으며 `egress`를 거부합니다. 프록시는 rootful Docker에서 시험했으며 Podman과 rootless 엔진에서는 시험하지 않았습니다.

## 러너를 미리 띄워 두기

일반 러너는 컨테이너가 시작될 때까지, Docker-in-Docker라면 자체 Docker 데몬이 준비될 때까지도 기다려야 합니다. 풀에 `warm`을 설정하면 풀의 `local`·`ssh://` 호스트마다 그 수만큼 러너를 미리 시작해 둡니다. 미리 띄운 러너는 작업도 자격 증명도 없이 대기합니다. 작업이 그 호스트에 배정되면 매니저가 러너 하나의 이름을 작업 러너 이름으로 바꾸고 작업의 일회용 JIT 설정을 넣어 주므로, 작업은 컨테이너와 데몬 시작을 건너뜁니다.

```dotenv
RUNQUILL_WORKER_POOLS='{"default":{"warm":2,"warm_max_idle_minutes":30}}'
```

- `warm`은 호스트당 개수이며 `0`(끔, 기본값)부터 `100`까지입니다. `warm_max_idle_minutes`가 지나도록 작업을 받지 못한 러너는 새것으로 교체되며 최대 `1440`입니다. 기본값은 `30`입니다.
- 미리 띄운 러너는 빈 슬롯만 채웁니다. 대기하는 동안에는 `RUNQUILL_MAX_RUNNERS`, 호스트 제한, 저장소 제한에 포함되지 않습니다. 작업이 가져간 러너는 다른 러너처럼 슬롯을 차지하며, 작업이나 전역 제한에 슬롯이 필요하면 매니저가 미리 띄운 러너를 제거합니다. `os__NAME__`으로 다른 이미지를 고르거나 풀과 한도가 다른 [러너 크기](#작업마다-더-크거나-작은-러너-쓰기)를 고른 작업은 새로 시작하면서 미리 띄운 러너 하나를 정리해 슬롯을 비웁니다. 미리 띄운 러너가 대기하는 동안 다른 호스트에서 작업이 새로 시작되면, 스케줄러 패스가 끝날 때까지 전체 컨테이너 수가 대기 중인 러너 수만큼 `RUNQUILL_MAX_RUNNERS`를 넘을 수 있습니다.
- 매니저는 스케줄러 패스마다 호스트당 최대 하나씩 러너를 미리 띄웁니다. cordon되었거나 연결되지 않았거나 러너 이미지를 기다리는 호스트는 건너뛰며, 호스트를 cordon하면 대기 중인 러너도 제거합니다. 이미지가 이 기능을 지원하지 않는 등의 이유로 러너가 일찍 종료되면 매니저는 그 호스트에서 15초부터 두 배씩 최대 10분까지 다시 시도를 미룹니다.
- 작업은 풀의 현재 이미지 이름, CPU·메모리·프로세스 제한, Docker-in-Docker 모드, 대기 시간과 일치하는 러너만 가져갑니다. 일치하지 않는 러너는 매니저가 교체합니다. 같은 태그가 새 이미지를 가리키게 되면 러너가 대기 시간에 도달해 교체될 때 반영됩니다.
- 재시작한 매니저는 이미 실행 중인 러너를 그대로 이어받습니다. 매니저가 없으면 러너는 대기 시간보다 5분 뒤에 스스로 종료됩니다.
- 캐시 볼륨과 Docker 저장소는 작업 저장소의 것인데 작업이 오기 전에는 저장소를 알 수 없으므로 `warm`은 `cache: true`나 `docker_store`와 함께 쓸 수 없습니다. 매니저는 아웃바운드 `agent://` 워커가 있는 풀의 `warm`을 거부하며, K3s는 워커 풀을 쓰지 않습니다.
- 이 기능에는 이번 릴리스 이후의 러너 이미지가 필요합니다. 풀의 사용자 지정 이미지는 기본 엔트리포인트를 유지해야 합니다.
- 미리 띄운 러너도 다른 러너처럼 작업을 최대 하나만 받고 끝나면 제거됩니다. 대기 중에도 메모리를 쓰고 Docker-in-Docker라면 데몬도 실행 중이므로 `warm`은 호스트 용량 안에서 정하세요.
- 미리 띄운 러너의 이름은 `runquill-warm-…`입니다. 대기 중인 수와 현재 목표 수는 **호스트** 화면이나 `runquill status --json`의 `warm`, `warm_target` 항목에서 확인할 수 있고, [일정](#시간대별로-웜-러너-수-바꾸기) 구간이 정한 목표에는 `warm_scheduled`가 붙습니다. `gc --dry-run` 목록과 `gc --remove-orphans` 삭제 대상에서는 대기 중인 웜 러너가 제외됩니다. `docker ps --filter name=runquill-warm-`으로 확인하세요. Podman에서는 아직 시험하지 않았습니다.

### 시간대별로 웜 러너 수 바꾸기

`warm_schedule`은 업무 시간처럼 매주 반복되는 구간 동안 다른 `warm` 수를 씁니다. 어느 구간에도 속하지 않으면 풀의 `warm`을 씁니다. `warm_timezone`은 구간의 IANA 표준 시간대 이름(예: `Asia/Seoul`)이며 기본값은 UTC입니다.

```dotenv
RUNQUILL_WORKER_POOLS='{"default":{"warm":1,"warm_timezone":"Asia/Seoul","warm_schedule":[{"days":"mon-fri","from":"09:00","to":"18:00","warm":3},{"days":"fri","from":"22:00","to":"06:00","warm":0}]}}'
```

이 풀은 서울 시각으로 평일 09:00~18:00에는 호스트당 3개, 금요일 22:00부터 토요일 06:00까지는 0개, 그 밖에는 1개를 유지합니다.

- `days`는 구간이 시작하는 요일입니다. `mon`부터 `sun`까지의 이름, `mon-fri`나 `fri-mon` 같은 범위, `sat,sun`처럼 쉼표로 나열한 값을 씁니다. 비우면 매일입니다.
- `from`과 `to`는 24시간제 `HH:MM`입니다. `to`가 `from`보다 이르면 다음 날까지 이어지고, 같으면 24시간 동안 이어집니다. 끝 시각은 포함하지 않습니다.
- 구간은 서로 겹칠 수 없으므로 어느 순간이든 수를 정하는 구간은 많아야 하나입니다. 매니저는 겹치는 구간이 있는 일정을 거부하고 처음 겹치는 시각을 알려 줍니다. 풀마다 구간은 최대 32개이고, 각 구간의 `warm`은 `0`부터 `100`까지입니다.
- 구간은 `warm_timezone`의 벽시계 시각을 따릅니다. 시계가 앞당겨지는 날에는 건너뛴 시간에 시작하는 구간이 바뀐 시각부터 시작하고, 건너뛴 시간 안에만 있는 구간은 그날 적용되지 않습니다. 시계가 늦춰지는 날에는 반복되는 시간 안의 구간이 두 번 모두 적용되고, 그 시간을 가로지르는 구간은 계속 적용됩니다. 매니저에 표준 시간대 데이터가 들어 있으므로 컨테이너의 설정과 관계없습니다.
- 스케줄러는 패스마다 일정을 확인합니다. 구간이 수를 늘리면 평소처럼 패스마다 호스트당 최대 하나씩 러너를 띄웁니다. 구간이 끝나거나 수를 줄이면 같은 패스에서 남는 대기 러너를 오래된 것부터 제거합니다. 이미 작업을 가져간 러너에는 영향이 없습니다.
- 어느 구간이나 `warm`이 0보다 크면 `cache: true`, `docker_store`, 아웃바운드 워커 제한이 적용됩니다.
- 패널 **설정**에서 풀마다 구간과 표준 시간대를 편집합니다. **호스트**에는 현재 목표가 나오고 구간이 정한 값이면 표시가 붙으며, `runquill doctor`는 풀마다 일정을 보여 줍니다.

## 실패한 러너를 디버깅용으로 남겨 두기

Runquill은 작업이 끝나면 바로 러너를 삭제합니다. 풀에 `keep_failed_minutes`를 설정하면 실패한 작업의 멈춘 러너를 그 시간 동안 남겨 두므로 로그를 읽고 파일을 복사할 수 있습니다.

```dotenv
RUNQUILL_WORKER_POOLS='{"default":{"keep_failed_minutes":120,"keep_failed_max":2}}'
```

**남겨 둔 러너에는 작업 공간과 빌드 결과물이 그대로 남아 있습니다.** 체크아웃한 코드, 빌드 산출물, 단계가 시크릿으로 만든 파일까지 러너가 삭제될 때까지 호스트 디스크에 남습니다. 이런 데이터를 맡겨도 되는 호스트의 풀에서만 켜고, 시간은 짧게 두세요.

- 기본값은 꺼짐입니다. `keep_failed_minutes`는 `0`(끔)부터 `10080`(7일)까지입니다. `keep_failed_max`는 풀의 호스트마다 남겨 둘 러너 수의 상한으로 최대 `20`이며, `0`이거나 생략하면 `2`입니다. 호스트에 이미 그만큼 남아 있으면 이후 실패한 작업의 러너는 평소처럼 삭제되므로, 호스트의 여유 디스크에 맞춰 정하세요.
- 비공개 저장소의 작업만 남깁니다. 공개 저장소의 러너는 바로 삭제하고, GitHub `workflow_job` 결과가 `failure`나 `timed_out`이 아닌 작업(성공, 취소 등)의 러너도 바로 삭제합니다. 웹훅으로 결과가 아직 오지 않았으면 매니저가 GitHub에 묻고, GitHub가 아직 진행 중이라고 하면 기다립니다.
- 러너는 멈춘 뒤에 남깁니다. GitHub가 실패를 알린 뒤에도 컨테이너가 계속 실행 중이면 매니저는 최대 2분 기다린 다음 평소처럼 삭제합니다.
- 남겨 둔 러너는 슬롯을 차지하지 않습니다. 작업의 리스는 해제되고, 러너는 GitHub에서 등록 해제되며, 작업은 평소처럼 끝난 것으로 기록됩니다. 매니저는 목록을 대기열 데이터베이스에 두므로 재시작해도 남겨 둔 러너와 삭제 시각이 유지됩니다. 백업에는 이 목록이 들어가지 않습니다.
- 시간이 다 되면 매니저가 러너를 삭제합니다. 컨테이너가 사라졌거나 호스트가 설정에서 빠진 러너도 목록에서 지웁니다. 새 `keep_failed_minutes`는 이후 실패에 적용되며, 이미 남겨 둔 러너의 삭제 시각은 바뀌지 않습니다.
- 설정에서 워커를 빼려면 다른 러너처럼 남겨 둔 러너도 모두 삭제되어야 합니다.

남겨 둔 러너는 패널 **러너** 화면에 **디버깅용으로 남겨 둠**으로 표시됩니다. 러너 창에는 삭제 시각, 실패한 작업, 로그를 읽고 작업 폴더와 진단 폴더를 복사하는 명령이 나옵니다. 예를 들면 다음과 같습니다.

```sh
docker logs runquill-12345-9f2c4e1a07b3
docker cp runquill-12345-9f2c4e1a07b3:/home/runner/_work ./runquill-12345-9f2c4e1a07b3-work
docker cp runquill-12345-9f2c4e1a07b3:/home/runner/_diag ./runquill-12345-9f2c4e1a07b3-diag
```

`ssh://` 호스트에서는 명령에 엔진의 원격 옵션이 붙고, 아웃바운드 `agent://` 워커의 명령은 워커에서 직접 실행합니다. `local`과 `ssh://` 호스트의 남겨 둔 러너는 **로그** 탭에서도 읽을 수 있습니다. 관리자는 **지금 삭제**로 시간이 되기 전에 러너를 삭제할 수 있으며, 감사 로그에는 `runner.kept.remove`로 기록됩니다. `runquill status`는 남겨 둔 러너를 `KEPT RUNNER` 아래에, `runquill status --json`은 `kept_runners`에 같은 `inspect_commands`와 함께 보여 줍니다. `runquill gc --dry-run`에는 `kept until …`으로 나오고, `gc --remove-orphans`는 이 러너를 건너뜁니다.

K3s에는 워커 풀이 없으므로 `RUNQUILL_K8S_KEEP_FAILED_MINUTES`와 `RUNQUILL_K8S_KEEP_FAILED_MAX`를 대신 설정합니다. [K3s 러너 설정](../deploy/k3s/README.ko.md#러너-설정)

## 저장소 간 슬롯 공유

슬롯이 비면 실행 중인 러너가 가장 적은 저장소의 작업을 먼저 시작하고, 같으면 가장 오래 기다린 작업을 고릅니다. 같은 저장소 안에서는 발견한 순서대로 시작합니다. `RUNQUILL_MAX_PER_REPOSITORY`를 설정하면 매니저 전체에서 저장소마다 풀별 러너 수를 제한합니다. 값은 `0`(무제한, 기본값)부터 `10000`까지입니다. 한도에 걸린 작업은 대기열에 남고 다른 저장소의 작업을 막지 않습니다. k3s에서도 모든 러너가 하나의 풀을 공유하는 것으로 보고 같은 한도를 적용합니다.

`RUNQUILL_SCHEDULER_WORKERS`는 스케줄링 한 번에 병렬로 처리할 러너 시작과 정리 작업 수입니다. `1`(순차)부터 `32`까지 설정할 수 있고 기본값은 `4`입니다. Docker 호스트 하나에 대한 호출은 순서대로 처리합니다. Compose에서는 [오버레이](operations.ko.md#매니저-설정-추가)로 이 값을 전달합니다.

## 러너 이미지와 컨테이너 엔진

릴리스는 Ubuntu 24.04 기반 `runquill-runner:<버전>`과 `-ubuntu22.04`, `-ubuntu26.04`, `-debian12`, `-debian13` 변형 이미지를 게시합니다. 매니저는 `local`과 `ssh://` 호스트에 없는 러너 이미지를 직접 받습니다(기본값 `RUNQUILL_IMAGE_PULL=missing`, 주기적으로 새로 받으려면 `always`). 아웃바운드 `agent://` 워커, 로컬에서 빌드한 이미지, `RUNQUILL_IMAGE_PULL=never` 설정에서는 이미지를 직접 준비합니다. 매니저는 자신이 받은 이미지와 30일 동안 어떤 러너도 쓰지 않은 캐시 볼륨도 삭제합니다. [러너 이미지](runner-images.ko.md) `RUNQUILL_CONTAINER_ENGINE=podman`을 설정하면 `local`과 `ssh://` 호스트에 Podman CLI를 사용하고, rootless 엔진의 러너는 Docker-in-Docker 없이 시작합니다. Podman은 실험 기능입니다. Podman과 rootless 엔진은 실제 호스트에서 아직 검증하지 않았습니다. [엔진과 이미지](container-engines.ko.md)

## 탄력적 러너 한도

`RUNQUILL_ELASTIC=observe` 또는 `apply`를 설정하면 `local` Docker 호스트에서 바쁜 러너가 다른 러너나 빈 슬롯에 약속되지 않은 CPU와 메모리를 풀이나 러너 크기의 `cpus`, `memory_mib`의 배수까지 빌려 씁니다. 한도는 그 설정값 아래로 내려가지 않고 메모리는 줄이지 않습니다. `observe`는 결정만 기록하며 **호스트** 화면에서 확인할 수 있습니다. `apply`는 실험 기능입니다. 부하가 걸린 실제 호스트에서는 아직 검증하지 않았습니다. [탄력적 한도](elastic-limits.ko.md)
