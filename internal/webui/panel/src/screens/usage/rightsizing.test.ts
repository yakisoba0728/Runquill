import { describe, expect, it } from "vitest";
import type { Settings } from "../settings/draft";
import type { RightsizingGroup } from "../../types";
import { applyTarget, appliedPolicy } from "./rightsizing";

const settings = (): Settings => ({
  backend: "docker",
  webhook_enabled: true,
  policy: {
    revision: 4,
    slot_limit: 4,
    poll_interval: "30s",
    runner_image: "runner:1",
    docker_hosts: ["local"],
    host_limits: {},
    worker_pools: {
      default: { hosts: null, repositories: null, cpus: 0, memory_mib: 0, image: "" },
      build: { hosts: ["local"], repositories: null, cpus: 2, memory_mib: 4096, image: "", cache_writes: "all",
        sizes: { large: { cpus: 8 }, lean: { memory_mib: 1024, note: "kept" } } },
    },
  },
});

const group = (patch: Partial<RightsizingGroup>): RightsizingGroup => ({
  key: "build", pool: "build", jobs: 5, sampled_jobs: 5, oom_kills: 0,
  cpu: { limit: 2, peak_max: 1.9, verdict: "tight", suggested: 3.25 },
  memory: { limit: 4096, peak_max: 500, verdict: "oversized", suggested: 1024 },
  ...patch,
});

describe("right-sizing apply", () => {
  it("writes a pool's suggested limits and keeps everything else", () => {
    const target = applyTarget(group({}), settings());
    expect(target).toEqual({ pool: "build", changes: [{ resource: "cpu", from: 2, to: 3.25 }, { resource: "memory", from: 4096, to: 1024 }] });
    const policy = appliedPolicy(settings(), target!);
    expect(policy.revision).toBe(4);
    expect(policy.worker_pools!.build).toEqual({ ...settings().policy.worker_pools!.build, cpus: 3.25, memory_mib: 1024 });
    expect(policy.worker_pools!.default).toEqual(settings().policy.worker_pools!.default);
  });

  it("writes a runner size's limits, from the pool's when the size leaves one out", () => {
    const target = applyTarget(group({ key: "build large", size: "large", memory: undefined, cpu: { limit: 8, peak_max: 1, verdict: "oversized", suggested: 1.75 } }), settings());
    expect(target).toEqual({ pool: "build", size: "large", changes: [{ resource: "cpu", from: 8, to: 1.75 }] });
    expect(appliedPolicy(settings(), target!).worker_pools!.build.sizes).toEqual({ large: { cpus: 1.75 }, lean: { memory_mib: 1024, note: "kept" } });

    const lean = applyTarget(group({ key: "build lean", size: "lean", cpu: undefined, memory: { limit: 1024, peak_max: 1000, verdict: "tight", suggested: 1792 } }), settings());
    expect(lean?.changes).toEqual([{ resource: "memory", from: 1024, to: 1792 }]);
    const pool = appliedPolicy(settings(), lean!).worker_pools!.build;
    expect(pool.sizes!.lean).toEqual({ memory_mib: 1792, note: "kept" });
    expect([pool.cpus, pool.memory_mib]).toEqual([2, 4096]);
  });

  it("offers nothing it cannot apply", () => {
    const k8s = { ...settings(), backend: "kubernetes" };
    expect(applyTarget(group({}), k8s)).toBeNull();
    expect(applyTarget(group({}), undefined)).toBeNull();
    expect(applyTarget(group({ pool: undefined, key: "" }), settings())).toBeNull(); // no worker pools
    expect(applyTarget(group({ pool: "gone", key: "gone" }), settings())).toBeNull();
    expect(applyTarget(group({ size: "huge", key: "build huge" }), settings())).toBeNull();
    expect(applyTarget(group({ cpu: { limit: 2, peak_max: 1, verdict: "ok" }, memory: { limit: 4096, peak_max: 2000, verdict: "ok" } }), settings())).toBeNull();
    // Already applied: the saved limit equals the suggestion.
    expect(applyTarget(group({ cpu: { limit: 2, peak_max: 0.1, verdict: "oversized", suggested: 2 }, memory: undefined }), settings())).toBeNull();
  });
});
