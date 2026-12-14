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

# VFS works when the outer Docker host also uses an overlay filesystem.
docker_host=unix:///var/run/docker.sock
dockerd_args=(--host="$docker_host" --storage-driver=vfs)
# The manager or worker validated the URL; Docker uses a mirror only for Docker Hub images.
if [[ -n "${RUNQUILL_REGISTRY_MIRROR:-}" ]]; then
    dockerd_args+=("--registry-mirror=$RUNQUILL_REGISTRY_MIRROR")
fi
dockerd "${dockerd_args[@]}" &
dockerd_pid=$!

docker_deadline=$((SECONDS + 60))
while ((SECONDS < docker_deadline)); do
    kill -0 "$dockerd_pid"
    if timeout --kill-after=1s 2s docker --host="$docker_host" info >/dev/null 2>&1; then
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
    fi
    sleep 1
done

echo 'Docker did not become ready' >&2
exit 1
