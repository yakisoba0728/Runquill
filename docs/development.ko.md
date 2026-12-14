# Runquill 개발, 테스트 및 릴리스

[Runquill README](../README.ko.md) · [English](development.md)

## 저장소 구조

| 경로 | 역할 |
| --- | --- |
| `main.go` | `go build .`, `go run .`에서 사용하는 실행 진입점입니다. |
| `internal/app/` | CLI, 매니저, 대기열, 러너 백엔드, GitHub 연동, 패널 API와 통합 테스트를 둡니다. |
| `internal/workflow/`, `internal/route/` | 오프라인 워크플로 검사와 변환, 스케줄러도 쓰는 러너 라벨 규칙을 담당합니다. |
| `internal/webui/` | 바이너리에 포함되는 설치 마법사와 패널 파일입니다. 패널 소스는 `panel/`, 커밋한 빌드 결과는 `panelv2/`에 있습니다. |
| `internal/backupseal/` | 암호화된 백업 형식과 스트리밍 암·복호화를 담당합니다. |
| `runner/`, `deploy/`, `api/`, `examples/` | 러너 이미지, K3s 매니페스트, Grafana 대시보드와 Prometheus 규칙, OpenAPI 명세, 워크플로 예제입니다. 설치 스크립트와 Compose 파일은 루트에 둡니다. `internal/app`의 테스트가 대시보드와 규칙을 메트릭과 대조합니다. |

## 개발과 릴리스

Go 1.26.12 이상을 사용합니다. 매니저는 네이티브 바이너리로 빌드되며 외부 런타임 의존성은 Docker CLI입니다.

```sh
go test -race ./...
go vet ./...
CGO_ENABLED=0 go build -o runquill .
```

매니저와 워커는 Linux에서만 실행하며 테스트도 Linux에서 실행합니다. Windows와 macOS 빌드는 [원격 CLI](remote-cli.ko.md)와 `runquill workflow check`용이며 CI가 두 OS의 교차 컴파일을 확인합니다.

러너 Dockerfile은 GitHub Actions 러너 이미지와 모든 OS 기반 이미지를 다이제스트로 고정하고, 매니저 Dockerfile도 Go와 Docker CLI 이미지를 같은 방식으로 고정합니다. `--build-arg RUNQUILL_RUNNER_BASE=IMAGE`로 호환 이미지에 자체 도구를 추가할 수 있습니다. 다른 기반 이미지는 `--build-arg RUNQUILL_RUNNER_OS=`에 `ubuntu22.04`, `ubuntu26.04`, `debian12`, `debian13` 중 하나를 넣어 빌드합니다. Kubernetes `plain` 모드와 `privileged: false` 풀을 위해 러너 파일은 `/home/runner`에 두고 사용자 UID는 1001로 유지합니다.

러너 이미지를 빌드한 뒤 `RUNQUILL_TEST_DOCKER_IMAGE=runquill-runner:local go test ./internal/app -run '^TestDockerRunner$' -v`로 중첩 Docker 검증을 실행합니다. 로컬 GitHub 리스너 대역으로 Docker 빌드, PostgreSQL, 바인드 마운트, 컨테이너 삭제를 확인합니다. 같은 이미지로 `-run '^TestDockerWarmRunner$'`를 실행하면 두 러너 모드에서 [미리 띄운 러너](workers.ko.md#러너를-미리-띄워-두기)를 시작하고 각각에 JIT 설정을 넘겨 봅니다. 이 테스트는 Docker 데몬의 `runquill-warm-*` 컨테이너를 다른 프로세스의 것까지 모두 나열하고 지우므로, 실제 매니저가 쓰는 데몬에서 실행하거나 다른 테스트 실행과 동시에 돌리지 마세요. 같은 이미지와 함께 `RUNQUILL_TEST_EGRESS_PROXY_IMAGE`에 같은 체크아웃으로 빌드한 매니저 이미지를 지정하고 `-run '^TestDockerEgressRunner$'`를 실행하면 [외부 접속을 제한한 풀](workers.ko.md#러너-외부-접속-제한)의 Docker-in-Docker 러너를 시작합니다. 인터넷에 연결된 상태에서 러너, 내부 Docker 데몬, 작업 컨테이너가 허용한 호스트에는 프록시를 거쳐서만 접속하고 다른 곳은 거절되는지 확인합니다. 이 테스트는 그 데몬에서 어느 러너도 쓰지 않는 `runquill-egress-*` 프록시와 네트워크를 지웁니다.

[CI](../.github/workflows/ci.yml)는 Go 점검을 amd64와 arm64 네이티브 이미지 빌드, 중첩 Docker 검증과 병렬로 실행합니다. amd64 런타임 점검에서는 K3s도 실행해 호스트 정비, 러너 배정, Pod와 Secret 정리를 확인합니다. 러너 이미지나 그 빌드 워크플로가 바뀌면 추가 OS 빌드 4개도 실행합니다. 별도 작업이 actionlint와 zizmor로 워크플로를 검사하고, amd64 이미지 작업은 빌드한 매니저와 러너 이미지를 Trivy로 스캔합니다. 기반 이미지는 이 저장소 밖에서 바뀌므로, 스캔은 수정판이 있는 HIGH·CRITICAL 취약점을 작업 요약에 보고만 하고 빌드를 실패시키지 않습니다. 관리자와 뷰어에 별도 GitHub 계정을 쓰는 [OAuth 검증](../internal/app/panel_live_oauth_test.go)은 전용 OAuth 앱을 준비해 실행할 수 있습니다.

버전 태그를 올리면 [릴리스 워크플로](../.github/workflows/release.yml)가 아키텍처와 OS별 네이티브 작업에서 각 이미지를 한 번씩 빌드합니다. 테스트한 이미지를 GHCR에 게시하고, 단독 실행 파일은 같은 매니저 이미지에서 꺼냅니다. 릴리스 파일과 다중 아키텍처 이미지에는 서명된 빌드 출처 증명을 붙이고, 이미지 digest를 릴리스 파일 `IMAGES`에 나열하며, [`deploy/k3s/runquill.yaml`](../deploy/k3s/runquill.yaml)의 버전 태그를 바꿔 만든 `runquill-k3s.yaml`에서는 매니저 이미지를 digest로 고정합니다. 게시한 이미지를 아키텍처마다, 그리고 두 실행 파일을 [Syft](https://github.com/anchore/syft)로 스캔해 SPDX JSON SBOM을 `image-IMAGE-ARCH.spdx.json`(예: `image-runquill-runner-debian12-arm64.spdx.json`)과 `runquill-linux-ARCH.spdx.json`으로 첨부하고 `SHA256SUMS`에 넣습니다. 각 SBOM은 해당 실행 파일이나, 다중 아키텍처 태그를 받을 때 그 아키텍처에서 선택되는 플랫폼 이미지에 대해 증명을 붙입니다. 체크아웃에서 바로 적용하는 사용자를 위해 저장소 사본은 최신 릴리스 태그로 유지하고, 릴리스마다 문서 예시와 함께 갱신합니다. 그런 다음 두 아키텍처에서 공개 설치 스크립트로 게시된 릴리스를 검증합니다. 포크는 자기 GitHub 소유자의 네임스페이스에 게시합니다. 익명으로 받을 수 있게 하려면 두 패키지를 공개로 바꿉니다. [GitHub Container registry 접근](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry)

### 릴리스 후보

릴리스마다 먼저 커밋에 접미사가 붙은 태그를 달아 후보를 게시합니다.

```sh
git tag -a v1.1.0-rc.1 -m "Release v1.1.0-rc.1"
git push origin v1.1.0-rc.1
```

접미사가 있는 태그는 릴리스와 같은 점검, 빌드, 증명, SBOM을 거쳐 GitHub prerelease로 게시됩니다. 그런 다음 워크플로가 두 아키텍처에서 공개 설치 스크립트로 설치해 보고, 직전 정식 릴리스에서 이 후보로 업그레이드하는 리허설을 합니다. 따로 지정하지 않으면 prerelease를 고르는 곳은 없습니다. `--version` 없는 `install.sh`와 문서의 `releases/latest/download/install.sh` 링크는 GitHub의 최신 릴리스를 따르는데 prerelease는 최신 릴리스가 되지 않습니다. 업그레이드 리허설도 정식 릴리스에서만 시작하고, 워크플로는 `latest` 같은 움직이는 이미지 태그를 올리지 않습니다. 후보는 `sh install.sh --version v1.1.0-rc.1`로 설치합니다. `deploy/k3s/runquill.yaml`과 문서 예시는 최신 릴리스에 그대로 둡니다.

문제를 고쳤다면 고친 커밋에 새 후보 `-rc.2`를 게시합니다. 후보를 검증했다면 같은 커밋에 릴리스 버전 태그를 답니다.

```sh
git tag -a v1.1.0 -m "Release v1.1.0" 'v1.1.0-rc.1^{commit}'
git push origin v1.1.0
```

워크플로는 후보의 이미지를 복사하지 않고 그 커밋에서 릴리스를 다시 빌드합니다. 실행 파일과 매니저 이미지에는 버전이 들어 있고, `runquill --version`이 보여 주는 이 값을 워크플로가 태그와 대조하므로 다이제스트가 후보와 달라집니다. 두 출처 증명이 같은 커밋을 가리키는지 확인합니다.

```sh
commit=$(git rev-parse 'v1.1.0^{commit}')
for tag in v1.1.0-rc.1 v1.1.0; do
  gh attestation verify "oci://ghcr.io/yakisoba0728/runquill:$tag" --repo yakisoba0728/Runquill --source-digest "$commit"
done
```

## 의존성 업데이트

[Dependabot](../.github/dependabot.yml)은 GitHub Actions, Go 모듈, 패널 npm 패키지, 두 Dockerfile의 Docker 기반 이미지마다 매주 묶음 풀 리퀘스트 하나를 엽니다. 출시된 지 7일이 지난 버전만 제안합니다. 러너 OS 기반 이미지는 릴리스 코드네임(`jammy`, `bookworm`, `resolute`, `trixie`)으로 고정하므로 Dependabot은 변형을 다른 릴리스로 옮기지 않고 다이제스트만 갱신합니다. Go 이미지는 패치, Docker CLI 이미지는 마이너 태그 업데이트를 받고, Go 마이너나 Docker CLI 메이저 버전은 건너뜁니다. 새 러너 OS 릴리스는 `releaseRunnerOS`, 워크플로, 문서를 직접 고쳐 추가합니다.

npm 풀 리퀘스트에서는 브랜치를 체크아웃해 `internal/webui/panel`에서 `npm ci && npm run build`를 실행하고, 다시 빌드한 `internal/webui/panelv2/` 결과물을 푸시합니다. 그러지 않으면 CI의 커밋된 에셋 검사가 실패합니다.

주간 실행 뒤에도 다이제스트가 뒤처져 있으면 고정한 태그의 다이제스트를 조회해 해당 `FROM` 줄의 `sha256`을 직접 바꿉니다.

```sh
docker buildx imagetools inspect ubuntu:jammy --format '{{json .Manifest.Digest}}'
```

## 웹 패널 빌드와 테스트

[`.node-version`](../internal/webui/panel/.node-version)에 고정된 버전을 사용합니다. 현재 Node 26.13.1입니다. Go 빌드는 커밋된 결과를 바이너리에 포함하므로 Node가 필요 없습니다.

```sh
cd internal/webui/panel
npm ci
npm run typecheck
npm test
npm run build
npm run size
npx playwright install
npx playwright test
```

패널 소스가 바뀌면 `internal/webui/panelv2/`의 결과도 함께 커밋합니다. CI는 다시 빌드한 결과가 커밋된 파일과 정확히 일치하는지 확인하고, `go run . panel --demo`를 띄워 Chromium, Firefox, WebKit에서 Playwright를 실행합니다. Ubuntu에서는 `npx playwright install --with-deps`로 시스템 라이브러리도 설치합니다. GitHub Pages 샘플과 릴리스의 `runquill-panel-demo.tar.gz`는 같은 v2 결과를 사용합니다. 릴리스 데모를 열려면 압축을 풀고 `panelv2/` 디렉터리를 HTTP로 서빙합니다. [패널 개발 안내](../internal/webui/panel/README.md)

패널의 모습을 확인하려면 `npm run build` 뒤에 `npm run screenshots`를 실행합니다. 커밋된 빌드를 `go run . panel --demo`로 18190 포트(`--port N`이나 `PANEL_SCREENSHOTS_PORT`로 바꿈)에 띄우고, 화면, 테마(다크, 라이트), 폭(1440, 1366, 390)마다 PNG를 하나씩 `SCREEN-THEME-WIDTH.png` 이름으로 저장합니다. 샘플 패널에 없는 설정, 팀, 감사 기록, API 토큰은 정해 둔 응답으로 라이브 모드에서 엽니다. 저장할 폴더는 `npm run screenshots -- DIR`로 넘기거나 `RUNQUILL_SCREENSHOTS_DIR`로 정합니다. 기본값 `internal/webui/panel/screenshots/`는 git이 무시합니다. 그 뒤의 인자는 Playwright에 넘어갑니다(예: `npm run screenshots -- DIR --grep home`). 새 화면은 `e2e/screenshots.shot.ts`에 더합니다.

## 설치와 업그레이드 검증

Linux에서 셸 문법과 호스트 준비 테스트를 실행합니다. 오프라인 테스트는 가짜 파일시스템과 대체 명령을 사용합니다.

```sh
sh -n install.sh
sh .github/scripts/test-install-offline.sh dash
sh .github/scripts/test-install-offline.sh bash
```

Docker, Compose와 로그인된 `gh`가 있다면 게시된 두 릴리스 사이의 업그레이드를 검증할 수 있습니다.

```sh
python3 .github/scripts/smoke-docker-upgrade.py v1.0.0 v1.1.0
```

이 검증은 이전 릴리스에서 패널 설정과 대기 작업을 만들고 같은 대기열 볼륨으로 업그레이드합니다. 그런 다음 별도의 Docker 워커를 등록해 원래 작업의 완료와 러너 정리를 확인합니다. 이 업그레이드 테스트는 로컬 GitHub API 대역을 사용합니다.

CI는 최신 공개 릴리스를 풀 리퀘스트의 코드로 업그레이드합니다. 그 릴리스보다 새 버전으로 매니저와 러너 이미지를 빌드하고, 소스에서 준비한 릴리스 파일로 소스의 `install.sh --upgrade`를 실행합니다. 로컬에서 같은 검증을 하려면 빌드에 그 버전 태그를 붙이고 `--local`을 전달합니다.

```sh
docker build --build-arg VERSION=v0.6.1-ci -t ghcr.io/yakisoba0728/runquill:v0.6.1-ci .
docker build -t ghcr.io/yakisoba0728/runquill-runner:v0.6.1-ci runner
python3 .github/scripts/smoke-docker-upgrade.py --local v0.6.0 v0.6.1-ci
```

릴리스가 아직 없으면 CI는 이 검증을 건너뜁니다. 릴리스 워크플로는 게시 후 직전 공개 릴리스에서 새 태그로의 업그레이드를 검증합니다.

## 실제 GitHub App 웹훅 검증

기존 배포를 검사하려면 [운영 가이드](operations.ko.md#웹훅만으로-작업-수신-확인)를 따릅니다. [실제 웹훅 스모크 테스트](../.github/scripts/smoke-live-webhook.py)는 검증용 매니저, 별도 Docker 워커, HTTPS 릴레이를 임시로 만듭니다. Docker, Python 3, OpenSSL, curl이 설치된 Linux에서 비공개 테스트 저장소의 기본 브랜치를 대상으로 수동 실행합니다. 먼저 Runquill 소스에서 `docker build -t runquill-live-manager:ci .`로 매니저를 빌드합니다.

개인 계정에 전용 GitHub App을 만들고 **선택한 저장소**로 테스트 저장소 하나에만 설치합니다. 테스트 App에 초기 웹훅 URL을 설정하고 HTTPS 검증을 켭니다. 본문 형식은 JSON을 선택하고 **Workflow job** 이벤트를 구독합니다. 다른 매니저나 러너가 이 저장소의 작업을 가져가지 않도록 합니다. 테스트 저장소의 기본 브랜치에 `.github/workflows/runquill-webhook-job.yml`을 추가합니다. `workflow_dispatch`에 필수 문자열 입력 `nonce`를 정의하고, [작업별 Runquill 라벨](workflows.ko.md#워크플로에서-러너-선택)을 쓰는 짧은 작업 하나를 둡니다.

`GITHUB_REPOSITORY=OWNER/REPO`, `GITHUB_REF=refs/heads/DEFAULT_BRANCH`와 대상 Actions를 조회하고 실행할 수 있는 `GITHUB_TOKEN`을 전달합니다. `RUNQUILL_APP_ID`, `RUNQUILL_APP_PRIVATE_KEY`, `RUNQUILL_WEBHOOK_SECRET`은 보호된 CI 시크릿이나 변수에서 공급합니다. Runquill 소스에서 `python3 .github/scripts/smoke-live-webhook.py`를 실행합니다. 폴링을 끈 상태에서 서명된 대기·완료 웹훅과 Docker 워커 실행, 컨테이너 삭제, 러너 등록 해제를 확인합니다. 스크립트가 테스트 App의 웹훅 URL을 임시로 바꾸고 종료 시 복원합니다. 중단에 대비해 같은 러너의 항상 실행되는 단계에서 `--restore-webhook`으로 복원할 수도 있습니다.
