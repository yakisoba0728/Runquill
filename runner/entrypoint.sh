#!/bin/bash
# Shell tracing would expose the JIT credential.
set +ax
set -euo pipefail

jit_file="${RUNQUILL_JIT_FILE:-/run/runquill-jit}"
jit_wait=${RUNQUILL_JIT_WAIT:-}
if [[ -n "$jit_wait" && ! "$jit_wait" =~ ^[0-9]{1,10}$ ]]; then
    echo 'RUNQUILL_JIT_WAIT must be a nonnegative number of seconds' >&2
    exit 1
fi
jit_deadline=$((10#${jit_wait:-0}))
unset jit_config

dockerd_pid=
runner_pid=

# ShellCheck cannot see this call through the EXIT trap.
# shellcheck disable=SC2317,SC2329
cleanup() {
    local pid
    trap '' INT TERM
    # The runner may still need Docker to clean up its job.
    for pid in "$runner_pid" "$dockerd_pid"; do
        [[ -n "$pid" ]] || continue
        kill -TERM "$pid" 2>/dev/null || :
        wait "$pid" || :
    done
}
trap 'cleanup' EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

# A warm runner starts before its job exists: it waits up to RUNQUILL_JIT_WAIT seconds for the
# manager to write the JIT config, and exits cleanly when none arrives.
read_jit() {
    while [[ ! -e "$jit_file" ]] && ((SECONDS < jit_deadline)); do
        if [[ -n "$dockerd_pid" ]]; then
            kill -0 "$dockerd_pid"
        fi
        sleep 0.2
    done
    if [[ ! -e "$jit_file" ]] && ((jit_deadline > 0)); then
        echo 'No job was handed to this warm runner' >&2
        exit 0
    fi
    if [[ ! -f "$jit_file" ]]; then
        echo 'JIT configuration file is missing or invalid' >&2
        exit 1
    fi
    jit_config=$(cat -- "$jit_file")
    rm -- "$jit_file"
    if [[ -z "$jit_config" ]]; then
        echo 'JIT configuration file is empty' >&2
        exit 1
    fi
}

if [[ -z "$jit_wait" ]]; then
    read_jit
fi
if [[ "${RUNQUILL_RUNNER_MODE:-dind}" == plain ]]; then
    if [[ -z "${jit_config:-}" ]]; then
        read_jit
    fi
    # The runner reads ACTIONS_RUNNER_INPUT_JITCONFIG as --jitconfig and removes it from its own
    # environment, so job steps never inherit it. Unlike argv, a process environment is readable
    # only by its own user and root, so `ps` on the host cannot show the credential.
    ACTIONS_RUNNER_INPUT_JITCONFIG=$jit_config exec ./run.sh
fi

# A worker pool with an egress allowlist puts the runner on an internal network whose only way out is
# the pool's proxy. dockerd reads HTTP_PROXY and HTTPS_PROXY from this environment for its pulls, and the
# Docker CLI passes the proxy from its configuration to the job, service and build containers it creates.
write_docker_proxy_config() {
    local proxy=$RUNQUILL_EGRESS_PROXY bypass=${NO_PROXY:-} home config
    if [[ ! "$proxy" =~ ^http://[][0-9A-Fa-f:.]+:[0-9]+$ || ! "$bypass" =~ ^[][0-9A-Za-z:.,*_-]*$ ]]; then
        echo 'RUNQUILL_EGRESS_PROXY and NO_PROXY must hold the proxy address and host names Runquill sets' >&2
        exit 1
    fi
    config=$(printf '{"proxies":{"default":{"httpProxy":"%s","httpsProxy":"%s","noProxy":"%s"}}}' "$proxy" "$proxy" "$bypass")
    for home in /root /home/runner; do
        if [[ -e "$home/.docker/config.json" ]]; then
            echo "Keeping $home/.docker/config.json from the image; add the egress proxy to its \"proxies\" for containers that jobs start" >&2
            continue
        fi
        install -d -m 0700 "$home/.docker"
        printf '%s\n' "$config" >"$home/.docker/config.json"
    done
    chown -R runner:runner /home/runner/.docker
}

if [[ -n "${RUNQUILL_EGRESS_PROXY:-}" ]]; then
    write_docker_proxy_config
fi

docker_host=unix:///var/run/docker.sock
dockerd_args=(--host="$docker_host")
# The manager or worker validated the URL; Docker uses a mirror only for Docker Hub images.
if [[ -n "${RUNQUILL_REGISTRY_MIRROR:-}" ]]; then
    dockerd_args+=("--registry-mirror=$RUNQUILL_REGISTRY_MIRROR")
fi

# start_dockerd starts dockerd with extra arguments and waits until it answers. It returns 1 when dockerd
# exits first, and ends the script when dockerd does not answer within 60 seconds.
start_dockerd() {
    local deadline=$((SECONDS + 60))
    dockerd "${dockerd_args[@]}" "$@" &
    dockerd_pid=$!
    while ((SECONDS < deadline)); do
        if ! kill -0 "$dockerd_pid" 2>/dev/null; then
            wait "$dockerd_pid" || :
            dockerd_pid=
            return 1
        fi
        if timeout --kill-after=1s 2s docker --host="$docker_host" info >/dev/null 2>&1; then
            return 0
        fi
        sleep 1
    done
    echo 'Docker did not become ready' >&2
    exit 1
}

# tidy_store removes the containers, networks and volumes an earlier job left in a kept Docker store, so only
# images and build cache carry over, and empties the store once they outgrow RUNQUILL_DOCKER_STORE_MAX_GB.
# A command that fails costs the job only a tidy store, so none of them stops it.
tidy_store() {
    local containers size limit=$((store_max_gb * 1000000000))
    containers=$(docker --host="$docker_host" ps -aq) || return 0
    if [[ -n "$containers" ]]; then
        # One container ID per word.
        # shellcheck disable=SC2086
        docker --host="$docker_host" rm -f $containers >/dev/null || :
    fi
    docker --host="$docker_host" network prune -f >/dev/null || :
    docker --host="$docker_host" volume prune -af >/dev/null || :
    # docker system df prints decimal sizes such as 4.446MB, the same units the limit uses.
    size=$(docker --host="$docker_host" system df --format '{{.Size}}' | awk '{
        unit = $1; sub(/^[0-9.]+/, "", unit); n = $1 + 0
        if (unit == "kB") n *= 1e3; else if (unit == "MB") n *= 1e6; else if (unit == "GB") n *= 1e9
        else if (unit == "TB") n *= 1e12; else if (unit == "PB") n *= 1e15
        total += n
    } END { printf "%.0f\n", total }') || return 0
    if ((size > limit)); then
        echo "The Docker store holds $((size / 1000000000)) GB of images and build cache, more than its limit of $store_max_gb GB; emptying it" >&2
        docker --host="$docker_host" system prune -af >/dev/null || :
    fi
}

# A kept Docker store is a volume at /var/lib/docker that outlives this runner; the manager leases it to one
# runner at a time. VFS would copy every image layer in full, so a store uses overlay2, which a volume supports.
store_max_gb=
if [[ "${RUNQUILL_DOCKER_STORE:-}" == 1 ]] && mountpoint -q /var/lib/docker; then
    store_max_gb=${RUNQUILL_DOCKER_STORE_MAX_GB:-20}
    if [[ ! "$store_max_gb" =~ ^[1-9][0-9]{0,5}$ ]]; then
        echo 'RUNQUILL_DOCKER_STORE_MAX_GB must be a whole number of GB from 1 to 999999' >&2
        exit 1
    fi
    if ! start_dockerd --storage-driver=overlay2; then
        echo 'Docker cannot use overlay2 on the Docker store here; this job starts with an empty Docker store' >&2
        store_max_gb=
    fi
fi
if [[ -z "$dockerd_pid" ]]; then
    # VFS works when the outer Docker host also uses an overlay filesystem. A store that cannot be used keeps
    # its contents, so the data root moves into the container, which the runner's removal deletes.
    data_root=()
    if [[ "${RUNQUILL_DOCKER_STORE:-}" == 1 ]]; then
        data_root=(--data-root=/var/lib/runquill-docker)
    fi
    if ! start_dockerd --storage-driver=vfs "${data_root[@]}"; then
        echo 'Docker exited before it became ready' >&2
        exit 1
    fi
fi
if [[ -n "$store_max_gb" ]]; then
    tidy_store
fi
if [[ -z "${jit_config:-}" ]]; then
    read_jit
fi
# Drop privileges without a signal-relaying process between us and run.sh.
# The credential goes only into run.sh's environment, as in plain mode above.
HOME=/home/runner SHELL=/bin/bash USER=runner LOGNAME=runner ACTIONS_RUNNER_INPUT_JITCONFIG=$jit_config \
    setpriv --reuid runner --regid runner --init-groups ./run.sh &
runner_pid=$!
unset jit_config
status=0
wait "$runner_pid" || status=$?
runner_pid=
exit "$status"
