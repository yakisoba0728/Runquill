package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// storeTestDocker fakes the engine for Docker store leases: "ps" lists the mounts of the containers that
// "create" made, so a store stays busy until the test removes its line, as "rm" would.
func storeTestDocker(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("STORE_TEST_DIR", dir)
	t.Setenv("STORE_TEST_LABEL", "1")
	if err := os.WriteFile(filepath.Join(dir, "mounts"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(`#!/bin/sh
set -eu
cd "$STORE_TEST_DIR"
printf '%s\n' "$*" >> commands
case "$1" in
  image)
    case "$*" in
      *io.runquill.docker-store*) printf '%s\n' "$STORE_TEST_LABEL" ;;
      *) printf '%s\n' '`+cacheFixtureImageID+`|linux|amd64' ;;
    esac ;;
  info) echo worker-engine ;;
  ps) case "$*" in *Mounts*) cat mounts ;; esac ;;
  create)
    mounts=
    for arg in "$@"; do
      case "$arg" in type=volume,src=*) src=${arg#type=volume,src=}; mounts="$mounts${mounts:+,}${src%%,*}" ;; esac
    done
    printf '%s\n' "$mounts" >> mounts ;;
  cp) cat >/dev/null ;;
  start|rm|volume) ;;
  *) exit 3 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	// Podman runs the same fake, for an outbound worker whose engine cannot keep a store.
	if err := os.Symlink(filepath.Join(dir, "docker"), filepath.Join(dir, "podman")); err != nil {
		t.Fatal(err)
	}
	return dir
}

func storeTestHost() docker {
	return docker{image: "runner:local", engine: containerEngines["docker"], dockerStores: 2, dockerStoreMaxGB: 20,
		security: &engineSecurity{info: &engineInfo{Engine: "docker"}}}
}

func storeTestCreates(t *testing.T, dir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "commands"))
	if err != nil {
		t.Fatal(err)
	}
	var creates []string
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		if !strings.HasPrefix(line, "create ") {
			continue
		}
		store := "-"
		for field := range strings.FieldsSeq(line) {
			if rest, ok := strings.CutPrefix(field, "type=volume,src=runquill-docker-"); ok {
				store = "runquill-docker-" + strings.Split(rest, ",")[0]
			}
		}
		creates = append(creates, store)
	}
	return creates
}

func TestDockerStoreLeasesOneStorePerRunner(t *testing.T) {
	dir := storeTestDocker(t)
	host := storeTestHost()
	ctx := withRunnerRepository(t.Context(), 7)
	for i := range 3 {
		if err := host.start(ctx, fmt.Sprintf("runquill-%d-0123456789ab", i+1), "jit"); err != nil {
			t.Fatal(err)
		}
	}
	// Every store is busy, so the third runner starts with an empty data root.
	if got := storeTestCreates(t, dir); !slices.Equal(got, []string{"runquill-docker-7-1", "runquill-docker-7-2", "-"}) {
		t.Fatalf("stores %v", got)
	}
	// Removing the first runner frees its store; another repository has stores of its own.
	if err := os.WriteFile(filepath.Join(dir, "mounts"), []byte("runquill-docker-7-2\n/var/run/docker.sock,runquill-cache-7\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := host.start(ctx, "runquill-4-0123456789ab", "jit"); err != nil {
		t.Fatal(err)
	}
	if err := host.start(withRunnerRepository(t.Context(), 8), "runquill-5-0123456789ab", "jit"); err != nil {
		t.Fatal(err)
	}
	if got := storeTestCreates(t, dir)[3:]; !slices.Equal(got, []string{"runquill-docker-7-1", "runquill-docker-8-1"}) {
		t.Fatalf("stores after removal %v", got)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "commands"))
	if !strings.Contains(string(data), "--env RUNQUILL_DOCKER_STORE=1 --env RUNQUILL_DOCKER_STORE_MAX_GB=20") {
		t.Fatalf("store runner did not get the entrypoint settings:\n%s", data)
	}
}

func TestDockerStoreConcurrentStartsNeverShareAStore(t *testing.T) {
	dir := storeTestDocker(t)
	host := storeTestHost()
	host.dockerStores = 4
	ctx := withRunnerRepository(t.Context(), 7)
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := range 6 {
		wg.Go(func() { errs <- host.start(ctx, fmt.Sprintf("runquill-%d-0123456789ab", i+1), "jit") })
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	got := storeTestCreates(t, dir)
	slices.Sort(got)
	if !slices.Equal(got, []string{"-", "-", "runquill-docker-7-1", "runquill-docker-7-2", "runquill-docker-7-3", "runquill-docker-7-4"}) {
		t.Fatalf("concurrent stores %v", got)
	}
}

func TestDockerStoreSkippedWhereItCannotBeUsed(t *testing.T) {
	for _, test := range []struct {
		name  string
		ctx   func(context.Context) context.Context
		host  func(docker) docker
		label string
	}{
		// cache_writes: a run that may not write the shared cache must not read or write the store either.
		{"scratch cache", withScratchCache, func(d docker) docker { return d }, "1"},
		{"scratch cache with a shared cache pool", withScratchCache, func(d docker) docker { d.cache = true; return d }, "1"},
		{"plain runner", func(ctx context.Context) context.Context { return ctx }, func(d docker) docker { d.unprivileged = true; return d }, "1"},
		{"rootless engine", func(ctx context.Context) context.Context { return ctx },
			func(d docker) docker {
				d.security = &engineSecurity{info: &engineInfo{Engine: "docker", Rootless: true}}
				return d
			}, "1"},
		{"store off", func(ctx context.Context) context.Context { return ctx }, func(d docker) docker { d.dockerStores = 0; return d }, "1"},
		{"image without support", func(ctx context.Context) context.Context { return ctx }, func(d docker) docker { return d }, ""},
		{"Podman agent", func(ctx context.Context) context.Context { return ctx }, func(d docker) docker { d.engine = containerEngines["podman"]; return d }, "1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := storeTestDocker(t)
			t.Setenv("STORE_TEST_LABEL", test.label)
			host := test.host(storeTestHost())
			if err := host.start(test.ctx(withRunnerRepository(t.Context(), 7)), "runquill-1-0123456789ab", "jit"); err != nil {
				t.Fatal(err)
			}
			data, _ := os.ReadFile(filepath.Join(dir, "commands"))
			if strings.Contains(string(data), "runquill-docker-") || strings.Contains(string(data), "RUNQUILL_DOCKER_STORE") {
				t.Fatalf("runner got a Docker store:\n%s", data)
			}
		})
	}
}

func TestDockerStoreNeedsARepositoryAndAWorkingEngine(t *testing.T) {
	dir := storeTestDocker(t)
	host := storeTestHost()
	if err := host.start(t.Context(), "runquill-1-0123456789ab", "jit"); err == nil || !strings.Contains(err.Error(), "repository ID") {
		t.Fatalf("start without a repository: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte("#!/bin/sh\ncase \"$1\" in image) echo 1 ;; *) echo down >&2; exit 1 ;; esac\n"), 0700); err != nil {
		t.Fatal(err)
	}
	// Without the list of mounted stores no store is provably free, so the launch fails and retries.
	if err := host.start(withRunnerRepository(t.Context(), 7), "runquill-1-0123456789ab", "jit"); err == nil || !strings.Contains(err.Error(), "list mounted Docker stores") {
		t.Fatalf("start with an unreachable engine: %v", err)
	}
}

func TestDockerStorePoolSettings(t *testing.T) {
	fleet, _ := testDockerFleet(t)
	pools, err := fleet.configurePools(`{"default":{"docker_store":true},"build":{"hosts":["` + fleetTestWorker + `"],"docker_store":true,"docker_store_volumes":4,"docker_store_max_gb":80,"runtime":"sysbox-runc"}}`)
	if err != nil {
		t.Fatal(err)
	}
	local, _ := fleet.host("local")
	worker, _ := fleet.host(fleetTestWorker)
	if local.dockerStores != defaultDockerStores || local.dockerStoreMaxGB != defaultDockerStoreMaxGB || worker.dockerStores != 4 || worker.dockerStoreMaxGB != 80 {
		t.Fatalf("hosts %+v %+v", local, worker)
	}
	if !pools["default"].cacheWritesRestricted(repository{Private: false}) || pools["default"].cacheWritesRestricted(repository{Private: true}) {
		t.Fatal("a Docker store must follow the cache_writes defaults")
	}
	if restricted := (workerPool{DockerStore: true, CacheWrites: cacheWritesDefaultBranch}).cacheWritesRestricted(repository{Private: true}); !restricted {
		t.Fatal("cache_writes default_branch must restrict a Docker store")
	}
	for raw, want := range map[string]string{
		`{"default":{"docker_store":true,"privileged":false}}`:                                       "privileged: false",
		`{"default":{"docker_store_volumes":33}}`:                                                    "docker_store_volumes must be between 0 and 32",
		`{"default":{"docker_store_volumes":-1}}`:                                                    "docker_store_volumes must be between 0 and 32",
		`{"default":{"docker_store_max_gb":100001}}`:                                                 "docker_store_max_gb must be between 0 and 100000",
		`{"default":{"docker_store":true,"warm":1}}`:                                                 "warm cannot be combined with docker_store",
		`{"default":{"docker_store":"yes"}}`:                                                         "cannot unmarshal",
		`{"default":{"docker_store":true,"docker_stores":3}}`:                                        "unknown field",
		`{"default":{"docker_store":true,"warm_schedule":[{"from":"09:00","to":"18:00","warm":2}]}}`: "warm cannot be combined with docker_store",
	} {
		fleet, _ := testDockerFleet(t)
		if _, err := fleet.configurePools(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
	// Turning the store off keeps its numbers, as the panel's pool editor saves them.
	if _, err := fleet.configurePools(`{"default":{"docker_store_volumes":4,"docker_store_max_gb":80}}`); err != nil {
		t.Fatal(err)
	}
	if local, _ := fleet.host("local"); local.dockerStores != 0 {
		t.Fatalf("store off: %+v", local)
	}
	t.Setenv("RUNQUILL_CONTAINER_ENGINE", "podman")
	podman, err := newDockerFleet("runner:local", "local")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := podman.configurePools(`{"default":{"docker_store":true}}`); err == nil || !strings.Contains(err.Error(), `docker_store needs Docker, but host "local" uses podman`) {
		t.Fatalf("Podman store: %v", err)
	}
}

func TestDockerStoreTaskForOutboundWorker(t *testing.T) {
	fleet, _ := workerTestFleet(t)
	pools, err := fleet.configurePools(`{"build":{"hosts":["` + testWorkerHost + `"],"docker_store":true,"docker_store_volumes":3,"cache":true}}`)
	if err != nil || pools == nil {
		t.Fatal(err)
	}
	host, _ := fleet.host(testWorkerHost)
	if host.dockerStores != 3 {
		t.Fatalf("worker host %+v", host)
	}
	valid := workerTask{ID: rand.Text(), Operation: "start", Name: testWorkerJob, Image: testWorkerImage, JIT: "x", Expires: time.Now(),
		CacheRepository: 42, DockerStoreRepository: 42, DockerStores: 3, DockerStoreMaxGB: 20}
	if !validWorkerTask(valid) {
		t.Fatal("rejected a Docker store task")
	}
	for _, change := range []func(*workerTask){
		func(task *workerTask) { task.DockerStoreRepository = 0 },
		func(task *workerTask) { task.DockerStoreRepository = 43 },
		func(task *workerTask) { task.DockerStores = 0 },
		func(task *workerTask) { task.DockerStores = maxDockerStores + 1 },
		func(task *workerTask) { task.DockerStoreMaxGB = 0 },
		func(task *workerTask) { task.DockerStoreMaxGB = maxDockerStoreMaxGB + 1 },
		func(task *workerTask) { task.Unprivileged = true },
		func(task *workerTask) { task.ScratchCache = true },
		func(task *workerTask) {
			task.Operation, task.Image, task.JIT, task.CacheRepository = "remove", "", "", 0
		},
	} {
		task := valid
		change(&task)
		if validWorkerTask(task) {
			t.Errorf("accepted invalid Docker store task %+v", task)
		}
	}
	// An agent older than Docker stores rejects the task instead of starting without its store.
	var legacy struct {
		ID              string    `json:"id"`
		Operation       string    `json:"operation"`
		Name            string    `json:"name"`
		Image           string    `json:"image"`
		JIT             string    `json:"jit"`
		CacheRepository int64     `json:"cache_repository_id"`
		ScratchCache    bool      `json:"scratch_cache"`
		Expires         time.Time `json:"expires_at"`
	}
	data, err := json.Marshal(valid)
	if err != nil {
		t.Fatal(err)
	}
	if err := decodeWorkerJSON(bytes.NewReader(data), &legacy); err == nil || !strings.Contains(err.Error(), "unknown field") {
		t.Fatalf("legacy agent accepted a Docker store task: %v", err)
	}
	// A run that may not write the shared cache gets no store fields, so an older agent still starts it.
	valid.DockerStoreRepository, valid.DockerStores, valid.DockerStoreMaxGB, valid.ScratchCache = 0, 0, 0, true
	if data, err = json.Marshal(valid); err != nil {
		t.Fatal(err)
	}
	if err := decodeWorkerJSON(bytes.NewReader(data), &legacy); err != nil {
		t.Fatalf("legacy agent rejected a scratch task: %v", err)
	}
}

func TestWorkerStartsDockerStoreRunner(t *testing.T) {
	dir := storeTestDocker(t)
	task := workerTask{ID: rand.Text(), Operation: "start", Name: testWorkerJob, Image: testWorkerImage, JIT: "test-jit",
		DockerStoreRepository: 42, DockerStores: 2, DockerStoreMaxGB: 30, Expires: time.Now().Add(15 * time.Second)}
	if err := os.WriteFile(filepath.Join(dir, "mounts"), []byte("runquill-docker-42-1\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if !validWorkerTask(task) {
		t.Fatal("rejected a Docker store task")
	}
	c := &workerClient{engine: "worker-engine", target: docker{image: testWorkerImage, worker: testWorkerName,
		engine: containerEngines["docker"], security: &engineSecurity{info: &engineInfo{Engine: "docker"}}}}
	if err := c.apply(t.Context(), task, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := storeTestCreates(t, dir); !slices.Equal(got, []string{"runquill-docker-42-2"}) {
		t.Fatalf("worker stores %v", got)
	}
	data, _ := os.ReadFile(filepath.Join(dir, "commands"))
	if !strings.Contains(string(data), "RUNQUILL_DOCKER_STORE_MAX_GB=30") || strings.Contains(string(data), "runquill-cache-42") {
		t.Fatalf("worker store runner:\n%s", data)
	}
}

// TestDockerStoreRunner runs two jobs of one repository in turn on real Docker-in-Docker runners and checks
// that the second sees the image the first built, and that a tidy store drops the first job's containers.
func TestDockerStoreRunner(t *testing.T) {
	image := os.Getenv("RUNQUILL_TEST_DOCKER_IMAGE")
	if image == "" {
		t.Skip("set RUNQUILL_TEST_DOCKER_IMAGE to a locally built runner image")
	}
	entrypoint, err := os.ReadFile("../../runner/entrypoint.sh")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	tag := fmt.Sprintf("runquill-store-smoke:%d", time.Now().UnixNano())
	for file, content := range map[string]string{
		"Dockerfile":    "FROM " + image + "\nLABEL io.runquill.docker-store=1\nCOPY --chmod=755 entrypoint.sh /usr/local/bin/runquill-runner\nCOPY --chmod=755 run.sh /home/runner/run.sh\n",
		"entrypoint.sh": string(entrypoint),
		// Each job reports what the store held when it started, then leaves an image and a stopped container.
		"run.sh": `#!/bin/bash
set -euo pipefail
test "$ACTIONS_RUNNER_INPUT_JITCONFIG" = store-test-config
{
  docker info --format 'driver={{.Driver}}'
  docker image ls --format 'image={{.Repository}}:{{.Tag}}' | sort
  docker ps -aq | sed 's/^/container=/'
} > /tmp/report
printf 'FROM scratch\nLABEL store=test\n' | docker build -q -t store-test:kept - >/dev/null
docker create --name leftover store-test:kept /nothing >/dev/null
cat /tmp/report >&2
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 6*time.Minute)
	defer cancel()
	if output, err := exec.CommandContext(ctx, "docker", "build", "-t", tag, dir).CombinedOutput(); err != nil {
		t.Fatalf("build smoke image: %v\n%s", err, output)
	}
	t.Cleanup(func() { dockerCommand(context.Background(), nil, "image", "rm", tag) })
	repository := time.Now().UnixNano() % 1_000_000_000
	host := docker{image: tag, pool: defaultWorkerPool, security: &engineSecurity{}, dockerStores: 1, dockerStoreMaxGB: 20}
	store := dockerStoreVolume(repository, 1)
	t.Cleanup(func() { dockerCommand(context.Background(), nil, "volume", "rm", "-f", store) })
	name := func(n int) string {
		name := fmt.Sprintf("runquill-%d-%012x", n, time.Now().UnixNano()&0xffffffffffff)
		t.Cleanup(func() { host.remove(context.Background(), name) })
		return name
	}
	mounts := func(runner string) string {
		output, err := exec.CommandContext(ctx, "docker", "inspect", runner, "--format", "{{range .Mounts}}{{.Name}} {{end}}").CombinedOutput()
		if err != nil {
			t.Fatalf("inspect %s: %v\n%s", runner, err, output)
		}
		return string(output)
	}
	run := func(runner string) string {
		t.Helper()
		if err := host.start(withRunnerRepository(ctx, repository), runner, "store-test-config"); err != nil {
			t.Fatal(err)
		}
		exit, err := exec.CommandContext(ctx, "docker", "wait", runner).CombinedOutput()
		logs, _ := exec.Command("docker", "logs", runner).CombinedOutput()
		if err != nil || strings.TrimSpace(string(exit)) != "0" {
			t.Fatalf("runner %s exited %s (%v):\n%s", runner, exit, err, logs)
		}
		return string(logs)
	}
	firstRunner := name(1)
	first := run(firstRunner)
	if !strings.Contains(mounts(firstRunner), store) {
		t.Fatalf("first runner did not lease %s: %s", store, mounts(firstRunner))
	}
	// The exited first runner still holds the store, so another runner starts with an empty data root.
	busy := name(2)
	if err := host.start(withRunnerRepository(ctx, repository), busy, "store-test-config"); err != nil {
		t.Fatal(err)
	}
	if got := mounts(busy); strings.Contains(got, "runquill-docker-") {
		t.Fatalf("a busy store was leased twice: %s", got)
	}
	// Removing the first runner, as the manager does after its job, frees the store for the next one.
	if err := errors.Join(host.remove(ctx, busy), host.remove(ctx, firstRunner)); err != nil {
		t.Fatal(err)
	}
	second := run(name(3))
	if !strings.Contains(first, "driver=overlay2") || strings.Contains(first, "image=store-test:kept") {
		t.Fatalf("first job did not start on an empty overlay2 store:\n%s", first)
	}
	if !strings.Contains(second, "driver=overlay2") || !strings.Contains(second, "image=store-test:kept") || strings.Contains(second, "container=") {
		t.Fatalf("second job did not reuse a tidy store:\n%s", second)
	}
}

// TestRunnerEntrypointDockerStore runs the DinD entrypoint with stand-ins for dockerd, docker, mountpoint and
// setpriv, to check which storage it gives dockerd and how it tidies and limits a kept store.
func TestRunnerEntrypointDockerStore(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not found")
	}
	script, err := filepath.Abs("../../runner/entrypoint.sh")
	if err != nil {
		t.Fatal(err)
	}
	stubs := map[string]string{
		"dockerd": `#!/bin/sh
printf '%s\n' "$*" >> "$STUB_DIR/dockerd.log"
case "$*" in *overlay2*) if [ "${STUB_OVERLAY:-}" = fail ]; then echo 'driver not supported: overlay2' >&2; exit 1; fi ;; esac
touch "$STUB_DIR/ready"
exec sleep 30
`,
		"docker": `#!/bin/sh
shift # --host=...
case "$1" in
  info) [ -e "$STUB_DIR/ready" ] ;;
  ps) printf 'abc\ndef\n' ;;
  system) if [ "$2" = df ]; then printf '%b' "$STUB_DF"; else printf '%s\n' "$*" >> "$STUB_DIR/docker.log"; fi ;;
  *) printf '%s\n' "$*" >> "$STUB_DIR/docker.log" ;;
esac
`,
		"mountpoint": "#!/bin/sh\n[ \"${STUB_MOUNTED:-}\" = 1 ]\n",
		"setpriv":    "#!/bin/sh\nwhile [ \"$1\" != --init-groups ]; do shift; done\nshift\nexec \"$@\"\n",
		"run.sh":     "#!/bin/sh\nprintf '%s' \"$ACTIONS_RUNNER_INPUT_JITCONFIG\" > \"$STUB_DIR/ran\"\n",
	}
	for _, test := range []struct {
		name, mounted, overlay, maxGB, df string
		dockerd                           []string
		docker                            []string
		fails                             string
	}{
		{"kept store within its limit", "1", "", "20", "12.5GB\n0B\n0B\n3.1GB\n", []string{"--host=unix:///var/run/docker.sock --storage-driver=overlay2"},
			[]string{"rm -f abc def", "network prune -f", "volume prune -af"}, ""},
		{"kept store past its limit", "1", "", "20", "18.25GB\n0B\n0B\n3.5GB\n", []string{"--host=unix:///var/run/docker.sock --storage-driver=overlay2"},
			[]string{"rm -f abc def", "network prune -f", "volume prune -af", "system prune -af"}, ""},
		{"overlay2 unavailable", "1", "fail", "20", "", []string{"--host=unix:///var/run/docker.sock --storage-driver=overlay2",
			"--host=unix:///var/run/docker.sock --storage-driver=vfs --data-root=/var/lib/runquill-docker"}, nil, ""},
		{"store not mounted", "", "", "20", "", []string{"--host=unix:///var/run/docker.sock --storage-driver=vfs --data-root=/var/lib/runquill-docker"}, nil, ""},
		{"invalid limit", "1", "", "0", "", nil, nil, "RUNQUILL_DOCKER_STORE_MAX_GB must be a whole number"},
		// Without RUNQUILL_DOCKER_STORE the daemon starts as before, even over a mount at /var/lib/docker.
		{"no store", "1", "", "", "", []string{"--host=unix:///var/run/docker.sock --storage-driver=vfs"}, nil, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			dir := t.TempDir()
			for name, content := range stubs {
				if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(dir, "jit"), []byte("store-config"), 0600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.CommandContext(t.Context(), bash, script)
			cmd.Dir = dir
			cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "STUB_DIR="+dir, "STUB_MOUNTED="+test.mounted,
				"STUB_OVERLAY="+test.overlay, "STUB_DF="+strings.ReplaceAll(test.df, "\n", `\n`), "RUNQUILL_JIT_FILE="+filepath.Join(dir, "jit"),
				"RUNQUILL_DOCKER_STORE_MAX_GB="+test.maxGB)
			if test.maxGB != "" {
				cmd.Env = append(cmd.Env, "RUNQUILL_DOCKER_STORE=1")
			}
			output, err := cmd.CombinedOutput()
			if test.fails != "" {
				if err == nil || !strings.Contains(string(output), test.fails) {
					t.Fatalf("expected failure %q: %v\n%s", test.fails, err, output)
				}
				return
			}
			if err != nil {
				t.Fatalf("entrypoint: %v\n%s", err, output)
			}
			if ran, _ := os.ReadFile(filepath.Join(dir, "ran")); string(ran) != "store-config" {
				t.Fatalf("runner got %q\n%s", ran, output)
			}
			read := func(name string) []string {
				data, _ := os.ReadFile(filepath.Join(dir, name))
				if text := strings.TrimSpace(string(data)); text != "" {
					return strings.Split(text, "\n")
				}
				return nil
			}
			if got := read("dockerd.log"); !slices.Equal(got, test.dockerd) {
				t.Errorf("dockerd started with %q, want %q\n%s", got, test.dockerd, output)
			}
			if got := read("docker.log"); !slices.Equal(got, test.docker) {
				t.Errorf("docker commands %q, want %q\n%s", got, test.docker, output)
			}
		})
	}
}
