package app

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/yakisoba0728/Runquill/internal/route"
)

const (
	defaultWorkerPool     = route.DefaultPool
	maxPerRepositoryLimit = 10_000
	// defaultRunnerPidsLimit keeps a fork bomb in one job from using up the host's process IDs.
	defaultRunnerPidsLimit = 16384
	maxRunnerPidsLimit     = 1 << 22 // the kernel's highest pid_max
	maxRunnerSizes         = 16
)

// runnerSize is a named runner size of a pool, which a job selects with size__SIZE__ in its label. A zero
// field keeps the pool's own value, so a size changes only what it sets.
type runnerSize struct {
	CPUs      float64 `json:"cpus,omitempty"`
	MemoryMiB int64   `json:"memory_mib,omitempty"`
}

type workerPool struct {
	Hosts        []string `json:"hosts"`
	Repositories []string `json:"repositories"`
	CPUs         float64  `json:"cpus"`
	MemoryMiB    int64    `json:"memory_mib"`
	Image        string   `json:"image"`
	Privileged   *bool    `json:"privileged,omitempty"` // nil keeps the Docker-in-Docker default
	Cache        bool     `json:"cache,omitempty"`
	// CacheWrites is "all" or "default_branch"; empty means "all", or "default_branch" for public repositories.
	CacheWrites string `json:"cache_writes,omitempty"`
	// Runtime is the experimental OCI runtime passed to --runtime: empty keeps the engine's default, and
	// sysboxRuntime runs Docker-in-Docker without --privileged on Docker hosts with Sysbox installed.
	Runtime string `json:"runtime,omitempty"`
	// MaxPerRepository caps one repository's runners in this pool; 0 uses RUNQUILL_MAX_PER_REPOSITORY.
	MaxPerRepository int `json:"max_per_repository,omitempty"`
	// Images limits the runner image catalogue names jobs in this pool may select; nil allows all.
	Images []string `json:"images,omitempty"`
	// Warm keeps this many started runners per local or SSH host waiting for a job's JIT config.
	Warm int `json:"warm,omitempty"`
	// WarmMaxIdleMinutes replaces a warm runner no job took; 0 uses defaultWarmMaxIdle.
	WarmMaxIdleMinutes int `json:"warm_max_idle_minutes,omitempty"`
	// WarmSchedule sets another warm count during weekly windows in WarmTimezone; see warm_schedule.go.
	WarmSchedule []warmScheduleRule `json:"warm_schedule,omitempty"`
	// WarmTimezone is the IANA zone of WarmSchedule's times; empty means UTC.
	WarmTimezone string `json:"warm_timezone,omitempty"`
	// PidsLimit caps each runner's processes and threads; 0 uses defaultRunnerPidsLimit and -1 the engine's default.
	PidsLimit int64 `json:"pids_limit,omitempty"`
	// KeepFailedMinutes keeps the stopped runner of a failed job of a private repository this long; 0 removes it
	// at once. See kept_runners.go. The manager decides, so outbound workers need no new release.
	KeepFailedMinutes int `json:"keep_failed_minutes,omitempty"`
	// KeepFailedMax caps the failed runners kept on each host of the pool; 0 uses defaultKeepFailedMax.
	KeepFailedMax int `json:"keep_failed_max,omitempty"`
	// Sizes are the runner sizes jobs in this pool may select instead of CPUs and MemoryMiB. A runner of
	// any size takes one slot.
	Sizes map[string]runnerSize `json:"sizes,omitempty"`
	// Egress is experimental: when set, runners reach only its hosts and GitHub through an allowlist proxy.
	Egress *egressPolicy `json:"egress,omitempty"`
	// DockerStore keeps each repository's Docker-in-Docker data root in volumes on every host; see docker_store.go.
	DockerStore bool `json:"docker_store,omitempty"`
	// DockerStoreVolumes is how many stores one repository may hold on each host; 0 uses defaultDockerStores.
	DockerStoreVolumes int `json:"docker_store_volumes,omitempty"`
	// DockerStoreMaxGB empties a store whose images and build cache outgrow it; 0 uses defaultDockerStoreMaxGB.
	DockerStoreMaxGB int `json:"docker_store_max_gb,omitempty"`

	schedule *warmSchedule // WarmSchedule once configurePools has checked it
}

type workerPools map[string]workerPool

type invalidWarmPoolError struct{ error }

func (f *dockerFleet) configurePools(raw string) (workerPools, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	var pools workerPools
	if err := decoder.Decode(&pools); err != nil {
		return nil, fmt.Errorf("RUNQUILL_WORKER_POOLS: %w", err)
	}
	if len(pools) == 0 {
		return nil, errors.New("RUNQUILL_WORKER_POOLS must define at least one pool")
	}
	if err := decoder.Decode(new(any)); !errors.Is(err, io.EOF) {
		return nil, errors.New("RUNQUILL_WORKER_POOLS must contain exactly one JSON object")
	}

	poolByHost := make(map[string]string)
	for name, pool := range pools {
		if !route.ValidPoolName(name) || name != defaultWorkerPool && len(pool.Hosts) == 0 {
			return nil, fmt.Errorf("invalid worker pool %q: named pools require at least one Docker host", name)
		}
		if !validCPUs(pool.CPUs) {
			return nil, fmt.Errorf("worker pool %q: cpus must be zero or between 0.01 and 1000000", name)
		}
		if rounded := ceilCPU(pool.CPUs); rounded != pool.CPUs {
			// Docker refuses --cpus with too many decimal places. The panel takes at most two; a value
			// from RUNQUILL_WORKER_POOLS or an earlier version rounds up so the manager still starts and
			// each runner keeps its share.
			slog.Warn("rounding worker pool cpus up to two decimal places", "pool", name, "cpus", pool.CPUs, "rounded", rounded)
			pool.CPUs = rounded
			pools[name] = pool
		}
		for size, limits := range pool.Sizes {
			if rounded := ceilCPU(limits.CPUs); validCPUs(limits.CPUs) && rounded != limits.CPUs {
				slog.Warn("rounding runner size cpus up to two decimal places", "pool", name, "size", size, "cpus", limits.CPUs, "rounded", rounded)
				limits.CPUs = rounded
				pool.Sizes[size] = limits
			}
		}
		if !validMemoryMiB(pool.MemoryMiB) {
			return nil, fmt.Errorf("worker pool %q: memory_mib must be zero or at least 6 MiB, within a 64-bit byte count", name)
		}
		if err := checkRunnerSizes(name, pool.Sizes); err != nil {
			return nil, err
		}
		if !validPidsLimit(pool.PidsLimit) {
			return nil, fmt.Errorf("worker pool %q: pids_limit must be -1, 0 or between 1 and %d", name, maxRunnerPidsLimit)
		}
		if pool.MaxPerRepository < 0 || pool.MaxPerRepository > maxPerRepositoryLimit {
			return nil, fmt.Errorf("worker pool %q: max_per_repository must be between 0 and %d", name, maxPerRepositoryLimit)
		}
		if strings.HasPrefix(pool.Image, "-") || strings.ContainsAny(pool.Image, " \t\r\n") {
			return nil, fmt.Errorf("worker pool %q: image must be a Docker image reference", name)
		}
		if pool.CacheWrites != "" && pool.CacheWrites != cacheWritesAll && pool.CacheWrites != cacheWritesDefaultBranch {
			return nil, fmt.Errorf("worker pool %q: cache_writes must be %q or %q", name, cacheWritesAll, cacheWritesDefaultBranch)
		}
		if !validRuntime(pool.Runtime) {
			return nil, fmt.Errorf("worker pool %q: runtime must be %q or absent", name, sysboxRuntime)
		}
		if err := checkKeepFailed(pool.KeepFailedMinutes, pool.KeepFailedMax); err != nil {
			return nil, fmt.Errorf("worker pool %q: %w", name, err)
		}
		if err := checkDockerStorePool(pool); err != nil {
			return nil, fmt.Errorf("worker pool %q: %w", name, err)
		}
		if err := checkPoolImageNames(pool.Images); err != nil {
			return nil, fmt.Errorf("worker pool %q: %w", name, err)
		}
		if pool.Egress != nil {
			allow, err := normalizeEgressEntries(pool.Egress.Allow)
			if err != nil {
				return nil, fmt.Errorf("worker pool %q: %w", name, err)
			}
			pool.Egress = &egressPolicy{Allow: allow}
			pools[name] = pool
		}
		for i, nameInConfig := range pool.Repositories {
			owner, _, _ := strings.Cut(nameInConfig, "/")
			repo, valid := ownedRepositoryPath(nameInConfig, owner)
			if !valid {
				return nil, fmt.Errorf("worker pool %q: invalid repository %q", name, nameInConfig)
			}
			pool.Repositories[i] = repo
		}
		for _, host := range pool.Hosts {
			if _, err := f.host(host); err != nil {
				return nil, fmt.Errorf("worker pool %q: %w", name, err)
			}
			if existing, present := poolByHost[host]; present {
				return nil, fmt.Errorf("Docker host %q appears more than once in worker pools (%s, %s)", host, existing, name)
			}
			poolByHost[host] = name
		}
	}
	if _, ok := pools[defaultWorkerPool]; !ok {
		pools[defaultWorkerPool] = workerPool{}
	}
	egress, err := f.egressSettings(pools)
	if err != nil {
		return nil, err
	}
	for name, pool := range pools {
		schedule, err := compileWarmSchedule(pool)
		if err == nil {
			err = checkWarmPool(pool)
		}
		if err != nil {
			return nil, invalidWarmPoolError{fmt.Errorf("worker pool %q: %w", name, err)}
		}
		pool.schedule = schedule
		pools[name] = pool
	}
	for i := range f.hosts {
		host := &f.hosts[i]
		host.pool = poolByHost[host.label()]
		if host.pool == "" {
			host.pool = defaultWorkerPool
		}
		pool := pools[host.pool]
		host.cpus, host.memoryMiB, host.pidsLimit, host.sizes = pool.CPUs, pool.MemoryMiB, pool.PidsLimit, pool.Sizes
		host.unprivileged, host.cache, host.runtime = pool.Privileged != nil && !*pool.Privileged, pool.Cache, pool.Runtime
		if pool.Image != "" {
			host.image = pool.Image
		}
		host.dockerStores, host.dockerStoreMaxGB = pool.dockerStores()
		if err := host.runtimeEngineConflict(); err != nil && host.agentName() == "" {
			return nil, fmt.Errorf("worker pool %q: %w", host.pool, err)
		}
		if err := host.dockerStoreEngineConflict(); err != nil && host.agentName() == "" {
			return nil, fmt.Errorf("worker pool %q: %w", host.pool, err)
		}
		if pool.maxWarm() > 0 && host.agentName() != "" {
			return nil, invalidWarmPoolError{fmt.Errorf("worker pool %q: warm runners are not supported on outbound worker %s", host.pool, host.label())}
		}
		host.warm, host.warmSchedule, host.warmMaxIdle = pool.Warm, pool.schedule, warmMaxIdle(pool)
		host.keepFailed = keepFailedPolicyOf(pool.KeepFailedMinutes, pool.KeepFailedMax)
		host.egress = nil
		if pool.Egress != nil {
			host.egress = &egressConfig{allow: egressAllowlistFor(egress.endpoints, pool.Egress.Allow), image: egress.image}
		}
	}
	return pools, nil
}

// poolEgressSettings is what every egress pool shares: the GitHub instance and the proxy image.
type poolEgressSettings struct {
	endpoints githubEndpoints
	image     string
}

// egressSettings reads the deployment's egress settings when a pool needs them.
func (f *dockerFleet) egressSettings(pools workerPools) (poolEgressSettings, error) {
	if !slices.ContainsFunc(slices.Collect(maps.Values(pools)), func(pool workerPool) bool { return pool.Egress != nil }) {
		return poolEgressSettings{}, nil
	}
	endpoints, err := githubEndpointsFromEnv()
	if err != nil {
		return poolEgressSettings{}, err
	}
	image, err := egressProxyImage(os.Getenv)
	return poolEgressSettings{endpoints: endpoints, image: image}, err
}

func validPidsLimit(limit int64) bool {
	return limit >= -1 && limit <= maxRunnerPidsLimit
}

func validCPUs(cpus float64) bool {
	return cpus >= 0 && cpus <= 1_000_000 && (cpus == 0 || cpus >= 0.01)
}

func validMemoryMiB(memory int64) bool {
	return memory >= 0 && memory <= (1<<63-1)>>20 && (memory == 0 || memory >= 6)
}

// checkRunnerSizes validates a pool's sizes; an empty map is dropped on save, like an absent one.
func checkRunnerSizes(pool string, sizes map[string]runnerSize) error {
	if len(sizes) > maxRunnerSizes {
		return fmt.Errorf("worker pool %q may define at most %d runner sizes", pool, maxRunnerSizes)
	}
	for _, name := range slices.Sorted(maps.Keys(sizes)) {
		size := sizes[name]
		switch {
		case !route.ValidSizeName(name):
			return fmt.Errorf("worker pool %q: invalid runner size name %q (use 1 to 32 lowercase letters, digits or hyphens)", pool, name)
		case !validCPUs(size.CPUs):
			return fmt.Errorf("worker pool %q: runner size %q: cpus must be zero or between 0.01 and 1000000", pool, name)
		case !validMemoryMiB(size.MemoryMiB):
			return fmt.Errorf("worker pool %q: runner size %q: memory_mib must be zero or at least 6 MiB, within a 64-bit byte count", pool, name)
		case size.CPUs == 0 && size.MemoryMiB == 0:
			return fmt.Errorf("worker pool %q: runner size %q must set cpus or memory_mib", pool, name)
		}
	}
	return nil
}

// runnerLimits are the CPU and memory limits one runner gets: its pool's, or those of the size its job
// selects. Size is "" for the pool's own limits.
type runnerLimits struct {
	Size      string
	CPUs      float64
	MemoryMiB int64
}

// limits resolves a size of the pool; an unknown or empty size gives the pool's own limits.
func (p workerPool) limits(size string) runnerLimits {
	limits := runnerLimits{CPUs: p.CPUs, MemoryMiB: p.MemoryMiB}
	selected, ok := p.Sizes[size]
	if !ok {
		return limits
	}
	limits.Size = size
	if selected.CPUs != 0 {
		limits.CPUs = selected.CPUs
	}
	if selected.MemoryMiB != 0 {
		limits.MemoryMiB = selected.MemoryMiB
	}
	return limits
}

// jobLimits is the runner size and limits of a job whose pool forJob accepted. Without worker pools,
// such as on Kubernetes, a size selector is ignored like a pool selector.
func (p workerPools) jobLimits(j job, pool string) runnerLimits {
	if p == nil {
		return runnerLimits{}
	}
	size, _ := routeSize(j.route)
	return p[pool].limits(size)
}

// routeSize returns the size__SIZE__ selector of a stored route, or "" when it selects none. A malformed
// pool or OS selector hides it; forJob and the runner image selection report those.
func routeSize(label string) (string, error) {
	parts := strings.SplitN(label, "-", 4)
	if len(parts) != 4 {
		return "", nil
	}
	selected, err := route.Select(parts[3])
	if errors.Is(err, route.ErrInvalidSize) {
		return "", err
	}
	return selected.Size, nil
}

func (p workerPools) forJob(j job) (string, error) {
	if p == nil {
		return "", nil
	}
	name := defaultWorkerPool
	parts := strings.SplitN(j.route, "-", 4)
	if len(parts) == 4 {
		if requested, ok := strings.CutPrefix(parts[3], "pool__"); ok {
			selected, suffix, found := strings.Cut(requested, "__")
			if !found || suffix == "" || !route.ValidPoolName(selected) {
				return "", errors.New("invalid worker pool label suffix (use pool__POOL__JOB)")
			}
			name = selected
		}
	}
	pool, found := p[name]
	if !found {
		return name, fmt.Errorf("worker pool %q is not configured", name)
	}
	if !pool.allows(j.repository) {
		return name, fmt.Errorf("repository %s is not allowed to use worker pool %q", j.repository, name)
	}
	size, err := routeSize(j.route)
	if err != nil {
		return name, err
	}
	if _, found := pool.Sizes[size]; size != "" && !found {
		return name, fmt.Errorf("worker pool %q has no runner size %q", name, size)
	}
	return name, nil
}

const (
	cacheWritesAll           = "all"
	cacheWritesDefaultBranch = "default_branch"
)

// cacheWritesRestricted reports whether only default-branch runs of repo may write the pool's shared cache
// volumes and Docker stores. Public repositories default to it because anyone can trigger some of their workflows.
func (p workerPool) cacheWritesRestricted(repo repository) bool {
	return (p.Cache || p.DockerStore) && (p.CacheWrites == cacheWritesDefaultBranch || p.CacheWrites == "" && !repo.Private)
}

func (p workerPool) allows(repo string) bool {
	return p.Repositories == nil || slices.Contains(p.Repositories, repo)
}
