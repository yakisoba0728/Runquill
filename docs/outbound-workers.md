# Outbound Docker workers

[Runquill README](../README.md) · [한국어](outbound-workers.ko.md)

A worker polls the Runquill manager over HTTPS and runs jobs on its own Docker engine. It needs outbound access to the manager and GitHub. Each worker requires Linux amd64 or arm64, rootful Docker with cgroup v2, a locally preloaded Runquill runner image, and the Runquill executable. Use a dedicated engine for trusted workflows, as with the Docker backend.

## Register from the panel

Preconfigure a slot for the worker and set the manager origin that serves `/worker/v1/*` over HTTPS. This can differ from the panel origin. Keep the existing `local` and `ssh://` targets if you use them.

```dotenv
RUNQUILL_DOCKER_HOSTS=local,agent://worker-a
RUNQUILL_DOCKER_HOST_LIMITS=agent://worker-a=1
RUNQUILL_WORKER_ENROLLMENT_URL=https://workers.example.com
```

For Compose, apply `compose.yaml` and `compose.panel.yaml`, plus any overlays used by your current installation. The worker auth overlay is needed for `workers.json` registrations. Configure the trusted proxy as described under [Connect](#connect). If the panel's **Settings** already saved a worker list, the manager adds the new `agent://` host to it at startup and keeps the other saved workers, as described in [panel navigation](panel.md#navigation).

As a panel administrator, open **Hosts**, choose **Enroll worker** on the slot, and run the displayed command on the worker. The command registers its Docker engine, creates a private token file in the current directory, and starts the worker using the image configured for that host. Preload that image before starting. The code expires after ten minutes, works once, and is replaced if you issue a new one. Share it only with the operator of the selected machine.

The displayed command pipes the code from the shell's built-in `printf` to `--code-file -`, so other users of the worker cannot read it from the process list and enroll first. The code still stays in your shell history. To keep it out, run the enroll part alone and paste the code when the command waits for input, or save it to a private file and pass that path.

```sh
runquill worker enroll --name worker-a --manager https://workers.example.com --token-file runquill-worker-a.token --code-file -
```

`--code-file` needs a v0.7.0 or later worker binary. Only for an older binary, pass the code as `--code 'CODE'` instead, which exposes it in `ps` while the command runs. When the worker uses the code, the manager audits it as `worker.enrollment.use` with the worker, its Docker engine ID and whether it was a first enrollment or a rotation.

Keep the token file and use the displayed restart command from the same directory in your service manager. If the enrollment request loses its reply, the restart command can still connect with the saved token if the manager accepted the code. A configured slot awaiting its first credentials stays unavailable without reserving unused capacity.

Worker credentials are checked against their Docker engine. The manager stores token hashes with the queue, and queue backups include those bindings. Only a sealed backup restores them. After an unsealed restore, [enroll the workers again](backups.md#restore). Pending enrollment codes are excluded from backups. Keep worker token files separately. Removing `RUNQUILL_WORKER_ENROLLMENT_URL` disables code issuance while registered workers keep using their existing credentials.

## Register manually

On the worker, create a private token file and obtain the Docker engine ID and token digest. Send the engine ID and digest to the manager administrator.

```sh
(umask 077 && openssl rand -hex 32 >"$PWD/worker-a.token")
docker info --format '{{.ID}}'
tr -d '\r\n' <"$PWD/worker-a.token" | sha256sum
```

On the manager, create `workers.json` using the exact values. The raw token stays on the worker.

```json
{
  "worker-a": {
    "engine_id": "WORKER_ENGINE_ID",
    "token_sha256": "WORKER_TOKEN_SHA256"
  }
}
```

List the worker in the manager's configuration. Keep `local` or an existing SSH target in the list if you want to continue using it. Each target needs its own engine. The per-host limit bounds the capacity reserved when a worker is offline.

```dotenv
RUNQUILL_DOCKER_HOSTS=agent://worker-a
RUNQUILL_DOCKER_HOST_LIMITS=agent://worker-a=1
RUNQUILL_WORKER_AUTH_FILE=./workers.json
```

For Compose, append the outbound-worker overlay to the `COMPOSE_FILE` line in `.env`, after the files already listed, for example `COMPOSE_FILE=compose.yaml:compose.panel.yaml:compose.worker.yaml`, so later plain `docker compose` commands and [upgrades](operations.md#upgrade) keep it. Then apply it. Leave out `--no-build` if you build the manager from source.

```sh
docker compose up -d --no-build
```

## Connect

Use a trusted HTTPS reverse proxy for `/worker/v1/*` to the manager's HTTP listener. Workers send `POST /worker/v1/{name}/poll` and enroll with `POST /worker/v1/{name}/enroll`. Keep the manager's HTTP port bound to loopback or accessible only to that proxy. The proxy must overwrite `X-Forwarded-Proto` with the actual external scheme. Runquill accepts that header from a loopback peer or a single explicitly configured `RUNQUILL_WORKER_PROXY_IP`. Set this to the proxy's source IP as seen by the manager, which can be the Docker bridge gateway when proxying to a Compose port on the host. Restrict access to the backend listener to prevent other clients from impersonating that peer. Keep authorization headers and response bodies out of proxy logs.

On the worker, start Runquill with the worker name, HTTPS manager origin, and private token file. Use the same image configured for this host in the manager or its pool. Load or pull that image through your usual trusted image supply first. The manager pulls runner images only on the `local` host and `ssh://` hosts, never on an outbound worker. A worker starts only this image, so it never takes a job whose `os__NAME__` label selects a different [catalogue image](runner-images.md), and the manager's [cleanup of unused images and cache volumes](runner-images.md#cleanup-of-unused-images-and-cache-volumes) skips it.

```sh
RUNQUILL_RUNNER_IMAGE=runquill-runner:local \
  runquill worker --name worker-a --manager https://runquill.example.com \
  --token-file "$PWD/worker-a.token"
```

`--name`, `--manager` and `--token-file` default to `RUNQUILL_WORKER_NAME`, `RUNQUILL_WORKER_URL` and `RUNQUILL_WORKER_TOKEN_FILE`. The worker validates the server certificate. Literal loopback HTTP is available for local testing. Keep the worker process running with your service manager. It locks a file beside its token file to prevent two processes from using the same credentials concurrently. Use a unique token and name per worker.

To use a [Docker Hub mirror](runner-images.md#docker-hub-mirror) for this worker's privileged runners, set `RUNQUILL_REGISTRY_MIRROR` in the worker's environment, for example `http://10.0.0.5:5000`. The manager's value does not reach workers. The worker refuses to start with an invalid value, and an older worker ignores the variable.

Run the same Runquill release on the worker as on the manager. A worker in a pool with `privileged: false`, `cache: true`, `cache_writes`, `pids_limit`, `egress` or `docker_store` must be upgraded with the manager, because older workers reject runner tasks that carry those settings. For a pool with [`egress`](workers.md#limit-runner-egress), the worker also starts its proxy from the manager image of its release. Load that image first, or point `RUNQUILL_EGRESS_PROXY_IMAGE` at the copy you load. [Runner sizes](workers.md#give-jobs-bigger-or-smaller-runners) need no upgrade, because a task carries a size's limits in the same `cpus` and `memory_mib` fields as the pool's. [`keep_failed_minutes`](workers.md#keep-failed-runners-for-debugging) needs no upgrade either: the manager keeps a failed job's stopped runner by not sending its removal until the time runs out. If either the manager or the worker runs an older release, keep their clocks within a few seconds of each other, or the worker rejects tasks as expired. The cache volume and [Docker stores](workers.md#keep-docker-images-between-jobs) live on the worker's own engine, and the manager does not remove unused ones there.

Use `runquill status` or the panel to view the worker. Existing reserve, slot, pool, and cordon behavior applies. After a disconnect, Runquill waits for fresh inventory before acting on that worker's previous runner leases. A restarted worker can take over its previous session after up to 45 seconds. After a clean job, the manager removes the worker-owned container by its verified Docker ID.

The Docker integration test exercises panel code issuance, CLI enrollment, signed fixture webhooks, job execution in a real container, and removal. It uses a local GitHub API fixture and runs on both Linux architectures in CI.

### Failed credentials

The manager counts failed worker tokens and enrollment codes by client address, separately from the panel's [failed sign-ins](panel.md#failed-sign-ins). After 30 failures from one address within a minute, a failed poll or enrollment gets `429` with `Retry-After` instead of `401` until that minute ends, and the manager logs `refusing a client that keeps failing authentication` with `surface=worker`. A poll's token is always checked first, so a worker with a valid token keeps working. During that minute the address's enrollments are refused before the code is looked up, except a code the panel issued in the last hour. Behind the proxy every worker shares the proxy's address. A worker retries a refused poll every 2 seconds, so one left running with a revoked or replaced token reaches the limit by itself. Stop it, or restart it with its new token.

## Rotation and replacement

To rotate the token of a panel-enrolled worker, open **Hosts** as an administrator and choose **Rotate worker token** on the worker. The current token and the worker's jobs keep working until the worker enrolls with the new code. Run the displayed command on the worker from the directory that holds its token file. It enrolls a new token file beside the current one, which the running worker keeps locked, and moves it into place. If the worker uses another token file, change both file names in the command. Then restart the worker with the displayed start command so it reads the new token. From the moment the enrollment succeeds until that restart, the old process gets `401` and the worker is offline. The restarted worker reconnects at once. A rotation must come from the Docker engine the worker enrolled with, so the manager can still reconcile the runners it holds, and the enroll command reports an error from any other engine. If the enroll command loses its reply and a rerun with a new code says the credential is already in use, the manager accepted the first attempt: move the `.new` file into place and restart the worker. Like a first enrollment code, the code works once and expires after ten minutes. Issuing it is audited as `worker.enrollment.rotate`.

To revoke a panel-enrolled worker, pause its assignments and wait for its jobs to finish, then choose **Revoke worker credentials** on **Hosts** and confirm. Revoking deletes the saved token binding and any pending enrollment code, so the worker's next request fails with `401`, and the slot waits for a new enrollment without reserving capacity. As with removing a worker from **Settings**, the manager refuses while the worker holds a runner lease or a reserved slot or reports a runner container, so no lease is left on an engine the manager can no longer reach. Cancel the worker's jobs first to cut it off sooner. Revoking requires `RUNQUILL_WORKER_ENROLLMENT_URL`, because without it the manager does not start while a configured worker lacks credentials. To decommission the worker, remove it from `RUNQUILL_DOCKER_HOSTS` after revoking. Revocations are audited as `worker.credentials.revoke`. Credentials from `RUNQUILL_WORKER_AUTH_FILE` cannot be rotated or revoked from the panel. Change them in that file as follows.

For a manually registered worker, cordon `agent://worker-a` and wait for its jobs to drain before rotating credentials or replacing the engine. Stop the worker, generate a fresh token, update the manager's digest in `workers.json` and restart the manager, then restart and uncordon the worker. A manual credential for a panel-enrolled host replaces its saved binding on manager restart. Keep the same name and engine ID for token rotation. For an engine replacement, update the engine ID after draining. If a worker is permanently decommissioned with unresolved leases, those leases remain reserved until the manager can reconcile that worker. Review `runquill gc --dry-run` before deleting any unfamiliar runner locally. `runquill gc --remove-orphans` skips outbound workers.
