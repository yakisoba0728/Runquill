# K3s에서 Runquill 실행

[English](README.md) · 한국어

매니저 Deployment 하나를 실행하고, GitHub Actions 작업마다 Kubernetes가 새 Pod를 배치하게 합니다. SQLite는 영구 볼륨에 둡니다. 매니저는 Docker 배포와 같은 GitHub App, 웹훅, 폴링, `runs-on` 라벨을 사용합니다. Kubernetes 모드는 상태 출력과 패널에 `kubernetes`라는 러너 풀 하나만 보여 줍니다.

## 설치

기본 StorageClass가 있고, 노드가 릴리스 이미지를 받고 GitHub에 접속할 수 있는 K3s 클러스터를 사용합니다. 아래 네임스페이스는 Runquill 전용으로 둡니다. 매니페스트는 매니저와 러너 Pod를 restricted Pod Security가 적용된 별도 네임스페이스에 둡니다. 작업은 Kubernetes API 자격 증명을 받지 않습니다.

클러스터에 접속할 수 있는 Linux 컴퓨터에 릴리스 파일을 받습니다. App을 설정하거나 매니페스트를 적용하기 전에 사용할 `kubectl` 컨텍스트를 선택합니다.

```sh
cd ~ && curl -fsSLO https://github.com/yakisoba0728/Runquill/releases/latest/download/install.sh && sh install.sh --download-only
cd "$HOME/runquill"
```

1. `./runquill setup --k3s`를 실행하고 GitHub App을 설치합니다. 기본값은 **All repositories**입니다. [선택한 저장소](../../docs/install.ko.md#선택한-저장소만-연결)만 쓰려면 `./runquill setup --k3s --repository-scope selected`를 사용합니다.
2. 패널을 켜려면 패널 설정 안내를 지원하는 릴리스에서 `./runquill setup --k3s --panel`을 사용합니다. v0.2.0이나 수동 설치에서는 `.env`에 [패널 설정](../../docs/operations.ko.md#웹-패널과-팀-권한)을 추가하고 같은 파일에 `RUNQUILL_PANEL_ADDR=0.0.0.0:8081`을 설정합니다.
3. 매니저 매니페스트를 적용하고 설치 파일로 설정 Secret을 만듭니다.

```sh
kubectl apply -f runquill-k3s.yaml
kubectl -n runquill-system create secret generic runquill-config --from-env-file=.env
kubectl -n runquill-system create secret generic runquill-github-key --from-file=github-app.pem
kubectl -n runquill-system rollout status deployment/runquill
kubectl -n runquill-system exec deployment/runquill -- runquill doctor --repo OWNER/REPO
```

v0.7.0 이후 릴리스의 `runquill-k3s.yaml`은 매니저 이미지를 digest로 고정합니다. 러너 이미지는 매니저가 그 태그에서 OS 변형 태그를 만들기 때문에 버전 태그로 남고, 모든 이미지의 digest는 릴리스 파일 `IMAGES`에 있습니다. Git 체크아웃에서는 `kubectl apply -f deploy/k3s/runquill.yaml`을 사용하고 두 이미지 참조를 사용할 버전에 맞춥니다. 설정을 바꿀 때는 Secret을 갱신하고 Deployment를 재시작해 새 값을 읽게 합니다.

[첫 작업](../../docs/workflows.ko.md#첫-작업-확인)을 실행하고 아래 명령으로 지켜봅니다.

```sh
kubectl -n runquill-runners get pods --watch
kubectl -n runquill-system exec deployment/runquill -- runquill status --json
kubectl -n runquill-system logs -f deployment/runquill
kubectl -n runquill-system port-forward svc/runquill 8080:8080 8081:8081
```

폴링만 쓴다면 매니저는 GitHub로 나가는 연결만 있으면 됩니다. 웹훅을 받으려면 공개 HTTPS `/webhook`을 Service의 8080 포트로 연결합니다. 팀이 함께 쓰는 패널은 8081 포트에 별도 HTTPS 출처를 구성하고, 프록시를 거칠 때 공개 Host 헤더를 유지합니다. 루프백 패널은 `http://127.0.0.1:8081/auth/github/callback`을 등록하고 위의 포트 포워딩을 사용합니다. 매니페스트의 `runquill-manager` NetworkPolicy는 매니저 Pod로 들어오는 트래픽을 8080과 8081 포트에만 허용합니다. K3s는 기본으로 NetworkPolicy를 적용하므로, 루프백이 아닌 `RUNQUILL_METRICS_ADDR`처럼 다른 리스너를 노출한다면 이 정책에 추가합니다. GitHub, Kubernetes API, S3 백업, 알림 웹훅의 주소는 클러스터마다 다르므로 정책은 나가는 트래픽을 열어 둡니다. 필요하면 직접 egress 정책을 추가합니다. 클러스터의 Secret 암호화를 사용하고 매니저 네임스페이스, 볼륨, GitHub App 키에 대한 접근을 제한합니다.

대기 중인 러너 Pod는 스케줄링, 이미지 받기, 볼륨 마운트, 컨테이너 시작 원인을 패널과 `runquill status --json`에 보여 줄 수 있습니다. 현재 매니페스트를 적용하면 Runquill이 러너 네임스페이스의 경고 Event를 읽어 마운트 문제를 진단할 수 있습니다. Kubernetes의 자세한 정보는 `kubectl describe pod -n runquill-runners POD_NAME`으로 확인합니다.

시작하고 5분이 지나도 작업을 맡지 않은 러너 Pod는 제거되고, 작업은 대기열로 돌아갑니다. 이미지를 받는 중인 Pod는 Docker 호스트가 같은 이미지를 받을 때 쓰는 시간과 같은 15분까지 시작 후 유지되고, 받기가 끝난 뒤에도 러너가 작업을 맡을 수 있도록 5분을 더 받습니다. Runquill은 Pod의 `PodReadyToStartContainers` 조건으로 받는 중인지 판단하며, Kubernetes 1.29 이상은 이 조건을 기본으로 보고합니다. `ErrImagePull`, `ImagePullBackOff`, `ErrImageNeverPull`, `InvalidImageName`으로 받기에 실패한 Pod는 시작 후 5분이 지나면 제거됩니다. 어느 경우든 패널과 `runquill status`의 작업 재시도 사유에 이전 러너를 제거한 이유가 남고, 이 제거는 [`launch_failing` 알림](../../docs/notifications.ko.md)에서 실패한 시작으로 셉니다. 처음 받는 데 15분보다 오래 걸린다면 노드에 이미지를 미리 받아 두거나 아래 설명처럼 노드끼리 공유합니다.

러너 Pod는 NotReady 노드에 있을 때처럼 Terminating 상태에 머물 수 있습니다. Runquill은 이를 기다리지 않습니다. 작업은 다른 러너를 위해 대기열로 돌아가고, Pod는 계속 슬롯을 차지합니다. 삭제가 시작되고 5분이 지나면 매니저가 유예 기간 없이 Pod를 삭제하고, Kubernetes가 그 자격 증명 Secret도 함께 지웁니다. 이 삭제는 매니저의 스케줄러만 수행하며 `runquill status`, `runquill doctor`, `runquill gc --dry-run`은 아무것도 바꾸지 않습니다. 매니저 재시작 전에 삭제됐거나 `kubectl delete`나 노드 드레인으로 삭제된 Pod를 포함해, 러너 네임스페이스의 모든 Runquill Pod에 적용됩니다.

## 러너 설정

| 설정 | 기본값 | 효과 |
| --- | --- | --- |
| `RUNQUILL_MAX_RUNNERS` | `2` | 클러스터 노드 전체의 한도입니다. 대기 중이거나 종료 중인 Pod도 슬롯을 차지합니다. |
| `RUNQUILL_K8S_IMAGE_PULL_SECRET` | 설정 안 됨 | 목록 이미지를 포함해 사용자 지정 또는 비공개 러너 이미지를 받을 때 쓰는 `runquill-runners`의 레지스트리 Secret입니다. 선택 사항입니다. |
| `RUNQUILL_RUNNER_IMAGES` | 설정 안 됨 | 작업이 `os__NAME__`으로 고르는 러너 OS 이름과 이미지의 JSON 맵입니다. 선택 사항이며, 릴리스 빌드에는 공개된 변형이 이미 들어 있습니다. |
| `RUNQUILL_K8S_NODE_SELECTOR` | 설정 안 됨 | 노드 라벨 이름과 값의 JSON 맵입니다. 선택 사항입니다. |
| `RUNQUILL_K8S_JOB_CPU` | 설정 안 됨 | 러너와 init 컨테이너 모두의 CPU 요청과 한도입니다. 예: `2`. 선택 사항입니다. |
| `RUNQUILL_K8S_JOB_MEMORY` | 설정 안 됨 | 러너와 init 컨테이너 모두의 메모리 요청과 한도입니다. 예: `4Gi`. 선택 사항입니다. |
| `RUNQUILL_K8S_RUNNER_MODE` | `plain` | `plain`은 UID 1001로 단계를 직접 실행합니다. `dind`는 Docker 빌드와 컨테이너 기반 작업, 액션, 서비스를 위해 권한 있는 Docker 데몬을 추가합니다. |
| `RUNQUILL_REGISTRY_MIRROR` | 설정 안 됨 | `dind` 데몬이 쓰는 Docker Hub 풀스루 미러입니다. 예: `http://10.0.0.5:5000`. Pod 네트워크에서 닿는 주소를 사용합니다. 선택 사항이며, [Docker Hub 미러](../../docs/runner-images.ko.md#docker-hub-미러)의 제한을 참고하세요. |
| `RUNQUILL_K8S_KEEP_FAILED_MINUTES` | `0` | 비공개 저장소에서 실패한 작업의 멈춘 Pod를 디버깅용으로 남겨 둘 시간(분)이며 최대 `10080`입니다. `0`이면 바로 삭제합니다. [실패한 러너를 디버깅용으로 남겨 두기](../../docs/workers.ko.md#실패한-러너를-디버깅용으로-남겨-두기)를 참고하세요. |
| `RUNQUILL_K8S_KEEP_FAILED_MAX` | `2` | 남겨 둘 Pod 수의 상한이며 `1`부터 `20`까지입니다. `0`도 `2`로 봅니다. 상한을 넘은 이후의 실패한 Pod는 평소처럼 삭제합니다. |

DinD는 신뢰하는 워크플로만 실행하는 전용 클러스터에서 사용합니다. 승인한 워커 노드에 라벨을 붙이고 `RUNQUILL_K8S_NODE_SELECTOR`로 그 노드를 선택하며, 권한 있는 Pod는 러너 네임스페이스에서만 허용합니다. 매니저 네임스페이스는 restricted로 유지합니다. 이 백엔드에서는 `RUNQUILL_DOCKER_HOSTS`, `RUNQUILL_DOCKER_HOST_LIMITS`, `RUNQUILL_WORKER_POOLS`를 비워 둡니다. `RUNQUILL_MAX_PER_REPOSITORY`, `RUNQUILL_SCHEDULER_WORKERS`, `RUNQUILL_LOG_*`와 `RUNQUILL_NOTIFY_*` 설정은 여기에도 적용됩니다. `.env`에 추가하고 `runquill-config`를 다시 만든 뒤 Deployment를 재시작합니다. 실행 중인 작업을 중단하지 않고 새 배정을 멈추려면 `runquill host cordon kubernetes`를 사용합니다.

작업은 `os__NAME__` 라벨로 다른 [러너 OS](../../docs/runner-images.ko.md#runs-on에서-os-선택)를 고를 수 있습니다. 선택한 목록 이미지가 러너 Pod의 이미지를 대신하고 kubelet이 그 이미지를 받으므로, 여기서는 `RUNQUILL_IMAGE_PULL`이 효과가 없고 사용하지 않는 이미지와 캐시 볼륨 정리도 이 백엔드를 건너뜁니다. 공개된 모든 변형은 `plain` 모드에 필요한 UID 1001 러너 사용자를 유지합니다.

각 노드는 러너 이미지를 처음 실행할 때 받습니다. 다른 노드가 이미 가진 이미지를 노드끼리 가져오게 하려면 [K3s 노드 사이에서 받은 이미지 공유](../../docs/runner-images.ko.md#k3s-노드-사이에서-받은-이미지-공유)에서 신뢰 관련 주의 사항을 읽은 뒤 K3s 내장 레지스트리 미러를 켭니다.

`RUNQUILL_CONTAINER_ENGINE`은 설정하지 않습니다. 이 백엔드는 `docker` 외의 값을 거부합니다. [탄력적 한도](../../docs/elastic-limits.ko.md)와 [러너 로그](../../docs/panel.ko.md#러너-로그)는 Kubernetes 러너에 적용되지 않습니다. [예약 백업](../../docs/backups.ko.md)은 여기서도 동작합니다. `RUNQUILL_BACKUP_DIR`을 영구 볼륨의 경로로 지정하되 가능하면 대기열 PVC가 아닌 곳을 쓰거나, S3로 업로드합니다.

`RUNQUILL_K8S_KEEP_FAILED_MINUTES`를 설정하면 비공개 저장소에서 실패한 작업의 멈춘 Pod가 시간이 다 되거나 관리자가 패널 **러너** 화면에서 삭제할 때까지 슬롯을 차지하지 않고 `runquill-runners`에 남습니다. 작업 공간과 빌드 결과물도 노드에 함께 남습니다. `kubectl -n runquill-runners logs POD -c runner`와 `kubectl -n runquill-runners describe pod POD`로 확인하며, 이 명령은 패널과 `runquill status --json`에도 나옵니다. 멈춘 컨테이너에는 `kubectl cp`와 `kubectl exec`가 닿지 않으므로 작업 파일은 노드에서만 읽을 수 있습니다.

K3s 기본 local-path 볼륨은 저장소 노드에서 매니저 재시작 후에도 유지됩니다. 노드를 잃었을 때 복구하려면 클러스터에 맞는 영구 스토리지와 백업을 사용합니다. 매니저 복제본은 하나로 유지합니다. 러너 백엔드를 바꾸기 전에 실행 중인 작업을 모두 끝냅니다.

기본 매니페스트는 시작, 준비, 생존 프로브에 대기열 데이터베이스만 확인하는 `/healthz`를 사용합니다. 이 확인은 하나뿐인 대기열 연결 뒤에서 기다리므로 각 프로브는 응답을 5초 이상 기다립니다. 준비 프로브는 약 30초 동안 응답이 없으면 매니저를 Service에서 빼고, 생존 프로브는 약 2분 동안 응답이 없으면 매니저를 재시작합니다. 매니저는 CPU 50m과 메모리 64Mi를 요청하고 CPU 1개와 512Mi로 제한됩니다. 큰 운영 환경이나 사용량이 많은 패널에서는 Deployment의 한도를 높입니다. 8080 포트의 `GET /readyz`는 멈춘 스케줄러나 실패하는 GitHub App 인증도 보고하므로 프로브나 알림에 사용할 수 있습니다. `runquill gc --remove-orphans`는 Docker 호스트만 지원하고 이 백엔드는 건너뜁니다.

## 업그레이드와 제거

지원하는 릴리스에서는 [업그레이드](../../docs/operations.ko.md#업그레이드)처럼 설치 디렉터리 밖에서 새 설치 스크립트를 내려받아 그 디렉터리를 지정합니다. 그러면 `runquill-k3s.yaml`을 포함한 릴리스 파일이 바뀝니다. 그다음 설치 디렉터리에서 새 매니페스트를 적용합니다. Secret과 대기열 PVC는 유지됩니다.

```sh
cd ~ && curl -fsSLO https://github.com/yakisoba0728/Runquill/releases/latest/download/install.sh
sh install.sh --upgrade --dir "$HOME/runquill"
cd "$HOME/runquill"
kubectl apply -f runquill-k3s.yaml
kubectl -n runquill-system rollout status deployment/runquill
```

제거하려면 매니페스트의 객체를 삭제합니다. 그러면 매니저, 러너 Pod, Secret, 대기열 PVC와 함께 두 네임스페이스가 모두 지워집니다. 대기열이 필요할 수 있다면 먼저 백업하고, [제거 가이드](../../docs/operations.ko.md#제거)에 따라 GitHub App을 삭제합니다.

```sh
kubectl delete -f runquill-k3s.yaml
```
