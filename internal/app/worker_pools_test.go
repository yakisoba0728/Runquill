package app

import (
	"archive/tar"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/yakisoba0728/Runquill/internal/route"
)

func TestWorkerPoolsValidatePolicyAndSetDockerResources(t *testing.T) {
	fleet, logPath := testDockerFleet(t)
	raw := fmt.Sprintf(`{"build":{"hosts":[%q],"repositories":["Owner/project"],"cpus":2.5,"memory_mib":4096,"pids_limit":512,"image":"registry.example/runquill:build","runtime":"sysbox-runc"}}`, fleetTestWorker)
	pools, err := fleet.configurePools(raw)
	if err != nil {
		t.Fatal(err)
	}
	snapshots, err := fleet.snapshot(t.Context())
	if err != nil || snapshots[0].Pool != "default" || snapshots[1].Pool != "build" {
		t.Fatalf("incorrect pool assignment: %+v, %v", snapshots, err)
	}
	selected := job{repository: "owner/project", route: "runquill-98-2-pool__build__test-0"}
	if pool, err := pools.forJob(selected); pool != "build" || err != nil {
		t.Fatalf("allowed repository was rejected: %q, %v", pool, err)
	}
	selected.repository = "owner/other"
	if pool, err := pools.forJob(selected); pool != "build" || err == nil {
		t.Fatalf("repository restriction was bypassed: %q, %v", pool, err)
	}
	if err := fleet.startOn(t.Context(), fleetTestWorker, "build-runner", "jit-config"); err != nil {
		t.Fatal(err)
	}
	if err := fleet.startOn(t.Context(), "local", "default-runner", "jit-config"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var buildFlags, defaultFlags bool
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.Contains(line, "create --name build-runner") {
			buildFlags = strings.Contains(line, "--cpus 2.5 --memory 4096m --memory-swap 4096m --pids-limit 512 ") && strings.HasSuffix(line, " registry.example/runquill:build") &&
				strings.Contains(line, "--runtime sysbox-runc ") && !strings.Contains(line, "--privileged")
		}
		if strings.Contains(line, "create --name default-runner") {
			defaultFlags = !strings.Contains(line, "--memory") && !strings.Contains(line, "--cpus") && strings.Contains(line, "--pids-limit 16384 ") &&
				!strings.Contains(line, "registry.example/runquill:build") && !strings.Contains(line, "--runtime") && strings.Contains(line, "--privileged")
		}
	}
	if !buildFlags || !defaultFlags {
		t.Fatalf("incorrect Docker flags in %s", data)
	}
	for _, input := range []string{
		`{"build": {"hosts":["unknown"]}}`,
		`{"build": {"hosts":["local"],"memory_mib":2}}`,
		`{"build": {"hosts":["local"],"cpus":-1}}`,
		`{"build": {"hosts":["local"],"pids_limit":-2}}`,
		`{"build": {"hosts":["local"],"pids_limit":4194305}}`,
		`{"build": {"hosts":["local"],"repositories":["../outside"]}}`,
		`{"build": {"hosts":["local"]},"other":{"hosts":["local"]}}`,
		`{"build": {"hosts":["local"],"privileged":"no"}}`,
		`{"build": {"hosts":["local"],"cache":"/cache"}}`,
		`{"build": {"hosts":["local"],"cache":true,"cache_writes":"main"}}`,
		`{"build": {"hosts":["local"],"cache":true,"cache_writes":"Default_Branch"}}`,
		// Only Sysbox is offered: another runtime would still need --privileged for Docker-in-Docker.
		`{"build": {"hosts":["local"],"runtime":"runsc"}}`,
		`{"build": {"hosts":["local"],"runtime":"Sysbox-runc"}}`,
		`{"build": {"hosts":["local"],"runtime":"--privileged"}}`,
		`{"build": {"hosts":["local"],"runtime":"/usr/bin/sysbox-runc"}}`,
		`{"build": {"hosts":["local"],"runtime":true}}`,
		raw + raw,
	} {
		if _, err := fleet.configurePools(input); err == nil {
			t.Errorf("accepted invalid worker pools: %s", input)
		}
	}
	for _, input := range []string{`{"build":{"hosts":["local"],"runtime":"sysbox-runc"}}`, `{"build":{"hosts":["local"],"runtime":""}}`} {
		if _, err := fleet.configurePools(input); err != nil {
			t.Errorf("rejected runtime in %s: %v", input, err)
		}
	}
	for _, writes := range []string{"all", "default_branch"} {
		if _, err := fleet.configurePools(`{"build":{"hosts":["local"],"cache":true,"cache_writes":"` + writes + `"}}`); err != nil {
			t.Errorf("rejected cache_writes %q: %v", writes, err)
		}
	}
}

func TestWorkerPoolRunnerSizes(t *testing.T) {
	fleet, logPath := testDockerFleet(t)
	raw := fmt.Sprintf(`{"build":{"hosts":[%q],"cpus":2,"memory_mib":4096,"sizes":{"large":{"cpus":8,"memory_mib":16384},"wide":{"cpus":4.001},"lean":{"memory_mib":1024}}}}`, fleetTestWorker)
	pools, err := fleet.configurePools(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got := pools["build"].Sizes["wide"].CPUs; got != 4.01 {
		t.Fatalf("size cpus not rounded up to two decimal places: %v", got)
	}
	for label, want := range map[string]string{
		"runquill-1-1-pool__build__test":                        "build ",
		"runquill-1-1-pool__build__size__large__test":           "build large",
		"runquill-1-1-pool__build__os__debian12__size__lean__x": "build lean",
		"runquill-1-1-pool__build__size__huge__test":            `build error: worker pool "build" has no runner size "huge"`,
		"runquill-1-1-pool__build__size__Large__test":           "build error: " + route.ErrInvalidSize.Error(),
		"runquill-1-1-size__large__test":                        `default error: worker pool "default" has no runner size "large"`,
		// Out of order, the size is part of the job name.
		"runquill-1-1-size__large__pool__build__test":     `default error: worker pool "default" has no runner size "large"`,
		"runquill-1-1-pool__build__size__large__os__x__y": "build large",
	} {
		j := job{repository: "owner/project", route: label}
		pool, err := pools.forJob(j)
		got := pool + " " + pools.jobLimits(j, pool).Size
		if err != nil {
			got = pool + " error: " + err.Error()
		}
		if got != want {
			t.Errorf("%s: got %q, want %q", label, got, want)
		}
	}
	for size, want := range map[string]runnerLimits{
		"":      {CPUs: 2, MemoryMiB: 4096},
		"large": {Size: "large", CPUs: 8, MemoryMiB: 16384},
		"wide":  {Size: "wide", CPUs: 4.01, MemoryMiB: 4096},
		"lean":  {Size: "lean", CPUs: 2, MemoryMiB: 1024},
		"huge":  {CPUs: 2, MemoryMiB: 4096},
	} {
		if got := pools["build"].limits(size); got != want {
			t.Errorf("limits(%q) = %+v, want %+v", size, got, want)
		}
	}
	// Without worker pools, a size selector is ignored like a pool selector.
	if pool, err := workerPools(nil).forJob(job{route: "runquill-1-1-size__large__test"}); pool != "" || err != nil {
		t.Fatalf("no pools: %q, %v", pool, err)
	}
	if limits := workerPools(nil).jobLimits(job{route: "runquill-1-1-size__large__test"}, ""); limits != (runnerLimits{}) {
		t.Fatalf("no pools: %+v", limits)
	}

	ctx := withRunnerLimits(t.Context(), pools["build"].limits("large"))
	if err := fleet.startOn(ctx, fleetTestWorker, "large-runner", "jit-config"); err != nil {
		t.Fatal(err)
	}
	if err := fleet.startOn(withRunnerLimits(t.Context(), pools["build"].limits("")), fleetTestWorker, "plain-runner", "jit-config"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	var large, plain bool
	for line := range strings.SplitSeq(string(data), "\n") {
		if strings.Contains(line, "create --name large-runner") {
			large = strings.Contains(line, "--label io.runquill.size=large --label io.runquill.cpus=8 --label io.runquill.memory_mib=16384 --cpus 8 --memory 16384m --memory-swap 16384m ")
		}
		if strings.Contains(line, "create --name plain-runner") {
			plain = !strings.Contains(line, "io.runquill.size") && strings.Contains(line, "--cpus 2 --memory 4096m ")
		}
	}
	if !large || !plain {
		t.Fatalf("incorrect Docker flags for runner sizes in %s", data)
	}

	for _, input := range []string{
		`{"build":{"hosts":["local"],"sizes":{"Large":{"cpus":4}}}}`,
		`{"build":{"hosts":["local"],"sizes":{"x_l":{"cpus":4}}}}`,
		`{"build":{"hosts":["local"],"sizes":{"large":{}}}}`,
		`{"build":{"hosts":["local"],"sizes":{"large":{"cpus":-1}}}}`,
		`{"build":{"hosts":["local"],"sizes":{"large":{"cpus":0.001}}}}`,
		`{"build":{"hosts":["local"],"sizes":{"large":{"memory_mib":5}}}}`,
		`{"build":{"hosts":["local"],"sizes":{"large":{"cpus":4,"pids_limit":10}}}}`,
		`{"build":{"hosts":["local"],"sizes":{"large":4}}}`,
		`{"build":{"hosts":["local"],"sizes":{` + sizesJSON(17) + `}}}`,
	} {
		if _, err := fleet.configurePools(input); err == nil {
			t.Errorf("accepted invalid runner sizes: %s", input)
		}
	}
	if _, err := fleet.configurePools(`{"build":{"hosts":["local"],"sizes":{` + sizesJSON(16) + `}}}`); err != nil {
		t.Errorf("rejected 16 runner sizes: %v", err)
	}
}

func sizesJSON(n int) string {
	var sizes []string
	for i := range n {
		sizes = append(sizes, fmt.Sprintf(`"s%d":{"cpus":1}`, i))
	}
	return strings.Join(sizes, ",")
}

func TestWorkerPoolsSetPrivilegeAndRepositoryCache(t *testing.T) {
	// Pool copies of a host keep the manager's mirror, and only privileged runners receive it.
	t.Setenv("RUNQUILL_REGISTRY_MIRROR", "http://10.0.0.5:5000/")
	fleet, logPath := testDockerFleet(t)
	raw := fmt.Sprintf(`{"build":{"hosts":[%q],"privileged":false,"cache":true},"default":{"privileged":true}}`, fleetTestWorker)
	if _, err := fleet.configurePools(raw); err != nil {
		t.Fatal(err)
	}
	if err := fleet.startOn(t.Context(), fleetTestWorker, "uncached", "jit-config"); err == nil {
		t.Fatal("cache-enabled pool started a runner without a repository")
	}
	archive := func() map[string]*tar.Header {
		t.Helper()
		file, err := os.Open(logPath + ".tar")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		entries := make(map[string]*tar.Header)
		for reader := tar.NewReader(file); ; {
			header, err := reader.Next()
			if err == io.EOF {
				return entries
			}
			if err != nil {
				t.Fatal(err)
			}
			entries[header.Name] = header
		}
	}
	for _, repo := range []int64{7, 8} {
		if err := fleet.startOn(withRunnerRepository(t.Context(), repo), fleetTestWorker, fmt.Sprint("cached-", repo), "jit-config"); err != nil {
			t.Fatal(err)
		}
	}
	entries := archive()
	if jit, dir, cache, tools := entries["run/runquill/jit"], entries["run/runquill/"], entries["home/runner/.cache/"], entries["home/runner/.cache/tools/"]; jit == nil || jit.Uid != 1001 ||
		dir == nil || dir.Uid != 1001 || cache == nil || cache.Uid != 1001 || tools == nil || tools.Uid != 1001 || len(entries) != 4 {
		t.Fatalf("unprivileged runner archive: %+v", entries)
	}
	if err := fleet.startOn(withRunnerRepository(t.Context(), 7), "local", "default-runner", "jit-config"); err != nil {
		t.Fatal(err)
	}
	if entries := archive(); len(entries) != 1 || entries["run/runquill-jit"] == nil || entries["run/runquill-jit"].Uid != 0 {
		t.Fatalf("privileged runner archive: %+v", entries)
	}
	if _, err := fleet.configurePools(`{"default":{"cache":true}}`); err != nil {
		t.Fatal(err)
	}
	if err := fleet.startOn(withRunnerRepository(t.Context(), 7), "local", "privileged-cached", "jit-config"); err != nil {
		t.Fatal(err)
	}
	if entries := archive(); len(entries) != 3 || entries["run/runquill-jit"] == nil || entries["run/runquill-jit"].Uid != 0 ||
		entries["home/runner/.cache/"] == nil || entries["home/runner/.cache/"].Uid != 1001 ||
		entries["home/runner/.cache/tools/"] == nil || entries["home/runner/.cache/tools/"].Uid != 1001 {
		t.Fatalf("privileged cached runner archive: %+v", entries)
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(data), runnerCacheImageFormat); count != 3 {
		t.Fatalf("expected one image identity lookup per cached launch, got %d:\n%s", count, data)
	}
	var cached7, cached8, privileged, privilegedCached bool
	for line := range strings.SplitSeq(string(data), "\n") {
		unprivileged := !strings.Contains(line, "--privileged") && !strings.Contains(line, "RUNQUILL_REGISTRY_MIRROR") &&
			strings.Contains(line, "--user 1001:1001 --security-opt no-new-privileges --cap-drop ALL --env RUNQUILL_RUNNER_MODE=plain --env RUNQUILL_JIT_FILE=/run/runquill/jit")
		mounted := func(repository int) bool {
			return strings.Contains(line, fmt.Sprintf("--mount type=volume,src=runquill-cache-%d,dst=/home/runner/.cache,volume-label=io.runquill.cache=1", repository)) &&
				strings.Contains(line, fmt.Sprintf("--mount type=volume,src=runquill-cache-%d-tools-", repository)) &&
				strings.Contains(line, "--env GOMODCACHE=/home/runner/.cache/go-mod ") &&
				strings.Contains(line, ",dst=/home/runner/.cache/tools,volume-label=io.runquill.cache=1,volume-nocopy --env RUNNER_TOOL_CACHE=/home/runner/.cache/tools "+cacheFixtureImageID)
		}
		switch {
		case strings.Contains(line, "create --name cached-7"):
			cached7 = unprivileged && mounted(7)
		case strings.Contains(line, "create --name cached-8"):
			cached8 = unprivileged && mounted(8) && !strings.Contains(line, "runquill-cache-7")
		case strings.Contains(line, "create --name default-runner"):
			privileged = strings.Contains(line, "--privileged --env RUNQUILL_REGISTRY_MIRROR=http://10.0.0.5:5000 --pids-limit 16384 runner:local") && !strings.Contains(line, "--mount") && !strings.Contains(line, "--user") &&
				!strings.Contains(line, "RUNNER_TOOL_CACHE") && !strings.Contains(line, "GOMODCACHE")
		case strings.Contains(line, "create --name privileged-cached"):
			privilegedCached = strings.Contains(line, "--privileged --env RUNQUILL_REGISTRY_MIRROR=http://10.0.0.5:5000 --pids-limit 16384 --env npm_config_cache=") && mounted(7) && !strings.Contains(line, "--user")
		case strings.Contains(line, "create --name uncached"):
			t.Errorf("created a runner without its cache scope: %s", line)
		}
	}
	if !cached7 || !cached8 || !privileged || !privilegedCached {
		t.Fatalf("incorrect Docker runtime options in %s", data)
	}
}

func TestPoolSchedulerDoesNotSpillOrBlockOtherPools(t *testing.T) {
	const worker = "ssh://builder@worker"
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var labels []string
	var labelsMu sync.Mutex
	var renamed atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/app/installations/1/access_tokens":
			fmt.Fprint(w, `{"token":"fixture"}`)
		case r.URL.Path == "/repos/owner/repo":
			name := "owner/repo"
			if renamed.Load() {
				name = "owner/renamed"
			}
			fmt.Fprintf(w, `{"id":2,"full_name":%q,"private":true,"owner":{"login":"owner"}}`, name)
		case strings.HasPrefix(r.URL.Path, "/repos/owner/repo/actions/jobs/"):
			fmt.Fprint(w, `{"status":"queued"}`)
		case r.URL.Path == "/repos/owner/repo/actions/runners/generate-jitconfig":
			var request struct{ Labels []string }
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				t.Error(err)
			}
			if len(request.Labels) != 1 {
				t.Errorf("expected a single route label, got %+v", request.Labels)
			}
			labelsMu.Lock()
			labels = append(labels, request.Labels...)
			labelsMu.Unlock()
			fmt.Fprint(w, `{"runner":{"id":52},"encoded_jit_config":"test-config"}`)
		default:
			t.Errorf("unexpected GitHub call: %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	q, err := openQueue(filepath.Join(t.TempDir(), "queue.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	ctx, now := t.Context(), time.Now()
	runtime := &testRuntime{hosts: []dockerHostSnapshot{
		{Name: "local", Pool: "default", Containers: make(map[string]string)},
		{Name: worker, Pool: "build", Containers: map[string]string{"occupying-build-worker": "running"}},
	}}
	scoped := &cacheScopeRuntime{testRuntime: runtime}
	s := &scheduler{queue: q, github: &github{client: server.Client(), base: server.URL, key: key, appID: "1", owner: "owner"},
		runtime: scoped, limit: 2, hostLimits: map[string]int{worker: 1},
		pools: workerPools{defaultWorkerPool: {}, "build": {Repositories: []string{"owner/repo"}}},
	}
	for _, j := range []job{
		{id: 1, installationID: 1, repositoryID: 2, repository: "owner/repo", route: "runquill-17-1-pool__build__first"},
		{id: 2, installationID: 1, repositoryID: 9, repository: "owner/other", route: "runquill-18-1-pool__build__denied"},
		{id: 3, installationID: 1, repositoryID: 2, repository: "owner/repo", route: "runquill-17-1-local"},
	} {
		if _, err := q.record(ctx, j, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.tick(ctx, now); err != nil {
		t.Fatal(err)
	}
	leases, err := q.jobs(ctx, "WHERE runner_name IS NOT NULL ORDER BY sequence")
	if err != nil || len(leases) != 1 || leases[0].id != 3 || leases[0].runnerHost != "local" {
		t.Fatalf("busy pool blocked or spilled into another pool: %+v, %v", leases, err)
	}
	var reason string
	if err := q.QueryRowContext(ctx, "SELECT retry_reason FROM jobs WHERE job_id = 2").Scan(&reason); err != nil ||
		!strings.Contains(reason, "is not allowed to use worker pool") {
		t.Fatalf("missing repository pool denial: %q, %v", reason, err)
	}
	clear(runtime.hosts[1].Containers)
	renamed.Store(true)
	if err := s.tick(ctx, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := q.QueryRowContext(ctx, "SELECT retry_reason FROM jobs WHERE job_id = 1").Scan(&reason); err != nil ||
		!strings.Contains(reason, "owner/renamed") || !strings.Contains(reason, "is not allowed") {
		t.Fatalf("renamed repository escaped pool restrictions: %q, %v", reason, err)
	}
	renamed.Store(false)
	if err := s.tick(ctx, now.Add(retryDelay+time.Second)); err != nil {
		t.Fatal(err)
	}
	labelsMu.Lock()
	defer labelsMu.Unlock()
	leases, err = q.jobs(ctx, "WHERE runner_name IS NOT NULL ORDER BY sequence")
	if err != nil || len(leases) != 2 || leases[0].id != 1 || leases[0].runnerHost != worker ||
		!slices.Equal(labels, []string{"runquill-17-1-local", "runquill-17-1-pool__build__first"}) {
		t.Fatalf("wrong worker pool or modified unique labels: %+v %v %v", leases, labels, err)
	}
	if !slices.Equal(scoped.volumes, []string{"runquill-cache-2", "runquill-cache-2"}) {
		t.Fatalf("runner starts were not scoped to their repository: %v", scoped.volumes)
	}
}

type cacheScopeRuntime struct {
	*testRuntime
	volumes []string
}

func (r *cacheScopeRuntime) startOn(ctx context.Context, host, name, jit string) error {
	volume, err := runnerCacheVolume(ctx)
	if err != nil {
		return err
	}
	r.volumes = append(r.volumes, volume)
	return r.testRuntime.startOn(ctx, host, name, jit)
}

// sizeRuntime records the runner limits each start asks for.
type sizeRuntime struct {
	*testRuntime
	limits map[string]runnerLimits
}

func (r *sizeRuntime) startOn(ctx context.Context, host, name, jit string) error {
	limits, _ := runnerLimitsFrom(ctx)
	r.limits[name] = limits
	return r.testRuntime.startOn(ctx, host, name, jit)
}

// A job that selects a runner size takes one slot of its pool and starts with the size's limits; one that
// names a size its pool lacks waits with the reason.
func TestSchedulerStartsRunnersOfTheirSize(t *testing.T) {
	q := testQueue(t)
	now := time.Now()
	recordRepositoryJob(t, q, 1, "owner/a", "runquill-1-1-size__large__big", now)
	recordRepositoryJob(t, q, 2, "owner/a", "runquill-1-1-plain", now)
	recordRepositoryJob(t, q, 3, "owner/a", "runquill-1-1-size__huge__other", now)
	var requests atomic.Int64
	runtime := &sizeRuntime{testRuntime: &testRuntime{hosts: []dockerHostSnapshot{{Name: "local", Pool: defaultWorkerPool, Containers: map[string]string{}}}},
		limits: make(map[string]runnerLimits)}
	pools := workerPools{defaultWorkerPool: {CPUs: 2, MemoryMiB: 4096, Sizes: map[string]runnerSize{"large": {CPUs: 8}}}}
	s := &scheduler{queue: q, github: imageGateGitHub(t, &requests), runtime: runtime, limit: 4, pools: pools}
	if err := s.tick(t.Context(), now); err != nil {
		t.Fatal(err)
	}
	got := map[int64]string{}
	for _, id := range []int64{1, 2, 3} {
		j := readJob(t, q, id)
		got[id] = fmt.Sprintf("%+v %s", runtime.limits[j.runnerName], j.retryReason)
	}
	want := map[int64]string{
		1: "{Size:large CPUs:8 MemoryMiB:4096} ",
		2: "{Size: CPUs:0 MemoryMiB:0} ",
		3: `{Size: CPUs:0 MemoryMiB:0} select worker pool: worker pool "default" has no runner size "huge"`,
	}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("starts %v\nwant %v", got, want)
	}
	if len(runtime.started) != 2 {
		t.Fatalf("started %d runners, want 2", len(runtime.started))
	}
}
