package app

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func savedSettingsFixture(t *testing.T, hosts, limits, pools, saved string) (*queue, config, runnerConfiguration) {
	t.Helper()
	t.Setenv("RUNQUILL_CONTAINER_ENGINE", "docker")
	cfg := config{limit: 2, pollInterval: 30 * time.Second, runnerImage: "runquill-runner:local"}
	fleet, err := parseDockerFleet(cfg.runnerImage, hosts)
	if err != nil {
		t.Fatal(err)
	}
	hostLimits, err := fleet.limits(limits)
	if err != nil {
		t.Fatal(err)
	}
	workerPools, err := fleet.configurePools(pools)
	if err != nil {
		t.Fatal(err)
	}
	q, err := openQueue(filepath.Join(t.TempDir(), "queue.sqlite3"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { q.close() })
	if _, err := q.Exec("INSERT INTO operation_settings VALUES (1, 7, ?)", saved); err != nil {
		t.Fatal(err)
	}
	return q, cfg, runnerConfiguration{runtime: fleet, kind: "docker", hostCount: len(fleet.hosts), hostLimits: hostLimits, pools: workerPools}
}

func loadedHosts(state *operationState) []string {
	var hosts []string
	for _, host := range state.runners.runtime.(*dockerFleet).hosts {
		hosts = append(hosts, host.label())
	}
	return hosts
}

func TestSavedSettingsFollowDeployedAgentHosts(t *testing.T) {
	const saved = `{"docker_hosts":["local","ssh://deploy@build-1"],"host_limits":{"ssh://deploy@build-1":2},
		"worker_pools":{"build":{"hosts":["ssh://deploy@build-1"]}}}`
	q, cfg, base := savedSettingsFixture(t, "local,agent://worker-a", "agent://worker-a=3",
		`{"secure":{"hosts":["agent://worker-a"],"repositories":["owner/app"]}}`, saved)
	ops, err := loadOperations(t.Context(), q.DB, cfg, base)
	if err != nil {
		t.Fatalf("saved settings stopped the manager after an agent host was deployed: %v", err)
	}
	state := ops.current.Load()
	if got := loadedHosts(state); !slices.Equal(got, []string{"local", "ssh://deploy@build-1", "agent://worker-a"}) {
		t.Fatalf("hosts %v", got)
	}
	if state.policy.Revision != 7 || state.runners.hostLimits["ssh://deploy@build-1"] != 2 || state.runners.hostLimits["agent://worker-a"] != 3 {
		t.Fatalf("saved or deployed limits were lost: %+v", state.policy)
	}
	secure := state.runners.pools["secure"]
	if !slices.Equal(secure.Hosts, []string{"agent://worker-a"}) || !slices.Equal(secure.Repositories, []string{"owner/app"}) ||
		!slices.Equal(state.runners.pools["build"].Hosts, []string{"ssh://deploy@build-1"}) {
		t.Fatalf("the agent host left its deployed pool: %+v", state.runners.pools)
	}
	if len(state.adjusted) == 0 {
		t.Fatal("the adjustment was not reported")
	}
	var stored string
	if err := q.QueryRow("SELECT policy FROM operation_settings").Scan(&stored); err != nil || stored != saved {
		t.Fatalf("loading rewrote the saved settings: %q, %v", stored, err)
	}
	// The panel still cannot enroll or remove agent hosts.
	for _, hosts := range [][]string{{"local", "ssh://deploy@build-1"}, {"local", "agent://worker-a", "agent://worker-b"}} {
		policy := state.policy
		policy.Hosts, policy.HostLimits, policy.Pools = hosts, nil, nil
		if _, err := ops.resolve(policy); err == nil {
			t.Fatalf("panel settings changed agent hosts to %v", hosts)
		}
	}
}

func TestSavedSettingsDropRemovedHosts(t *testing.T) {
	const saved = `{"host_limits":{"local":1,"agent://worker-b":1},
		"worker_pools":{"only-b":{"hosts":["agent://worker-b"]},"mixed":{"hosts":["local","agent://worker-b"],"cpus":2}}}`
	q, cfg, base := savedSettingsFixture(t, "local,agent://worker-a", "", "", saved)
	ops, err := loadOperations(t.Context(), q.DB, cfg, base)
	if err != nil {
		t.Fatalf("saved settings stopped the manager after a host was removed: %v", err)
	}
	state := ops.current.Load()
	if got := loadedHosts(state); !slices.Equal(got, []string{"local", "agent://worker-a"}) {
		t.Fatalf("hosts %v", got)
	}
	if _, ok := state.runners.hostLimits["agent://worker-b"]; ok || state.runners.hostLimits["local"] != 1 {
		t.Fatalf("limits %v", state.runners.hostLimits)
	}
	if _, ok := state.runners.pools["only-b"]; ok || !slices.Equal(state.runners.pools["mixed"].Hosts, []string{"local"}) ||
		state.runners.pools["mixed"].CPUs != 2 {
		t.Fatalf("pools %+v", state.runners.pools)
	}
}

func TestUnusableSavedSettingsStillStopTheManager(t *testing.T) {
	// Starting with the deployment settings instead would drop saved pool restrictions.
	q, cfg, base := savedSettingsFixture(t, "local", "", "", `{"slot_limit":0,"docker_hosts":["ftp://nowhere"]}`)
	if _, err := loadOperations(t.Context(), q.DB, cfg, base); err == nil || !strings.Contains(err.Error(), "load saved operation settings") {
		t.Fatalf("unusable saved settings were accepted: %v", err)
	}
}

// A slot limit or pool CPU share saved before their bounds existed must not stop the manager: it
// starts with the value fitted, reports it, and the panel refuses to save it again.
func TestSavedSettingsFitSlotLimitAndPoolCPUs(t *testing.T) {
	const saved = `{"slot_limit":1000000000000,"worker_pools":{"fine":{"hosts":["local"],"cpus":0.0123456789}}}`
	q, cfg, base := savedSettingsFixture(t, "local", "", "", saved)
	ops, err := loadOperations(t.Context(), q.DB, cfg, base)
	if err != nil {
		t.Fatalf("saved settings stopped the manager: %v", err)
	}
	state := ops.current.Load()
	if state.policy.Limit != maxSlotLimit || state.runners.pools["fine"].CPUs != 0.02 {
		t.Fatalf("saved settings were not fitted: limit %d, pools %+v", state.policy.Limit, state.runners.pools)
	}
	adjusted := strings.Join(state.adjusted, "; ")
	if !strings.Contains(adjusted, "lowered slot_limit from 1000000000000 to 1000") ||
		!strings.Contains(adjusted, "rounded worker_pools[fine].cpus from 0.0123456789 up to 0.02") {
		t.Fatalf("adjustments not reported: %q", adjusted)
	}
	for _, test := range []struct {
		limit int
		cpus  float64
		want  string
	}{
		{maxSlotLimit + 1, 1, "Enter a slot limit of at most 1000."},
		{1 << 40, 1, "Enter a slot limit of at most 1000."},
		{maxSlotLimit, 0.0123456789, "with at most two decimal places"},
		{maxSlotLimit, 1.125, "with at most two decimal places"},
		{maxSlotLimit, 1.25, ""},
		{maxSlotLimit, 0.29, ""},
	} {
		policy := state.policy
		policy.Limit = test.limit
		policy.Pools = workerPools{"fine": {Hosts: []string{"local"}, CPUs: test.cpus}}
		_, err := ops.resolve(policy)
		if test.want == "" && err != nil || test.want != "" && (err == nil || !strings.Contains(err.Error(), test.want)) {
			t.Errorf("limit %d cpus %v: %v, want %q", test.limit, test.cpus, err, test.want)
		}
	}
}

func TestRunnerLimitIsBounded(t *testing.T) {
	// Values above the cap worked before it existed, so they are lowered instead of stopping the manager.
	for value, want := range map[string]int{"1": 1, "1000": 1000, "1001": 1000, "1000000000000": 1000, "0": 0, "-1": 0, "x": 0} {
		t.Setenv("RUNQUILL_MAX_RUNNERS", value)
		limit, err := runnerLimit()
		if limit != want || (want == 0) != (err != nil) || err != nil && !strings.Contains(err.Error(), "from 1 to 1000") {
			t.Errorf("RUNQUILL_MAX_RUNNERS=%s: %d, %v; want %d", value, limit, err, want)
		}
	}
}

func TestEnvironmentPoolCPUsRoundUp(t *testing.T) {
	fleet, err := parseDockerFleet("runner:test", "local,ssh://ci@build1,ssh://ci@build2")
	if err != nil {
		t.Fatal(err)
	}
	pools, err := fleet.configurePools(`{"default":{"cpus":1.125},"fine":{"hosts":["ssh://ci@build1"],"cpus":0.0123456789},"even":{"hosts":["ssh://ci@build2"],"cpus":1.5}}`)
	if err != nil {
		t.Fatalf("RUNQUILL_WORKER_POOLS with precise cpus stopped the manager: %v", err)
	}
	for name, want := range map[string]float64{"default": 1.13, "fine": 0.02, "even": 1.5} {
		if got := pools[name].CPUs; got != want {
			t.Errorf("pool %s cpus = %v, want %v", name, got, want)
		}
	}
}

func TestSlotLimitMessageNamesTheCap(t *testing.T) {
	if want := fmt.Sprintf("Enter a slot limit of at most %d.", maxSlotLimit); slotLimitMessage != want {
		t.Fatalf("slotLimitMessage = %q, want %q", slotLimitMessage, want)
	}
}
