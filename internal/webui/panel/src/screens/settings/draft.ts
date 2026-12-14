// The settings form's model (design §3.6), kept apart from the screen so the rules are tested: the editable draft made
// from GET /api/settings, how many list entries differ from it, and the PUT body, assembled as v1 settings.js does.
import { t } from "../../i18n";

/** A worker pool as the server stores it; fields this editor does not show (max_per_repository, cache_writes) pass through. */
export interface WorkerPool {
  hosts?: string[] | null;
  repositories?: string[] | null;
  cpus?: number;
  memory_mib?: number;
  /** Absent or 0: the default of 16384; -1: the container engine's default. */
  pids_limit?: number;
  image?: string;
  privileged?: boolean;
  cache?: boolean;
  /** Experimental: "sysbox-runc" runs Docker-in-Docker without privileged mode; absent uses the engine's default. */
  runtime?: string;
  /** Experimental: runners reach only these hosts and GitHub through a proxy; absent keeps the default network. */
  egress?: { allow?: string[] | null } | null;
  /** Keeps each repository's Docker-in-Docker images and build cache in Docker store volumes on each host. */
  docker_store?: boolean;
  /** Docker stores one repository may hold on each host; absent or 0 uses 2. */
  docker_store_volumes?: number;
  /** A runner empties a store whose images and build cache exceed this many GB; absent or 0 uses 20. */
  docker_store_max_gb?: number;
  images?: string[];
  warm?: number;
  warm_max_idle_minutes?: number;
  /** Weekly windows with another warm count, in warm_timezone (UTC when absent); warm applies outside them. */
  warm_schedule?: WarmWindow[] | null;
  warm_timezone?: string;
  /** Minutes to keep the stopped runner of a failed private-repository job for debugging; absent or 0 removes it. */
  keep_failed_minutes?: number;
  /** Kept failed runners per host; absent or 0 means 2. */
  keep_failed_max?: number;
  /** Runner sizes jobs select with size__NAME__; a field a size leaves out keeps the pool's value. */
  sizes?: Record<string, RunnerSize> | null;
  [field: string]: unknown;
}

/** One runner size (worker_pools.go runnerSize): absent or 0 keeps the pool's own limit. */
export interface RunnerSize {
  cpus?: number;
  memory_mib?: number;
  [field: string]: unknown;
}

/** A runner size as typed. */
export interface SizeRow {
  key: string;
  name: string;
  cpus: string;
  memory: string;
}

/** One warm_schedule window (warm_schedule.go): days such as mon-fri, HH:MM times, the warm count per host. */
export interface WarmWindow {
  days?: string;
  from: string;
  to: string;
  warm: number;
}

/** A warm_schedule window as typed. */
export interface WindowRow {
  key: string;
  days: string;
  from: string;
  to: string;
  warm: string;
}

export interface Policy {
  revision: number;
  slot_limit: number;
  poll_interval: string;
  runner_image: string;
  docker_hosts?: string[] | null;
  host_limits?: Record<string, number> | null;
  worker_pools?: Record<string, WorkerPool> | null;
}

export interface Settings {
  backend: string;
  webhook_enabled: boolean;
  policy: Policy;
  runner_images?: { label?: string }[] | null;
}

export interface Worker {
  key: string;
  address: string;
  limit: string;
}

export interface Pool {
  key: string;
  name: string;
  cpus: string;
  memory: string;
  /** The process limit as typed: empty keeps the default. */
  pids: string;
  warm: string;
  warmIdle: string;
  /** The warm_schedule time zone as typed: empty means UTC. */
  timezone: string;
  schedule: WindowRow[];
  sizes: SizeRow[];
  image: string;
  /** Comma-separated, as typed. */
  images: string;
  /** One per line (commas work too), as typed. */
  hosts: string;
  restrict: boolean;
  repositories: string;
  privileged: boolean;
  cache: boolean;
  /** "sysbox-runc", or empty for the engine's default runtime. */
  runtime: string;
  /** keep_failed_minutes and keep_failed_max as typed: empty is off and the default of 2. */
  keepFailed: string;
  keepFailedMax: string;
  /** Whether runners reach only the egress allowlist and GitHub. */
  egress: boolean;
  /** The egress allowlist, one host per line (commas work too), as typed. */
  egressAllow: string;
  dockerStore: boolean;
  /** Docker stores per repository and host, and their size limit in GB, as typed: empty keeps the default. */
  storeVolumes: string;
  storeMaxGB: string;
  /** The pool as loaded, so fields the editor does not show are saved back unchanged. */
  original: WorkerPool;
}

/** Text fields: useFormDirty compares them with Object.is. */
export interface FleetValues {
  slot_limit: string;
  poll_interval: string;
  runner_image: string;
  [field: string]: unknown;
}

export interface Draft {
  revision: number;
  fleet: FleetValues;
  workers: Worker[];
  pools: Pool[];
}

// v1 shows an unset (or zero) pool number as an empty box.
const text = (value: unknown) => (value ? String(value) : "");

/** The form's values for a settings answer. Call once per answer and use it for both the baseline and the edit. */
export function draftOf({ policy }: Settings): Draft {
  return {
    revision: policy.revision,
    fleet: { slot_limit: String(policy.slot_limit ?? ""), poll_interval: policy.poll_interval ?? "", runner_image: policy.runner_image ?? "" },
    workers: (policy.docker_hosts ?? []).map((address, i) => ({ key: "w" + i, address, limit: String(policy.host_limits?.[address] ?? "") })),
    pools: Object.entries(policy.worker_pools ?? {}).map(([name, pool], i) => ({
      key: "p" + i,
      name,
      cpus: text(pool.cpus),
      memory: text(pool.memory_mib),
      pids: text(pool.pids_limit),
      warm: text(pool.warm),
      warmIdle: text(pool.warm_max_idle_minutes),
      timezone: pool.warm_timezone ?? "",
      schedule: (pool.warm_schedule ?? []).map((window, j) => ({
        key: "s" + j, days: window.days ?? "", from: window.from, to: window.to, warm: String(window.warm ?? 0),
      })),
      sizes: Object.entries(pool.sizes ?? {}).map(([size, limits], j) => ({
        key: "z" + j, name: size, cpus: text(limits.cpus), memory: text(limits.memory_mib),
      })),
      image: pool.image ?? "",
      images: (pool.images ?? []).join(", "),
      hosts: (pool.hosts ?? []).join("\n"),
      restrict: Array.isArray(pool.repositories),
      repositories: (pool.repositories ?? []).join("\n"),
      privileged: pool.privileged !== false,
      cache: pool.cache === true,
      runtime: pool.runtime ?? "",
      keepFailed: text(pool.keep_failed_minutes),
      keepFailedMax: text(pool.keep_failed_max),
      egress: pool.egress != null,
      egressAllow: (pool.egress?.allow ?? []).join("\n"),
      dockerStore: pool.docker_store === true,
      storeVolumes: text(pool.docker_store_volumes),
      storeMaxGB: text(pool.docker_store_max_gb),
      original: pool,
    })),
  };
}

/** Entries added, removed or changed between two lists keyed by key (each counts once). */
export function listChanges<T extends { key: string }>(saved: readonly T[], current: readonly T[]) {
  const before = new Map(saved.map((entry) => [entry.key, JSON.stringify(entry)]));
  let n = 0;
  for (const entry of current) {
    if (before.get(entry.key) !== JSON.stringify(entry)) n++;
    before.delete(entry.key);
  }
  return n + before.size;
}

// Pool images are runner image catalogue names (runner_images.go runnerImageName).
export const runnerImageName = /^[a-z0-9][a-z0-9.-]{0,39}$/;
export const maxRunnerImages = 64;

const list = (value: string) => value.split(/[,\n]/).map((part) => part.trim()).filter(Boolean);

/** The allowed runner OS names; undefined (absent) allows every name. */
function poolImages(value: string, pool: string) {
  const names = list(value);
  if (!names.length) return undefined;
  const invalid = names.find((name) => !runnerImageName.test(name));
  if (invalid) throw new Error(t("Pool {pool}: {name} is not a runner OS name. Use 1 to 40 lowercase letters, digits, dots or hyphens.", { pool, name: invalid }));
  if (names.length > maxRunnerImages) throw new Error(t("Pool {pool} may allow at most {n} runner OS names.", { pool, n: maxRunnerImages }));
  return names;
}

// worker_pools.go: -1, 0 or 1 to maxRunnerPidsLimit.
export const maxPidsLimit = 4194304;

// kept_runners.go maxKeepFailedMinutes (seven days) and maxKeepFailedPerHost.
export const maxKeepFailedMinutes = 7 * 24 * 60;
export const maxKeepFailedPerHost = 20;

/** The pool's pids_limit: empty keeps a saved 0 or stays absent, which both mean the default. */
function pidsLimit(row: Pool) {
  const value = row.pids.trim();
  if (!value) return row.original.pids_limit === 0 ? 0 : undefined;
  const limit = Number(value);
  if (!Number.isInteger(limit) || limit < -1 || limit > maxPidsLimit) {
    throw new Error(t("Pool {pool}: the process limit must be -1, 0 or a whole number up to {n}.", { pool: row.name, n: maxPidsLimit }));
  }
  return limit;
}

// docker_store.go: docker_store_volumes 0 to 32 and docker_store_max_gb 0 to 100000, where 0 means the default.
export const maxDockerStores = 32;
export const maxDockerStoreGB = 100000;

/** A Docker store number: empty or 0 keeps the default and stays absent. */
function storeNumber(value: string, max: number, message: string, pool: string) {
  const text = value.trim();
  if (!text) return undefined;
  const n = Number(text);
  if (!Number.isInteger(n) || n < 0 || n > max) throw new Error(t(message, { pool, n: max }));
  return n || undefined;
}

/** The pool's warm_schedule; absent when it has no window. The server checks days, times, counts and overlaps. */
function warmSchedule(row: Pool): WarmWindow[] | undefined {
  if (!row.schedule.length) return undefined;
  return row.schedule.map((window) => {
    const days = window.days.trim().toLowerCase();
    return { ...(days ? { days } : {}), from: window.from, to: window.to, warm: Number(window.warm) };
  });
}

// Runner size names follow pool names (route.ValidSizeName), and a pool has at most maxRunnerSizes.
export const runnerSizeName = /^[a-z0-9][a-z0-9-]{0,31}$/;
export const maxRunnerSizes = 16;

/** The pool's sizes; absent when it has none. Each size keeps the fields this editor does not show. */
function runnerSizes(row: Pool): Record<string, RunnerSize> | undefined {
  if (!row.sizes.length) return undefined;
  if (row.sizes.length > maxRunnerSizes) throw new Error(t("Pool {pool} may define at most {n} runner sizes.", { pool: row.name, n: maxRunnerSizes }));
  const sizes: Record<string, RunnerSize> = {};
  for (const size of row.sizes) {
    const name = size.name.trim();
    if (!runnerSizeName.test(name)) {
      throw new Error(t("Pool {pool}: {name} is not a runner size name. Use 1 to 32 lowercase letters, digits or hyphens.", { pool: row.name, name }));
    }
    if (Object.hasOwn(sizes, name)) throw new Error(t("Pool {pool}: use a different name for each runner size.", { pool: row.name }));
    const cpus = Number(size.cpus) || undefined;
    const memory = Number(size.memory) || undefined;
    if (!cpus && !memory) throw new Error(t("Pool {pool}: runner size {name} needs a CPU or memory limit.", { pool: row.name, name }));
    sizes[name] = { ...row.original.sizes?.[name], cpus, memory_mib: memory };
  }
  return sizes;
}

/** The PUT /api/settings body (v1 settings.js); throws an Error with a translated message for a problem it can see. */
export function settingsBody({ revision, fleet, workers, pools }: Draft) {
  const rows = pools.map((pool) => ({ ...pool, name: pool.name.trim() }));
  if (new Set(rows.map((pool) => pool.name)).size !== rows.length) throw new Error(t("Use a different name for each worker pool."));
  const hosts = workers.map((worker) => ({ address: worker.address.trim(), limit: worker.limit.trim() }));
  return {
    revision,
    slot_limit: Number(fleet.slot_limit),
    poll_interval: fleet.poll_interval.trim(),
    runner_image: fleet.runner_image.trim(),
    docker_hosts: hosts.map((row) => row.address),
    host_limits: Object.fromEntries(hosts.filter((row) => row.limit).map((row) => [row.address, Number(row.limit)])),
    worker_pools: Object.fromEntries(rows.map((row) => [row.name, {
      ...row.original,
      hosts: list(row.hosts),
      repositories: row.restrict ? list(row.repositories) : null,
      cpus: Number(row.cpus),
      memory_mib: Number(row.memory),
      pids_limit: pidsLimit(row),
      image: row.image.trim(),
      // An absent value means the privileged default; keep it absent unless it changes.
      privileged: row.privileged ? (row.original.privileged === false ? true : row.original.privileged) : false,
      cache: row.cache,
      runtime: row.runtime || undefined,
      egress: row.egress ? { allow: list(row.egressAllow) } : undefined,
      docker_store: row.dockerStore || undefined,
      docker_store_volumes: storeNumber(row.storeVolumes, maxDockerStores, "Pool {pool}: Docker stores per repository must be a whole number up to {n}.", row.name),
      docker_store_max_gb: storeNumber(row.storeMaxGB, maxDockerStoreGB, "Pool {pool}: the Docker store size limit must be a whole number of GB up to {n}.", row.name),
      warm: Number(row.warm) || undefined,
      warm_max_idle_minutes: Number(row.warmIdle) || undefined,
      warm_schedule: warmSchedule(row),
      warm_timezone: row.timezone.trim() || undefined,
      keep_failed_minutes: Number(row.keepFailed) || undefined,
      keep_failed_max: Number(row.keepFailedMax) || undefined,
      images: poolImages(row.images, row.name),
      sizes: runnerSizes(row),
    }])),
  };
}
