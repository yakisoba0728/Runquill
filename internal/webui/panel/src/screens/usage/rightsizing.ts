// Applying a right-sizing suggestion (job_resources.go rightsizingResource.suggest): a pool group's suggested limits go
// to the pool's cpus and memory_mib, or to its runner size's, through PUT /api/settings, the same save, role check
// (admin) and audit entry (settings.update) as the Settings screen. Only what a suggestion changes is written.
import type { Policy, Settings } from "../settings/draft";
import type { RightsizingGroup } from "../../types";

export interface LimitChange {
  resource: "cpu" | "memory";
  /** The saved limit: cores or MiB, 0 for none. */
  from: number;
  to: number;
}

export interface ApplyTarget {
  pool: string;
  size?: string;
  changes: LimitChange[];
}

/**
 * What applying a pool group's suggestions would change in the saved settings, or null when there is nothing to apply:
 * no suggestion, a limit already at it, Kubernetes, no worker pools, or a pool or size the settings no longer have.
 */
export function applyTarget(row: RightsizingGroup, settings: Settings | null | undefined): ApplyTarget | null {
  if (!settings || settings.backend !== "docker" || !row.pool) return null;
  const pool = settings.policy.worker_pools?.[row.pool];
  if (!pool) return null;
  const size = row.size ? pool.sizes?.[row.size] : undefined;
  if (row.size && !size) return null;
  // A size's empty field keeps the pool's limit, which is the one its runners got.
  const current = { cpu: size?.cpus || pool.cpus || 0, memory: size?.memory_mib || pool.memory_mib || 0 };
  const changes = (["cpu", "memory"] as const).flatMap((resource) => {
    const to = row[resource]?.suggested;
    return typeof to === "number" && to > 0 && to !== current[resource] ? [{ resource, from: current[resource], to }] : [];
  });
  return changes.length ? { pool: row.pool, ...(row.size ? { size: row.size } : {}), changes } : null;
}

/** The PUT /api/settings body: the settings as read, with target's limits written to its pool or runner size. */
export function appliedPolicy(settings: Settings, target: ApplyTarget): Policy {
  const policy = settings.policy;
  const pool = { ...policy.worker_pools![target.pool] };
  const values = Object.fromEntries(target.changes.map((change) => [change.resource === "cpu" ? "cpus" : "memory_mib", change.to]));
  if (target.size) pool.sizes = { ...pool.sizes, [target.size]: { ...pool.sizes?.[target.size], ...values } };
  else Object.assign(pool, values);
  return { ...policy, worker_pools: { ...policy.worker_pools, [target.pool]: pool } };
}
