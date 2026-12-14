# Develop, test and release Runquill

[Runquill README](../README.md) · [한국어](development.ko.md)

## Repository layout

| Path | Purpose |
| --- | --- |
| `main.go` | Executable entry point for `go build .` and `go run .`. |
| `internal/app/` | CLI, manager, persistent queue, runner backends, GitHub integration and panel API. Integration tests live beside the manager code. |
| `internal/workflow/` and `internal/route/` | Offline workflow inspection and rewriting, and the runner label selectors shared with the scheduler. |
| `internal/webui/` | Embedded setup wizard and panel assets. Panel source is in `panel/` and its committed build is in `panelv2/`. |
| `internal/backupseal/` | The sealed backup format and its streaming encryption and decryption. |
| `runner/`, `deploy/`, `api/`, `examples/` | The runner image, K3s manifest, Grafana dashboard and Prometheus rules, OpenAPI contract and starter workflows. The installer and Compose files are at the root. A test in `internal/app` checks the dashboard and rules against the metrics. |

## Develop and release

Use Go 1.26.12 or later. The manager builds as a native binary with the Docker CLI as its external runtime dependency.

```sh
go test -race ./...
go vet ./...
CGO_ENABLED=0 go build -o runquill .
```

The manager and worker run only on Linux, and the tests run there. Windows and macOS builds are for the [remote CLI](remote-cli.md) and `runquill workflow check`, and CI cross-compiles both.

The runner Dockerfile pins the upstream GitHub Actions runner image and every OS base by digest, and the manager Dockerfile pins its Go and Docker CLI images the same way. Use `--build-arg RUNQUILL_RUNNER_BASE=IMAGE` to extend a compatible image with your own toolchain. Pass `--build-arg RUNQUILL_RUNNER_OS=` with `ubuntu22.04`, `ubuntu26.04`, `debian12` or `debian13` to build another base. Keep the runner files in `/home/runner` and its user at UID 1001 for Kubernetes plain mode and pools with `privileged: false`.

Run the nested Docker smoke test with `RUNQUILL_TEST_DOCKER_IMAGE=runquill-runner:local go test ./internal/app -run '^TestDockerRunner$' -v` after building the runner image. It checks Docker build, PostgreSQL, bind mounts, and removal with a local stand-in for the GitHub listener. `-run '^TestDockerWarmRunner$'` with the same image starts [warm runners](workers.md#keep-runners-warm) in both runner modes and hands each a JIT config. It lists and removes every `runquill-warm-*` container on the Docker daemon, including another process's, so do not run it against a daemon a real manager uses or alongside another copy of the test. `-run '^TestDockerEgressRunner$'` with the same image and `RUNQUILL_TEST_EGRESS_PROXY_IMAGE` set to a manager image built from the same checkout starts a Docker-in-Docker runner of an [egress pool](workers.md#limit-runner-egress). It checks, with internet access, that the runner, its inner Docker daemon and a job container reach an allowed host only through the proxy and are refused elsewhere. It removes `runquill-egress-*` proxies and networks that no runner uses on that daemon.

[CI](../.github/workflows/ci.yml) runs the Go checks in parallel with the native amd64 and arm64 image builds and nested Docker smoke tests. The amd64 runtime check also runs K3s to verify host maintenance, runner assignment, and Pod and Secret cleanup. Changes to the runner image or its build workflows trigger the four additional OS builds. A separate job lints the workflows with actionlint and zizmor, and the amd64 image jobs scan the built manager and runner images with Trivy. The scan reports HIGH and CRITICAL vulnerabilities that have fixes in the job summary without failing the build, because base images change outside this repository. The [two-account OAuth check](../internal/app/panel_live_oauth_test.go) can be run with a dedicated OAuth App and separate GitHub accounts for the administrator and viewer.

On a version tag, the [release workflow](../.github/workflows/release.yml) builds each image once across native architecture and OS jobs. It publishes the tested images to GHCR and takes the standalone binaries from those same manager images. It attests the release files and the multi-architecture images with signed build provenance, lists the image digests in the `IMAGES` release file, and pins the manager image by digest in `runquill-k3s.yaml`, which it makes from [`deploy/k3s/runquill.yaml`](../deploy/k3s/runquill.yaml) by replacing the version tags there. It scans each published image on each architecture and both binaries with [Syft](https://github.com/anchore/syft), attaches the SPDX JSON SBOMs as `image-IMAGE-ARCH.spdx.json` (such as `image-runquill-runner-debian12-arm64.spdx.json`) and `runquill-linux-ARCH.spdx.json`, lists them in `SHA256SUMS`, and attests each one against its binary or the platform image that a pull of the multi-architecture tag resolves to. Keep that repository copy at the latest release's tags, for anyone who applies it from a checkout, and update it with the documentation examples after each release. It then verifies the published release with the public installer on both architectures. Forks publish to their own GitHub owner's namespace. Set both packages to public to allow anonymous pulls. [GHCR access](https://docs.github.com/en/packages/working-with-a-github-packages-registry/working-with-the-container-registry)

### Release candidates

Publish a candidate before each release by tagging the commit with a suffix:

```sh
git tag -a v1.1.0-rc.1 -m "Release v1.1.0-rc.1"
git push origin v1.1.0-rc.1
```

A tag with a suffix is published as a GitHub prerelease, after the same checks, builds, attestations and SBOMs as a release. The workflow then installs it with the public installer on both architectures and rehearses an upgrade to it from the previous full release. Nothing picks a prerelease unless asked: `install.sh` without `--version` and the `releases/latest/download/install.sh` links in the documentation follow GitHub's latest release, which is never a prerelease, upgrade rehearsals start only from full releases, and the workflow pushes no floating image tag such as `latest`. Install a candidate with `sh install.sh --version v1.1.0-rc.1`. Leave `deploy/k3s/runquill.yaml` and the documentation examples at the latest release.

Fix a problem in a new candidate, `-rc.2`, on the fixed commit. Once a candidate is verified, tag the same commit with the release version:

```sh
git tag -a v1.1.0 -m "Release v1.1.0" 'v1.1.0-rc.1^{commit}'
git push origin v1.1.0
```

The workflow builds the release again from that commit rather than copying the candidate's images. The binary and the manager image carry their version, which `runquill --version` reports and the workflow checks against the tag, so their digests differ from the candidate's. Check that the provenance of both names the same commit:

```sh
commit=$(git rev-parse 'v1.1.0^{commit}')
for tag in v1.1.0-rc.1 v1.1.0; do
  gh attestation verify "oci://ghcr.io/yakisoba0728/runquill:$tag" --repo yakisoba0728/Runquill --source-digest "$commit"
done
```

## Dependency updates

[Dependabot](../.github/dependabot.yml) opens one grouped pull request a week for each ecosystem: GitHub Actions, Go modules, the panel's npm packages, and the Docker base images in both Dockerfiles. It proposes only versions released at least 7 days earlier. The runner OS bases are pinned by release codename (`jammy`, `bookworm`, `resolute`, `trixie`), so Dependabot refreshes their digests without moving a variant to another release. The Go and Docker CLI images take patch and minor tag updates respectively; Dependabot skips a Go minor or Docker CLI major version, and a new runner OS release means editing `releaseRunnerOS`, the workflows and the docs by hand.

On an npm pull request, check out the branch, run `npm ci && npm run build` in `internal/webui/panel`, and push the rebuilt `internal/webui/panelv2/` output. Otherwise CI fails the committed-assets check.

If a weekly run leaves a digest behind, look up the pinned tag and replace the `sha256` in its `FROM` line by hand:

```sh
docker buildx imagetools inspect ubuntu:jammy --format '{{json .Manifest.Digest}}'
```

## Build and test the web panel

Use the version pinned in [`.node-version`](../internal/webui/panel/.node-version), currently Node 26.13.1. The Go build embeds the committed assets and needs no Node installation.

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

Commit changes to `internal/webui/panelv2/` with panel source changes. CI checks that rebuilding produces exactly the committed files and runs Playwright on Chromium, Firefox and WebKit against `go run . panel --demo`. On Ubuntu, use `npx playwright install --with-deps` to install system libraries too. The same v2 build supplies the GitHub Pages sample and the release’s `runquill-panel-demo.tar.gz`. To open the release demo, extract the archive and serve the `panelv2/` directory over HTTP. [Panel development guide](../internal/webui/panel/README.md)

To review the look of the panel, run `npm run screenshots` after `npm run build`. It serves the committed build with `go run . panel --demo` on port 18190 (change it with `--port N` or `PANEL_SCREENSHOTS_PORT`) and saves one PNG per screen, theme (dark, light) and width (1440, 1366, 390), named `SCREEN-THEME-WIDTH.png`. Settings, Team, Audit log and API tokens, which the sample panel does not show, open in live mode with fixed answers. Pass a folder as `npm run screenshots -- DIR` or set `RUNQUILL_SCREENSHOTS_DIR`. The default, `internal/webui/panel/screenshots/`, is ignored by git. Further arguments go to Playwright, for example `npm run screenshots -- DIR --grep home`. Add a new screen to `e2e/screenshots.shot.ts`.

## Installer and upgrade checks

On Linux, run the shell syntax check and the stubbed host setup tests. The offline tests use a fake host filesystem and substitute commands.

```sh
sh -n install.sh
sh .github/scripts/test-install-offline.sh dash
sh .github/scripts/test-install-offline.sh bash
```

With a Docker daemon, Compose and an authenticated `gh`, rehearse an upgrade between two published releases:

```sh
python3 .github/scripts/smoke-docker-upgrade.py v1.1.0 v1.2.0
```

It seeds panel settings and a queued job in the older release, upgrades the same persistent queue, then enrolls a separate Docker worker and checks that it finishes the original job and cleans up the runner. The rehearsal uses a local GitHub API fixture.

CI upgrades the latest published release to the pull request's own code. It builds the manager and runner images with a version newer than that release, then runs the checkout's `install.sh --upgrade` against release files staged from the checkout. To do the same locally, tag the builds with that version and pass `--local`:

```sh
docker build --build-arg VERSION=v0.6.1-ci -t ghcr.io/yakisoba0728/runquill:v0.6.1-ci .
docker build -t ghcr.io/yakisoba0728/runquill-runner:v0.6.1-ci runner
python3 .github/scripts/smoke-docker-upgrade.py --local v0.6.0 v0.6.1-ci
```

CI skips the rehearsal while no release exists. Following publication, the release workflow upgrades the previous public release to the new tag.

## Live GitHub App webhook test

For an existing deployment, use the [operations runbook](operations.md#verify-webhook-only-delivery). The [live smoke script](../.github/scripts/smoke-live-webhook.py) instead creates a disposable manager, Docker worker, and HTTPS relay. Run it manually from a private fixture's default branch on Linux with Docker, Python 3, OpenSSL and curl. Build the source checkout with `docker build -t runquill-live-manager:ci .` first.

Use a dedicated personal-account GitHub App installed on that one private repository with **Only select repositories**. Configure an initial webhook URL for the fixture App with HTTPS verification and JSON delivery, then subscribe to **Workflow job**. Use a fixture that no other manager or runner can claim. On the fixture's default branch, add `.github/workflows/runquill-webhook-job.yml` with a required string input named `nonce` under `workflow_dispatch` and one short job with the [per-job Runquill label](workflows.md#choose-a-runner).

Pass `GITHUB_REPOSITORY=OWNER/REPO`, `GITHUB_REF=refs/heads/DEFAULT_BRANCH`, and a `GITHUB_TOKEN` that can read and dispatch the fixture's Actions workflow. Pass `RUNQUILL_APP_ID`, `RUNQUILL_APP_PRIVATE_KEY` and `RUNQUILL_WEBHOOK_SECRET` from protected CI secrets or variables. Invoke `python3 .github/scripts/smoke-live-webhook.py` from the Runquill checkout. The script disables polling, checks signed queued and completed deliveries, verifies execution on its Docker worker, and checks container and registration removal. It temporarily changes the fixture App's webhook URL and restores it on exit. An always-run step in the same runner environment can also call the script with `--restore-webhook` to recover an interrupted run.
