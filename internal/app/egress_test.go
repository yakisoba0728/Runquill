package app

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const egressTestImage = "registry.example/runquill:v9"

// egressTestDocker installs a fake engine that keeps networks, egress proxies and runners in files under
// the returned directory and logs each call to its "commands" file. An ssh:// host keeps its own files in
// a subdirectory named after the host with every other character replaced by "_".
func egressTestDocker(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("PATH", dir+":"+os.Getenv("PATH"))
	t.Setenv("EGRESS_TEST_DIR", dir)
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(`#!/bin/sh
set -eu
cd "$EGRESS_TEST_DIR"
if [ "$1" = --host ]; then
  state=$(printf '%s' "$2" | tr -c 'A-Za-z0-9' '_')
  mkdir -p "$state"
  cd "$state"
  shift 2
fi
printf '%s\n' "$*" >> commands
touch networks proxies attached runners containers
for last; do :; done
drop() { awk -v n="$1" -F '\t' '$1 != n' "$2" > "$2.new"; mv "$2.new" "$2"; }
case "$1" in
  info) echo worker-engine ;;
  network)
    case "$2" in
      ls)
        case "$*" in
          *'{{.Internal}}'*) cat networks ;;
          *) cut -f1 networks ;;
        esac ;;
      create) printf '%s\ttrue\n' "$last" >> networks ;;
      connect) printf '%s\t%s\n' "$4" "$3" >> attached ;;
      rm)
        if grep -qx "$3" busy-networks 2>/dev/null; then echo "network $3 has active endpoints" >&2; exit 1; fi
        drop "$3" networks ;;
      *) exit 3 ;;
    esac ;;
  ps)
    case "$*" in
      *io.runquill.egress=proxy*) cat proxies ;;
      *io.runquill.egress.proxy*) cat runners ;;
      *io.runquill.runner=1*) cat containers ;;
      *) exit 4 ;;
    esac ;;
  image)
    if [ "$3" = "$(cat missing-image 2>/dev/null)" ]; then echo "Error response from daemon: No such image: $3" >&2; exit 1; fi
    echo sha256:0123 ;;
  create)
    case "$3" in
      runquill-egress-*) printf '%s\tcreated\n' "$3" >> proxies ;;
      *) printf '%s\tcreated\n' "$3" >> containers ;;
    esac
    printf '%s\n' "$*" > "create-$3" ;;
  cp) cat > /dev/null ;;
  start)
    if [ -f fail-start ]; then echo 'start failed' >&2; exit 1; fi
    for list in proxies containers; do
      awk -v n="$2" 'BEGIN { FS = OFS = "\t" } $1 == n { $2 = "running" } { print }' "$list" > "$list.new"; mv "$list.new" "$list"
    done ;;
  rm) drop "$last" proxies; drop "$last" attached; drop "$last" containers ;;
  inspect)
    awk -v n="$last" -F '\t' '$1 == n { print $2 "=172.30.0.2" }' attached
    echo 'bridge=172.17.0.9' ;;
  logs) cat proxy-log 2>/dev/null || true ;;
  *) exit 3 ;;
esac
`), 0700); err != nil {
		t.Fatal(err)
	}
	return dir
}

func egressFile(t *testing.T, dir, name, content string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
}

func egressCommands(t *testing.T, dir string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(dir, "commands"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(data)), "\n")
}

func egressTestHost(allow ...string) docker {
	return docker{image: testWorkerImage, pool: "build", engine: containerEngines["docker"], security: &engineSecurity{},
		egress: &egressConfig{allow: allow, image: egressTestImage}}
}

func TestEnsureEgressCreatesTheNetworkAndProxyOnce(t *testing.T) {
	dir := egressTestDocker(t)
	d := egressTestHost("github.com", "registry.npmjs.org")
	name := d.egressProxyName()
	if !strings.HasPrefix(name, "runquill-egress-build-") || len(name) != len("runquill-egress-build-")+12 {
		t.Fatalf("proxy name %q", name)
	}
	route, err := d.ensureEgress(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if *route != (egressRoute{network: "runquill-egress-build", proxy: name, url: "http://172.30.0.2:3128"}) {
		t.Fatalf("route %+v", *route)
	}
	commands := strings.Join(egressCommands(t, dir), "\n")
	for _, want := range []string{
		"network create --internal --label io.runquill.egress=network --label io.runquill.egress.pool=build runquill-egress-build",
		"image inspect " + egressTestImage,
		"create --name " + name + " --label io.runquill.egress=proxy --label io.runquill.egress.pool=build --restart unless-stopped --pull never --read-only --cap-drop ALL --security-opt no-new-privileges --user 65534:65534",
		"--env RUNQUILL_EGRESS_ALLOW=github.com,registry.npmjs.org --env RUNQUILL_EGRESS_POOL=build " + egressTestImage + " egress-proxy",
		"network connect runquill-egress-build " + name,
		"start " + name,
	} {
		if !strings.Contains(commands, want) {
			t.Fatalf("missing %q in:\n%s", want, commands)
		}
	}
	if strings.Index(commands, "network connect") > strings.Index(commands, "start "+name) {
		t.Fatal("the proxy started before it joined the internal network")
	}

	// A later start only checks the running proxy.
	os.Remove(filepath.Join(dir, "commands"))
	again, err := d.ensureEgress(t.Context())
	if err != nil || *again != *route {
		t.Fatalf("second route %+v (%v)", again, err)
	}
	if commands := egressCommands(t, dir); len(commands) != 2 || !strings.HasPrefix(commands[0], "ps -a --filter label=io.runquill.egress=proxy") ||
		!strings.HasPrefix(commands[1], "inspect --type container") {
		t.Fatalf("a running proxy was touched: %q", commands)
	}
}

func TestEnsureEgressReplacesAStoppedOrDetachedProxy(t *testing.T) {
	for _, state := range []string{"exited", "created", "running"} {
		dir := egressTestDocker(t)
		d := egressTestHost("github.com")
		name := d.egressProxyName()
		egressFile(t, dir, "networks", "runquill-egress-build\ttrue\n")
		// A running proxy that is no longer on the runners' network is replaced too.
		egressFile(t, dir, "proxies", name+"\t"+state+"\n")
		route, err := d.ensureEgress(t.Context())
		if err != nil || route.url != "http://172.30.0.2:3128" {
			t.Fatalf("%s: route %+v (%v)", state, route, err)
		}
		commands := egressCommands(t, dir)
		removed, created := slices.Index(commands, "rm -f "+name), slices.IndexFunc(commands, func(c string) bool { return strings.HasPrefix(c, "create --name "+name) })
		if removed < 0 || created < removed || slices.ContainsFunc(commands, func(c string) bool { return strings.HasPrefix(c, "network create") }) {
			t.Fatalf("%s: %q", state, commands)
		}
	}
}

func TestEnsureEgressExplainsWhatIsMissing(t *testing.T) {
	dir := egressTestDocker(t)
	d := egressTestHost("github.com")
	egressFile(t, dir, "missing-image", egressTestImage)
	if _, err := d.ensureEgress(t.Context()); err == nil || err.Error() != `egress proxy image `+egressTestImage+` is not on Docker host "local" yet` {
		t.Fatalf("missing image: %v", err)
	}

	dir = egressTestDocker(t)
	egressFile(t, dir, "networks", "runquill-egress-build\tfalse\n")
	if _, err := d.ensureEgress(t.Context()); err == nil || !strings.Contains(err.Error(), "network runquill-egress-build on local is not internal") {
		t.Fatalf("bridged network: %v", err)
	}

	dir = egressTestDocker(t)
	egressFile(t, dir, "fail-start", "")
	_, err := d.ensureEgress(t.Context())
	if err == nil || !strings.Contains(err.Error(), "start egress proxy") {
		t.Fatalf("failed start: %v", err)
	}
	if data, _ := os.ReadFile(filepath.Join(dir, "proxies")); len(data) != 0 {
		t.Fatalf("a proxy that failed to start was kept: %q", data)
	}
}

func TestSweepEgressRemovesOnlyUnusedProxiesAndNetworks(t *testing.T) {
	dir := egressTestDocker(t)
	egressFile(t, dir, "proxies", "runquill-egress-build-aaaaaaaaaaaa\trunning\nrunquill-egress-build-bbbbbbbbbbbb\trunning\n"+
		"runquill-egress-build-cccccccccccc\texited\nsomeone-else\trunning\n")
	egressFile(t, dir, "runners", "runquill-egress-build-bbbbbbbbbbbb\n\n")
	egressFile(t, dir, "networks", "runquill-egress-build\ttrue\nrunquill-egress-old\ttrue\nrunquill-egress-busy\ttrue\nbridge\tfalse\n")
	egressFile(t, dir, "busy-networks", "runquill-egress-busy\n")
	d := docker{image: testWorkerImage, engine: containerEngines["docker"], security: &engineSecurity{}}
	if err := d.sweepEgress(t.Context(), "runquill-egress-build-aaaaaaaaaaaa", "runquill-egress-build"); err != nil {
		t.Fatal(err)
	}
	var removed []string
	for _, command := range egressCommands(t, dir) {
		if strings.HasPrefix(command, "rm ") || strings.HasPrefix(command, "network rm ") {
			removed = append(removed, command)
		}
	}
	// The kept proxy, a proxy a runner still uses, the kept network and names Runquill does not give stay.
	if strings.Join(removed, ",") != "rm -f runquill-egress-build-cccccccccccc,network rm runquill-egress-old,network rm runquill-egress-busy" {
		t.Fatalf("removed %q", removed)
	}

	// An outbound worker only lists its own objects.
	os.Remove(filepath.Join(dir, "commands"))
	d.worker = "builder"
	if err := d.sweepEgress(t.Context(), "", ""); err != nil {
		t.Fatal(err)
	}
	for _, command := range egressCommands(t, dir) {
		if (strings.HasPrefix(command, "ps ") || strings.HasPrefix(command, "network ls")) && !strings.Contains(command, "label=io.runquill.worker=builder") {
			t.Fatalf("worker sweep listed another worker's objects: %q", command)
		}
	}
}

func TestFleetSweepsEgressOnItsFirstPassAndThenEveryInterval(t *testing.T) {
	dir := egressTestDocker(t)
	keep := egressTestHost("github.com")
	keep.host = "ssh://builder@worker.example.com"
	remote := filepath.Join(dir, "ssh___builder_worker_example_com")
	fleet := &dockerFleet{egressSweep: &egressSweepClock{}, hosts: []docker{
		{image: testWorkerImage, engine: containerEngines["docker"], security: &engineSecurity{}}, keep,
		{image: testWorkerImage, host: testWorkerHost, engine: containerEngines["docker"], security: &engineSecurity{}},
		{image: testWorkerImage, host: "ssh://builder@down.example.com", engine: containerEngines["docker"], security: &engineSecurity{}},
	}}
	if err := os.Mkdir(remote, 0700); err != nil {
		t.Fatal(err)
	}
	// The host without an egress pool removes every unused proxy; the egress pool's host keeps its own.
	egressFile(t, dir, "proxies", "runquill-egress-old-000000000000\texited\n")
	egressFile(t, remote, "proxies", keep.egressProxyName()+"\trunning\nrunquill-egress-build-000000000000\texited\n")
	hosts := []hostCapacity{
		{dockerHostSnapshot: dockerHostSnapshot{Name: "local", Containers: map[string]string{}}},
		{dockerHostSnapshot: dockerHostSnapshot{Name: keep.host, Containers: map[string]string{}}},
		{dockerHostSnapshot: dockerHostSnapshot{Name: testWorkerHost, Containers: map[string]string{}}},
		{dockerHostSnapshot: dockerHostSnapshot{Name: "ssh://builder@down.example.com"}},
	}
	removals := func(dir string) []string {
		return slices.DeleteFunc(egressCommands(t, dir), func(c string) bool { return !strings.HasPrefix(c, "rm ") })
	}
	now := time.Unix(1_800_000_000, 0)
	fleet.sweepEgress(t.Context(), hosts, now)
	if got := removals(dir); len(got) != 1 || got[0] != "rm -f runquill-egress-old-000000000000" {
		t.Fatalf("local removals %q", got)
	}
	if got := removals(remote); len(got) != 1 || got[0] != "rm -f runquill-egress-build-000000000000" {
		t.Fatalf("pool host removals %q", got)
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if entry.IsDir() && entry.Name() != filepath.Base(remote) {
			t.Fatalf("swept %s; want the reachable local and SSH hosts only", entry.Name())
		}
	}
	os.Remove(filepath.Join(dir, "commands"))
	fleet.sweepEgress(t.Context(), hosts, now.Add(egressSweepInterval-time.Second))
	if commands := egressCommands(t, dir); commands[0] != "" {
		t.Fatalf("swept again within the interval: %q", commands)
	}
	fleet.sweepEgress(t.Context(), hosts, now.Add(egressSweepInterval))
	if commands := egressCommands(t, dir); commands[0] == "" {
		t.Fatal("did not sweep after the interval")
	}
}

func TestCreatePlanRoutesRunnersThroughTheEgressProxy(t *testing.T) {
	d := egressTestHost("github.com")
	plain := strings.Join(d.createPlan(containerEngines["docker"], "runquill-1-x", "", "", false).create, " ")
	if strings.Contains(plain, "--network") || strings.Contains(plain, "PROXY") {
		t.Fatalf("a runner without a route got proxy settings: %s", plain)
	}
	d.egressRoute = newEgressRoute("runquill-egress-build", "runquill-egress-build-0123456789ab", "172.30.0.2")
	for _, unprivileged := range []bool{false, true} {
		args := strings.Join(d.createPlan(containerEngines["docker"], "runquill-1-x", "", "", unprivileged).create, " ")
		want := "--network runquill-egress-build --label io.runquill.egress.proxy=runquill-egress-build-0123456789ab " +
			"--env HTTP_PROXY=http://172.30.0.2:3128 --env http_proxy=http://172.30.0.2:3128 " +
			"--env HTTPS_PROXY=http://172.30.0.2:3128 --env https_proxy=http://172.30.0.2:3128 " +
			"--env NO_PROXY=localhost,127.0.0.1,::1 --env no_proxy=localhost,127.0.0.1,::1 --env RUNQUILL_EGRESS_PROXY=http://172.30.0.2:3128"
		if !strings.Contains(args, want) || !strings.HasSuffix(args, " "+testWorkerImage) {
			t.Fatalf("unprivileged=%t: %s", unprivileged, args)
		}
	}
	if route := newEgressRoute("n", "p", "fd00::2"); route.url != "http://[fd00::2]:3128" {
		t.Fatalf("IPv6 proxy URL %q", route.url)
	}
}

func TestRunnerStartAndWarmPlanUseTheEgressProxy(t *testing.T) {
	dir := egressTestDocker(t)
	d := egressTestHost("github.com")
	d.unprivileged = true
	if err := d.start(t.Context(), testWorkerJob, "test-jit"); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "create-"+testWorkerJob))
	if err != nil || !strings.Contains(string(data), "--network runquill-egress-build --label io.runquill.egress.proxy="+d.egressProxyName()) {
		t.Fatalf("runner create: %s (%v)", data, err)
	}
	d.warmMaxIdle = time.Minute
	_, key, err := d.warmPlan(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	_, same, err := d.warmPlan(t.Context())
	if err != nil || same != key {
		t.Fatalf("warm key changed without a proxy change: %s %s (%v)", key, same, err)
	}
	// Another allowlist starts another proxy, so warm runners behind the old one are replaced.
	d.egress = &egressConfig{allow: []string{"github.com", "ghcr.io"}, image: egressTestImage}
	_, other, err := d.warmPlan(t.Context())
	if err != nil || other == key {
		t.Fatalf("warm key ignored the new allowlist: %v", err)
	}

	egressFile(t, dir, "missing-image", egressTestImage)
	d.egress = &egressConfig{allow: []string{"github.com", "quay.io"}, image: egressTestImage}
	if err := d.start(t.Context(), "runquill-56-0123456789ab", "test-jit"); err == nil ||
		!strings.Contains(err.Error(), `start the egress proxy of worker pool "build": egress proxy image`) {
		t.Fatalf("start without the proxy image: %v", err)
	}
}

func TestConfigurePoolsResolvesEgress(t *testing.T) {
	t.Setenv(egressProxyImageEnv, egressTestImage)
	t.Setenv(githubURLEnv, "")
	t.Setenv(githubAPIURLEnv, "")
	fleet, err := parseDockerHosts(testWorkerImage, "local,ssh://builder@worker.example.com,"+testWorkerHost, "http://10.0.0.5:5000")
	if err != nil {
		t.Fatal(err)
	}
	pools, err := fleet.configurePools(`{"build":{"hosts":["ssh://builder@worker.example.com","` + testWorkerHost + `"],` +
		`"egress":{"allow":["Registry.NPMjs.org.","*.docker.io","registry.npmjs.org","github.com"]}},"default":{"egress":{"allow":null}}}`)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(pools["build"].Egress.Allow, ","); got != "registry.npmjs.org,*.docker.io,github.com" {
		t.Fatalf("normalized entries %q", got)
	}
	github := strings.Join(githubRunnerHosts, ",")
	for _, host := range fleet.hosts {
		if host.egress == nil || host.egress.image != egressTestImage {
			t.Fatalf("%s: egress %+v", host.label(), host.egress)
		}
		want := github + ",registry.npmjs.org,*.docker.io"
		if host.pool == defaultWorkerPool {
			want = github
		}
		if got := strings.Join(host.egress.allow, ","); got != want {
			t.Fatalf("%s: allow %q, want %q", host.label(), got, want)
		}
	}
	// The manager adds its registry mirror on its own hosts; an outbound worker adds its own.
	local, _ := fleet.host("local")
	if allow := local.egressAllow(); allow[len(allow)-1] != "10.0.0.5" || slices.Contains(local.egress.allow, "10.0.0.5") {
		t.Fatalf("mirror host: %q", allow)
	}
	data, err := json.Marshal(pools["default"])
	if err != nil || !strings.Contains(string(data), `"egress":{"allow":[]}`) {
		t.Fatalf("an empty allowlist must stay on: %s (%v)", data, err)
	}

	if _, err := fleet.configurePools(`{"default":{}}`); err != nil {
		t.Fatal(err)
	}
	for _, host := range fleet.hosts {
		if host.egress != nil {
			t.Fatalf("%s kept egress after the setting was removed", host.label())
		}
	}
	for raw, want := range map[string]string{
		`{"default":{"egress":{"allow":["*.com"]}}}`:      `worker pool "default": invalid egress host "*.com"`,
		`{"default":{"egress":{"allow":["https://x"]}}}`:  `worker pool "default": invalid egress host "https://x"`,
		`{"default":{"egress":{"hosts":["github.com"]}}}`: `unknown field "hosts"`,
		`{"default":{"egress":["github.com"]}}`:           `cannot unmarshal array`,
	} {
		if _, err := fleet.configurePools(raw); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v, want %q", raw, err, want)
		}
	}
	t.Setenv(egressProxyImageEnv, "-v")
	if _, err := fleet.configurePools(`{"default":{"egress":{"allow":[]}}}`); err == nil || !strings.Contains(err.Error(), egressProxyImageEnv) {
		t.Fatalf("invalid proxy image: %v", err)
	}
	if _, err := fleet.configurePools(`{"default":{"cache":true}}`); err != nil {
		t.Fatalf("a deployment without egress pools read the proxy image: %v", err)
	}
}

func TestRunnerEgressHostsFollowTheGitHubInstance(t *testing.T) {
	if got := strings.Join(runnerEgressHosts(githubEndpoints{}), ","); got != strings.Join(githubRunnerHosts, ",") {
		t.Fatalf("github.com: %s", got)
	}
	for _, required := range []string{"github.com", "api.github.com", "*.actions.githubusercontent.com", "codeload.github.com", "*.blob.core.windows.net"} {
		if !slices.Contains(githubRunnerHosts, required) {
			t.Errorf("github.com runners need %s", required)
		}
	}
	for _, test := range []struct {
		endpoints githubEndpoints
		want      string
	}{
		{githubEndpoints{web: "https://github.example.com"}, "github.example.com,*.github.example.com"},
		{githubEndpoints{web: "https://GitHub.Example.com:8443"}, "github.example.com,*.github.example.com"},
		{githubEndpoints{web: "https://github.example.com", api: "https://api.example.net/v3"}, "github.example.com,*.github.example.com,api.example.net"},
		{githubEndpoints{web: "https://10.1.2.3"}, "10.1.2.3"},
	} {
		if got := strings.Join(runnerEgressHosts(test.endpoints), ","); got != test.want {
			t.Errorf("%+v: %s, want %s", test.endpoints, got, test.want)
		}
	}
	if allow := egressAllowlistFor(githubEndpoints{web: "https://github.example.com"}, []string{"github.example.com", "ghcr.io"}); strings.Join(allow, ",") != "github.example.com,*.github.example.com,ghcr.io" {
		t.Fatalf("joined allowlist %q", allow)
	}
}

func TestEgressProxyImageDefaults(t *testing.T) {
	saved, savedVersion := releaseImage, version
	t.Cleanup(func() { releaseImage, version = saved, savedVersion })
	for _, test := range []struct {
		proxy, manager, release, version, want string
	}{
		{"registry.example/runquill:pinned", "ghcr.io/o/runquill:v1", "ghcr.io/o/runquill", "v2", "registry.example/runquill:pinned"},
		{"", "ghcr.io/o/runquill:v1", "ghcr.io/o/runquill", "v2", "ghcr.io/o/runquill:v1"},
		{"", "", "ghcr.io/o/runquill", "v2", "ghcr.io/o/runquill:v2"},
		{"", "", "ghcr.io/o/runquill", "dev", "runquill-manager:local"},
		{"", "", "", "v2", "runquill-manager:local"},
	} {
		releaseImage, version = test.release, test.version
		env := map[string]string{egressProxyImageEnv: test.proxy, "RUNQUILL_MANAGER_IMAGE": test.manager}
		if got, err := egressProxyImage(func(name string) string { return env[name] }); err != nil || got != test.want {
			t.Errorf("%+v: %q (%v)", test, got, err)
		}
	}
}

func TestEgressProxyImageIsPulledOnLocalAndSSHHosts(t *testing.T) {
	local := egressTestHost("github.com")
	agent := egressTestHost("github.com")
	agent.host = testWorkerHost
	other := docker{image: testWorkerImage, host: "ssh://builder@plain.example.com"}
	fleet := &dockerFleet{hosts: []docker{local, agent, other}}
	var pairs []string
	for _, pair := range fleet.imagePairs() {
		pairs = append(pairs, pair.target.label()+"="+pair.image)
	}
	if strings.Join(pairs, ",") != "local="+testWorkerImage+",ssh://builder@plain.example.com="+testWorkerImage+",local="+egressTestImage {
		t.Fatalf("pairs %q", pairs)
	}
}

func TestWorkerTaskCarriesEgressAndLegacyWorkersRejectIt(t *testing.T) {
	task := workerTask{ID: rand.Text(), Operation: "start", Name: testWorkerJob, Image: testWorkerImage, JIT: "x", Expires: time.Now(),
		Egress: &workerEgress{Pool: "build", Allow: []string{"github.com", "*.docker.io"}}}
	if !validWorkerTask(task) {
		t.Fatal("rejected a valid egress task")
	}
	for _, egress := range []*workerEgress{
		{Pool: "Build!", Allow: []string{"github.com"}},
		{Pool: "build", Allow: []string{"https://github.com"}},
		{Pool: "build", Allow: make([]string, maxEgressProxyEntries+1)},
	} {
		invalid := task
		invalid.Egress = egress
		if validWorkerTask(invalid) {
			t.Errorf("accepted egress %+v", egress)
		}
	}
	remove := workerTask{ID: task.ID, Operation: "remove", Name: testWorkerJob, Expires: time.Now(), Egress: task.Egress}
	if validWorkerTask(remove) {
		t.Fatal("accepted egress on a removal")
	}
	// An agent from before egress decodes tasks strictly with the fields it knows.
	var legacy struct {
		ID        string    `json:"id"`
		Operation string    `json:"operation"`
		Name      string    `json:"name"`
		Image     string    `json:"image"`
		JIT       string    `json:"jit"`
		Expires   time.Time `json:"expires_at"`
	}
	data, err := json.Marshal(task)
	if err != nil {
		t.Fatal(err)
	}
	if err := decodeWorkerJSON(bytes.NewReader(data), &legacy); err == nil || err.Error() != `json: unknown field "egress"` {
		t.Fatalf("legacy worker egress rejection: %v", err)
	}
}

func TestOutboundWorkerRunsTheEgressProxyOnItsOwnEngine(t *testing.T) {
	t.Setenv(egressProxyImageEnv, egressTestImage)
	fleet, _ := workerTestFleet(t)
	dir := egressTestDocker(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	if _, err := fleet.configurePools(`{"default":{"privileged":false,"egress":{"allow":["registry.npmjs.org"]}}}`); err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(fleet.workers.route(http.NotFoundHandler()))
	defer server.Close()
	worker := &workerClient{token: testWorkerToken, engine: "worker-engine", session: rand.Text(),
		endpoint:    server.URL + "/worker/v1/" + testWorkerName + "/poll",
		target:      docker{image: testWorkerImage, worker: testWorkerName, mirror: "http://10.0.0.5:5000"},
		client:      &http.Client{Timeout: 6 * time.Second},
		egressImage: "registry.example/runquill:worker"}
	active, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- worker.run(active) }()
	for snapshots, err := fleet.snapshot(ctx); err != nil || snapshots[0].Err != nil || snapshots[0].Containers == nil; snapshots, err = fleet.snapshot(ctx) {
		select {
		case <-ctx.Done():
			t.Fatalf("worker did not connect: %+v (%v)", snapshots, err)
		case <-time.After(20 * time.Millisecond):
		}
	}
	err := fleet.startOn(ctx, testWorkerHost, testWorkerJob, "test-jit")
	stop()
	if runErr := <-done; err != nil || runErr != nil {
		t.Fatalf("start: %v, worker: %v", err, runErr)
	}
	target := worker.egressTarget(&workerEgress{Pool: defaultWorkerPool, Allow: append(slices.Clone(githubRunnerHosts), "registry.npmjs.org")})
	proxy := target.egressProxyName()
	commands := strings.Join(egressCommands(t, dir), "\n")
	for _, want := range []string{
		"network create --internal --label io.runquill.egress=network --label io.runquill.egress.pool=default --label io.runquill.worker=builder runquill-egress-default",
		"create --name " + proxy + " --label io.runquill.egress=proxy --label io.runquill.egress.pool=default --label io.runquill.worker=builder",
		// The worker runs the proxy from its own image and adds its own registry mirror.
		"--env RUNQUILL_EGRESS_ALLOW=" + strings.Join(githubRunnerHosts, ",") + ",registry.npmjs.org,10.0.0.5 --env RUNQUILL_EGRESS_POOL=default registry.example/runquill:worker egress-proxy",
	} {
		if !strings.Contains(commands, want) {
			t.Fatalf("missing %q in:\n%s", want, commands)
		}
	}
	data, err := os.ReadFile(filepath.Join(dir, "create-"+testWorkerJob))
	if err != nil || !strings.Contains(string(data), "--label io.runquill.worker=builder --network runquill-egress-default --label io.runquill.egress.proxy="+proxy) ||
		!strings.Contains(string(data), "--env HTTPS_PROXY=http://172.30.0.2:3128") {
		t.Fatalf("worker runner create: %s (%v)", data, err)
	}
	if worker.egressKeep != (egressKeep{proxy, "runquill-egress-default"}) || !worker.egressUsed {
		t.Fatalf("worker keeps %+v", worker.egressKeep)
	}
}

func TestKubernetesModeRefusesEgress(t *testing.T) {
	t.Setenv("RUNQUILL_BACKEND", "kubernetes")
	t.Setenv("RUNQUILL_WORKER_POOLS", `{"default":{"egress":{"allow":["registry.npmjs.org"]}}}`)
	if _, err := configureRunnerRuntime(testWorkerImage); err == nil || !strings.Contains(err.Error(), "egress allowlists need Docker hosts and are not supported in Kubernetes mode") {
		t.Fatalf("Kubernetes start: %v", err)
	}
	ops := &operations{base: runnerConfiguration{runtime: &kubeRunners{}, kind: "kubernetes"}}
	_, err := ops.resolve(operationPolicy{Limit: 1, Image: testWorkerImage, PollInterval: "30s",
		Pools: workerPools{defaultWorkerPool: {Egress: &egressPolicy{Allow: []string{}}}}})
	if err == nil || err.Error() != "Runner egress allowlists need Docker workers and are unavailable in Kubernetes mode." {
		t.Fatalf("Kubernetes settings: %v", err)
	}
	if poolsSetEgress(`{"default":{"egress":null}}`) || !poolsSetEgress(`{"a":{},"b":{"egress":{}}}`) || poolsSetEgress("not json") {
		t.Fatal("poolsSetEgress")
	}
}

func TestEgressPoolsAreReportedAsExperimental(t *testing.T) {
	pools := workerPools{"build": {Egress: &egressPolicy{}}, "default": {}, "lint": {Egress: &egressPolicy{Allow: []string{"ghcr.io"}}}}
	var warnings []string
	checkExperimentalPools(pools, func(text string) { warnings = append(warnings, text) })
	if strings.Join(warnings, "\n") != `runner egress allowlist (worker pool "build" egress) is experimental and not verified in a real environment`+"\n"+
		`runner egress allowlist (worker pool "lint" egress) is experimental and not verified in a real environment` {
		t.Fatalf("doctor warnings %q", warnings)
	}
	var logs bytes.Buffer
	var logged sync.Map
	logger := slog.New(slog.NewTextHandler(&logs, nil))
	logExperimentalFeatures(logger, &logged, experimentalPoolFeatures(pools))
	logExperimentalFeatures(logger, &logged, experimentalPoolFeatures(pools))
	if count := strings.Count(logs.String(), "experimental feature enabled"); count != 2 || !strings.Contains(logs.String(), `setting="worker pool \"build\" egress"`) {
		t.Fatalf("startup warnings: %s", logs.String())
	}
}

func TestDoctorReportsTheEgressProxyAndItsRefusals(t *testing.T) {
	dir := egressTestDocker(t)
	d := egressTestHost("github.com")
	var reports, warnings []string
	report := func(name string, err error) {
		if err != nil {
			name += ": " + err.Error()
		}
		reports = append(reports, name)
	}
	warn := func(text string) { warnings = append(warnings, text) }
	checkEgress(t.Context(), d, nil, report, warn)
	if strings.Join(reports, "\n") != "egress proxy image "+egressTestImage+"\n"+`egress proxy of worker pool "build": starts with the pool's next runner` || len(warnings) != 0 {
		t.Fatalf("before the first runner: %q %q", reports, warnings)
	}

	if _, err := d.ensureEgress(t.Context()); err != nil {
		t.Fatal(err)
	}
	egressFile(t, dir, "proxy-log", `{"level":"INFO","msg":"egress proxy started"}
{"level":"WARN","msg":"egress denied","host":"evil.example.com","port":"443"}
{"level":"WARN","msg":"egress denied","host":"pypi.org","port":"443"}
{"level":"WARN","msg":"egress denied","host":"pypi.org","port":"443"}
not json
`)
	reports, warnings = nil, nil
	checkEgress(t.Context(), d, nil, report, warn)
	if reports[1] != "egress proxy "+d.egressProxyName()+" on network runquill-egress-build at 172.30.0.2" ||
		len(warnings) != 1 || !strings.Contains(warnings[0], `egress proxy of worker pool "build" on local refused 3 requests in the last 24 hours: pypi.org (2), evil.example.com (1)`) {
		t.Fatalf("with refusals: %q %q", reports, warnings)
	}
	if !slices.Contains(egressCommands(t, dir), "logs --since 24h0m0s "+d.egressProxyName()) {
		t.Fatal("doctor did not read the proxy log")
	}

	egressFile(t, dir, "missing-image", egressTestImage)
	reports = nil
	checkEgress(t.Context(), d, nil, report, warn)
	if !strings.Contains(reports[0], "load "+egressTestImage+" on this host or set RUNQUILL_EGRESS_PROXY_IMAGE") {
		t.Fatalf("missing image: %q", reports)
	}
	total, hosts := describeEgressDenials(map[string]int{"a": 1, "b": 1, "c": 1, "d": 1, "e": 1, "f": 9, "g": 1})
	if total != 15 || hosts != "f (9), a (1), b (1), c (1), d (1), 2 more" {
		t.Fatalf("describe: %d %q", total, hosts)
	}
}

// TestDockerEgressRunner starts a Docker-in-Docker runner of an egress pool on the local engine and checks,
// from inside it, what the runner, its inner dockerd and a job container can reach. It needs internet
// access, a runner image built from this checkout and an image with this checkout's runquill binary.
func TestDockerEgressRunner(t *testing.T) {
	image, proxyImage := os.Getenv("RUNQUILL_TEST_DOCKER_IMAGE"), os.Getenv("RUNQUILL_TEST_EGRESS_PROXY_IMAGE")
	if image == "" || proxyImage == "" {
		t.Skip("set RUNQUILL_TEST_DOCKER_IMAGE to a locally built runner image and RUNQUILL_TEST_EGRESS_PROXY_IMAGE to a manager image")
	}
	dir := t.TempDir()
	suffix := time.Now().UnixNano()
	tag := fmt.Sprintf("runquill-egress-smoke:%d", suffix)
	name := fmt.Sprintf("runquill-%d-0123456789ab", suffix%1_000_000)
	for file, content := range map[string]string{
		"Dockerfile": "FROM " + image + "\nCOPY --chmod=755 run.sh /home/runner/run.sh\n",
		"run.sh": `#!/bin/bash
set -euxo pipefail
test "$(id -un)" = runner
test "$https_proxy" = "$HTTPS_PROXY" && test "$http_proxy" = "$HTTPS_PROXY"
# The runner reaches an allowed host through the proxy, and nothing else.
test "$(curl -sS -m 20 -o /dev/null -w '%{http_code}' https://api.github.com/zen)" = 200
if curl -sS -m 20 -o /dev/null https://example.com 2>err; then exit 1; fi
grep 'CONNECT tunnel failed, response 403' err
if curl -sS -m 10 --noproxy '*' -o /dev/null https://api.github.com/zen; then exit 1; fi
if curl -sS -m 10 --noproxy '*' -o /dev/null https://1.1.1.1; then exit 1; fi
# The inner dockerd pulls through the proxy, and the Docker CLI hands the proxy to job containers.
grep '"httpsProxy":"'"$HTTPS_PROXY"'"' ~/.docker/config.json
docker pull -q busybox:1.37.0
test "$(docker run --rm busybox:1.37.0 sh -c 'echo $https_proxy')" = "$HTTPS_PROXY"
if docker run --rm busybox:1.37.0 wget -q -O /dev/null http://example.com 2>err; then exit 1; fi
grep '403 Forbidden' err
if docker run --rm busybox:1.37.0 sh -c 'unset http_proxy HTTP_PROXY; wget -q -T 10 -O /dev/null http://example.com'; then exit 1; fi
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
	d := docker{image: tag, pool: fmt.Sprintf("smoke-%d", suffix%1_000_000), egress: &egressConfig{
		// Docker Hub serves layers from storage that depends on the region: CloudFront under docker.com,
		// S3 for GitHub-hosted runners, or Cloudflare R2.
		allow: []string{"api.github.com", "*.docker.io", "*.docker.com", "docker-images-prod.s3.dualstack.us-east-1.amazonaws.com",
			"*.r2.cloudflarestorage.com"}, image: proxyImage}}
	t.Cleanup(func() {
		d.remove(context.Background(), name)
		if err := d.sweepEgress(context.Background(), "", ""); err != nil {
			t.Errorf("remove the egress proxy and network: %v", err)
		}
		dockerCommand(context.Background(), nil, "image", "rm", tag)
	})
	if err := d.start(ctx, name, "test-config"); err != nil {
		t.Fatal(err)
	}
	exit, err := exec.CommandContext(ctx, "docker", "wait", name).CombinedOutput()
	logs, _ := exec.Command("docker", "logs", "--tail", "200", name).CombinedOutput()
	denied, deniedErr := d.egressDenials(ctx, d.egressProxyName(), time.Hour)
	if err != nil || strings.TrimSpace(string(exit)) != "0" {
		t.Fatalf("runner exit=%s, error=%v, proxy refusals %v\n%s", exit, err, denied, logs)
	}
	if deniedErr != nil || denied["example.com"] < 2 || denied["api.github.com"] != 0 {
		t.Fatalf("proxy refusals %v (%v)", denied, deniedErr)
	}
	t.Logf("runner output:\n%s", logs)
}
