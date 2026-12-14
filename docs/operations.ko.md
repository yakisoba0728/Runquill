# Runquill 운영

[Runquill README](../README.ko.md) · [English](operations.md)

이 가이드의 명령은 설치 디렉터리에서 실행합니다. 기존 배포에 사용한 Compose 파일을 같은 순서로 지정하세요. `setup`과 설정 마법사는 이 파일 목록을 `.env`의 `COMPOSE_FILE`에 기록하므로(예: `COMPOSE_FILE=compose.yaml:compose.panel.yaml`) `docker compose`만 실행해도 같은 파일을 사용합니다. `compose.settings.yaml` 같은 자체 오버레이는 이 목록 끝에 추가합니다. 이전 버전으로 설치했거나 `.env`를 직접 작성해 `COMPOSE_FILE`이 없다면, `docker compose`만 보이는 예제에도 패널을 쓸 때는 `-f compose.yaml -f compose.panel.yaml`을 붙이고 SSH 워커 또는 자체 오버레이 파일도 이어서 지정합니다. `COMPOSE_FILE` 줄을 직접 추가해도 됩니다.

## 재부팅 후 확인

systemd 서버에서 Docker 서비스와 매니저 컨테이너의 자동 시작 상태를 확인합니다. 표준 Compose의 매니저에는 `restart: unless-stopped`가 설정되어 있습니다. 재부팅 전에 매니저가 실행 중이고 활성 작업이 없는지 확인하세요. Cloudflare Tunnel을 쓰는 경우 cloudflared 서비스도 확인합니다.

```sh
cd "$HOME/runquill"
systemctl is-enabled docker.service
docker compose -f compose.yaml -f compose.panel.yaml ps
docker compose -f compose.yaml -f compose.panel.yaml exec -T manager runquill status
systemctl is-enabled cloudflared.service
```

재부팅 후 SSH로 다시 접속합니다. 아래 예제가 사용하는 공개 주소는 내 도메인으로 바꿉니다. 별도 터널이 없다면 cloudflared 점검과 마지막 HTTPS 요청은 사용 중인 패널 접속 방식으로 바꿉니다.

```sh
cd "$HOME/runquill"
uptime -s
systemctl is-active docker.service cloudflared.service
docker compose -f compose.yaml -f compose.panel.yaml ps
curl -fsS http://127.0.0.1:8080/readyz
curl -fsS -o /dev/null -w '%{http_code}\n' https://runner-ci.example.com/
```

`/readyz`에서 `ready: true`를 확인합니다. [첫 작업을 실행](workflows.ko.md#첫-작업-확인)하고 매니저를 수동으로 시작하지 않은 상태에서 작업 접수, 실행, 러너 정리까지 확인합니다.

## 웹훅만으로 작업 수신 확인

1. 공개 HTTPS 웹훅이 이미 활성화된 테스트 환경을 사용합니다. 먼저 기존 폴링 간격을 기록합니다.
2. 패널 관리자 **설정**에서 폴링 간격을 `0`으로 저장합니다. 패널 저장값이 없는 배포에서는 `.env`의 `RUNQUILL_POLL_INTERVAL`을 `0`으로 바꾸고 기존 Compose 파일로 매니저를 다시 띄웁니다. 패널에 저장한 값은 `.env` 기본값보다 우선합니다.
3. 연결한 비공개 저장소에서 새 [첫 작업](workflows.ko.md#첫-작업-확인)을 실행합니다. GitHub App의 **Advanced → Recent deliveries**에서 같은 작업 ID의 `queued` 이벤트가 HTTP `202`를 받았는지 확인합니다. 매니저 로그에서 `source=webhook` 및 `added=true`와 함께 `runner started`, `runner removed`가 기록됐는지 봅니다. GitHub에서 작업 성공과 러너 등록 해제를 확인합니다.
4. 테스트 전 간격으로 복원합니다. 웹훅 누락을 폴링으로 보완할 경우 기본값은 `30s`입니다.

## 증상별 점검

| 증상 | 먼저 확인할 항목 |
| --- | --- |
| GitHub에서 작업이 대기 중인데 Runquill에서 보이지 않음 | `runquill doctor --repo OWNER/REPO`와 `runquill diagnose OWNER/REPO`로 App 접근 범위, 저장소 소유자, 작업 라벨, 최근 폴링 상태를 확인합니다. |
| Runquill에 작업이 보이지만 러너가 시작되지 않음 | 패널의 대기열과 호스트 화면에서 남은 슬롯, 풀 및 OS 설정과 마지막 재시도 사유를 확인합니다. |
| 웹훅 응답이 `401` | 실제 GitHub 전달 요청이면 App과 매니저의 웹훅 시크릿이 같은지 확인합니다. 서명 없는 직접 테스트의 `401`은 정상입니다. |
| 패널, CLI, MCP, 웹훅, 워커가 `Retry-After`와 함께 `429`를 받음 | 한 주소가 보낸 인증 정보가 1분 안에 30번 실패했습니다. 매니저 로그에서 `refusing a client that keeps failing authentication`을 찾습니다. `surface`는 `panel`, `webhook`, `worker` 중 하나이고 `client`는 주소입니다. 프록시나 터널 뒤에서는 프록시의 주소입니다. 그곳에서 폐기된 토큰, 예전 워커 토큰, 잘못된 웹훅 시크릿을 찾으세요. 거부는 그 1분이 끝나면 풀립니다. 웹훅 서명은 항상 확인하므로 GitHub의 전달은 계속 통과합니다. [실패한 로그인](panel.ko.md#실패한-로그인)과 [워커 인증 정보](outbound-workers.ko.md#실패한-인증-정보)를 참고하세요. |
| 터널에서 `502` 또는 서비스 연결 오류 | `systemctl status cloudflared`, `curl -fsS http://127.0.0.1:8080/readyz`, Compose 컨테이너 상태와 패널의 8081 포트 라우팅을 확인합니다. |
| 로그인 후 콜백 오류 | 실제 브라우저 주소, `RUNQUILL_PANEL_URL`, App의 `/auth/github/callback` 등록 주소에서 스킴과 호스트, 포트가 일치하는지 확인합니다. |

## 샘플 패널

[GitHub Pages 데모](https://yakisoba0728.github.io/Runquill/)가 게시되면 첫 작업 정리, 웹훅 누락 후 복구, 워커 오프라인을 샘플 데이터로 체험할 수 있습니다. 로컬에서는 `"$HOME/runquill/runquill" panel --demo`를 실행하고 [127.0.0.1:8081](http://127.0.0.1:8081/)을 엽니다. 소스 체크아웃에서는 `go run . panel --demo`를 사용합니다. 다른 루프백 포트를 지정하려면 `--port PORT`를 붙이고, 빈 포트를 자동으로 고르려면 `--port 0`을 붙입니다.

데모를 게시하려면 **Settings → Pages → Source**에서 **GitHub Actions**를 선택하고 `main`에서 [Publish sample panel](../.github/workflows/demo-pages.yml) 워크플로를 실행합니다. 워크플로는 데모의 HTML, CSS, 스크립트와 라이선스를 게시합니다. 배포 주소는 실행 결과에 표시됩니다. [GitHub Pages 설정](https://docs.github.com/en/pages/getting-started-with-github-pages/configuring-a-publishing-source-for-your-github-pages-site)

## 웹 패널과 팀 권한

안내형 패널 설정을 지원하는 릴리스에서 `sh install.sh --dir "$HOME/runquill" --panel`을 실행하면 설치 프로그램이 패널 오버레이를 포함해 Compose를 시작합니다. `setup`으로 구성한 기존 설치에 추가하려면 설치 디렉터리에서 `./runquill setup --panel`을 실행하고 화면에 표시된 Compose 명령을 따릅니다. 브라우저에서 HTTPS 주소로 접속하려면 `--panel-url https://panel.example.com`을 추가합니다. 기본 주소는 `http://127.0.0.1:8081`입니다.

패널을 켜고 새로 설치하면 GitHub App 하나로 러너 등록과 로그인까지 진행합니다. 설정 과정에서 패널 콜백을 등록하고 앱 자격 증명을 로컬에 저장합니다. 개인 계정은 설치 소유자를 첫 관리자로 자동 등록합니다. 조직 설치에서는 첫 관리자의 숫자 GitHub 계정 ID를 입력하세요. 해당 계정으로 `gh api user --jq .id`를 실행하면 확인할 수 있습니다. 매니저가 시작되면 등록한 GitHub 계정으로 로그인합니다.

기존 러너 전용 설치에 패널을 추가할 때는 별도의 [GitHub OAuth App](https://docs.github.com/en/apps/oauth-apps/building-oauth-apps/creating-an-oauth-app)을 연결할 수 있습니다. 수동으로 설정하려면 패널 주소를 OAuth App의 홈페이지로 등록하고 콜백 주소에는 `/auth/github/callback`을 붙입니다. `.env`에 다음 값을 입력합니다.

```dotenv
RUNQUILL_PANEL_URL=http://127.0.0.1:8081
RUNQUILL_PANEL_GITHUB_CLIENT_ID=your-oauth-client-id
RUNQUILL_PANEL_GITHUB_CLIENT_SECRET=your-oauth-client-secret
RUNQUILL_PANEL_BOOTSTRAP_ID=12345678
```

매니저 설정에 위 값을 추가하고 패널 오버레이로 빌드합니다. 패널은 로컬 8081 포트에 열리고 기존 8080 포트는 웹훅 서비스에 사용됩니다.

```sh
RUNQUILL_MANAGER_IMAGE=runquill-manager:local docker compose -f compose.yaml -f compose.panel.yaml up -d --build
```

릴리스로 설치한 경우 이미지 이름을 재정의하지 않고 같은 Compose 파일에 `--no-build`를 사용합니다. 멀티 서버 설정에서는 `-f compose.ssh.yaml`도 전달합니다. 바이너리를 직접 실행하는 경우 `RUNQUILL_PANEL_ADDR=127.0.0.1:8081`을 설정합니다. 원격 루프백 접속에는 SSH 터널을 이용하세요. 팀이 공유할 때는 `RUNQUILL_PANEL_URL`에 HTTPS 주소를 지정하고, HTTPS 역프록시에서 원래 Host 헤더를 유지해 패널의 8081 포트로 전달합니다. HTTPS 주소를 쓰면 패널이 `Strict-Transport-Security: max-age=31536000`을 보내므로, 브라우저는 1년 동안 그 호스트 이름에 HTTPS로만 접속합니다. 공개 웹훅은 별도로 8080 포트로 전달합니다. 같은 호스트 이름에서 경로 규칙으로 분리하는 방법은 [Cloudflare Tunnel 가이드](cloudflare-tunnel.ko.md)를 참고하세요.

**패널 버전.** 패널 v1과 이를 고르던 `RUNQUILL_PANEL_V2`는 제거됐습니다. 매니저 환경이나 `.env`에 `RUNQUILL_PANEL_V2`가 남아 있으면 무시하고, 시작할 때 경고를 한 번 로그에 남깁니다. 편할 때 지우세요. 예전 패널의 북마크와 링크는 계속 해당 화면을 엽니다. 소스 체크아웃에서 샘플 데이터로 패널을 보려면 `go run . panel --demo`를 실행하세요.

| 역할 | 패널 권한 |
| --- | --- |
| Viewer | 개요, 대기열, 작업 기록, 러너, 호스트와 풀, 사용량을 봅니다. `fleet:read` API 토큰을 만들 수 있습니다. |
| Operator | Viewer 권한에 더해 호스트의 새 작업 배정을 멈추거나 재개하고, 대기 중인 작업을 취소하거나 즉시 재시도하고, 러너 로그를 봅니다. `hosts:write`와 `jobs:write` 토큰도 만들 수 있습니다. |
| Admin | Operator 권한에 더해 팀 사용자 등록·비활성화, 모든 토큰 조회와 폐기, 설정과 사용량 비용 단가 변경, 워크플로 이전, 백업 상태 확인, 대기열 백업 다운로드, 저장소 점검, 감사 기록 조회를 합니다. `audit:read` API 토큰도 만들 수 있습니다. |

팀 사용자는 등록된 GitHub 계정으로 로그인합니다. 관리자는 GitHub 로그인이나 숫자 계정 ID로 팀원을 추가합니다. 로그인을 입력하면 패널이 GitHub 공개 사용자 API로 계정 ID를 확인하며, 개인 사용자 계정만 등록할 수 있습니다. 토큰은 1~90일 뒤 만료되고 권한 범위는 하나이며 패널에서 폐기할 수 있습니다. 토큰 원문은 발급 시 한 번만 표시됩니다. `Authorization: Bearer <token>` 헤더로 보냅니다. 토큰은 자기 범위의 경로만 호출할 수 있으므로 조회와 변경을 함께 하려면 토큰 두 개가 필요합니다. 러너 로그, 워크플로 이전, 백업 등 관리자 경로에는 어떤 토큰도 쓸 수 없습니다. 예외로 `audit:read` 토큰은 감사 기록을 읽을 수 있습니다. 모든 경로는 [API 명세](../api/openapi.yaml)에 있습니다.

| 범위 | 경로 |
| --- | --- |
| `fleet:read` | `GET /snapshot`, `GET /api/events`, `GET /api/jobs`, `GET /api/jobs/{id}`, `GET /api/elastic`, `GET /api/hosts/resources`, `GET /api/usage`, `GET /api/usage/rightsizing`, `POST /mcp` |
| `hosts:write` | `POST /api/hosts/cordon`에 `{"host":"local","cordoned":true}`를 보냅니다. 배정을 멈춰도 실행 중인 러너는 계속 처리됩니다. |
| `jobs:write` | `POST /api/jobs/{id}/cancel`, `POST /api/jobs/{id}/retry` |
| `audit:read` | `GET /api/audit`. 관리자만 만들 수 있고, 소유자의 역할을 낮추면 삭제됩니다. |

**작업 기록**은 최신 작업부터 대기, 실행 중, 종료, 실패 결과와 함께 보여줍니다. 저장소, 결과, 최근 1시간·24시간·7일로 필터링할 수 있습니다. 끝난 작업은 7일 동안 보관하고 작업 로그는 GitHub에 남습니다. `GET /api/jobs`도 같은 목록을 반환하며 `repository`, `outcome`, `since`와 `until`(Unix 초), `limit`(최대 100), 그리고 응답의 `next` 값을 `before`로 받습니다. 각 행에는 GitHub가 보고한 작업 결론이 `github_conclusion`(`success`, `failure`, `cancelled` 등)으로, 워크플로 이름과 브랜치가 `workflow_name`과 `head_branch`로 들어 있습니다. Runquill은 이 값을 `workflow_job` completed 웹훅에서 읽거나, 러너가 끝났을 때 GitHub에 직접 물어보므로 폴링만 쓰는 설치에서도 기록됩니다. 같은 라벨의 다른 러너가 가져간 작업처럼 Runquill 러너 없이 실행 중인 작업은 5분 동안 바뀌지 않으면 GitHub에 확인하고, 그 뒤로는 바뀌지 않은 시간만큼 기다렸다가 최대 1시간 간격으로 다시 확인합니다.

Operator와 Admin은 러너 없이 대기 중인 작업을 패널이나 `jobs:write` 토큰으로 관리할 수 있습니다. **지금 재시도**는 재시도 대기 시간을 없애 다음 스케줄링에서 작업을 시도하게 합니다. **작업 취소**는 작업을 `cancelled by @LOGIN` 사유로 실패 처리하고 러너를 시작하지 않습니다. GitHub의 실행은 GitHub에서 취소하거나 다시 실행할 때까지 대기 상태로 남습니다.

감사 기록에는 로그인, 팀, 토큰, 호스트, 작업, 설정, 백업 변경과 러너 로그 조회, 워크플로 이전이 실행한 사람의 로그인과 함께 남습니다. 작업 종류나 실행한 사람의 로그인 또는 ID로 필터링하고, 이전 기록을 페이지 단위로 불러올 수 있습니다. 설정 변경은 바뀐 항목마다 이전 값과 새 값을 기록하며, 이름이 비밀값으로 보이는 항목은 값을 남기지 않습니다.

매니저는 1시간마다 `RUNQUILL_AUDIT_RETENTION`(기본값 `365d`)보다 오래된 감사 기록을 삭제합니다. `2160h` 같은 Go 기간이나 `90d` 같은 일 단위 값을 `1h` 이상으로 지정합니다. `0`(또는 `off`)으로 지정하면 모든 기록을 보관합니다. 삭제한 기록은 되돌릴 수 없고 대기열 백업에도 감사 기록은 포함되지 않으므로, 오래된 기록이 필요하다면 미리 보관 기간을 늘려 두세요. 패널을 켠 상태에서 잘못된 값이나 음수 값을 지정하면 매니저가 시작하지 않으며, `runquill doctor`가 설정된 보관 기간을 보여 줍니다. Compose 패널 오버레이를 쓰면 `.env`에 지정하고 Compose를 다시 실행합니다.

패널은 Server-Sent Events로 실시간 갱신하고, 스트림을 쓸 수 없으면 폴링으로 전환합니다. Cmd+K 또는 Ctrl+K로 명령 팔레트를 열고, 밝은 테마·어두운 테마·시스템 설정 중에서 고를 수 있습니다. 화면별 기능과 사용 권한은 [패널 가이드](panel.ko.md)에서 확인하세요.

패널에서 작업을 선택하면 러너 라벨, 대기 또는 시작 원인, 최근 재시도 이유를 확인할 수 있습니다. 설정된 GitHub App 접근 범위는 **GitHub 연결**에 표시됩니다. 패널에는 발견한 작업만 표시되므로, 화면에 작업이 없으면 `runquill diagnose OWNER/REPO`로 GitHub App의 접근 범위, 작업의 GitHub 라벨, 작업 발견(웹훅·폴링)을 점검하세요. 같은 원인은 `runquill status --json`의 작업별 `diagnostic` 객체에 `code`와 `message`로도 표시됩니다.

## 사용량 통계

**사용량** 화면과 `GET /api/usage`는 끝난 작업의 수, 실패, 러너 사용 시간, 대기 시간을 UTC 날짜, 저장소, 풀, 호스트별로 보여줍니다. 작업은 끝난 UTC 날짜에 한 번만 집계합니다. 실패는 Runquill이 포기했거나 패널에서 취소한 작업이며 GitHub 작업 결과와는 다릅니다. GitHub 결론은 `github_succeeded`와 `github_failed`로 따로 셉니다. 일별 합계는 대기열 DB에 400일 동안 보관하지만 대기열 백업에는 포함되지 않습니다. [자세히](panel.ko.md#사용량-통계)

매니저는 작업마다 측정한 CPU와 메모리 최고값, 러너의 메모리 부족 종료 여부도 기록합니다. `runquill usage --rightsizing`은 최고값이 한도보다 훨씬 낮거나 한도에 가까운 풀이나 워크플로 작업을 보여 줍니다. [작업 자원](elastic-limits.ko.md#작업-자원)

### 사용량 비용

사용량 화면은 러너 사용 시간을 금액으로도 보여 줄 수 있습니다. 러너 1시간당 직접 정한 비용(워커 풀별로 따로 정할 수 있음)과, 입력한 분당 가격으로 계산한 GitHub 호스팅 러너 비용입니다. Runquill에는 가격이 들어 있지 않으므로 GitHub 가격은 [GitHub 러너 가격표](https://docs.github.com/en/billing/reference/actions-runner-pricing)에서 확인해 입력하세요. 관리자는 패널의 **사용량** 화면에서 단가를 설정합니다. 배포 기본 단가를 주려면 `RUNQUILL_USAGE_COST`에 JSON 객체 하나를 설정합니다.

```sh
RUNQUILL_USAGE_COST='{"currency":"USD","runner_hour":0.05,"github_minute":0.008,"pools":{"gpu":{"runner_hour":1.2}}}'
```

`currency`는 `USD`나 `KRW` 같은 세 글자 코드입니다. `runner_hour`와 `github_minute`는 기본 단가이며 0부터 1000000까지입니다. 하나를 빼면 그 금액은 계산하지 않습니다. `pools`는 워커 풀 64개까지 단가를 따로 정합니다. `runner_hour` 단가가 있으면 `daily_budget`과 `monthly_budget`을 넘은 UTC 기준 하루나 한 달마다 한 번 [`cost_budget` 인시던트](notifications.ko.md#이벤트와-인시던트)를 엽니다. 값이 올바르지 않으면 매니저가 시작되지 않습니다. 패널에서 저장한 단가와 패널의 **비용 계산 끄기**는 이 값을 대체합니다. 이 값과 같은 단가를 저장하면 패널 쪽 값이 없어지므로, 이후 환경변수를 바꾸면 다시 적용됩니다. 단가가 없으면 사용량 보고서는 이전과 같습니다. [사용량 비용](panel.ko.md#사용량-비용)

## 러너 로그

Operator와 Admin은 **러너** 화면에서 러너를 선택한 뒤 **로그** 탭에서 작업을 맡은 러너의 컨테이너 출력을 보거나 이어서 받을 수 있습니다. GitHub 단계 로그가 아니라 러너 프로세스의 로그입니다. `local`과 `ssh://` 호스트의 러너만 지원하며 API 토큰으로는 볼 수 없습니다. 실제 운영 환경에서는 아직 검증하지 않았습니다. [자세히](panel.ko.md#러너-로그)

## 원격 CLI

다른 컴퓨터에서 패널 API로 `runquill fleet status`, `jobs list`, `jobs show`, `runners list`, `hosts list`, `pools list`, `usage`, `usage --rightsizing`, `elastic`, `hosts cordon`, `hosts uncordon`, `jobs cancel`, `jobs retry`, `audit tail`을 실행할 수 있습니다. `RUNQUILL_URL`에 패널 주소를 지정하고 토큰은 `RUNQUILL_TOKEN`이나 `--token-file`로 전달합니다. 스크립트에서는 `--json`을 붙입니다. 명령마다 맞는 토큰 범위가 필요합니다. `audit tail`에는 관리자만 만들 수 있는 `audit:read` 토큰이 필요합니다. [원격 CLI 가이드](remote-cli.ko.md)

## 코딩 에이전트용 MCP

`POST /mcp`는 운영 현황, 작업, 호스트, 사용량, 작업 리소스 적정성, 탄력적 한도 결정을 읽기 전용 [Model Context Protocol](https://modelcontextprotocol.io/) 도구로 제공합니다. HTTP로 `fleet:read` 토큰을 보내거나, `runquill mcp`를 패널로 전달하는 로컬 stdio 서버로 실행합니다. 브라우저 세션은 항상 거부합니다. 실제 MCP 클라이언트로는 아직 검증하지 않았습니다. [MCP 가이드](mcp.ko.md)

## 상태 확인과 업그레이드

대기 작업 수, 러너 슬롯 사용량, 시작 및 정리 횟수를 모니터링하려면 별도 [Prometheus 메트릭 리스너](metrics.ko.md)를 활성화하세요.

```sh
docker compose exec manager runquill status
```

실행 중인 러너 수와 서버별 상태·슬롯 사용량, GitHub 작업 링크를 한 번에 확인할 수 있습니다. `WAITING`은 바로 실행할 수 있는 작업의 발견 순서를 표시하며, [저장소 간 슬롯 공유](workers.ko.md#저장소-간-슬롯-공유) 때문에 실제 시작 순서는 다를 수 있습니다. `RETRY`에는 다음 시도까지 남은 시간과 최근 실패 또는 리스 대조 사유(있는 경우)가 표시됩니다. 바이너리를 직접 실행하는 경우 매니저와 같은 큐 및 러너 백엔드 설정으로 `runquill status`를 실행합니다.

운영 패널에서 대기 순서, 대기 시간, 재시도 이유를 확인하고 저장소, 작업 ID, 풀로 작업을 필터링할 수 있습니다. 워커와 러너 표에는 호스트 상태, 사용 중·예약 슬롯, 정비 상태, 실행 시간이 표시됩니다. 풀 용량은 전체 한도를 적용하기 전의 워커 슬롯을 보여주고, 개요에는 실제로 사용할 수 있는 슬롯 수가 표시됩니다.

관리자는 **설정**에서 전체 및 워커별 슬롯 한도, GitHub 폴링 주기, 러너 이미지, Docker 워커와 풀 정책을 바꿀 수 있습니다. 변경 내용은 대기열 DB와 감사 기록에 저장되며, 매니저를 재시작하지 않고 새 작업 할당에 적용됩니다. 초기값은 배포 설정에서 가져옵니다. SSH 워커는 배포 시 등록한 SSH 인증을 사용하고, 아웃바운드 에이전트에는 배포 시 등록한 인증 파일이 필요합니다. GitHub App, 패널 주소 및 Tailscale은 설치 마법사에서 설정합니다.

스크립트나 모니터링 도구에서는 `docker compose exec -T manager runquill status --json`을 사용합니다. 스키마 버전 1에 `slot_limit`, `runners`, `hosts`, `jobs`가 들어 있습니다. 사용 중인 슬롯은 응답한 서버에서 관측한 값이고, 예약 슬롯에는 오프라인 서버와 소유 서버를 확인할 수 없는 러너 기록이 포함됩니다. Docker 호스트 구성이 충돌하면 작업 목록과 `docker_error`가 출력되고, `runners`는 `null`이며 명령은 실패 코드로 종료합니다.

`runquill doctor --json`은 점검 결과를 `{"checks":[{"name":"configuration","ok":false,"error":"set RUNQUILL_OWNER"}],"passed":false}` 형식의 JSON 문서 하나로 출력합니다. 통과한 항목에는 `error`가 없습니다. 하나라도 실패하면 사람이 읽는 출력과 같이 종료 코드 1로 끝납니다. 사람이 읽는 출력은 실패가 있으면 마지막 줄에 이 문서의 [증상별 점검](#증상별-점검) 링크를 안내합니다.

doctor는 값이 잘못되면 매니저가 시작하지 않는 설정도 읽어 확인합니다. S3 설정을 포함한 [예약 백업](backups.ko.md), [알림](#알림-보내기), [탄력적 한도](elastic-limits.ko.md), [메트릭 리스너](metrics.ko.md)가 대상이며, 설정한 항목만 보고하고 S3 버킷에는 접속하지 않습니다. 없는 `RUNQUILL_BACKUP_DIR`은 만들지 않고, 매니저가 만든다고 안내합니다. 대기열 데이터베이스가 있으면 읽기 전용으로 SQLite `PRAGMA quick_check`를 실행합니다. 손상이 발견되면 매니저를 멈추고 백업에서 [대기열을 복구](#대기열-백업과-복구)합니다.

`doctor`는 레지스트리 미러 설정, 각 Docker 풀의 캐시 사용 여부와 호스트당 웜 러너 목표 수, 그리고 캐시를 사용하는 접근 가능한 로컬 및 SSH 호스트의 캐시 볼륨 수를 표시합니다.

GitHub에서 작업이 대기 중이라면 `docker compose exec manager runquill diagnose OWNER/REPO`로 원인을 확인할 수 있습니다. 저장소 범위의 읽기 전용 토큰으로 App의 접근 권한을 확인하고, 마지막 저장소 폴링 결과, 잘못된 라벨, 재시도 이유, 워커 슬롯 부족을 함께 보여줍니다.

`docker compose exec manager runquill gc --dry-run`은 대기열 리스와 맞지 않는 Runquill 러너 컨테이너를 찾아 Docker 호스트와 상태를 보여줍니다. 큐에 관련 작업 정보가 있으면 GitHub 작업 상태도 조회하고, 큐나 호스트가 응답하지 않으면 부분 조회임을 표시합니다. 이 명령은 컨테이너와 큐 데이터를 읽기만 합니다.

정리하려면 `docker compose exec manager runquill gc --remove-orphans`를 실행합니다. 대기열 리스가 없고 작업을 실행하고 있을 수 없는 러너 컨테이너를 삭제하며, 남겨둔 러너는 이유와 함께 출력합니다. `--grace`(기본 `10m`, 최소 `1m`)보다 최근에 만든 러너는 건드리지 않으므로 시작 중인 러너는 안전합니다. 리스가 다른 호스트에 기록된 러너, 큐에 작업 기록이 없는데 실행 중인 러너, GitHub에서 작업이 끝나지 않았거나 러너가 사용 중으로 보이는 경우, GitHub에 연결할 수 없는 경우에는 러너를 남깁니다. 큐에 작업이 있는 러너는 GitHub 러너 등록을 먼저 삭제한 뒤 Docker ID로 컨테이너를 삭제합니다. `local`과 `ssh://` 호스트에서만 동작하며, `agent://` 워커와 Kubernetes 백엔드는 건너뛰었다고 표시합니다. 호스트 조회나 삭제에 실패하면 상태 코드 1로 종료합니다.

`docker compose exec manager runquill gc --unused --dry-run`은 Runquill이 받은 러너 이미지와 캐시 볼륨 중 `RUNQUILL_CLEANUP_AFTER`(기본 `30d`) 동안, Docker 저장소 중 `RUNQUILL_CLEANUP_DOCKER_STORES_AFTER`(기본 `7d`) 동안 어떤 러너도 쓰지 않은 항목을 보여줍니다. `--dry-run` 없이 실행하면 삭제하며, 매니저도 `RUNQUILL_CLEANUP_INTERVAL`마다 같은 기준으로 정리합니다. `--older-than`으로 다른 보존 기간을 지정할 수 있습니다. 직접 받거나 빌드한 이미지는 삭제하지 않습니다. [정리](runner-images.ko.md#사용하지-않는-이미지와-캐시-볼륨-정리)

- `RUNQUILL_MAX_RUNNERS`의 기본값은 2이고, 패널의 슬롯 한도처럼 1부터 1000까지 받습니다. 그보다 큰 `RUNQUILL_MAX_RUNNERS`는 경고와 함께 1000으로 낮춥니다. 이전 버전에서 그보다 큰 슬롯 한도를 저장했다면 매니저가 시작할 때 1000으로 낮추며, 패널에서 설정을 저장할 때까지 `runquill doctor`가 이 변경을 보고합니다. 생성에 실패했거나 러너가 작업을 받지 못하고 종료된 작업은 15초 뒤 재시도하며, 그동안 다음 작업이 빈자리를 사용할 수 있습니다. 연속으로 실패할 때마다 대기 시간이 두 배로 늘어 최대 10분이 되므로, 러너 이미지가 손상되어도 GitHub API 요청 한도를 소진하지 않습니다. 러너 등록에서 걸린 경우를 포함해 GitHub 요청 한도에 걸린 경우는 실패로 세지 않고, GitHub가 알려준 재설정 시각을 GitHub 시계에서 매니저 시계로 바꿔 그때까지 기다립니다. **지금 재시도**를 누르면 다시 15초부터 시작합니다. GitHub는 24시간 넘게 대기한 self-hosted 작업을 실패 처리합니다. [GitHub 러너 배정 규칙](https://docs.github.com/en/actions/reference/runners/self-hosted-runners#routing-precedence-for-self-hosted-runners)
- Runquill은 24시간 안에 시작하지 못한 작업을 사유와 마지막 재시도 오류와 함께 실패로 기록합니다. 저장소가 더 이상 조건에 맞지 않을 때(예: 보관 처리되었거나, 다른 소유자로 옮겨졌거나, `RUNQUILL_ALLOW_PUBLIC_REPOSITORIES` 없이 공개로 바뀐 경우)와 공개 저장소의 작업이 fork의 워크플로 실행에서 온 경우에도 바로 실패로 기록합니다. 워크플로 실행이나 저장소가 삭제되어 GitHub가 대기 중인 작업을 404 Not Found로 답하면 `GitHub job no longer exists` 사유로 바로 실패 처리합니다. 패널에서 취소한 작업도 실패로 기록됩니다. 실패한 작업은 대기열로 돌아오지 않습니다. GitHub의 실행은 GitHub에서 취소하거나 다시 실행할 때까지 대기 상태로 남고, 다시 실행하면 새 작업이 생깁니다. 사유는 패널의 작업 기록에 표시되며, 이런 이유로 실패한 작업은 매니저 로그에도 `job failed`로 남습니다.
- 매니저 로그는 `docker compose logs -f manager`로 확인합니다. 작업 단계 출력은 평소처럼 GitHub 워크플로에 남습니다. 러너 Dockerfile은 GitHub Actions 러너를 다이제스트로 고정하므로 `--pull`만으로는 같은 버전이 다시 빌드됩니다. 소스 설치에서 새 러너 버전을 적용하려면 체크아웃을 갱신한 뒤 `docker build --pull -t runquill-runner:local runner`를 다시 실행하거나, `docker build --pull --build-arg RUNQUILL_RUNNER_BASE=ghcr.io/actions/actions-runner:latest -t runquill-runner:local runner`로 현재 업스트림 이미지를 빌드합니다. 이미 실행 중인 작업은 사용하던 이미지로 마무리됩니다. `RUNQUILL_LOG_FORMAT`을 `text` 또는 `json`으로 설정하면 구조화된 로그를 남기고, `RUNQUILL_LOG_LEVEL`은 `debug`, `info`, `warn`, `error` 중 하나로 설정합니다. 형식을 지정하지 않으면 기존 형태의 로그를 출력합니다. 잘못된 값을 넣으면 명령이 상태 코드 2로 종료합니다. `compose.yaml`은 Docker 데몬의 기본 로그 드라이버 대신 `json-file`을 사용해 매니저 로그를 10 MB 파일 최대 세 개까지 보관합니다. `journald` 같은 다른 드라이버를 쓰려면 자체 오버레이에서 매니저의 `logging`을 지정합니다. Compose는 파일 간 `logging.options`를 병합하므로 해당 드라이버가 받지 않는 옵션은 비웁니다.
- 8080 포트의 `GET /healthz`는 대기열 DB가 응답하면 HTTP 200을 반환합니다. `GET /readyz`는 여기에 더해 최근 2분 안에 스케줄링이 성공했고 GitHub App 인증 실패가 없어야 준비 상태로 봅니다. 그렇지 않으면 HTTP 503과 함께 `scheduler`가 `starting`, `failing`, `stalled` 중 하나인 JSON을 반환하며, `database`와 `github_auth`에 나머지 점검 결과가 표시됩니다. 오류 상세는 매니저 로그에만 남습니다. Compose 매니저는 이미지에 포함된 `wget`으로 30초마다 `/healthz`를 확인하므로 `docker compose ps`에 `healthy` 또는 `unhealthy`가 표시됩니다. Docker는 이 상태를 표시할 뿐 컨테이너를 재시작하지 않습니다.
- 매니저 시계가 약 1분 넘게 어긋나면 GitHub는 App JWT를 거부합니다. 매니저는 GitHub API 응답마다 `Date` 헤더로 GitHub 시계를 읽어, 자기 시계와 최대 1시간 차이 안에서 JWT 시각을 GitHub 시계에 맞춥니다. 그래서 시계가 어긋나면 요청 하나가 실패하고 다음 요청부터 GitHub 시각을 씁니다. 설치 토큰 만료도 같은 시계로 판단합니다. 리디렉션으로 다른 호스트에서 온 응답은 무시합니다. 차이가 30초 이상 바뀔 때마다 로그에 경고를 남기고, 차이가 1시간 한도를 넘으면 App JWT가 계속 실패하므로 오류로 기록합니다. 외부 워커와 작업 시각도 이 시계를 쓰므로 시계 동기화는 계속 유지하세요.
- 러너는 저장소 범위의 일회용 JIT 러너입니다. 기본 풀에서는 작업마다 새 컨테이너와 내부 Docker 데몬이 생기므로 `docker build`, `services:`, `container:`를 사용할 수 있습니다. 작업이 끝나면 컨테이너와 내부 이미지, 볼륨, 작업 디렉터리가 삭제됩니다. `cache`를 켠 풀의 이름 있는 캐시 볼륨은 작업이 끝나도 남고, 로컬과 SSH 호스트에서는 정리 보존 기간을 따릅니다.
- 운영 환경마다 매니저 하나를 실행합니다. 원래 Python 버전에서 올라오는 경우를 포함해 업그레이드할 때는 Compose의 `queue` 볼륨을 유지합니다. 매니저를 재시작해도 대기열과 현재 러너 기록을 이어받습니다.
- Compose는 이 볼륨을 `프로젝트이름_queue`로 만듭니다. 프로젝트 이름은 기본적으로 설치 디렉터리 이름을 소문자로 바꾸고 영문자, 숫자, `-`, `_` 외의 문자를 뺀 값이므로 `$HOME/runquill`에서는 `runquill_queue`가 됩니다. 디렉터리 이름을 바꾸거나 다른 이름의 디렉터리로 옮기거나 다른 `-p`를 지정하면 매니저가 빈 새 볼륨으로 시작해 러너 기록, 저장된 패널 설정, 대기 작업을 잃습니다. 현재 볼륨 이름은 `docker volume ls --filter name=_queue`로 확인합니다. 다른 디렉터리에서 실행하려면 매니저를 멈춘 뒤 `.env`의 `COMPOSE_PROJECT_NAME`에 기존 프로젝트 이름(예: `COMPOSE_PROJECT_NAME=runquill`)을 지정하고 그곳에서 시작합니다.
- 매니저를 시작할 때와 매번 검색을 마치고 `RUNQUILL_POLL_INTERVAL`(기본 `30s`)이 지난 뒤 GitHub API에서 대기 작업을 찾습니다. 폴링은 접근 가능한 저장소의 대기 중·실행 중 워크플로를 최근 활동 순으로 확인하며, 요청됨·대기·보류 상태는 저장소 목록이 유지되는 동안 성공한 네 번의 조회 안에 순환 확인합니다. 웹훅과 폴링으로 같은 GitHub 작업을 받으면 큐 기록 하나를 공유합니다. 이 값을 `0`으로 설정하면 웹훅만 사용합니다.
- 작업별 타이밍에는 첫 발견 경로, 러너 등록 성공, GitHub가 제공한 작업 시작 시각이 기록됩니다. 발견 지연은 GitHub에서 작업이 생성된 시각부터 Runquill이 발견한 시각까지이며, GitHub가 작업 생성 시각을 제공한 경우에만 계산합니다. 대기 시간은 발견부터 첫 등록까지, 아직 대기 중이면 지금까지 기다린 시간입니다. 값이 없으면 `status --json`에서 생략합니다. 작업 기록, `GET /api/jobs/{id}`, `runquill jobs show`에는 GitHub가 보고한 완료 시각과, GitHub 기준 시작부터 완료까지의 실행 시간도 나옵니다. [작업 단계 히스토그램](metrics.ko.md#작업-단계-히스토그램)은 같은 단계를 모아 보여 줍니다.

## 업그레이드

새 설치 스크립트를 받아 기존 설치 디렉터리를 지정합니다. `--dir`의 기본값은 `./runquill`입니다.

```sh
curl -fsSLO https://github.com/yakisoba0728/Runquill/releases/latest/download/install.sh
sh install.sh --upgrade --dir "$HOME/runquill"
```

이 설치 스크립트로 설치하거나 업그레이드할 수 있는 최소 릴리스는 v0.5.0입니다. 그보다 오래된 `--version`은 거부하고 해당 릴리스의 설치 스크립트 링크를 보여 줍니다. 설치된 릴리스는 `./runquill --version`으로 확인하며, v0.5.0보다 오래된 설치는 업그레이드하지 않습니다. 이런 설치는 먼저 v0.7.1 설치 스크립트로 v0.7.1까지 올리고 그 안내에 따라 매니저를 재시작한 뒤 새 설치 스크립트를 실행합니다.

```sh
curl -fsSL -o install-v0.7.1.sh https://github.com/yakisoba0728/Runquill/releases/download/v0.7.1/install.sh
sh install-v0.7.1.sh --upgrade --version v0.7.1 --dir "$HOME/runquill"
```

설치 스크립트는 체크섬을 검증하고 바뀐 릴리스 파일을 교체합니다. 이전 파일은 `.previous/`에 보관합니다. 릴리스 파일을 되돌리려면 설치 디렉터리에서 `cp -p .previous/* .`를 실행합니다. 매니저까지 되돌릴 때는 이전 이미지 태그도 복구하고, 데이터베이스 호환 여부는 해당 릴리스 노트를 확인합니다. 업그레이드 전에 [대기열을 백업](#대기열-백업과-복구)하세요. `--upgrade`는 릴리스 파일만 다루며 `--version`, `--dir`, `--yes`, `--no-install`과 함께 쓸 수 있습니다.

설치 스크립트는 아무것도 재시작하지 않습니다. `.env`에 릴리스 이미지가 지정되어 있으면 새로 설정할 `RUNQUILL_MANAGER_IMAGE`와 `RUNQUILL_RUNNER_IMAGE` 값과 함께, 이미지 다운로드, `docker compose up -d --no-build`, `doctor` 명령을 출력합니다. `.env`에 `COMPOSE_FILE`이 있으면 이 명령만으로 기록된 오버레이를 사용하고, 없으면 평소 쓰는 `-f` 파일을 붙이라고 안내합니다. 새 러너 이미지는 매니저가 `local`과 `ssh://` 호스트에 받습니다. 아웃바운드 워커에서는 새 이미지를 받아 두고 `runquill worker` 실행 파일도 업그레이드합니다. `setup`이 `.env`에 `RUNQUILL_BACKEND=kubernetes`를 기록한 K3s 설치에서는 `kubectl apply -f runquill-k3s.yaml`만 안내합니다. 두 설정이 모두 없는 이전 설치에는 Compose와 K3s 안내를 함께 출력합니다.

수동 설치에서는 `.env`의 두 이미지 태그를 새 릴리스로 바꾸고 [매니저 시작](install.ko.md#매니저-시작)의 다운로드 명령을 다시 실행합니다.

Compose 설치에서는 태그를 수정한 뒤 아래 순서로 적용합니다. 이 명령은 `.env`의 `COMPOSE_FILE`에서 Compose 파일을 읽습니다. 이 설정이 없다면 `-f compose.yaml -f compose.panel.yaml`과 다른 오버레이를 붙입니다. 실행 중인 작업이 끝난 뒤 시작하고, 같은 디렉터리와 같은 프로젝트 이름으로 실행해 `queue` 볼륨을 유지합니다. 대기 작업을 이어받는지 확인한 뒤 [첫 작업](workflows.ko.md#첫-작업-확인)을 실행합니다.

```sh
cd "$HOME/runquill"
docker compose pull manager
docker compose up -d --no-build
docker compose exec -T manager runquill doctor
docker compose exec -T manager runquill status
```

## 매니저 설정 추가

매니저는 기본으로 Docker를 사용합니다(`RUNQUILL_BACKEND=docker`). [기본 K3s 매니페스트](../deploy/k3s/runquill.yaml)는 `RUNQUILL_BACKEND=kubernetes`와 `RUNQUILL_K8S_RUNNER_NAMESPACE=runquill-runners`를 설정합니다. Pod 리소스, 노드 선택, 러너 모드는 [K3s 러너 설정](../deploy/k3s/README.ko.md#러너-설정)을 참고하세요.

매니저를 직접 실행할 때 `RUNQUILL_BIND`와 `RUNQUILL_PORT`로 웹훅과 상태 확인 리스너를 설정합니다. 기본값은 각각 `127.0.0.1`과 `8080`입니다. `RUNQUILL_DB`의 기본값은 작업 디렉터리의 `runquill.sqlite3`입니다. 기본 Compose 파일은 컨테이너 안에서 `0.0.0.0`에 바인딩하고 호스트의 루프백 인터페이스에서 8080 포트를 열며, 데이터베이스 기본 경로는 `/data/runquill.sqlite3`입니다.

Compose는 `compose.yaml`에 적힌 변수만 매니저에 전달합니다. `RUNQUILL_MAX_PER_REPOSITORY`, `RUNQUILL_SCHEDULER_WORKERS`, `RUNQUILL_LOG_FORMAT`, `RUNQUILL_LOG_LEVEL`, [알림](#알림-보내기) 변수, `RUNQUILL_ELASTIC*`, `RUNQUILL_JOB_RESOURCES`, `RUNQUILL_BACKUP_*`, `RUNQUILL_METRICS_*`, `RUNQUILL_IMAGE_PULL*`, `RUNQUILL_RUNNER_IMAGES`, `RUNQUILL_CLEANUP_*`, [`RUNQUILL_USAGE_COST`](#사용량-비용), `compose.mirror.yaml` 없이 쓰는 [`RUNQUILL_REGISTRY_MIRROR`](runner-images.ko.md#docker-hub-미러), [`RUNQUILL_ALLOW_PUBLIC_REPOSITORIES`](workflows.ko.md#공개-저장소에서-작업-실행) 같은 선택 설정은 값을 `.env`에 두고 `compose.yaml` 옆에 `compose.settings.yaml` 같은 오버레이를 저장합니다. `--upgrade`는 `compose.yaml`을 교체하지만 이 파일은 그대로 둡니다.

```yaml
services:
  manager:
    environment:
      RUNQUILL_MAX_PER_REPOSITORY: ${RUNQUILL_MAX_PER_REPOSITORY:-0}
      RUNQUILL_SCHEDULER_WORKERS: ${RUNQUILL_SCHEDULER_WORKERS:-4}
      RUNQUILL_LOG_FORMAT: ${RUNQUILL_LOG_FORMAT:-}
      RUNQUILL_LOG_LEVEL: ${RUNQUILL_LOG_LEVEL:-}
      RUNQUILL_NOTIFY_URL: ${RUNQUILL_NOTIFY_URL:-}
      RUNQUILL_NOTIFY_FORMAT: ${RUNQUILL_NOTIFY_FORMAT:-}
      RUNQUILL_NOTIFY_COOLDOWN: ${RUNQUILL_NOTIFY_COOLDOWN:-}
      RUNQUILL_NOTIFY_STALL_AFTER: ${RUNQUILL_NOTIFY_STALL_AFTER:-}
      RUNQUILL_IMAGE_PULL: ${RUNQUILL_IMAGE_PULL:-}
      RUNQUILL_IMAGE_PULL_INTERVAL: ${RUNQUILL_IMAGE_PULL_INTERVAL:-}
      RUNQUILL_RUNNER_IMAGES: ${RUNQUILL_RUNNER_IMAGES:-}
      RUNQUILL_CLEANUP_AFTER: ${RUNQUILL_CLEANUP_AFTER:-}
      RUNQUILL_CLEANUP_IMAGES_AFTER: ${RUNQUILL_CLEANUP_IMAGES_AFTER:-}
      RUNQUILL_CLEANUP_CACHE_AFTER: ${RUNQUILL_CLEANUP_CACHE_AFTER:-}
      RUNQUILL_CLEANUP_DOCKER_STORES_AFTER: ${RUNQUILL_CLEANUP_DOCKER_STORES_AFTER:-}
      RUNQUILL_USAGE_COST: ${RUNQUILL_USAGE_COST:-}
      RUNQUILL_CLEANUP_INTERVAL: ${RUNQUILL_CLEANUP_INTERVAL:-}
      RUNQUILL_ALLOW_PUBLIC_REPOSITORIES: ${RUNQUILL_ALLOW_PUBLIC_REPOSITORIES:-false}
```

`docker compose -f compose.yaml -f compose.settings.yaml up -d`로 적용합니다. 다른 오버레이도 함께 전달하고, 릴리스 이미지를 쓴다면 `--no-build`를 추가합니다. 예약 백업에는 백업 디렉터리 마운트와 암호 파일도 필요하므로 [백업 가이드](backups.ko.md#compose)의 오버레이를 사용합니다. 탄력적 한도 변수는 [탄력적 한도 가이드](elastic-limits.ko.md#compose)에 있습니다. 비공개 레지스트리에서 받으려면 [비공개 레지스트리](runner-images.ko.md#비공개-레지스트리)처럼 Docker 로그인 정보를 매니저에 마운트하고 `DOCKER_CONFIG`를 설정합니다. 매니저 이미지에는 Docker CLI만 있으므로 Compose에서 `RUNQUILL_CONTAINER_ENGINE=podman`은 쓸 수 없습니다. k3s에서는 매니저가 `runquill-config` Secret의 모든 변수를 읽으므로 `.env`에 추가하고 Secret을 다시 만든 뒤 Deployment를 재시작합니다.

## 알림 보내기

`RUNQUILL_NOTIFY_URL`에 Slack 같은 서비스의 수신 웹훅 주소를 설정하면 운영 알림을 받습니다. 많은 서비스가 주소에 토큰을 넣으므로 이 주소는 비밀값으로 다룹니다. Runquill은 주소를 로그에 남기지 않습니다. 주소는 HTTPS여야 하며 HTTP는 루프백 호스트에만 허용합니다. 다른 호스트로의 리다이렉트와, 이벤트를 본문 없는 GET으로 다시 보내게 되는 301, 302, 303 리다이렉트는 따르지 않습니다. 같은 호스트로의 307, 308 리다이렉트만 따릅니다. 따르지 않은 리다이렉트는 전송 실패로 집계합니다.

| 이벤트 | 보내는 시점 |
| --- | --- |
| `queue_stalled`, `queue_recovered` | 러너 없이 대기 중인 가장 오래된 작업이 `RUNQUILL_NOTIFY_STALL_AFTER`(기본 `10m`)보다 오래 기다릴 때, 그리고 대기 시간이 기준 아래로 내려갈 때 |
| `host_offline`, `host_recovered` | Docker 호스트, 아웃바운드 워커, Kubernetes 백엔드의 상태를 조회하지 못할 때, 그리고 다시 조회될 때 |
| `job_failed` | 24시간 안에 시작하지 못했거나, 저장소가 더 이상 조건에 맞지 않거나, 공개 저장소의 작업이 fork의 워크플로 실행에서 와서 Runquill이 작업을 실패로 기록할 때. `reason`에 어느 경우인지 나옵니다. 패널에서 취소한 작업은 알리지 않습니다. |
| `backup_failed`, `backup_recovered` | [예약 백업](backups.ko.md)이나 S3 업로드가 실패할 때, 그리고 이후 실행에서 둘 다 성공할 때. `reason`에는 비밀값을 지운 오류가 담깁니다. |
| `github_unreachable`, `github_recovered` | GitHub가 App 인증을 HTTP 401이나 403으로 거부하거나 GitHub 사용량 제한으로 매니저가 기다리는 상태가 10분 동안 계속될 때, 그리고 그 상태가 풀릴 때. 인증 실패는 시도 후 10분 동안만 반영하므로, 유휴 매니저의 한 번 실패로는 보내지 않습니다. 네트워크 오류만으로도 보내지 않습니다. |

저장소별 한도를 설정한 경우 이미 실행 중인 러너가 있는 저장소의 작업은 대기 시간 계산에서 빠지므로, 한도 때문에 기다리는 작업만으로는 `queue_stalled`가 발생하지 않습니다. 문제가 계속되면 `RUNQUILL_NOTIFY_COOLDOWN`(기본 `30m`)마다 다시 알립니다. 복구 알림은 해당 문제를 알린 경우에만 한 번 보냅니다. 패널에서 저장한 [알림 규칙](notifications.ko.md#알림-규칙)은 `RUNQUILL_NOTIFY_COOLDOWN`과 `RUNQUILL_NOTIFY_STALL_AFTER`를 대신하고, [무음과 점검 창](notifications.ko.md#무음과-점검-창)은 맞는 이벤트를 보내지 않습니다.

`RUNQUILL_NOTIFY_FORMAT=slack`(기본값)은 `text`와 함께 `source`, `kind`, `host`, `repository`, `job`(러너 라벨), `job_id`, `reason`, `waiting_seconds`(대기열이 기다린 시간 또는 GitHub에 접근하지 못한 시간), `timestamp`를 보냅니다. `{"text": ...}`만 받는 수신 서비스에는 `text`를 사용합니다. 이벤트마다 최대 세 번, 요청당 10초 제한으로 보내며 네트워크 오류와 HTTP 429, 5xx 응답에서 재시도합니다. 보낼 알림은 대기열 데이터베이스에 남으므로 재시작해도 사라지지 않습니다. 채널마다 500개까지 대기시키고, 넘치면 가장 낮은 심각도 중 가장 오래된 알림부터 버립니다. 매니저가 종료될 때는 5초 안에 보낼 차례가 오는 알림을 최대 10초 기다립니다. [메트릭](metrics.ko.md)을 켜면 `runquill_notifications_*` 카운터로 전송 결과를 확인할 수 있습니다.

Runquill은 각 문제를 운영자가 확인(ack)할 수 있는 인시던트로도 기록하고, 패널의 **알림** 화면에서 추가한 Slack, Discord, Telegram, 서명 웹훅 채널로 보냅니다. [알림과 인시던트](notifications.ko.md)를 참고하세요.

## 대기열 백업과 복구

매니저를 실행한 채 SQLite 대기열을 백업할 수 있습니다. 볼륨을 잃어도 복구할 수 있도록 백업을 볼륨 밖으로 복사합니다.

```sh
umask 077
docker compose exec -T manager runquill backup --output /data/queue-backup.sqlite3
docker compose cp manager:/data/queue-backup.sqlite3 ./queue-backup.sqlite3
```

관리자는 패널에서도 같은 백업을 내려받을 수 있습니다. 다운로드 진행률이 표시되고, 큰 대기열은 최대 30분까지 걸릴 수 있으며, 백업 파일이 준비된 뒤에는 다른 패널 작업을 막지 않습니다.

백업은 버전 정보와 함께 소유자만 읽고 쓸 수 있는 새 파일에 저장합니다. 대기 작업, 러너 리스, 워커 정비 상태, 저장소 조회 기록, 패널에서 저장한 운영 설정, 등록된 워커의 식별 정보와 토큰 해시가 포함됩니다. 이렇게 암호화하지 않은 백업을 복구하면 워커 인증 정보는 되살아나지 않습니다. 워커 재등록과, 백업 암호가 설정되어 있을 때 필요한 `--allow-plaintext`는 [복구](backups.ko.md#복구)를 참고하세요. 저장소와 작업 정보가 들어 있으므로 비공개로 보관합니다. GitHub App PEM, 배포 설정, OAuth 비밀값은 별도로 백업합니다. 패널 사용자, 세션, 토큰, 감사 기록은 제외됩니다. 복구 후 패널을 사용하려면 `RUNQUILL_PANEL_BOOTSTRAP_ID`에 첫 관리자의 숫자 GitHub 계정 ID를 설정하고 팀 등록과 토큰 발급을 다시 진행합니다.

기존 매니저를 중지하고 원본 큐를 보관합니다. 백업할 때 사용한 `RUNQUILL_OWNER`와 `RUNQUILL_APP_ID`로 복구 대상 볼륨에 새 큐를 준비합니다.

```sh
docker compose stop manager
docker compose run --rm --no-deps -e RUNQUILL_DB=/data/recovered.sqlite3 \
    -v "$PWD/queue-backup.sqlite3:/run/queue-backup.sqlite3:ro" \
    manager restore --from /run/queue-backup.sqlite3
```

새 큐는 활성화할 때까지 매니저 시작을 차단합니다. 워커와 GitHub에서 백업 시점 이후 생성된 러너를 확인합니다. 해당 환경에서 준비한 큐로 `gc --dry-run`을 실행해 추적되지 않은 러너를 점검할 수 있습니다. 남은 러너를 정리하고 기존 매니저가 중지되어 있는지 확인한 뒤 `.env`에 `RUNQUILL_DB=/data/recovered.sqlite3`를 설정하고 다음 명령을 실행합니다.

```sh
docker compose run --rm --no-deps manager restore --activate
docker compose up -d
```

SSH 워커나 패널을 사용한다면 기존 Compose 파일 조합을 그대로 사용합니다. k3s에서는 기존 매니저를 중지한 상태로 PVC에 복구 파일을 준비하고 활성화한 뒤 Deployment의 `RUNQUILL_DB`에 새 경로를 설정합니다. 원본 큐 파일은 되돌릴 수 있도록 남아 있고, 한 운영 환경에는 매니저 하나만 실행합니다.

## 백업 예약, 암호화, 업로드

`RUNQUILL_BACKUP_INTERVAL`과 `RUNQUILL_BACKUP_DIR`을 설정하면 백업을 자동으로 만들고, `RUNQUILL_BACKUP_PASSPHRASE` 또는 `RUNQUILL_BACKUP_PASSPHRASE_FILE`을 설정하면 암호화합니다. 관리자는 패널의 **최신 백업 검증**에서 가장 최근 로컬 백업을 확인할 수 있습니다. `runquill backup --seal`로 같은 형식의 암호화 백업을 직접 만들 수 있고, `runquill restore --from`에 암호를 주면 복구합니다. `RUNQUILL_BACKUP_S3_*` 변수를 설정하면 매니저가 백업을 S3 호환 버킷에도 복사하며 `runquill restore --from-s3`로 복구합니다. `RUNQUILL_BACKUP_S3_ALLOW_PLAINTEXT=true`가 없으면 암호화하지 않은 백업은 올리지 않습니다. [백업 가이드](backups.ko.md)

## 제거

먼저 호스트를 `cordon`하고 실행 중인 작업이 끝나기를 기다립니다. 다시 설치할 수도 있다면 [대기열을 백업](#대기열-백업과-복구)합니다. 설치 디렉터리에서 쓰는 Compose 파일을 모두 지정해 서비스를 내려야 `compose.mirror.yaml`의 `registry-mirror` 같은 오버레이 서비스와 그 볼륨도 함께 지워집니다. 아래 명령은 `.env`의 `COMPOSE_FILE`에서 파일 목록을 읽습니다. 이 줄이 없다면 시작할 때와 같은 순서로 파일마다 `-f`를 붙입니다. 예를 들어 `-f compose.yaml -f compose.panel.yaml -f compose.mirror.yaml`입니다. `-v`는 대기 작업, 리스, 패널에서 저장한 설정이 담긴 `queue` 볼륨과 그 오버레이들의 볼륨을 삭제하고, `--rmi all`은 매니저 이미지와 다른 서비스 이미지를 삭제합니다.

```sh
docker compose down -v --rmi all
```

러너 컨테이너, 캐시 볼륨, 러너 이미지는 Compose가 관리하지 않습니다. SSH 워커와 아웃바운드 워커를 포함한 각 Docker 호스트에서 남은 항목을 삭제합니다. 이미지는 `RUNQUILL_RUNNER_IMAGE`와 풀의 `image`에 지정한 이름, 작업이 고른 러너 이미지 목록의 이미지를 확인합니다.

```sh
docker ps -a --filter label=io.runquill.runner=1
docker rm -f $(docker ps -aq --filter label=io.runquill.runner=1)
docker volume rm $(docker volume ls -q -f label=io.runquill.cache=1)
docker image rm ghcr.io/yakisoba0728/runquill-runner:YOUR_RELEASE_TAG
```

그다음 `.env`, GitHub App 키, 토큰 파일이 들어 있는 설치 디렉터리를 삭제합니다. 직접 만든 Tailscale Funnel이나 Serve 리스너를 끄고, 아웃바운드 워커의 `runquill worker`도 중지합니다. Cloudflare Tunnel을 썼다면 이 배포에 해당하는 DNS 레코드와 라우팅 규칙만 제거합니다. 다른 서비스와 터널을 공유한다면 그 터널은 유지합니다.

설치 스크립트가 호스트에 적용한 변경은 그대로 남습니다. 되돌리려면 `sudo gpasswd -d "$USER" docker`로 사용자를 `docker` 그룹에서 뺍니다. Docker는 배포판별 [Docker 제거 절차](https://docs.docker.com/engine/install/ubuntu/#uninstall-docker-engine)에 따라 삭제하고, `/etc/apt/keyrings/docker.asc`와 `/etc/apt/sources.list.d/docker.sources` 또는 `/etc/yum.repos.d/docker-ce.repo`도 지웁니다.

k3s에서는 `kubectl delete -f runquill-k3s.yaml`로 Runquill 네임스페이스 두 개와 그 안의 매니저, 러너 Pod, Secret, 대기열 PVC를 삭제합니다.

마지막으로 **Settings → Developer settings → GitHub Apps → *해당 App* → Advanced → Delete GitHub App**에서 GitHub App을 삭제합니다. 조직 App은 조직 설정에서 같은 메뉴를 사용합니다. App을 삭제하면 모든 설치에서 제거됩니다. 별도의 패널 OAuth App도 같은 방식으로 삭제하고, 저장소의 **Settings → Actions → Runners**에 남은 `runquill-` 러너가 있으면 삭제합니다. [GitHub App 삭제](https://docs.github.com/en/apps/maintaining-github-apps/deleting-a-github-app)

## 기능 검증 현황

Runquill 문서에서 설명하는 기능은 Go 테스트로 확인하며, CI의 중첩 Docker 테스트와 K3s 수명 주기 점검은 실제 컨테이너를 실행합니다. 다음 기능은 구현되어 있지만 가짜 서버나 기록된 출력으로만 테스트했고, 실제 환경에서는 아직 실행하지 않았습니다.

- Podman(실험 기능)과 rootless 컨테이너 엔진
- 실제 GitHub 저장소를 대상으로 한 워크플로 이전
- 실제 MCP 클라이언트에서 사용하는 MCP 엔드포인트와 `runquill mcp`
- K3s, SSH, 아웃바운드 워커에서의 스케줄러 병렬 처리(`RUNQUILL_SCHEDULER_WORKERS`)
- 부하가 걸린 실제 Docker 호스트의 탄력적 한도(`local` 호스트에만 적용하며 `RUNQUILL_ELASTIC=apply`는 실험 기능)
- 실제 운영 환경의 러너 로그 스트리밍
- 실제 `actions/setup-*` 작업에서의 도구 캐시
- `ssh://` 호스트에서 작업이 요청한 러너 이미지 받기
- 비공개 레지스트리에서 러너 이미지 받기
- 아웃바운드 `agent://` 워커에서의 러너 OS 선택(`os__NAME__`)

`RUNQUILL_ELASTIC=apply`, `RUNQUILL_CONTAINER_ENGINE=podman`, 워커 풀의 [`egress`](workers.ko.md#러너-외부-접속-제한)로 실험 기능을 켜면 Runquill이 시작할 때 경고 로그를 한 번 남기고, `runquill doctor`도 각각을 경고 항목으로 보여 줍니다. 패널이 `egress`를 설정한 풀을 저장할 때도 매니저가 경고를 남깁니다.

러너 이미지 자동 받기와 실제 Docker에서의 정리, 다섯 가지 OS 변형의 러너 실행, 저장소별 도구 캐시 디렉터리 유지, rootful Docker에서 외부 접속 프록시 뒤의 Docker-in-Docker 러너는 개발자 컴퓨터의 실제 Docker로 확인했지만 운영 환경에서는 아직 확인하지 않았습니다.

암호화된 예약 백업의 업로드와 복구는 인증을 켠 로컬 SeaweedFS에서 확인했습니다. [S3 검증 테스트](backups.ko.md#s3-호환-스토리지에-업로드)

이 기능에서 문제를 발견하면 이슈로 알려주세요.
