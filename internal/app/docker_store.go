package app

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"sync"
)

// A Docker store keeps the data root of a Docker-in-Docker runner's own dockerd, /var/lib/docker, in a named
// volume, so pulled images and build cache outlive the runner. Each repository has up to docker_store_volumes
// stores on each host, runquill-docker-<repository ID>-<1..n>.
//
// dockerd needs its data root to itself, so a store is leased to one runner at a time, and the lease is the
// runner container itself: a store that any container on the engine mounts, in any state, is busy until that
// container is removed. The engine is the record, so a manager restart, a crashed runner or a lost reply cannot
// leave two daemons on one store or a store held by nothing. A runner that finds every store of its repository
// busy, or that may not write the shared cache (cache_writes), starts with an empty data root as before.
//
// The runner image's entrypoint does the rest: it runs dockerd with overlay2 on the store, removes the
// containers, networks and volumes an earlier job left, and empties a store whose images and build cache
// outgrew RUNQUILL_DOCKER_STORE_MAX_GB. The asset cleanup removes stores nobody used for the retention.
const (
	dockerStorePath         = "/var/lib/docker"
	defaultDockerStores     = 2
	maxDockerStores         = 32
	defaultDockerStoreMaxGB = 20
	maxDockerStoreMaxGB     = 100_000
	// dockerStoreImageLabel marks runner images whose entrypoint tidies and limits a kept store.
	dockerStoreImageLabel = "io.runquill.docker-store"
)

var dockerStoreVolumeName = regexp.MustCompile(`^runquill-docker-[0-9]+-[0-9]+$`)

func dockerStoreVolume(repository int64, slot int) string {
	return "runquill-docker-" + strconv.FormatInt(repository, 10) + "-" + strconv.Itoa(slot)
}

func checkDockerStorePool(pool workerPool) error {
	switch {
	case pool.DockerStoreVolumes < 0 || pool.DockerStoreVolumes > maxDockerStores:
		return fmt.Errorf("docker_store_volumes must be between 0 and %d", maxDockerStores)
	case pool.DockerStoreMaxGB < 0 || pool.DockerStoreMaxGB > maxDockerStoreMaxGB:
		return fmt.Errorf("docker_store_max_gb must be between 0 and %d", maxDockerStoreMaxGB)
	case pool.DockerStore && pool.Privileged != nil && !*pool.Privileged:
		return errors.New("docker_store keeps the data root of Docker-in-Docker, which privileged: false turns off")
	}
	return nil
}

// dockerStores returns how many stores a repository may hold per host and their size limit; 0 stores is off.
func (p workerPool) dockerStores() (stores, maxGB int) {
	if !p.DockerStore {
		return 0, 0
	}
	return cmp.Or(p.DockerStoreVolumes, defaultDockerStores), cmp.Or(p.DockerStoreMaxGB, defaultDockerStoreMaxGB)
}

// dockerStoreEngineConflict refuses stores on Podman: its volume and mount listing differ, and it is untested.
// configurePools checks the manager's hosts; an outbound worker on Podman starts its runners without a store.
func (d docker) dockerStoreEngineConflict() error {
	if d.dockerStores == 0 {
		return nil
	}
	engine, err := d.containerEngine()
	if err != nil {
		return err
	}
	if engine.name != "docker" {
		return fmt.Errorf("docker_store needs Docker, but host %q uses %s", d.label(), engine.name)
	}
	return nil
}

// dockerStoreLocks serialises choosing a store and creating the runner that mounts it, per engine, so two
// starts in this process never pick the same free store.
var dockerStoreLocks sync.Map

func (d docker) lockDockerStores() func() {
	value, _ := dockerStoreLocks.LoadOrStore(d.label(), new(sync.Mutex))
	m := value.(*sync.Mutex)
	m.Lock()
	return sync.OnceFunc(m.Unlock)
}

// dockerStore returns the store a new runner of the repository leases, or "" to start it with an empty data root.
// The caller holds lockDockerStores until the runner container exists.
func (d docker) dockerStore(ctx context.Context, engine *containerEngine) (string, error) {
	repository, err := runnerCacheRepository(ctx)
	if err != nil {
		return "", errors.New("Docker store requires a repository ID")
	}
	if engine.name != "docker" {
		slog.Warn("Docker stores need Docker; starting the runner with an empty Docker store", "host", d.label(), "engine", engine.name)
		return "", nil
	}
	label, err := d.command(ctx, nil, "image", "inspect", d.image, "--format", `{{index .Config.Labels "`+dockerStoreImageLabel+`"}}`)
	if err != nil {
		return "", fmt.Errorf("inspect runner image for Docker store: %w", err)
	}
	if strings.TrimSpace(label) != "1" {
		// An older entrypoint would keep vfs layers in the store and never limit or tidy it.
		slog.Warn("runner image does not support Docker stores; starting the runner with an empty Docker store",
			"host", d.label(), "image", logImage(d.image))
		return "", nil
	}
	mounted, err := d.mountedVolumes(ctx)
	if err != nil {
		return "", fmt.Errorf("list mounted Docker stores: %w", err)
	}
	for slot := 1; slot <= d.dockerStores; slot++ {
		if name := dockerStoreVolume(repository, slot); !mounted[name] {
			return name, nil
		}
	}
	slog.Info("every Docker store of the repository is in use; starting the runner with an empty Docker store",
		"host", d.label(), "repository_id", repository, "stores", d.dockerStores)
	return "", nil
}

// mountedVolumes names the volumes mounted by any container on the engine, whatever its state.
func (d docker) mountedVolumes(ctx context.Context) (map[string]bool, error) {
	output, err := d.command(ctx, nil, "ps", "-a", "--no-trunc", "--format", "{{.Mounts}}")
	if err != nil {
		return nil, err
	}
	mounted := make(map[string]bool)
	for line := range strings.SplitSeq(output, "\n") {
		for name := range strings.SplitSeq(strings.TrimSpace(line), ",") {
			if name != "" {
				mounted[name] = true
			}
		}
	}
	return mounted, nil
}
