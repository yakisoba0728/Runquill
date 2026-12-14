# Docker workers and pools

[Runquill README](../README.md) · [한국어](workers.ko.md)

## Add Docker worker servers

List the Docker engines served by one manager in `.env`. Each worker needs rootful Docker on Linux with cgroup v2 and an SSH account allowed to use its Docker socket. The manager pulls the image named by `RUNQUILL_RUNNER_IMAGE` onto each worker over that connection. Use a dedicated SSH key and verify the worker's host key when populating `known_hosts`.

```dotenv
RUNQUILL_DOCKER_HOSTS=local,ssh://builder@worker.example.com
RUNQUILL_MAX_RUNNERS=3
RUNQUILL_DOCKER_HOST_LIMITS=local=2,ssh://builder@worker.example.com=1
RUNQUILL_SSH_DIR=/path/to/runquill-ssh
```

Put the dedicated SSH key, `known_hosts`, and an SSH `config` in that directory. Configure the worker with `IdentityFile /root/.ssh/id_ed25519` (or its actual key path), `BatchMode yes` and `StrictHostKeyChecking yes`.

Append the SSH overlay to the `COMPOSE_FILE` line in `.env`, after the files already listed, so every plain `docker compose` command, including [upgrades](operations.md#upgrade), keeps it. An install without that line adds it as described in [Operate Runquill](operations.md), for example `COMPOSE_FILE=compose.yaml:compose.panel.yaml:compose.ssh.yaml` with the panel. Leave out `--no-build` if you build the manager from source.

```sh
docker compose up -d --no-build
docker compose exec manager runquill doctor
```

The manager picks the eligible engine with the fewest occupied slots. `RUNQUILL_MAX_RUNNERS`, from 1 to 1000, caps the group (a larger value is lowered to 1000 with a warning) and `RUNQUILL_DOCKER_HOST_LIMITS` optionally caps individual engines. Each entry uses the exact host name from `RUNQUILL_DOCKER_HOSTS`.

If a worker disconnects, its runner leases and last observed untracked runner slots count toward the global limit. Healthy workers can take jobs in the remaining slots. A worker that has never been reached reserves its configured limit, or the global limit if it has no host-specific limit.

Use `cordon` before maintenance to stop new assignments to a worker while existing jobs finish. `status` shows the worker's connectivity, mode, and slot usage. Wait for its slots to clear before removing it from the fleet. Run `uncordon` to resume assignments. The queue volume preserves this setting across manager restarts.

```sh
docker compose exec manager runquill host cordon ssh://builder@worker.example.com
docker compose exec manager runquill status
docker compose exec manager runquill host uncordon ssh://builder@worker.example.com
```

### Forget a removed worker

The scheduler only checks leases on the hosts it runs. If a worker leaves `RUNQUILL_DOCKER_HOSTS` or **Settings** while runners still hold slots on it, for example because the machine died, its runner leases and last observed untracked slots keep counting toward `RUNQUILL_MAX_RUNNERS`. `runquill doctor` warns about such a host and names the command that releases it:

```sh
docker compose exec manager runquill host forget --dry-run ssh://builder@old.example.com
docker compose exec manager runquill host forget ssh://builder@old.example.com
```

- It accepts only a host missing from the current configuration (saved settings first, as `status` shows them). Remove the host from the configuration first.
- For each lease it deletes the runner's GitHub registration first, so the runner cannot take a job afterwards, then records GitHub's job state and releases the lease. A waiting job is retried on another host. A runner that GitHub reports busy keeps its lease, and the command exits with status 1. Run it again once that job ends.
- Once no lease names the host, it deletes the host's saved state, including its untracked slots and cordon, and records `host.forget` in the panel audit log with the manager as the actor.
- `--dry-run` asks GitHub for each runner's state and prints what would happen without changing anything.
- Run it next to the manager, like `host cordon`. It writes the same queue database, so the manager can keep running. Containers still running on an unreachable machine are not removed; clean them up there.

For workers behind NAT, add [outbound Docker workers](outbound-workers.md) that connect over HTTPS.

## Route jobs to worker pools

Set `RUNQUILL_WORKER_POOLS` to a JSON object in `.env` to opt in. The keys are pool names and `hosts` are exact entries from `RUNQUILL_DOCKER_HOSTS`. A host belongs to one pool. Unlisted hosts belong to `default`. Pool settings can apply to `default` too.

```dotenv
RUNQUILL_WORKER_POOLS='{"build":{"hosts":["ssh://builder@worker.example.com"],"repositories":["you/project"],"cpus":4,"memory_mib":8192}}'
```

The `repositories` list controls which repositories can use the pool. Omit it for access by any eligible repository. An empty list grants access to none. `cpus` and `memory_mib` set Docker limits for each new runner. Omit them for Docker’s defaults. `cpus` takes at most two decimal places, such as `1.5` or `0.25`. The panel refuses more. A `RUNQUILL_WORKER_POOLS` value or a setting saved by an earlier version with more is rounded up, with a warning, when the manager starts, and `runquill doctor` fails a host with fewer CPUs than its pool's `cpus`, because Docker refuses to start such runners. `pids_limit` caps each runner's process IDs, so a fork bomb in one job cannot use up the host's. It defaults to `16384`, also for pools that do not set it. Every thread counts, and with Docker-in-Docker the inner Docker daemon, containerd and every job and service container share the runner's limit. A job that reaches it fails with errors such as `fork: Resource temporarily unavailable` or `pthread_create failed`, and Runquill reports no separate cause. Raise it for very parallel builds, such as many browser instances, Bazel, Gradle or JVM services, with a value from `1` to `4194304`, or set `-1` to leave the engine's default, which is usually unlimited. Outbound workers apply the default once upgraded. K3s does not use worker pools and sets no per-runner process limit; use the kubelet's `podPidsLimit` there. Use the optional `image` key to select a different Runquill-compatible image for a pool. The manager pulls it on each host in the pool. Build it on those hosts yourself if it exists in no registry. The global runner limit and per-host limits still apply.

Express the pool in the suffix of the unique job label. A label without the pool prefix uses `default`. For a matrix, include `strategy.job-index` as usual.

```yaml
runs-on: ${{ format('runquill-{0}-{1}-pool__build__compile-{2}', github.run_id, github.run_attempt, strategy.job-index) }}
```

Waiting jobs use slots in their requested pool, and available pools can advance while another is full. For workloads with different trust requirements, deploy workers on dedicated machines and limit repository access to each pool.

A label that names an unconfigured pool, or a repository the pool does not allow, keeps the job waiting with a retry reason such as `worker pool "build" is not configured`. Fix the pool in the panel's **Settings** and the job starts on a later pass without a manager restart. Only the 24-hour expiry fails it.

Pools accept eleven more optional keys.

```dotenv
RUNQUILL_WORKER_POOLS='{"lint":{"hosts":["local"],"privileged":false,"cache":true,"cache_writes":"default_branch","max_per_repository":2,"images":["ubuntu22.04"]}}'
```

- `privileged` defaults to `true`, which gives each runner its own Docker daemon and adds `--privileged` unless the runtime is `sysbox-runc`. Set it to `false` to run the runner as UID 1001 with all capabilities dropped and `no-new-privileges`. Those jobs cannot use `docker`, service containers, job containers or `sudo`. A custom `image` for such a pool needs a runner user with UID 1001 that owns `/home/runner`.
- `cache: true` mounts a named Docker volume `runquill-cache-<repository ID>` at `/home/runner/.cache`. Jobs from the same repository on the same host share these package and build-tool caches, including the npm, Go module, NuGet and Bun caches that the runner points there. The runner mounts `RUNNER_TOOL_CACHE` at `/home/runner/.cache/tools` in a separate volume for the repository, image ID and platform, so `actions/setup-*` reuses tools for the same image. Each host keeps its own volumes. On local and SSH hosts the manager removes a volume that no runner has used for 30 days. List volumes with `docker volume ls -f label=io.runquill.cache=1`. [Tool cache and cleanup](runner-images.md#tool-cache) · [Docker build layers](workflows.md#reuse-docker-build-layers-across-jobs)
- `cache_writes` chooses which jobs of a `cache: true` or `docker_store: true` pool use the shared cache volumes and Docker stores. `all` lets every job read and write them. `default_branch` gives them only to runs on the default branch, and other jobs start with an empty cache and an empty Docker store. Without the key, private repositories use `all` and public repositories use `default_branch`. [Protect the shared cache](#protect-the-shared-cache)
- `docker_store`, `docker_store_volumes` and `docker_store_max_gb` keep the images and build cache of Docker-in-Docker runners between jobs of the same repository on the same host. `docker_store` defaults to `false`. [Keep Docker images between jobs](#keep-docker-images-between-jobs)
- `runtime` is experimental. `sysbox-runc` starts the pool's runners under Sysbox, so Docker-in-Docker runs without `--privileged`. Omit it to use the engine's default runtime. [Run Docker-in-Docker without privileged](#run-docker-in-docker-without-privileged)
- `egress` is experimental. `{"allow":["registry.npmjs.org","*.docker.io"]}` lets the pool's runners on Docker workers reach only those hosts and GitHub, through a proxy. Omit it to keep the default network. [Limit runner egress](#limit-runner-egress)
- `max_per_repository` caps how many runners one repository can hold in that pool. It overrides `RUNQUILL_MAX_PER_REPOSITORY` for the pool. Without either value, a repository can use every free slot.
- `images` lists the [runner OS](workflows.md#choose-the-runner-os) names that jobs in the pool may select with `os__NAME__`. Omit it to allow every name.
- `sizes` names [runner sizes](#give-jobs-bigger-or-smaller-runners) with their own `cpus` and `memory_mib`, which jobs in the pool select with `size__NAME__`.

[Outbound workers](outbound-workers.md) in a pool with `privileged: false`, `cache: true`, `cache_writes`, `runtime`, `egress` or `docker_store` must run the same Runquill release as the manager. Older agents reject runner tasks that carry these settings, so upgrade the workers along with the manager. [`keep_failed_minutes` and `keep_failed_max`](#keep-failed-runners-for-debugging) need no upgrade: the manager decides to keep a runner and never sends them to a worker.

The administrator panel's pool editor lets you set Docker-in-Docker, shared caching, kept Docker images with their number of stores and size limit, the experimental container runtime and egress allowlist, allowed runner OS names, [runner sizes](#give-jobs-bigger-or-smaller-runners), `warm`, `warm_max_idle_minutes`, `warm_schedule`, `warm_timezone`, `keep_failed_minutes` and `keep_failed_max`. It preserves `cache_writes` and `max_per_repository` when you save. Once settings have been saved in the panel, they take precedence over `RUNQUILL_WORKER_POOLS`.

### Protect the shared cache

With `cache_writes` set to `all`, every job of a repository on a host writes the same cache volumes. A pull request job can then leave altered packages or tools that a later default-branch job runs. With `"cache_writes":"default_branch"`, a job mounts the repository's shared cache volumes only when its workflow run meets all of these:

- The event is `push`, `schedule` or `workflow_dispatch`.
- The run's head branch is the repository's default branch.
- The run's head repository is the repository itself.

Every other job gets an empty anonymous volume at `/home/runner/.cache` instead, with the same cache variables and `RUNNER_TOOL_CACHE`, and in a pool with [`docker_store`](#keep-docker-images-between-jobs) an empty Docker data root instead of a store. This includes `pull_request`, `pull_request_target`, `merge_group`, `issue_comment`, `workflow_run` and pushes to other branches. Tools write to it as usual, and the engine removes it with the runner, so nothing it writes reaches another job. These jobs do not read the shared cache either. A read-only mount was not used, because npm, Go and `actions/setup-*` fail when they cannot write their cache, and a privileged runner can remount it writable.

Runquill decides just before it registers the runner. It reads the event, head branch and head repository from GitHub's workflow run API, and the default branch from the repository API, with the installation token. Nothing the job runs can change these values. GitHub gives the runner to any queued job in the repository whose labels the runner has, so for a default-branch run Runquill also lists the repository's unfinished workflow runs and their jobs. Besides the job's label, the runner has the labels GitHub gives every self-hosted runner: `self-hosted`, `Linux`, and `X64` or `ARM64`. If a run that may not write the cache has an unfinished job whose labels are all among these, compared without case, such as `runs-on: self-hosted` or the same Runquill label, the job gets an empty cache instead. Each launch in the pool costs one run lookup, plus, for a default-branch run, five run listings and a job listing for each unfinished run that may not write the cache. If a lookup fails, the job waits and retries.

- A job that asks for the same label or only for those default labels in the seconds between the check and the runner taking its job can still get the shared cache.
- GitHub does not say whether a run's head branch is a branch or a tag. A tag with the default branch's name, pushed by someone with write access, counts as the default branch. Block such tags with a tag ruleset.
- A job in a runner started with `--privileged` can reach shared volumes on the host. Use `privileged: false` where the protection must hold against a hostile job.
- Outbound workers need this release. Older agents reject the task, and the job retries until the worker is upgraded.

### Keep Docker images between jobs

A Docker-in-Docker runner starts its own `dockerd` with an empty data root, so each job pulls its images and builds its layers again. Set `docker_store` on a pool to keep that data root, `/var/lib/docker`, in a volume on the host. The images a job pulls or builds and its build cache are then there for the next job of the same repository on the same host.

```dotenv
RUNQUILL_WORKER_POOLS='{"build":{"hosts":["ssh://builder@worker.example.com"],"docker_store":true,"docker_store_volumes":2,"docker_store_max_gb":20,"cache_writes":"default_branch"}}'
```

- `docker_store` turns the stores on. It defaults to `false`, and a pool without it runs as before.
- `docker_store_volumes` is how many stores one repository can hold on each host, from 1 to 32. The default is 2. Each store is a Docker volume named `runquill-docker-<repository ID>-<n>`.
- `docker_store_max_gb` is a store's size limit in GB, from 1 to 100000. The default is 20. A runner that starts on a store whose images and build cache take more empties it first, so that job starts with an empty store. The size is what `docker system df` reports, which can count a layer both as an image and as build cache.
- The manager removes a store that no runner has used for 7 days on local and SSH hosts. [Cleanup](runner-images.md#cleanup-of-unused-images-and-cache-volumes)
- In the panel's pool editor, check **Keep Docker images between jobs** and set **Docker stores per repository and host** and **Docker store size limit (GB)**.

How a store is leased:

- `dockerd` needs its data root to itself, so a store belongs to one runner at a time. The runner container that mounts it holds it from its creation until its removal, whether it is running, has exited or is [kept for debugging](#keep-failed-runners-for-debugging). A runner is removed shortly after its job ends, so a job that starts right after the previous one finished can get another store. Before it starts a runner, Runquill asks the engine which volumes any container mounts, so a manager restart or a crashed runner cannot hand one store to two runners. Starts on one host wait for each other while a store is chosen.
- A runner takes the first store of its repository that no container mounts. If every store is in use, the job starts with an empty data root, as without `docker_store`, and nothing it writes is kept.
- A job whose run may not write the shared cache under [`cache_writes`](#protect-the-shared-cache) also starts with an empty data root. The store and the cache volumes follow the same decision, and without `cache_writes` public repositories use `default_branch`.
- A store keeps images and build cache. When a runner starts on it, it removes the containers, networks and volumes that the previous job left there.

Requirements and limits:

- Only pools that run Docker-in-Docker can keep a store: privileged runners, or runners with the `sysbox-runc` runtime. The manager refuses `docker_store` together with `privileged: false`, with `warm` or a `warm_schedule`, and on local and SSH hosts with `RUNQUILL_CONTAINER_ENGINE=podman`. On a rootless engine, runners start without Docker-in-Docker and without a store. K3s does not use worker pools, so it has no stores.
- The inner `dockerd` uses the `overlay2` storage driver on a store, which works on a volume, instead of `vfs`, which copies every image layer in full. If `dockerd` cannot start with `overlay2` on a host, the job starts with an empty data root and the store keeps its contents.
- It needs the runner image of this release. The manager mounts a store only into images labelled `io.runquill.docker-store=1`, and starts other images, such as an older custom image, with an empty data root and a warning in its log. A custom image built `FROM` a Runquill runner image keeps the label and the entrypoint.
- An outbound `agent://` worker in such a pool must run this release. Older agents reject the task, and the job retries until the worker is upgraded. A job that may not use a store carries no store settings, so older agents still run it. An agent on Podman starts its runners without a store. The manager does not remove unused stores on outbound workers: list them there with `docker volume ls -f label=io.runquill.cache=1` and remove them with `docker volume rm`.
- Plan disk space for up to `docker_store_volumes` × `docker_store_max_gb` per repository on each host. Stores count among the cache volumes in `runquill doctor` and on the **Hosts** screen.

> [!WARNING]
> A store keeps whatever a job wrote into it. With `cache_writes: all`, a pull request job can leave an image or build cache entry that a later default-branch job uses, such as a base image retagged under a name the default-branch build pulls. Set `"cache_writes":"default_branch"` on pools with `docker_store`, so that only push, schedule and manual runs on the default branch use the stores. Public repositories use it by default. A privileged runner can also reach other volumes on its host, including other repositories' stores, so keep repositories that do not trust each other on separate hosts.

Exercised with real Docker on one host: two runners of one repository in turn, where the second job found the image the first one built and none of its containers, a runner started while the first runner's container still held the only store, which got an empty data root, and a store emptied when it passed its size limit. Exercised on an outbound worker whose engine ran in Docker-in-Docker: a job found the image an earlier job built, without that job's containers, volumes and networks, and while a kept failed runner held one store, the next job ran on the other. Not yet exercised: Sysbox hosts, SSH hosts and long-lived stores under real workloads.

### Run Docker-in-Docker without privileged

**Experimental.** Set `"runtime":"sysbox-runc"` on a pool to start its runners with `--runtime sysbox-runc`. Docker-in-Docker runners then start without `--privileged` and still run their own Docker daemon. Sysbox gives each container its own user namespace, so root in the runner is not root on the host. [Sysbox](https://github.com/nestybox/sysbox)

```dotenv
RUNQUILL_WORKER_POOLS='{"build":{"hosts":["ssh://builder@worker.example.com"],"runtime":"sysbox-runc"}}'
```

In the panel, choose `sysbox-runc` under **Container runtime** in the pool editor.

Runquill's tests check the engine arguments, the settings checks and warm runners with test fixtures. Sysbox runners have not run on a real Sysbox host yet, so Docker builds, service containers and the shared cache under Sysbox are unverified. Check them on your hosts with the steps below before relying on the pool.

Prepare each host in the pool:

- Install Docker natively, not as a snap, and run it rootful. Sysbox cannot serve rootless Docker or Podman.
- Install Sysbox and check that `systemctl status sysbox` shows it running. Sysbox publishes packages for Ubuntu and Debian, supports amd64 and arm64, and needs kernel 5.12 or newer, or `shiftfs` on older kernels. [Sysbox installation and host requirements](https://github.com/nestybox/sysbox/blob/master/docs/user-guide/install-package.md)
- Check that `docker info --format '{{json .Runtimes}}'` lists `sysbox-runc`.

Runquill checks these where it can:

- Saving a pool with `sysbox-runc` in the panel checks each `local` and `ssh://` host that newly gets the runtime. It refuses a host that is rootless, uses Podman, does not list `sysbox-runc` or cannot be reached, and shows the reason.
- The manager refuses `sysbox-runc` on its own hosts when `RUNQUILL_CONTAINER_ENGINE=podman`.
- A rootless host shows the reason on the **Hosts** screen and gets no jobs from the pool.
- `runquill doctor` reports `experimental runtime sysbox-runc` for each local and SSH host in such a pool.
- An outbound `agent://` worker checks its own engine when it starts the runner and refuses Podman and rootless Docker. Agents older than this release reject the task. In both cases the job retries.
- If Sysbox is removed from a host later, each start on it fails with the engine's error, and the job retries.

To check a host yourself, start the runner image under Sysbox, start its Docker daemon the way Runquill does, and build and run an image inside it.

```sh
docker run --rm --runtime=sysbox-runc --entrypoint bash runquill-runner:local -c '
  dockerd --storage-driver=vfs >/tmp/dockerd.log 2>&1 &
  for i in $(seq 60); do docker info >/dev/null 2>&1 && break; sleep 1; done
  printf "FROM busybox\nRUN echo built\n" | docker build -t sysbox-check - &&
  docker run --rm sysbox-check echo ok'
```

Replace `runquill-runner:local` with your runner image. The command prints `ok` when Docker-in-Docker works. Then run a workflow in the pool that uses `docker build` and a service container, and, with `cache: true`, check that a second run reuses the cache.

- With `privileged: false`, the pool runs the plain runner under Sysbox.
- The inner Docker daemon still receives `RUNQUILL_REGISTRY_MIRROR` and keeps the `vfs` storage driver, or `overlay2` on a [Docker store](#keep-docker-images-between-jobs), which is unverified under Sysbox.
- Runquill accepts only `sysbox-runc`. Another runtime would still need `--privileged` for Docker-in-Docker.
- Warm runners use the pool runtime, and changing it replaces them. K3s does not use worker pools.

### Give jobs bigger or smaller runners

`sizes` names runner sizes inside a pool, so a job can ask for more or fewer resources without a pool of its own. Each size sets `cpus`, `memory_mib` or both. A field the size leaves out, or sets to `0`, keeps the pool's value.

```dotenv
RUNQUILL_WORKER_POOLS='{"build":{"hosts":["ssh://builder@worker.example.com"],"cpus":2,"memory_mib":4096,"sizes":{"large":{"cpus":8,"memory_mib":16384},"small":{"cpus":1}}}}'
```

A job picks a size with `size__NAME__` in its label, after any `pool__` and `os__` selectors. A job without one runs with the pool's limits, as before. [Choose a runner size](workflows.md#choose-a-runner-size)

```yaml
runs-on: ${{ format('runquill-{0}-{1}-pool__build__size__large__compile', github.run_id, github.run_attempt) }}
```

- Size names use 1 to 32 lowercase letters, digits or hyphens, and a pool has at most 16 sizes. `cpus` follows the pool's rules, with at most two decimal places.
- A label that names a size the pool does not have keeps the job waiting with a retry reason such as `worker pool "build" has no runner size "large"`. Add the size in **Settings** and the job starts on a later pass.
- Every runner takes one slot whatever its size. Slot limits do not weigh sizes, so keep the largest size within what each host of the pool can hold. `runquill doctor` fails a host with fewer CPUs than a size's `cpus`, as it does for the pool's.
- A size only changes the CPU and memory limits. The pool's image, Docker-in-Docker mode, cache, runtime and process limit still apply.
- A job whose size has other limits than the pool starts cold and retires one warm runner for its slot. Warm runners are started with the pool's limits.
- Runners of a size carry the labels `io.runquill.size`, `io.runquill.cpus` and `io.runquill.memory_mib`. [Elastic limits](elastic-limits.md) use those values as the runner's guarantee, and the **Hosts** screen counts them as the host's reserved CPU and memory.
- Outbound workers need no upgrade. The runner task carries the size's limits in the same fields as the pool's.
- Without `RUNQUILL_WORKER_POOLS`, and on K3s, which does not use worker pools, `size__NAME__` selects nothing and the job runs with the usual limits. `runquill workflow check` warns about a size the pool does not have.
- The panel's **Usage** screen groups right-sizing by pool and size, and an administrator can apply a suggestion to the size. [Right-sizing](panel.md#right-sizing)

### Limit runner egress

**Experimental.** Set `egress` on a pool so its runners reach only the hosts you list and the GitHub endpoints the runner needs. Pools without it keep the engine's default network.

```dotenv
RUNQUILL_WORKER_POOLS='{"build":{"hosts":["local"],"egress":{"allow":["registry.npmjs.org","*.docker.io","*.docker.com"]}}}'
```

In the panel, check **Limit runner egress** in the pool editor and list the hosts under **Egress allowlist**, one per line.

- An entry is a host name such as `registry.npmjs.org`, a wildcard such as `*.docker.io`, or an IP address. A wildcard matches every subdomain but not the name itself: `*.example.com` matches `a.example.com` and `a.b.example.com`, not `example.com`. Entries have no port, and an allowed host is allowed on every port. A pool takes up to 128 entries. An empty list lets runners reach only GitHub.
- Runquill adds what the runner itself needs, from GitHub's [domains a self-hosted runner reaches](https://docs.github.com/en/actions/reference/runners/self-hosted-runners#accessible-domains-by-function): `github.com`, `api.github.com`, `*.actions.githubusercontent.com` and `codeload.github.com`, `*.blob.core.windows.net` for job summaries, logs, artifacts and caches, and `objects.githubusercontent.com`, `objects-origin.githubusercontent.com`, `github-releases.githubusercontent.com` and `github-registry-files.githubusercontent.com` for runner updates. Add `ghcr.io`, `*.pkg.github.com` and `pkg-containers.githubusercontent.com` for GitHub Packages, `github-cloud.githubusercontent.com` and `github-cloud.s3.amazonaws.com` for Git LFS, and `release-assets.githubusercontent.com` for release downloads if jobs use them. Docker Hub needs `*.docker.io`, `*.docker.com` and the storage it serves image layers from, which depends on where the worker runs, such as `docker-images-prod.s3.dualstack.us-east-1.amazonaws.com` or a host under `*.r2.cloudflarestorage.com`. Add the exact host that `egress denied` names rather than a wildcard, since every bucket under such a domain accepts uploads too, or pull through the [Docker Hub mirror](runner-images.md#docker-hub-mirror).
- With [GitHub Enterprise Server](install.md#use-github-enterprise-server), Runquill adds the host of `RUNQUILL_GITHUB_URL`, its subdomains and its API host instead. Add the Actions storage your instance uses, and `github.com`, `api.github.com` and `codeload.github.com` if GitHub Connect lets jobs use actions from GitHub.com. [GHES runner requirements](https://docs.github.com/en/enterprise-server@latest/actions/reference/runners/self-hosted-runners)
- The host of the [Docker Hub mirror](runner-images.md#docker-hub-mirror) is added too, so the inner Docker daemon still pulls through it.

On each worker of the pool, Runquill creates an internal Docker network named `runquill-egress-POOL`, which has no route out, and a proxy container named `runquill-egress-POOL-HASH` on both that network and the default bridge. Runners join only the internal network, cannot resolve outside names, and get `HTTP_PROXY`, `HTTPS_PROXY` and `NO_PROXY=localhost,127.0.0.1,::1`, in lowercase too, which the Actions runner reads. [Proxy variables of the runner](https://docs.github.com/en/actions/hosting-your-own-runners/managing-self-hosted-runners/using-a-proxy-server-with-self-hosted-runners) The proxy runs `runquill egress-proxy` from the manager image as an unprivileged user on a read-only file system. It tunnels HTTPS and forwards plain HTTP to allowed hosts, answers anything else with `403` and an explanation, and refuses loopback and link-local addresses even under an allowed name, so a job cannot reach a cloud metadata service through it.

- With Docker-in-Docker, the inner Docker daemon pulls and builds through the proxy, and the runner image writes the proxy into the runner's Docker CLI configuration, so job containers, service containers and `docker run` containers get the proxy variables. Runner images from older releases leave those containers without the variables and with no way out. A job that calls a service container by name over HTTP, such as `http://search:9200`, must add the name to `no_proxy` and `NO_PROXY` in its `env`.
- Tools that ignore proxy variables cannot connect out, such as SSH, `git://`, database clients and `ping`. An allowed host can still receive data from a job, including any storage account under `*.blob.core.windows.net`, so the allowlist limits where jobs connect, not what they send there.
- Runquill starts the network and the proxy with the pool's first runner on a worker and reuses them. The proxy restarts with the engine. A proxy that stopped or lost its network is replaced. Changing the allowlist or the proxy image starts a new proxy for new runners, and warm runners are replaced. On `local` and `ssh://` hosts, the manager removes proxies that no runner uses and are not current, and the networks of pools that no longer set `egress` once their runners are gone, when it starts and every 10 minutes. An outbound worker does the same after its runner tasks. Proxies carry the label `io.runquill.egress=proxy`, networks `io.runquill.egress=network`.
- The proxy image is `RUNQUILL_EGRESS_PROXY_IMAGE`, else the `RUNQUILL_MANAGER_IMAGE` that Compose started, else this release's manager image. The manager pulls it on `local` and `ssh://` hosts with the runner images. For a source build named `runquill-manager:local`, build or load it on SSH workers yourself. On an [outbound worker](outbound-workers.md), load the manager image of the worker's release, or set `RUNQUILL_EGRESS_PROXY_IMAGE` for `runquill worker`.
- The proxy logs each refusal as `egress denied` with the pool, client, method, host and port. Read them with `docker logs runquill-egress-POOL-HASH`. `runquill doctor` shows the pool's allowlist size, checks the image and the proxy on each local and SSH host, and warns with the most refused hosts of the last 24 hours. It also reports the pool as experimental, and the manager logs a warning at startup and after the panel saves such a pool.
- K3s does not use worker pools and refuses `egress`. The proxy has been tested with rootful Docker, not with Podman or rootless engines.

## Keep runners warm

A cold runner waits for its container to start and, with Docker-in-Docker, for its own Docker daemon. Set `warm` on a pool to keep that many runners started on each `local` and `ssh://` host in the pool. They wait without a job or any credential. When a job is placed on the host, the manager renames one to the job's runner name and writes the job's single-use JIT config into it, so the job skips container and daemon startup.

```dotenv
RUNQUILL_WORKER_POOLS='{"default":{"warm":2,"warm_max_idle_minutes":30}}'
```

- `warm` is the number per host, from `0` (off, the default) to `100`. `warm_max_idle_minutes` replaces a warm runner that no job took, up to `1440`. The default is `30`.
- Warm runners fill only free slots. While idle they do not count toward `RUNQUILL_MAX_RUNNERS`, host limits or repository caps. A job that takes one uses its slot like any other runner, and the manager removes warm runners when jobs or the global limit need their slots. A job that selects another image with `os__NAME__`, or a [runner size](#give-jobs-bigger-or-smaller-runners) with other limits than the pool, starts cold and retires one warm runner for its slot. Until the end of a scheduler pass, the fleet can hold more containers than `RUNQUILL_MAX_RUNNERS`, at most the number of idle warm runners, when jobs start cold on other hosts while warm runners wait.
- The manager starts at most one warm runner per host in each scheduler pass. It skips hosts that are cordoned, unreachable or waiting for their runner image, and cordoning a host removes its idle warm runners. A warm runner that exits early, for example from an image without warm support, makes the manager back off on that host, doubling from 15 seconds to 10 minutes.
- A job takes a warm runner only if it matches the pool's current image name, CPU, memory and process limits, Docker-in-Docker mode and idle time. The manager replaces the others. A tag that moves to a new image is picked up as warm runners reach their idle time.
- After a restart the manager adopts the warm runners already running. If the manager is gone, a warm runner exits on its own 5 minutes after its idle time.
- `warm` cannot be combined with `cache: true` or `docker_store`, because the cache volume and the Docker store belong to the job's repository, which is unknown before the job arrives. The manager rejects `warm` for pools with outbound `agent://` workers, and K3s does not use worker pools.
- Warm runners need the runner image from this release or later. A custom pool image must keep its entrypoint.
- Each warm runner takes at most one job and is removed afterwards, like any runner. Idle warm runners still hold memory and, with Docker-in-Docker, a running daemon, so keep `warm` within the host's capacity.
- Warm runners are named `runquill-warm-…`. See idle counts and current targets in **Hosts** or in the `warm` and `warm_target` fields of `runquill status --json`, where `warm_scheduled` marks a target set by a [schedule](#change-warm-runners-by-time-of-day) window. `gc --dry-run` omits idle warm runners, and `gc --remove-orphans` skips them. List them with `docker ps --filter name=runquill-warm-`. Podman has not been tested with warm runners.

### Change warm runners by time of day

`warm_schedule` sets another `warm` count during weekly windows, such as office hours. Outside every window the pool's `warm` applies. `warm_timezone` names the IANA time zone of the windows, such as `Asia/Seoul`, and defaults to UTC.

```dotenv
RUNQUILL_WORKER_POOLS='{"default":{"warm":1,"warm_timezone":"Asia/Seoul","warm_schedule":[{"days":"mon-fri","from":"09:00","to":"18:00","warm":3},{"days":"fri","from":"22:00","to":"06:00","warm":0}]}}'
```

This pool keeps 3 warm runners per host on weekdays from 09:00 to 18:00 Seoul time, none from Friday 22:00 to Saturday 06:00, and 1 otherwise.

- `days` lists the days a window starts on: `mon` to `sun`, ranges such as `mon-fri` or `fri-mon`, and commas, such as `sat,sun`. Empty means every day.
- `from` and `to` are `HH:MM` on a 24-hour clock. A window whose `to` is earlier than its `from` runs into the next day, and one whose `to` equals its `from` lasts 24 hours. The end is exclusive.
- Windows may not overlap, so one window at most decides the count at any moment. The manager refuses a schedule whose windows overlap and names the first minute they share. A pool has at most 32 windows, each with a `warm` from `0` to `100`.
- Windows follow the wall clock of `warm_timezone`. When clocks go forward, a window that starts in the skipped hour begins at the jump, and one inside it does not happen that day. When clocks go back, a window inside the repeated hour applies during both passes of it, and one that spans it stays on throughout. The manager carries its own time zone data, so it does not depend on the container's.
- The scheduler checks the schedule on every pass. When a window raises the count, it starts at most one warm runner per host per pass, as usual. When a window ends or lowers the count, it removes the surplus idle warm runners in the same pass, oldest first. A job that already took a warm runner is not affected.
- The `cache: true`, `docker_store` and outbound worker restrictions apply when any window or `warm` is above 0.
- The panel's **Settings** edits the windows and time zone of each pool. **Hosts** shows the current target, marked when a window sets it, and `runquill doctor` lists each pool's schedule.

## Keep failed runners for debugging

Runquill removes a runner as soon as its job ends. Set `keep_failed_minutes` on a pool to keep the stopped runner of a failed job that long instead, so you can read its log and copy its files.

```dotenv
RUNQUILL_WORKER_POOLS='{"default":{"keep_failed_minutes":120,"keep_failed_max":2}}'
```

**A kept runner still holds the job's workspace and build output**, including the checked-out code, build artifacts and any file a step wrote from a secret. They stay on the host's disk until the runner is removed. Turn this on only for pools whose hosts may hold that data, and keep the time short.

- It is off by default. `keep_failed_minutes` goes from `0` (off) to `10080` (seven days). `keep_failed_max` caps the kept runners on each host of the pool, up to `20`; `0` or no value means `2`. Once a host holds that many, the runners of further failed jobs there are removed as usual, so choose the cap from the host's free disk.
- Only jobs of private repositories are kept. Runners of public repositories are removed at once, and so are runners of jobs that GitHub's `workflow_job` result reports as anything other than `failure` or `timed_out`, such as success or cancelled. When the webhook has not delivered the result yet, the manager asks GitHub, and it waits while GitHub still reports the job in progress.
- A runner is kept once it has stopped. If its container still runs after GitHub reports the failure, the manager waits up to 2 minutes and then removes it as usual.
- A kept runner holds no slot. The job's lease is released, the runner is deregistered from GitHub and the job is recorded as finished as usual. The manager keeps the list in its queue database, so a restart keeps the kept runners and their removal time. Backups leave the list out.
- When the time runs out, the manager removes the runner. It also forgets a kept runner whose container is gone or whose host leaves the settings. A new `keep_failed_minutes` applies to later failures, and runners already kept keep their removal time.
- Removing a worker from the settings waits until its kept runners are gone, like its other runners.

Find kept runners in the panel's **Runners** screen, marked **Kept for debugging**. The runner's pane shows when it is removed, the failed job, and commands that read its log and copy its work and diagnostics folders, such as:

```sh
docker logs runquill-12345-9f2c4e1a07b3
docker cp runquill-12345-9f2c4e1a07b3:/home/runner/_work ./runquill-12345-9f2c4e1a07b3-work
docker cp runquill-12345-9f2c4e1a07b3:/home/runner/_diag ./runquill-12345-9f2c4e1a07b3-diag
```

For an `ssh://` host the commands add the engine's remote option, and an outbound `agent://` worker's commands run on the worker itself. The **Logs** tab also reads a kept runner on `local` and `ssh://` hosts. Administrators can remove a kept runner before its time with **Remove now**, which the audit log records as `runner.kept.remove`. `runquill status` lists kept runners under `KEPT RUNNER`, and `runquill status --json` in `kept_runners`, with the same `inspect_commands`. `runquill gc --dry-run` shows them as `kept until …`, and `gc --remove-orphans` skips them.

On K3s, set `RUNQUILL_K8S_KEEP_FAILED_MINUTES` and `RUNQUILL_K8S_KEEP_FAILED_MAX` instead, because that backend has no worker pools. [K3s runner settings](../deploy/k3s/README.md#runner-settings)

## Share capacity across repositories

When slots free up, Runquill starts the next job from the repository with the fewest active runners, and the longest-waiting job breaks ties. Jobs from one repository still start in discovery order. Set `RUNQUILL_MAX_PER_REPOSITORY` to cap each repository's runners per pool across the whole manager, from `0` (unlimited, the default) to `10000`. A job held by the cap waits in the queue without blocking other repositories. The cap also applies on K3s, where all runners share one pool.

`RUNQUILL_SCHEDULER_WORKERS` sets how many runner launches and cleanups one scheduler pass runs in parallel, from `1` (serial) to `32`. The default is `4`. Calls to one Docker host stay serial. Under Compose, pass these settings through an [overlay](operations.md#add-manager-settings).

## Runner images and container engines

Releases publish the runner image as `runquill-runner:<version>` on Ubuntu 24.04 and as `-ubuntu22.04`, `-ubuntu26.04`, `-debian12` and `-debian13` variants. The manager pulls missing runner images onto the `local` host and `ssh://` hosts itself (`RUNQUILL_IMAGE_PULL=missing`, the default, or `always` to refresh them). Load the image yourself on outbound `agent://` workers, for locally built images, and with `RUNQUILL_IMAGE_PULL=never`. The manager also removes images it pulled and cache volumes that no runner has used for 30 days. [Runner images](runner-images.md) `RUNQUILL_CONTAINER_ENGINE=podman` selects the Podman CLI for the `local` and `ssh://` hosts, and runners on a rootless engine start without Docker-in-Docker. Podman is experimental: Podman and rootless engines have not yet been exercised on a real host. [Engines and images](container-engines.md)

## Elastic runner limits

With `RUNQUILL_ELASTIC=observe` or `apply`, a busy runner on the `local` Docker host can borrow CPU and memory that no other runner or free slot has been promised, up to a multiple of its pool's `cpus` and `memory_mib`, or its runner size's. Limits never fall below those values, and memory is never lowered. `observe` only records the decisions, which the **Hosts** screen shows. `apply` is experimental: elastic limits have not yet been exercised on a real host under load. [Elastic limits](elastic-limits.md)
