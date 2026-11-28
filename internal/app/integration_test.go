package app

import (
	"context"
	"crypto"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestWebhook(t *testing.T) {
	q, err := openQueue(filepath.Join(t.TempDir(), "queue.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	handler := webhook(q, &github{owner: "owner"}, []byte("secret"), nil)

	for _, test := range []struct {
		id      int64
		action  string
		label   string
		private bool
		key     string
		status  int
	}{
		{1, "queued", "runquill-17-1-ci", true, "wrong", 401},
		{2, "completed", "runquill-17-1-ci", true, "secret", 202},
		{2, "queued", "runquill-17-1-ci", true, "secret", 202},
		{3, "queued", "runquill-17-1-ci", false, "secret", 202},
		{4, "queued", "ubuntu-latest", true, "secret", 202},
		{5, "queued", "runquill-17-1-ci", true, "secret", 202},
		{5, "queued", "runquill-17-1-ci", true, "secret", 202},
	} {
		payload := fmt.Sprintf(`{"action":%q,"installation":{"id":1},
            "repository":{"id":2,"full_name":"Owner/repo","private":%t,"owner":{"login":"Owner"}},
            "workflow_job":{"id":%d,"run_id":17,"labels":[%q]}}`,
			test.action, test.private, test.id, test.label)
		mac := hmac.New(sha256.New, []byte(test.key))
		mac.Write([]byte(payload))
		req := httptest.NewRequest(http.MethodPost, "/webhook", strings.NewReader(payload))
		req.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		req.Header.Set("X-GitHub-Event", "workflow_job")
		res := httptest.NewRecorder()
		handler.ServeHTTP(res, req)
		if res.Code != test.status {
			t.Fatalf("job %d: status %d, want %d", test.id, res.Code, test.status)
		}
	}
	jobs, err := q.jobs(t.Context(), "ORDER BY sequence")
	if err != nil || len(jobs) != 2 || jobs[0].id != 2 || jobs[0].phase != completed ||
		jobs[1].id != 5 || jobs[1].phase != queued {
		t.Fatalf("unexpected jobs: %+v, error %v", jobs, err)
	}
}

type testRuntime struct {
	hosts   []dockerHostSnapshot
	started []string
	removed []string
}

func (r *testRuntime) snapshot(context.Context) ([]dockerHostSnapshot, error) {
	hosts := slices.Clone(r.hosts)
	for i := range hosts {
		hosts[i].Containers = maps.Clone(hosts[i].Containers)
	}
	return hosts, nil
}

func (r *testRuntime) startOn(_ context.Context, host, name, jit string) error {
	if jit != "test-config" {
		return fmt.Errorf("unexpected test runner config")
	}
	for _, target := range r.hosts {
		if target.Name == host && target.Containers != nil && target.Err == nil {
			r.started = append(r.started, name)
			target.Containers[name] = "running"
			return nil
		}
	}
	return fmt.Errorf("start on unavailable test host %s", host)
}

func (r *testRuntime) removeOn(_ context.Context, host, name string) error {
	for _, target := range r.hosts {
		if target.Name == host && target.Containers[name] != "" {
			r.removed = append(r.removed, name)
			delete(target.Containers, name)
			return nil
		}
	}
	return fmt.Errorf("remove runner %s on unavailable test host %s", name, host)
}

func TestSchedulerRestoresLeasesAndMaintainsFIFO(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var deleted atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		switch r.Method + " " + r.URL.Path {
		case "POST /app/installations/1/access_tokens":
			signatureAt := strings.LastIndexByte(auth, '.')
			if signatureAt < 0 {
				t.Error("missing JWT signature")
				w.WriteHeader(401)
				return
			}
			signature, err := base64.RawURLEncoding.DecodeString(auth[signatureAt+1:])
			digest := sha256.Sum256([]byte(auth[:signatureAt]))
			if err != nil || rsa.VerifyPKCS1v15(&key.PublicKey, crypto.SHA256, digest[:], signature) != nil {
				t.Error("invalid JWT signature")
				w.WriteHeader(401)
				return
			}
			var body struct {
				RepositoryIDs []int64 `json:"repository_ids"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !slices.Equal(body.RepositoryIDs, []int64{2}) {
				t.Error("installation token must be scoped to the requested repository")
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, `{"token":"stub-installation-token"}`)
		case "GET /repos/owner/repo":
			fmt.Fprint(w, `{"id":2,"private":true,"owner":{"login":"owner"}}`)
		case "POST /repos/owner/repo/actions/runners/generate-jitconfig":
			var body struct {
				Name   string   `json:"name"`
				Labels []string `json:"labels"`
				Group  int      `json:"runner_group_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body.Labels) != 1 ||
				!strings.HasPrefix(body.Labels[0], "runquill-17-1-ci-") || body.Group != 1 ||
				auth != "stub-installation-token" {
				t.Error("unexpected JIT request")
				w.WriteHeader(400)
				return
			}
			fmt.Fprint(w, `{"runner":{"id":55},"encoded_jit_config":"test-config"}`)
		case "DELETE /repos/owner/repo/actions/runners/55":
			if deleted.Add(1) == 1 {
				w.WriteHeader(503)
				return
			}
			w.WriteHeader(204)
		case "GET /repos/owner/repo/actions/runners":
			fmt.Fprint(w, `{"runners":[]}`)
		case "GET /repos/owner/repo/actions/jobs/60":
			w.WriteHeader(503)
		default:
			if r.Method == "GET" && strings.HasPrefix(r.URL.Path, "/repos/owner/repo/actions/jobs/") {
				fmt.Fprint(w, `{"status":"queued"}`)
				return
			}
			t.Errorf("unexpected API request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(api.Close)

	path := filepath.Join(t.TempDir(), "queue.sqlite3")
	q, err := openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx, now := t.Context(), time.Now()
	const worker = "ssh://runner@worker"
	localRunners, workerRunners := make(map[string]string), make(map[string]string)
	runtime := &testRuntime{hosts: []dockerHostSnapshot{
		{Name: "local", Containers: localRunners},
		{Name: worker, Containers: workerRunners},
	}}
	gh := &github{base: api.URL, client: api.Client(), key: key, appID: "123", owner: "owner"}
	panel := newPanel(config{})
	metrics := &fleetMetrics{}
	s := &scheduler{queue: q, github: gh, runtime: runtime, limit: 2, panel: panel, metrics: metrics}
	for _, id := range []int64{70, 20, 40} {
		j := job{id: id, repository: "owner/repo", repositoryID: 2, installationID: 1,
			route: fmt.Sprintf("runquill-17-1-ci-%d", id)}
		if _, err := q.record(ctx, j, now); err != nil {
			q.close()
			t.Fatal(err)
		}
	}
	err = s.tick(ctx, now)
	q.close()
	if err != nil || len(runtime.started) != 2 ||
		!strings.HasPrefix(runtime.started[0], "runquill-70-") || !strings.HasPrefix(runtime.started[1], "runquill-20-") ||
		localRunners[runtime.started[0]] != "running" || workerRunners[runtime.started[1]] != "running" {
		t.Fatalf("first tick: started %v, error %v", runtime.started, err)
	}
	q, err = openQueue(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(q.close)
	s.queue = q
	runtime.hosts[1].Containers = nil
	runtime.hosts[1].Err = fmt.Errorf("worker disconnected")
	leases, err := q.jobs(ctx, "WHERE runner_name IS NOT NULL ORDER BY sequence")
	if err != nil || len(leases) != 2 || leases[0].runnerHost != "local" || leases[1].runnerHost != worker {
		t.Fatalf("restored host leases: %+v, error %v", leases, err)
	}
	if err := q.advance(ctx, 20, completed, now); err != nil {
		t.Fatal(err)
	}
	if err := s.tick(ctx, now); err != nil || len(runtime.started) != 2 {
		t.Fatalf("after restart with offline worker: started %v, error %v", runtime.started, err)
	}
	report := panel.snapshot.Fleet
	if report == nil || report.Runners == nil || report.Runners.ReservedSlots != 1 || report.Runners.OfflineHosts != 1 {
		t.Fatalf("panel failed to report the reserved offline slot: %+v", report)
	}
	sample := metrics.sample.Load()
	if sample == nil || sample.ready != 1 || sample.occupied != 1 || sample.reserved != 1 || sample.offline != 1 || sample.limit != 2 {
		t.Fatalf("metrics failed to report saturated fleet with waiting work: %+v", sample)
	}
	var scrape strings.Builder
	metrics.writePrometheus(&scrape)
	for _, private := range []string{"owner/repo", worker, runtime.started[0]} {
		if strings.Contains(scrape.String(), private) {
			t.Errorf("fleet metrics exposed %q", private)
		}
	}
	if err := q.advance(ctx, 70, completed, now); err != nil {
		t.Fatal(err)
	}
	finished := runtime.started[0]
	localRunners[finished] = "exited"
	if err := s.tick(ctx, now.Add(time.Second)); err != nil || deleted.Load() != 1 ||
		!slices.Equal(runtime.removed, []string{finished}) || len(runtime.started) != 3 ||
		!strings.HasPrefix(runtime.started[2], "runquill-40-") {
		t.Fatalf("cleanup: started %v, removed %v, deleted %v, error %v",
			runtime.started, runtime.removed, deleted.Load(), err)
	}
	if err := s.tick(ctx, now.Add(time.Second+retryDelay)); err != nil || deleted.Load() != 2 || len(runtime.removed) != 1 {
		t.Fatalf("runner registration cleanup retry: deletes=%d, error=%v", deleted.Load(), err)
	}
	runtime.hosts[1].Containers = workerRunners
	runtime.hosts[1].Err = nil
	if err := s.tick(ctx, now.Add(completionGrace)); err != nil || deleted.Load() != 3 ||
		!slices.Equal(runtime.removed, []string{finished, runtime.started[1]}) {
		t.Fatalf("cleanup after reconnection: removed %v, deletes=%d, error=%v", runtime.removed, deleted.Load(), err)
	}
	recent := panel.snapshot.Recent
	if len(recent) != 2 || recent[0].ID != 20 || recent[0].RunnerHost != worker || recent[0].CleanedAt == nil {
		t.Fatalf("panel failed to preserve the worker cleanup: %+v", recent)
	}

	t.Setenv("RUNQUILL_DB", path)
	t.Setenv("RUNQUILL_DOCKER_HOSTS", "local,"+worker)
	s.hostLimits = map[string]int{"local": 1}
	if err := setHostCordon(ctx, io.Discard, worker, true); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{50, 60} {
		j := job{id: id, repository: "owner/repo", repositoryID: 2, installationID: 1,
			route: fmt.Sprintf("runquill-17-1-ci-%d", id)}
		if _, err := q.record(ctx, j, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.tick(ctx, now.Add(completionGrace)); err != nil || len(runtime.started) != 3 {
		t.Fatalf("host at limit and worker cordoned: started %v, error %v", runtime.started, err)
	}
	if err := setHostCordon(ctx, io.Discard, worker, false); err != nil {
		t.Fatal(err)
	}
	if err := s.tick(ctx, now.Add(completionGrace)); err != nil || len(runtime.started) != 4 ||
		!strings.HasPrefix(runtime.started[3], "runquill-50-") || workerRunners[runtime.started[3]] != "running" {
		t.Fatalf("worker uncordoned: started %v, error %v", runtime.started, err)
	}
	if starts, releases := metrics.starts.Load(), metrics.releases.Load(); starts != 4 || releases != 2 {
		t.Fatalf("unexpected lifecycle metrics: %d starts, %d releases", starts, releases)
	}
	// Free a slot so the remaining job encounters the GitHub error.
	retryTime := now.Add(completionGrace + time.Second)
	if err := q.advance(ctx, 40, completed, retryTime); err != nil {
		t.Fatal(err)
	}
	localRunners[runtime.started[2]] = "exited"
	for range 2 {
		if err := s.tick(ctx, retryTime); err != nil {
			t.Fatal(err)
		}
	}
	if sample := metrics.sample.Load(); sample.ready != 0 || sample.retry != 1 || metrics.launchErrors.Load() != 1 {
		t.Fatalf("metrics after launch failure: %+v, errors=%d", sample, metrics.launchErrors.Load())
	}
}

// TestDockerRunnerToolCache starts cache-enabled runners through the real start path in both modes. Each
// replaced run.sh checks that RUNNER_TOOL_CACHE is writable and that only matching repository and
// image identities reuse downloaded tools. Other caches remain shared across images of one repository.
func TestDockerRunnerToolCache(t *testing.T) {
	image := os.Getenv("RUNQUILL_TEST_DOCKER_IMAGE")
	if image == "" {
		t.Skip("set RUNQUILL_TEST_DOCKER_IMAGE to a locally built runner image")
	}
	tag := fmt.Sprintf("runquill-toolcache:%d", time.Now().UnixNano())
	alternate := tag + "-alternate"
	// The alternate base can be a release image whose entrypoint still passes --jitconfig in argv.
	script := `#!/bin/bash
set -euo pipefail
legacy_argv=LEGACY_ARGV
test "$(id -u)" = 1001
mode=${ACTIONS_RUNNER_INPUT_JITCONFIG:-}
if [ "$#" -ne 0 ]; then
  if [ -z "$legacy_argv" ] || [ "$#" -ne 2 ] || [ "$1" != --jitconfig ]; then exit 3; fi
  mode=$2
fi
test "$RUNNER_TOOL_CACHE" = /home/runner/.cache/tools
test -d "$RUNNER_TOOL_CACHE" -a -w "$RUNNER_TOOL_CACHE"
test "$(stat -c %u "$RUNNER_TOOL_CACHE")" = 1001
. /etc/os-release
platform="$ID:$VERSION_ID"
marker="$RUNNER_TOOL_CACHE/node/22.0.0/x64.complete"
packages="/home/runner/.cache/runquill-test-package"
case "$mode" in
  write) mkdir -p "$(dirname "$marker")"; echo "$platform" > "$marker"; touch "$packages" ;;
  present) test "$(cat "$marker")" = "$platform"; test -f "$packages" ;;
  absent-image) test ! -e "$marker"; test -f "$packages" ;;
  absent-repo) test ! -e "$marker"; test ! -e "$packages" ;;
  *) exit 2 ;;
esac
printf 'runquill-test-platform=%s\n' "$platform"
`
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	buildDockerTestRunner(t, ctx, image, tag, strings.Replace(script, "LEGACY_ARGV", "", 1))
	alternateBase := os.Getenv("RUNQUILL_TEST_DOCKER_ALTERNATE_IMAGE")
	if alternateBase != "" {
		buildDockerTestRunner(t, ctx, alternateBase, alternate, strings.Replace(script, "LEGACY_ARGV", "1", 1))
	} else {
		buildAlternate := exec.CommandContext(ctx, "docker", "build", "-t", alternate, "-")
		buildAlternate.Stdin = strings.NewReader("FROM " + tag + "\nLABEL io.runquill.test.variant=alternate\n")
		if output, err := buildAlternate.CombinedOutput(); err != nil {
			t.Fatalf("build alternate tool cache image: %v\n%s", err, output)
		}
		t.Cleanup(func() { dockerCommand(context.Background(), nil, "image", "rm", alternate) })
	}
	base := time.Now().UnixNano() % 1_000_000_000
	for i, mode := range []struct {
		name         string
		unprivileged bool
	}{{"plain", true}, {"privileged", false}} {
		t.Run(mode.name, func(t *testing.T) {
			repository, other := 2_000_000_000+base*4+int64(i)*2, 2_000_000_000+base*4+int64(i)*2+1
			for _, id := range []int64{repository, other} {
				t.Cleanup(func() { dockerCommand(context.Background(), nil, "volume", "rm", fmt.Sprintf("runquill-cache-%d", id)) })
			}
			var firstPlatform string
			for step, run := range []struct {
				repository int64
				image      string
				check      string
			}{
				{repository, tag, "write"}, {repository, alternate, "absent-image"}, {repository, alternate, "write"},
				{repository, tag, "present"}, {repository, alternate, "present"}, {other, tag, "absent-repo"},
			} {
				d := docker{image: run.image, cache: true, unprivileged: mode.unprivileged}
				_, toolVolume, err := d.toolCache(ctx, fmt.Sprintf("runquill-cache-%d", run.repository))
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { dockerCommand(context.Background(), nil, "volume", "rm", toolVolume) })
				name := fmt.Sprintf("runquill-toolcache-%s-%d-%d", mode.name, base, step)
				t.Cleanup(func() { d.remove(context.Background(), name) })
				if err := d.start(withRunnerRepository(ctx, run.repository), name, run.check); err != nil {
					t.Fatal(err)
				}
				exit, err := exec.CommandContext(ctx, "docker", "wait", name).CombinedOutput()
				logs, logErr := dockerCommand(ctx, nil, "logs", "--tail", "50", name)
				if err != nil || strings.TrimSpace(string(exit)) != "0" || logErr != nil {
					t.Fatalf("%s for repository %d: exit=%s, error=%v, log error=%v\n%s", run.check, run.repository, exit, err, logErr, logs)
				}
				var platform string
				for line := range strings.SplitSeq(logs, "\n") {
					if value, found := strings.CutPrefix(line, "runquill-test-platform="); found {
						platform = value
					}
				}
				if platform == "" {
					t.Fatalf("runner did not report its OS: %s", logs)
				}
				if step == 0 {
					firstPlatform = platform
				}
				if run.check == "absent-image" && alternateBase != "" && platform == firstPlatform {
					t.Fatalf("alternate fixture ran the same OS %q", platform)
				}
				t.Logf("%s %s for repository %d", platform, run.check, run.repository)
			}
		})
	}
}

func buildDockerTestRunner(t *testing.T, ctx context.Context, image, tag, script string) {
	t.Helper()
	dir := t.TempDir()
	for file, content := range map[string]string{
		"Dockerfile": "FROM " + image + "\nCOPY --chmod=755 run.sh /home/runner/run.sh\n",
		"run.sh":     script,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if output, err := exec.CommandContext(ctx, "docker", "build", "-t", tag, dir).CombinedOutput(); err != nil {
		t.Fatalf("build runner fixture: %v\n%s", err, output)
	}
	t.Cleanup(func() { dockerCommand(context.Background(), nil, "image", "rm", tag) })
}

func TestDockerRunner(t *testing.T) {
	image := os.Getenv("RUNQUILL_TEST_DOCKER_IMAGE")
	if image == "" {
		t.Skip("set RUNQUILL_TEST_DOCKER_IMAGE to a locally built runner image")
	}
	dir := t.TempDir()
	tag := fmt.Sprintf("runquill-smoke:%d", time.Now().UnixNano())
	name := strings.ReplaceAll(tag, ":", "-")
	for file, content := range map[string]string{
		"Dockerfile": "FROM " + image + "\nCOPY --chmod=755 run.sh /home/runner/run.sh\n",
		"run.sh": `#!/bin/bash
set -euo pipefail
test "$(id -un)" = runner
test "$#" -eq 0
test "$ACTIONS_RUNNER_INPUT_JITCONFIG" = test-config
test ! -e /run/runquill-jit
test "$(cat /proc/1/cgroup)" = '0::/'
printf 'FROM alpine:3.23\nRUN echo runquill > /result\n' | docker build -t runquill-built -
test "$(docker run --rm runquill-built cat /result)" = runquill
docker network create smoke
docker run -d --name postgres --network smoke -e POSTGRES_PASSWORD=smoke-test \
  -p 5432/tcp --health-cmd pg_isready --health-interval 2s postgres:17-alpine
for i in {1..30}; do
  if [ "$(docker inspect -f '{{.State.Health.Status}}' postgres)" = healthy ]; then break; fi
  sleep 1
done
port=$(docker port postgres 5432/tcp | head -n1 | cut -d: -f2)
docker run --rm --network host -e PGPASSWORD=smoke-test postgres:17-alpine \
  psql -h 127.0.0.1 -p "$port" -U postgres -v ON_ERROR_STOP=1 -c 'SELECT 1'
docker run --rm --network smoke -v "$PWD:/work:ro" -e PGPASSWORD=smoke-test postgres:17-alpine \
  sh -ec 'test -f /work/run.sh; psql -h postgres -U postgres -v ON_ERROR_STOP=1 -c "SELECT 1"'
`,
	} {
		if err := os.WriteFile(filepath.Join(dir, file), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()
	if output, err := exec.CommandContext(ctx, "docker", "build", "-t", tag, dir).CombinedOutput(); err != nil {
		t.Fatalf("build smoke image: %v\n%s", err, output)
	}
	d := docker{image: tag, cpus: 1, memoryMiB: 2048}
	t.Cleanup(func() {
		d.remove(context.Background(), name)
		dockerCommand(context.Background(), nil, "image", "rm", tag)
	})
	if err := d.start(ctx, name, "test-config"); err != nil {
		t.Fatal(err)
	}
	limits, err := dockerCommand(ctx, nil, "inspect", "--format",
		"{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.HostConfig.MemorySwap}}", name)
	if err != nil || strings.TrimSpace(limits) != "1000000000 2147483648 2147483648" {
		t.Fatalf("runner resource limits: %q, %v", limits, err)
	}
	exit, err := exec.CommandContext(ctx, "docker", "wait", name).CombinedOutput()
	if err != nil || strings.TrimSpace(string(exit)) != "0" {
		logs, _ := exec.Command("docker", "logs", "--tail", "100", name).CombinedOutput()
		t.Fatalf("runner exit=%s, error=%v\n%s", exit, err, logs)
	}
	if err := d.remove(ctx, name); err != nil {
		t.Fatal(err)
	}
	states, err := d.containers(ctx)
	if _, exists := states[name]; err != nil || exists {
		t.Fatalf("runner still present: error=%v present=%t", err, exists)
	}
}
