import { describe, expect, it } from "vitest";
import { draftOf, listChanges, settingsBody, type Settings } from "./draft";

const settings = (): Settings => ({
  backend: "docker",
  webhook_enabled: true,
  policy: {
    revision: 7,
    slot_limit: 4,
    poll_interval: "30s",
    runner_image: "ghcr.io/x/runner:v1",
    docker_hosts: ["local", "agent://edge-1"],
    host_limits: { local: 2 },
    worker_pools: {
      build: { hosts: ["local"], repositories: null, cpus: 2, memory_mib: 4096, image: "", cache: true, cache_writes: "default_branch",
        max_per_repository: 3, warm: 2, warm_max_idle_minutes: 30, images: ["ubuntu22.04"] },
      lint: { hosts: [], repositories: ["o/r"], cpus: 1, memory_mib: 512, pids_limit: -1, image: "img", privileged: false },
    },
  },
});

describe("settings draft", () => {
  it("has no changes right after a load", () => {
    const draft = draftOf(settings());
    expect(listChanges(draft.workers, draft.workers) + listChanges(draft.pools, draft.pools)).toBe(0);
    // Two answers of the same settings make equal drafts (the baseline after a save).
    expect(JSON.stringify(draftOf(settings()))).toBe(JSON.stringify(draft));
  });

  it("counts added, removed and changed entries once each", () => {
    const { workers } = draftOf(settings());
    const edited = [{ ...workers[0], limit: "3" }, { key: "new", address: "ssh://b", limit: "" }];
    expect(listChanges(workers, edited)).toBe(3); // local changed, edge-1 removed, ssh://b added
    expect(listChanges(workers, [...workers])).toBe(0);
  });

  it("saves back what it loaded, pool fields it does not edit included", () => {
    const draft = draftOf(settings());
    const body = settingsBody(draft);
    expect(body).toMatchObject({ revision: 7, slot_limit: 4, poll_interval: "30s", docker_hosts: ["local", "agent://edge-1"], host_limits: { local: 2 } });
    expect(JSON.parse(JSON.stringify(body.worker_pools))).toEqual({
      build: { hosts: ["local"], repositories: null, cpus: 2, memory_mib: 4096, image: "", cache: true, cache_writes: "default_branch",
        max_per_repository: 3, warm: 2, warm_max_idle_minutes: 30, images: ["ubuntu22.04"] }, // privileged stays absent
      lint: { hosts: [], repositories: ["o/r"], cpus: 1, memory_mib: 512, pids_limit: -1, image: "img", privileged: false, cache: false },
    });
  });

  it("round-trips a warm schedule and its time zone, and drops an empty one", () => {
    const loaded = settings();
    loaded.policy.worker_pools!.build.warm_schedule = [{ days: "mon-fri", from: "09:00", to: "18:00", warm: 3 }, { from: "22:00", to: "06:00", warm: 0 }];
    loaded.policy.worker_pools!.build.warm_timezone = "Asia/Seoul";
    const draft = draftOf(loaded);
    expect(draft.pools[0].schedule.map(({ days, from, to, warm }) => [days, from, to, warm])).toEqual([
      ["mon-fri", "09:00", "18:00", "3"], ["", "22:00", "06:00", "0"],
    ]);
    expect(listChanges(draft.pools, draftOf(loaded).pools)).toBe(0);
    let pool = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools.build));
    expect(pool.warm_schedule).toEqual([{ days: "mon-fri", from: "09:00", to: "18:00", warm: 3 }, { from: "22:00", to: "06:00", warm: 0 }]);
    expect(pool.warm_timezone).toBe("Asia/Seoul");

    const edited = draftOf(loaded);
    edited.pools[0].schedule[0] = { ...edited.pools[0].schedule[0], days: " SAT,Sun ", warm: "5" };
    expect(listChanges(draft.pools, edited.pools)).toBe(1);
    expect(settingsBody(edited).worker_pools.build.warm_schedule?.[0]).toEqual({ days: "sat,sun", from: "09:00", to: "18:00", warm: 5 });

    Object.assign(edited.pools[0], { schedule: [], timezone: " " });
    pool = JSON.parse(JSON.stringify(settingsBody(edited).worker_pools.build));
    expect(pool).not.toHaveProperty("warm_schedule");
    expect(pool).not.toHaveProperty("warm_timezone");
  });

  it("round-trips runner sizes, keeps their unknown fields and drops an empty list", () => {
    const loaded = settings();
    loaded.policy.worker_pools!.build.sizes = { large: { cpus: 8, memory_mib: 16384 }, lean: { memory_mib: 1024, note: "kept" } };
    const draft = draftOf(loaded);
    expect(draft.pools[0].sizes.map(({ name, cpus, memory }) => [name, cpus, memory])).toEqual([["large", "8", "16384"], ["lean", "", "1024"]]);
    expect(draft.pools[1].sizes).toEqual([]);
    expect(listChanges(draft.pools, draftOf(loaded).pools)).toBe(0);
    let pool = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools.build));
    expect(pool.sizes).toEqual({ large: { cpus: 8, memory_mib: 16384 }, lean: { memory_mib: 1024, note: "kept" } });
    expect(JSON.parse(JSON.stringify(settingsBody(draft).worker_pools.lint))).not.toHaveProperty("sizes");

    const edited = draftOf(loaded);
    edited.pools[0].sizes[0] = { ...edited.pools[0].sizes[0], name: " huge ", cpus: "16" };
    expect(listChanges(draft.pools, edited.pools)).toBe(1);
    pool = JSON.parse(JSON.stringify(settingsBody(edited).worker_pools.build));
    expect(pool.sizes.huge).toEqual({ cpus: 16, memory_mib: 16384 });

    for (const [patch, message] of [
      [{ name: "Large" }, "Pool build: Large is not a runner size name. Use 1 to 32 lowercase letters, digits or hyphens."],
      [{ name: "lean" }, "Pool build: use a different name for each runner size."],
      [{ cpus: "", memory: "0" }, "Pool build: runner size large needs a CPU or memory limit."],
    ] as const) {
      const bad = draftOf(loaded);
      bad.pools[0].sizes[0] = { ...bad.pools[0].sizes[0], ...patch };
      expect(() => settingsBody(bad)).toThrow(message);
    }
    Object.assign(edited.pools[0], { sizes: [] });
    expect(JSON.parse(JSON.stringify(settingsBody(edited).worker_pools.build))).not.toHaveProperty("sizes");
  });

  it("keeps the privileged default absent and writes a change", () => {
    const draft = draftOf(settings());
    draft.pools[0].privileged = false;
    draft.pools[1].privileged = true;
    const pools = settingsBody(draft).worker_pools;
    expect([pools.build.privileged, pools.lint.privileged]).toEqual([false, true]);
  });

  it("round-trips the experimental runtime and leaves the default absent", () => {
    const loaded = settings();
    loaded.policy.worker_pools!.lint.runtime = "sysbox-runc";
    const draft = draftOf(loaded);
    expect(draft.pools.map((pool) => pool.runtime)).toEqual(["", "sysbox-runc"]);
    let pools = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools));
    expect(pools.build).not.toHaveProperty("runtime");
    expect(pools.lint.runtime).toBe("sysbox-runc");
    draft.pools[0].runtime = "sysbox-runc";
    draft.pools[1].runtime = "";
    expect(listChanges(draftOf(loaded).pools, draft.pools)).toBe(2);
    pools = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools));
    expect(pools.build.runtime).toBe("sysbox-runc");
    expect(pools.lint).not.toHaveProperty("runtime");
  });

  it("round-trips keeping failed runners and leaves it absent when off", () => {
    const loaded = settings();
    Object.assign(loaded.policy.worker_pools!.lint, { keep_failed_minutes: 120, keep_failed_max: 3 });
    const draft = draftOf(loaded);
    expect(draft.pools.map((pool) => [pool.keepFailed, pool.keepFailedMax])).toEqual([["", ""], ["120", "3"]]);
    let pools = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools));
    expect(pools.build).not.toHaveProperty("keep_failed_minutes");
    expect(pools.build).not.toHaveProperty("keep_failed_max");
    expect([pools.lint.keep_failed_minutes, pools.lint.keep_failed_max]).toEqual([120, 3]);
    Object.assign(draft.pools[0], { keepFailed: "60" });
    Object.assign(draft.pools[1], { keepFailed: "0", keepFailedMax: "" });
    expect(listChanges(draftOf(loaded).pools, draft.pools)).toBe(2);
    pools = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools));
    expect(pools.build.keep_failed_minutes).toBe(60);
    expect(pools.lint).not.toHaveProperty("keep_failed_minutes");
    expect(pools.lint).not.toHaveProperty("keep_failed_max");
  });

  it("round-trips the experimental egress allowlist and leaves it absent when off", () => {
    const loaded = settings();
    loaded.policy.worker_pools!.lint.egress = { allow: ["registry.npmjs.org", "*.docker.io"] };
    const draft = draftOf(loaded);
    expect(draft.pools.map(({ egress, egressAllow }) => [egress, egressAllow])).toEqual([[false, ""], [true, "registry.npmjs.org\n*.docker.io"]]);
    let pools = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools));
    expect(pools.build).not.toHaveProperty("egress");
    expect(pools.lint.egress).toEqual({ allow: ["registry.npmjs.org", "*.docker.io"] });
    Object.assign(draft.pools[0], { egress: true, egressAllow: " " });
    Object.assign(draft.pools[1], { egress: false });
    expect(listChanges(draftOf(loaded).pools, draft.pools)).toBe(2);
    pools = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools));
    // On with no host: the runners reach GitHub only.
    expect(pools.build.egress).toEqual({ allow: [] });
    expect(pools.lint).not.toHaveProperty("egress");
    draft.pools[0].egressAllow = "ghcr.io, *.docker.com\n\nregistry.npmjs.org";
    expect(settingsBody(draft).worker_pools.build.egress).toEqual({ allow: ["ghcr.io", "*.docker.com", "registry.npmjs.org"] });
  });

  it("round-trips kept Docker images and their numbers, and leaves the defaults absent", () => {
    const loaded = settings();
    Object.assign(loaded.policy.worker_pools!.build, { docker_store: true, docker_store_volumes: 4, docker_store_max_gb: 50 });
    const draft = draftOf(loaded);
    expect(draft.pools.map(({ dockerStore, storeVolumes, storeMaxGB }) => [dockerStore, storeVolumes, storeMaxGB])).toEqual([
      [true, "4", "50"], [false, "", ""],
    ]);
    let pools = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools));
    expect(pools.build).toMatchObject({ docker_store: true, docker_store_volumes: 4, docker_store_max_gb: 50 });
    for (const field of ["docker_store", "docker_store_volumes", "docker_store_max_gb"]) expect(pools.lint).not.toHaveProperty(field);
    // Turning the store off keeps its numbers for later; clearing a number returns it to the default.
    Object.assign(draft.pools[0], { dockerStore: false, storeMaxGB: " " });
    Object.assign(draft.pools[1], { dockerStore: true, storeVolumes: " 8 " });
    expect(listChanges(draftOf(loaded).pools, draft.pools)).toBe(2);
    pools = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools));
    expect(pools.build).not.toHaveProperty("docker_store");
    expect(pools.build).not.toHaveProperty("docker_store_max_gb");
    expect(pools.build.docker_store_volumes).toBe(4);
    expect(pools.lint).toMatchObject({ docker_store: true, docker_store_volumes: 8 });
    for (const storeVolumes of ["-1", "2.5", "33"]) {
      draft.pools[1].storeVolumes = storeVolumes;
      expect(() => settingsBody(draft)).toThrow("Pool lint: Docker stores per repository must be a whole number up to 32.");
    }
    draft.pools[1].storeVolumes = "0";
    expect(JSON.parse(JSON.stringify(settingsBody(draft).worker_pools.lint))).not.toHaveProperty("docker_store_volumes");
    draft.pools[1].storeMaxGB = "100001";
    expect(() => settingsBody(draft)).toThrow("Pool lint: the Docker store size limit must be a whole number of GB up to 100000.");
  });

  it("drops empty warm, OS list and unrestricted repositories, and trims", () => {
    const draft = draftOf(settings());
    Object.assign(draft.pools[0], { warm: "", warmIdle: "0", images: " ", restrict: false, repositories: "o/x", name: " build " });
    draft.workers[0].limit = "";
    const body = JSON.parse(JSON.stringify(settingsBody(draft)));
    expect(body.host_limits).toEqual({});
    expect(body.worker_pools.build).not.toHaveProperty("warm");
    expect(body.worker_pools.build).not.toHaveProperty("warm_max_idle_minutes");
    expect(body.worker_pools.build).not.toHaveProperty("images");
    expect(body.worker_pools.build.repositories).toBeNull();
  });

  it("reads lists one per line or comma-separated", () => {
    const draft = draftOf(settings());
    expect(draft.pools[0].images).toBe("ubuntu22.04");
    Object.assign(draft.pools[1], { hosts: "local\n ssh://a , ssh://b\n\n", repositories: "o/r\no/s" });
    const pool = settingsBody(draft).worker_pools.lint;
    expect([pool.hosts, pool.repositories]).toEqual([["local", "ssh://a", "ssh://b"], ["o/r", "o/s"]]);
  });

  it("refuses duplicate pool names and bad runner OS names", () => {
    const draft = draftOf(settings());
    draft.pools[1].name = "build";
    expect(() => settingsBody(draft)).toThrow("Use a different name for each worker pool.");
    draft.pools[1].name = "lint";
    draft.pools[1].images = "debian13, Ubuntu";
    expect(() => settingsBody(draft)).toThrow("Pool lint: Ubuntu is not a runner OS name.");
    draft.pools[1].images = Array.from({ length: 65 }, (_, i) => "os" + i).join(",");
    expect(() => settingsBody(draft)).toThrow("Pool lint may allow at most 64 runner OS names.");
  });

  it("edits the process limit and keeps an untouched one as saved", () => {
    const loaded = settings();
    loaded.policy.worker_pools!.build.pids_limit = 0;
    const draft = draftOf(loaded);
    expect(draft.pools.map((pool) => pool.pids)).toEqual(["", "-1"]);
    let pools = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools));
    expect([pools.build.pids_limit, pools.lint.pids_limit]).toEqual([0, -1]);
    Object.assign(draft.pools[0], { pids: " 4096 " });
    Object.assign(draft.pools[1], { pids: "" });
    pools = JSON.parse(JSON.stringify(settingsBody(draft).worker_pools));
    expect(pools.build.pids_limit).toBe(4096);
    expect(pools.lint).not.toHaveProperty("pids_limit");
    for (const pids of ["-2", "1.5", "4194305"]) {
      draft.pools[0].pids = pids;
      expect(() => settingsBody(draft)).toThrow("Pool build: the process limit must be -1, 0 or a whole number up to 4194304.");
    }
    draft.pools[0].pids = "4194304";
    expect(settingsBody(draft).worker_pools.build.pids_limit).toBe(4194304);
  });
});
