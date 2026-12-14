# Runquill on K3s

English · [한국어](README.ko.md)

Run one manager Deployment and let Kubernetes schedule a fresh Pod for each GitHub Actions job. SQLite lives on a persistent volume. The manager uses the same GitHub App, webhooks, polling, and `runs-on` labels as a Docker deployment. Kubernetes mode presents a single runner pool called `kubernetes` in status and in the panel.

## Install

Use a K3s cluster with a default StorageClass and nodes that can pull the release images and reach GitHub. Keep these namespaces dedicated to Runquill. The manifest places the manager and runner Pods in separate namespaces enforced by restricted Pod Security. A job receives no Kubernetes API credentials.

Download the release files to a Linux machine that can reach the cluster. Select the intended `kubectl` context before configuring the App or applying the manifests.

```sh
cd ~ && curl -fsSLO https://github.com/yakisoba0728/Runquill/releases/latest/download/install.sh && sh install.sh --download-only
cd "$HOME/runquill"
```

1. Run `./runquill setup --k3s` and install the GitHub App. The default is **All repositories**. For [selected repositories](../../docs/install.md#connect-selected-repositories), use `./runquill setup --k3s --repository-scope selected`.
2. To enable the panel, use `./runquill setup --k3s --panel` with a release that supports guided panel setup. For v0.2.0 and manual installs, add the [panel settings](../../docs/operations.md#web-panel-and-team-access) to `.env` and set `RUNQUILL_PANEL_ADDR=0.0.0.0:8081` in that file.
3. Apply the manager manifest and create the configuration Secrets from the installation files.

```sh
kubectl apply -f runquill-k3s.yaml
kubectl -n runquill-system create secret generic runquill-config --from-env-file=.env
kubectl -n runquill-system create secret generic runquill-github-key --from-file=github-app.pem
kubectl -n runquill-system rollout status deployment/runquill
kubectl -n runquill-system exec deployment/runquill -- runquill doctor --repo OWNER/REPO
```

In releases after v0.7.0, `runquill-k3s.yaml` pins the manager image by digest. The runner image stays a version tag because the manager derives the OS variant tags from it; the `IMAGES` release file lists every image digest. From a Git checkout, use `kubectl apply -f deploy/k3s/runquill.yaml` and match both image references to your version. For configuration updates, update the Secrets and restart the Deployment to read the new values.

Run the [first job](../../docs/workflows.md#verify-your-first-job). Watch it with these commands.

```sh
kubectl -n runquill-runners get pods --watch
kubectl -n runquill-system exec deployment/runquill -- runquill status --json
kubectl -n runquill-system logs -f deployment/runquill
kubectl -n runquill-system port-forward svc/runquill 8080:8080 8081:8081
```

For polling, the manager only needs outbound GitHub access. To receive webhooks, route public HTTPS `/webhook` to the Service's port 8080. For a shared team panel, configure a separate HTTPS origin on port 8081 and preserve the public Host header through the proxy. For a loopback panel, register `http://127.0.0.1:8081/auth/github/callback` and use the port-forward above. The manifest's `runquill-manager` NetworkPolicy admits traffic to the manager Pod only on ports 8080 and 8081. K3s enforces NetworkPolicy by default, so add any other listener you expose, such as a non-loopback `RUNQUILL_METRICS_ADDR`, to that policy. The policy leaves egress open because GitHub, the Kubernetes API, S3 backups and notification webhooks use addresses that differ per cluster; add your own egress policy if you need one. Use your cluster's secret encryption and restrict access to the manager namespace, volumes, and GitHub App key.

Pending runner Pods can show scheduling, image pull, volume mount and container startup causes in the panel and `runquill status --json`. Apply the current manifest to let Runquill list warning Events in its runner namespace for mount diagnostics. Full Kubernetes details are available through `kubectl describe pod -n runquill-runners POD_NAME`.

A runner Pod that has not taken its job five minutes after its launch is removed, and the job returns to the queue. A Pod still pulling its image is kept until 15 minutes after its launch, the time a Docker host gets for the same pull, and after the pull its runner has another five minutes to take the job. Runquill recognizes a pull in progress from the Pod's `PodReadyToStartContainers` condition, which Kubernetes 1.29 and later report by default. A Pod whose pull failed with `ErrImagePull`, `ImagePullBackOff`, `ErrImageNeverPull` or `InvalidImageName` is still removed after five minutes. Either way, the job's retry reason in the panel and `runquill status` says why the previous runner was removed, and the removal counts as a failed launch for the [`launch_failing` notification](../../docs/notifications.md). If a first pull takes longer than 15 minutes, pull the image on the nodes in advance or share it between nodes as described below.

A runner Pod can stay Terminating, for example on a NotReady node. Runquill does not wait for it: the job returns to the queue for another runner while the Pod keeps its slot. Five minutes after the deletion began, the manager deletes the Pod without a grace period, and Kubernetes removes its credential Secret with it. Only the manager's scheduler pass deletes it; `runquill status`, `runquill doctor` and `runquill gc --dry-run` change nothing. This applies to every Runquill Pod in the runner namespace, including one deleted before a manager restart or by `kubectl delete` or a node drain.

## Runner settings

| Setting | Default | Effect |
| --- | --- | --- |
| `RUNQUILL_MAX_RUNNERS` | `2` | Global limit across cluster nodes. Pending and terminating Pods consume slots. |
| `RUNQUILL_K8S_IMAGE_PULL_SECRET` | unset | Optional registry Secret in `runquill-runners` for a custom or private runner image, including catalogue images. |
| `RUNQUILL_RUNNER_IMAGES` | unset | Optional JSON map of runner OS names to images that jobs select with `os__NAME__`. Release builds already include the published variants. |
| `RUNQUILL_K8S_NODE_SELECTOR` | unset | Optional JSON map of node label names and values. |
| `RUNQUILL_K8S_JOB_CPU` | unset | Optional CPU request and limit for both the runner and its init container, for example `2`. |
| `RUNQUILL_K8S_JOB_MEMORY` | unset | Optional memory request and limit for both the runner and its init container, for example `4Gi`. |
| `RUNQUILL_K8S_RUNNER_MODE` | `plain` | `plain` executes steps directly under UID 1001. `dind` adds the privileged Docker daemon for Docker builds and container-based jobs, actions, and services. |
| `RUNQUILL_REGISTRY_MIRROR` | unset | Optional Docker Hub pull-through mirror for the `dind` daemon, such as `http://10.0.0.5:5000`. Use an address the Pod network reaches. See the [Docker Hub mirror](../../docs/runner-images.md#docker-hub-mirror) limits. |
| `RUNQUILL_K8S_KEEP_FAILED_MINUTES` | `0` | Minutes to keep the stopped Pod of a failed private-repository job for debugging, up to `10080`. `0` deletes it at once. See [Keep failed runners for debugging](../../docs/workers.md#keep-failed-runners-for-debugging). |
| `RUNQUILL_K8S_KEEP_FAILED_MAX` | `2` | Kept Pods at most, from `1` to `20`; `0` also means `2`. Later failed Pods are deleted as usual. |

For DinD, use a dedicated cluster with trusted workflows. Label the approved worker nodes, set `RUNQUILL_K8S_NODE_SELECTOR` to select them, and allow privileged Pods in the runner namespace only. Keep the manager namespace restricted. Leave `RUNQUILL_DOCKER_HOSTS`, `RUNQUILL_DOCKER_HOST_LIMITS`, and `RUNQUILL_WORKER_POOLS` empty for this backend. `RUNQUILL_MAX_PER_REPOSITORY`, `RUNQUILL_SCHEDULER_WORKERS`, the `RUNQUILL_LOG_*` and `RUNQUILL_NOTIFY_*` settings apply here as well. Add them to `.env`, recreate `runquill-config`, and restart the Deployment. Use `runquill host cordon kubernetes` to pause new assignments without interrupting active jobs.

A job can select another [runner OS](../../docs/runner-images.md#select-an-os-in-runs-on) with an `os__NAME__` label. The selected catalogue image replaces the runner Pod's image and the kubelet pulls it, so `RUNQUILL_IMAGE_PULL` has no effect here, and the cleanup of unused images and cache volumes skips this backend. All published variants keep the UID 1001 runner user that `plain` mode needs.

Each node pulls a runner image the first time it runs it. To let nodes fetch images another node already has, enable the K3s embedded registry mirror after reading its trust caveats in [Share pulled images between K3s nodes](../../docs/runner-images.md#share-pulled-images-between-k3s-nodes).

Leave `RUNQUILL_CONTAINER_ENGINE` unset; this backend refuses any value other than `docker`. [Elastic limits](../../docs/elastic-limits.md) and [runner logs](../../docs/panel.md#runner-logs) do not apply to Kubernetes runners. [Scheduled backups](../../docs/backups.md) work here too: point `RUNQUILL_BACKUP_DIR` at a path on a persistent volume, preferably not the queue PVC, or upload them to S3.

With `RUNQUILL_K8S_KEEP_FAILED_MINUTES` set, the stopped Pod of a failed private-repository job stays in `runquill-runners` without a slot until the time runs out or an administrator removes it in the panel's **Runners** screen. Its workspace and build output stay on the node with it. Read it with `kubectl -n runquill-runners logs POD -c runner` and `kubectl -n runquill-runners describe pod POD`, which the panel and `runquill status --json` list. `kubectl cp` and `kubectl exec` cannot reach a stopped container, so the job's files can be read only on the node itself.

The default K3s local-path volume persists manager restarts on its storage node. Use cluster-appropriate persistent storage and backups for recovery from node loss. Keep the manager at one replica. Drain existing jobs before switching the runner backend.

The bundled manifest uses `/healthz`, which checks only the queue database, for startup, readiness and liveness probes. Each probe waits up to 5 seconds or longer for an answer, because the check waits behind the single queue connection. The readiness probe takes the manager out of its Service after about 30 seconds without an answer, and the liveness probe restarts it after about two minutes. The manager requests 50m CPU and 64Mi memory and is limited to 1 CPU and 512Mi; raise the limits in the Deployment for a large fleet or a busy panel. `GET /readyz` on port 8080 also reports a stalled scheduler or failing GitHub App authentication if you want to probe or alert on it. `runquill gc --remove-orphans` supports Docker hosts only and skips this backend.

## Upgrade and uninstall

With a release that supports it, download the new installer outside the installation directory and point it at that directory, as in [Upgrade](../../docs/operations.md#upgrade). It replaces the release files, including `runquill-k3s.yaml`. Then apply the new manifest from the installation directory. The Secrets and the queue PVC are kept.

```sh
cd ~ && curl -fsSLO https://github.com/yakisoba0728/Runquill/releases/latest/download/install.sh
sh install.sh --upgrade --dir "$HOME/runquill"
cd "$HOME/runquill"
kubectl apply -f runquill-k3s.yaml
kubectl -n runquill-system rollout status deployment/runquill
```

To uninstall, delete the manifest's objects. This removes both namespaces with the manager, runner Pods, Secrets and the queue PVC. Back up the queue first if you might need it, then delete the GitHub App as described in the [uninstall guide](../../docs/operations.md#uninstall).

```sh
kubectl delete -f runquill-k3s.yaml
```
