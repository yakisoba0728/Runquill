// Sample time series, incidents and notifications for the sample panel: GET /api/metrics/catalog, /api/metrics/query,
// /api/incidents, /api/incidents/{id}, /api/notify/channels, /api/notify/deliveries and /api/silences, in the server's
// shapes (metrics_api.go, incidents.go, notify_api.go, alert_silences.go). Nothing is ever sent.
//
// Every value is a function of the series, its scope and the minute it describes, so the charts stay the same when they
// are read again and only grow at the right edge. Points exist for the last 7 days only, as if the manager was installed
// a week ago; earlier buckets are null. The scenario changes the recent past: the hosts there are, an offline host, and
// the incidents.
import type { Incident, IncidentBrief, IncidentSummary } from "../types";

type Kind = "gauge" | "counter" | "latency";
interface Def { name: string; unit: string; scopes: string[]; aggs: string[]; kind: Kind }

const def = (name: string, unit: string, scopes: string[], aggs: string[], kind: Kind = "gauge"): Def => ({ name, unit, scopes, aggs, kind });
const fleetPool = ["", "pool"];
const fleetHost = ["", "host"];
const every = ["", "pool", "host"];
const avgMax = ["avg", "max"];
const percentiles = ["p50", "p95"];

// The server's built-in series and the ones notifications register (metrics_series.go, metrics_series_notify.go).
const catalog: Def[] = [
  def("queue.ready", "jobs", fleetPool, avgMax),
  def("queue.retry", "jobs", fleetPool, avgMax),
  def("queue.oldest_wait", "seconds", fleetPool, ["max"]),
  def("runners.running", "runners", every, avgMax),
  def("runners.warm_idle", "runners", every, avgMax),
  def("slots.used", "slots", fleetHost, avgMax),
  def("slots.limit", "slots", fleetHost, avgMax),
  def("slots.reserved", "slots", fleetHost, avgMax),
  def("hosts.offline", "hosts", [""], ["max"]),
  def("host.cpu_reserved", "ratio", ["host"], avgMax),
  def("host.memory_reserved", "ratio", ["host"], avgMax),
  def("jobs.finished", "jobs", ["", "pool", "repo"], ["sum"], "counter"),
  def("jobs.finished.success", "jobs", fleetPool, ["sum"], "counter"),
  def("jobs.finished.failure", "jobs", fleetPool, ["sum"], "counter"),
  def("jobs.finished.cancelled", "jobs", fleetPool, ["sum"], "counter"),
  def("jobs.finished.expired", "jobs", fleetPool, ["sum"], "counter"),
  def("latency.scheduler_wait", "seconds", fleetPool, percentiles, "latency"),
  def("latency.github_assign", "seconds", fleetPool, percentiles, "latency"),
  def("latency.execution", "seconds", fleetPool, percentiles, "latency"),
  def("github.rate_remaining", "ratio", [""], ["min"]),
  def("freshness.webhook", "seconds", [""], ["max"]),
  def("freshness.poll", "seconds", [""], ["max"]),
  def("notify.sent", "notifications", ["channel"], ["sum"], "counter"),
  def("notify.failed", "notifications", ["channel"], ["sum"], "counter"),
  def("incidents.open", "incidents", [""], ["max"]),
];

const minute = 60;
const resolutions = [
  { seconds: 60, retention_seconds: 86400, max_range_seconds: 6 * 3600 },
  { seconds: 300, retention_seconds: 7 * 86400, max_range_seconds: 7 * 86400 },
  { seconds: 3600, retention_seconds: 90 * 86400, max_range_seconds: 90 * 86400 },
];
const maxPoints = 1500;
const maxSeries = 20;
/** The sample manager started this long ago. */
const recorded = 7 * 86400;

let scenario = "first";
/** Set by sample(): the scenario the answers describe. */
export function setScenario(name: string) {
  scenario = name;
}

const hostsOf = (): { name: string; limit: number; pool: string }[] => scenario === "first"
  ? [{ name: "agent://edge-1", limit: 1, pool: "default" }, { name: "builder-east", limit: 2, pool: "build" },
    { name: "builder-west", limit: 2, pool: "build" }, { name: "local", limit: 2, pool: "default" }]
  : [{ name: "builder-west", limit: 2, pool: "build" }, { name: "local", limit: 2, pool: "default" }];

const channels = ["channel:1", "channel:2"];

/** The scopes recorded for a series, as the catalog lists them. */
function scopesOf(series: Def): string[] {
  return series.scopes.flatMap((kind) => kind === "" ? [""] : kind === "host" ? hostsOf().map((host) => "host:" + host.name)
    : kind === "pool" ? ["pool:build", "pool:default"] : kind === "channel" ? channels : kind === "repo"
      ? ["repo:garden-lab/first-workflow", "repo:garden-lab/forecast", "repo:garden-lab/papertrail", "repo:garden-lab/pattern-kit"] : []);
}

// A hash of a few integers to [0, 1): the same inputs give the same noise on every read.
function noise(...parts: number[]) {
  let x = 0x9e3779b9;
  for (const part of parts) {
    x = Math.imul(x ^ (part | 0), 0x85ebca6b);
    x = Math.imul(x ^ (x >>> 13), 0xc2b2ae35);
    x ^= x >>> 16;
  }
  return (x >>> 0) / 4294967296;
}

const hash = (text: string) => [...text].reduce((h, c) => Math.imul(h ^ c.charCodeAt(0), 16777619), 2166136261);

/** How busy the fleet is at a moment, 0 to 1: a working day in UTC, quieter at weekends, with slow drift between days. */
function load(at: number) {
  const date = new Date(at * 1000);
  const hour = date.getUTCHours() + date.getUTCMinutes() / 60;
  const weekend = [0, 6].includes(date.getUTCDay());
  const day = Math.floor(at / 86400);
  const peak = Math.exp(-(((hour - 13) / 4.5) ** 2));
  return (0.12 + 0.88 * peak) * (weekend ? 0.35 : 0.85 + 0.3 * noise(day, 7));
}

// A few busy spells a week, when jobs pile up and the wait climbs past the stall alert.
function backlog(at: number) {
  const hour = Math.floor(at / 3600);
  if (noise(hour, 11) > 0.035) return 0;
  const into = (at % 3600) / 3600;
  return Math.sin(Math.PI * into) * (2 + 4 * noise(hour, 12));
}

const offlineSince = () => (scenario === "offline" ? Date.now() / 1000 - 1260 : Infinity);

/** One stored minute (or, for a latency series, one 5-minute interval) of a series and scope. */
function sampleAt(series: string, scope: string, at: number): { value: number; n?: number } | null {
  const n = (salt: number) => noise(hash(series + scope), at / minute, salt);
  const busy = load(at);
  const fleetCap = hostsOf().reduce((sum, host) => sum + host.limit, 0);
  const demand = busy * fleetCap * (0.75 + 0.5 * n(1)) + backlog(at);
  const offline = at >= offlineSince();
  const host = scope.startsWith("host:") ? hostsOf().find((candidate) => "host:" + candidate.name === scope) : undefined;
  const share = (name: string) => {
    if (!host) return 1;
    const total = hostsOf().reduce((sum, candidate) => sum + candidate.limit, 0);
    return host.limit / total * (0.7 + 0.6 * noise(hash(name + scope), at / minute));
  };
  const running = Math.min(fleetCap - (offline ? 2 : 0), Math.round(demand));
  switch (series) {
    case "queue.ready": return { value: Math.max(0, Math.round(demand - running + (n(2) < 0.08 ? 1 : 0))) };
    case "queue.retry": return { value: n(3) < 0.04 || (scenario === "first" && at > Date.now() / 1000 - 75) ? 1 : 0 };
    case "queue.oldest_wait": {
      const queued = Math.max(0, demand - running);
      return { value: queued > 0.5 ? Math.round(30 + queued * 90 * (0.5 + n(4)) + backlog(at) * 120) : n(4) < 0.1 ? Math.round(5 + n(5) * 40) : 0 };
    }
    case "runners.running":
      return { value: host ? Math.min(host.limit, Math.round(running * share(series))) : running };
    case "runners.warm_idle": return { value: Math.max(0, (host ? 1 : 3) - Math.round(busy * 3 * n(6))) };
    case "slots.used": {
      if (!host) return { value: running + (n(7) < 0.15 ? 1 : 0) };
      if (offline && host.name === "builder-west") return { value: 0 };
      return { value: Math.min(host.limit, Math.round(running * share(series) + (n(7) < 0.1 ? 1 : 0))) };
    }
    case "slots.limit": return { value: host ? host.limit : fleetCap };
    case "slots.reserved": return { value: offline && (!host || host.name === "builder-west") ? 1 : 0 };
    case "hosts.offline": return { value: offline ? 1 : 0 };
    case "host.cpu_reserved": case "host.memory_reserved": return { value: Math.min(1, Math.round(busy * (0.5 + 0.6 * n(8)) * 100) / 100) };
    case "jobs.finished": case "jobs.finished.success": case "jobs.finished.failure": case "jobs.finished.cancelled": case "jobs.finished.expired": {
      // About one job a minute at the busiest hour. Scopes other than the fleet take a share of it.
      const rate = busy * 0.9 * (scope ? 0.4 : 1);
      const count = (n(9) < rate ? 1 : 0) + (n(10) < rate * 0.3 ? 1 : 0);
      const roll = n(11);
      const result = roll < 0.97 ? "success" : roll < 0.985 ? "failure" : roll < 0.996 ? "cancelled" : "expired";
      return { value: series === "jobs.finished" || series.endsWith("." + result) ? count : 0 };
    }
    case "latency.scheduler_wait": {
      const jobs = Math.round(busy * 5 * (0.5 + n(12)));
      if (!jobs) return null;
      const p50 = 2 + busy * 5 + n(13) * 3 + backlog(at) * 20;
      return { value: p50, n: jobs };
    }
    case "latency.github_assign": {
      const jobs = Math.round(busy * 5 * (0.5 + n(12)));
      return jobs ? { value: 2 + n(14) * 4, n: jobs } : null;
    }
    case "latency.execution": {
      const jobs = Math.round(busy * 5 * (0.5 + n(12)));
      return jobs ? { value: 140 + n(15) * 420, n: jobs } : null;
    }
    case "github.rate_remaining": return { value: Math.round((0.98 - busy * 0.35 * (0.6 + 0.4 * n(16))) * 1000) / 1000 };
    case "freshness.webhook": return { value: Math.round(10 + (1 - busy) * 600 * n(17)) };
    case "freshness.poll": return { value: Math.round(3 + 30 * n(18)) };
    case "notify.sent": return { value: n(19) < 0.004 ? 1 : 0 };
    case "notify.failed": return { value: scope === "channel:2" && n(20) < 0.001 ? 1 : 0 };
    case "incidents.open": return { value: incidentsOpenAt(at) };
  }
  return null;
}

/** p95 from p50: a long tail that grows with the backlog. */
const tail = (series: string, at: number, p50: number) =>
  series === "latency.scheduler_wait" ? p50 * (2.6 + 1.6 * noise(hash(series), at / 300, 21)) + backlog(at) * 80 : p50 * (1.8 + noise(hash(series), at / 300, 21));

/** The value of one step-wide bucket, merged from its stored points like the server does. */
function bucket(series: Def, scope: string, agg: string, start: number, step: number, resolution: number, now: number): number | null {
  const first = Math.max(start, Math.ceil((now - recorded) / resolution) * resolution);
  const last = Math.min(start + step, Math.floor(now / resolution) * resolution);
  if (first >= last) return null;
  // A bucket of many stored points reads a handful of them: enough for the shape, and cheap for a 90-day range.
  const stride = series.kind === "latency" ? 300 : Math.max(minute, Math.ceil((last - first) / 12 / minute) * minute);
  const samples: { value: number; n?: number; at: number }[] = [];
  for (let at = first; at < last; at += stride) {
    const point = sampleAt(series.name, scope, at);
    if (point) samples.push({ ...point, at });
  }
  if (!samples.length) return null;
  const values = samples.map((sample) => sample.value);
  switch (agg) {
    case "max": return Math.max(...values);
    case "min": return Math.min(...values);
    case "sum": return values.reduce((a, b) => a + b, 0) * (stride / minute);
    case "p50": case "p95": {
      const weight = samples.reduce((a, sample) => a + (sample.n ?? 1), 0);
      const total = samples.reduce((a, sample) => a + (agg === "p50" ? sample.value : tail(series.name, sample.at, sample.value)) * (sample.n ?? 1), 0);
      return Math.round(total / weight * 10) / 10;
    }
    default: return Math.round(values.reduce((a, b) => a + b, 0) / values.length * 100) / 100;
  }
}

const finest = (series: Def) => (series.kind === "latency" ? 300 : 60);
const buckets = (from: number, to: number, step: number) => Math.floor((to - 1) / step) - Math.floor(from / step) + 1;

function resolution(from: number, to: number, now: number, series: Def) {
  for (const r of resolutions) {
    if (r.seconds >= finest(series) && to - from <= r.max_range_seconds && from >= now - r.retention_seconds) return r.seconds;
  }
  return 3600;
}

class QueryError extends Error {}

/** GET /api/metrics/query: the same checks and step choice as parseMetricQuery and planMetricQuery. */
function query(params: URLSearchParams) {
  const now = Math.floor(Date.now() / 1000);
  const names = params.getAll("series");
  const defs = names.map((name) => catalog.find((candidate) => candidate.name === name));
  if (!names.length || names.length > maxSeries || defs.some((candidate) => !candidate) || new Set(names).size !== names.length) {
    throw new QueryError("Name 1 to 20 different series from GET /api/metrics/catalog.");
  }
  const asked = params.getAll("scope").length ? [...new Set(params.getAll("scope"))] : [""];
  if (asked.length > maxSeries || asked.some((scope) => defs.some((candidate) => !candidate!.scopes.includes(scope ? scope.split(":")[0] : "")))) {
    throw new QueryError("Use a scope that every requested series records.");
  }
  const to = Number(params.get("to") || now);
  const from = Number(params.get("from") || to - 6 * 3600);
  if (!(from < to) || to - from > 90 * 86400) throw new QueryError("Use from and to as Unix seconds, with from before to and at most 90 days apart.");
  const agg = params.get("agg") ?? "";
  if (agg && defs.some((candidate) => !candidate!.aggs.includes(agg))) throw new QueryError("Use an agg that every requested series supports.");
  const wanted = Number(params.get("step") || 0);
  const refs = defs.flatMap((series) => asked.flatMap((scope) => {
    const scopes = scope.endsWith("*") ? scopesOf(series!).filter((candidate) => candidate.startsWith(scope.slice(0, -1))) : [scope];
    return scopes.map((each) => ({ series: series!, scope: each }));
  }));
  const truncated = refs.length > maxSeries;
  const kept = refs.slice(0, maxSeries);
  const budget = Math.floor(maxPoints / Math.max(1, kept.length));
  const series = kept.map(({ series: each, scope: where }) => {
    const res = resolution(from, to, now, each);
    let step = wanted;
    if (!step) {
      let k = Math.max(1, Math.ceil((to - from) / (res * budget)));
      while (buckets(from, to, k * res) > budget) k++;
      step = k * res;
    } else if (step % res) {
      throw new QueryError("Use a step in seconds that is a multiple of the resolution and gives at most 1500 points.");
    }
    const use = agg || each.aggs[0];
    const start = Math.floor(from / step) * step;
    const points = Array.from({ length: buckets(from, to, step) }, (_, i): [number, number | null] =>
      [start + i * step, bucket(each, where, use, start + i * step, step, res, now)]);
    return { name: each.name, scope: where, unit: each.unit, agg: use, resolution: res, step, points };
  });
  if (series.reduce((total, each) => total + each.points.length, 0) > maxPoints) {
    throw new QueryError("Use a step in seconds that is a multiple of the resolution and gives at most 1500 points.");
  }
  return { from, to, series, ...(truncated ? { truncated: true } : {}) };
}

function metricsCatalog() {
  return {
    max_points: maxPoints, max_series: maxSeries, resolutions,
    series: catalog.map((series) => ({
      name: series.name, unit: series.unit, kind: series.kind, aggs: series.aggs, scope_kinds: series.scopes.map((kind) => kind || "fleet"),
      resolutions: resolutions.map((r) => r.seconds).filter((seconds) => seconds >= finest(series)), scopes: scopesOf(series),
    })),
  };
}

// Incidents: a week of resolved ones shared by every scenario, and each scenario's open ones.
const iso = (seconds: number) => new Date(seconds * 1000).toISOString();

interface SampleIncident { id: number; kind: Incident["kind"]; scope: string; severity: Incident["severity"]; title: string; opened: number;
  last?: number; resolved?: number; occurrences?: number; flapping?: boolean; acked?: number; detail: Incident["detail"];
  notes?: { at: number; body: string }[] }

function incidentsFor(): SampleIncident[] {
  const now = Date.now() / 1000;
  const ago = (seconds: number) => Math.floor(now - seconds);
  const past: SampleIncident[] = [
    { id: 31, kind: "queue_stalled", scope: "", severity: "warning", title: "Queue stalled", opened: ago(5.6 * 86400), resolved: ago(5.6 * 86400 - 1140),
      detail: { event: "queue_stalled", waiting_seconds: 742, threshold_seconds: 600 } },
    { id: 34, kind: "host_offline", scope: "host:builder-east", severity: "critical", title: "Host offline", opened: ago(3.2 * 86400),
      resolved: ago(3.2 * 86400 - 480), occurrences: 2, flapping: true, acked: ago(3.2 * 86400 - 120), detail: { event: "host_offline", host: "builder-east" },
      notes: [{ at: ago(3.2 * 86400 - 300), body: "Switch port flapping in rack 2. Moved the uplink; watching it." }] },
    { id: 37, kind: "job_failed", scope: "repo:garden-lab/pattern-kit", severity: "warning", title: "Job failed", opened: ago(1.4 * 86400),
      resolved: ago(1.4 * 86400 - 3600), detail: { event: "job_failed", repository: "garden-lab/pattern-kit", job: "lint", job_id: 4819,
        reason: "cancelled by @garden-admin" } },
    { id: 39, kind: "backup_failed", scope: "", severity: "critical", title: "Scheduled backup failed", opened: ago(26 * 3600), resolved: ago(26 * 3600 - 3600 * 1.5),
      acked: ago(26 * 3600 - 600), detail: { event: "backup_failed", reason: "upload to s3.example.com timed out" },
      notes: [{ at: ago(26 * 3600 - 900), body: "Object storage maintenance window. The next scheduled run should pass." },
        { at: ago(26 * 3600 - 3600 * 1.6), body: "Confirmed: the next run uploaded fine." }] },
  ];
  if (scenario === "first") {
    return [...past, { id: 42, kind: "job_failed", scope: "repo:garden-lab/forecast", severity: "warning", title: "Job failed", opened: ago(24),
      detail: { event: "job_failed", repository: "garden-lab/forecast", job: "forecast", job_id: 4825,
        reason: "The container engine reported an out-of-memory kill. Check the worker pool memory limit." },
      notes: [{ at: ago(12), body: "Same memory spike as last week. Raising the default pool limit to 6 GiB." }] }];
  }
  if (scenario === "missed") {
    return [...past, { id: 41, kind: "github_unreachable", scope: "", severity: "critical", title: "GitHub unreachable", opened: ago(3 * 3600 + 400),
      resolved: ago(3 * 3600), detail: { event: "github_unreachable", reason: "webhook deliveries stopped; polling took over", waiting_seconds: 400 } }];
  }
  return [...past, { id: 43, kind: "host_offline", scope: "host:builder-west", severity: "critical", title: "Host offline", opened: ago(1260),
    acked: ago(1080), detail: { event: "host_offline", host: "builder-west" },
    notes: [{ at: ago(1000), body: "Power cycled builder-west from the console; waiting for it to boot." }] }];
}

function incidentsOpenAt(at: number) {
  return incidentsFor().filter((incident) => incident.opened <= at && (incident.resolved ?? Infinity) > at).length;
}

function full(incident: SampleIncident): Incident {
  return {
    id: incident.id, kind: incident.kind, scope: incident.scope, severity: incident.severity, title: incident.title,
    status: incident.resolved ? "resolved" : "open", detail: incident.detail, opened_at: iso(incident.opened),
    last_seen_at: iso(incident.last ?? incident.resolved ?? incident.opened), occurrences: incident.occurrences ?? 1,
    flapping: incident.flapping ?? false,
    ...(incident.resolved ? { resolved_at: iso(incident.resolved) } : {}),
    ...(incident.acked ? { acked_by: 583231, acked_login: "garden-admin", acked_at: iso(incident.acked) } : {}),
  };
}

/** The snapshot's incident summary (IncidentSummary). */
export function incidentSummary(): IncidentSummary {
  const open = incidentsFor().filter((incident) => !incident.resolved).sort((a, b) => b.opened - a.opened);
  const rank = { critical: 3, warning: 2, info: 1 } as const;
  const top = open.reduce<Incident["severity"] | undefined>((worst, incident) => (!worst || rank[incident.severity] > rank[worst] ? incident.severity : worst), undefined);
  const recent: IncidentBrief[] = open.slice(0, 5).map((incident) => {
    const { id, kind, scope, severity, title, opened_at, last_seen_at, occurrences } = full(incident);
    return { id, kind, scope, severity, title, opened_at, last_seen_at, occurrences, acked: !!incident.acked };
  });
  return { open: open.length, ...(top ? { severity: top } : {}), recent };
}

/** GET /api/incidents: newest first, filtered like the server (incidents open at or after since, opened at or before until). */
function incidents(params: URLSearchParams) {
  const status = params.get("status");
  const since = Number(params.get("since") || 0);
  const until = Number(params.get("until") || Infinity);
  const before = Number(params.get("before") || Infinity);
  const limit = Math.min(200, Math.max(1, Number(params.get("limit") || 50)));
  const severity = params.get("severity");
  const kind = params.get("kind");
  const scope = params.get("scope");
  const list = incidentsFor()
    .filter((incident) => (!status || (status === "open") === !incident.resolved) && (incident.resolved ?? Infinity) >= since &&
      incident.opened <= until && incident.id < before && (!severity || incident.severity === severity) && (!kind || incident.kind === kind) &&
      (!scope || incident.scope === scope))
    .sort((a, b) => b.opened - a.opened || b.id - a.id);
  const page = list.slice(0, limit);
  return { incidents: page.map(full), ...(list.length > limit ? { next: page[page.length - 1].id } : {}) };
}

// The series each kind names (incidentKinds in notify_message.go).
const seriesOfKind: Record<string, string[]> = {
  queue_stalled: ["queue.oldest_wait", "queue.ready", "slots.used"], host_offline: ["hosts.offline", "slots.reserved"],
  job_failed: ["jobs.finished"], github_unreachable: ["github.rate_remaining"], launch_failing: ["queue.retry", "runners.running"],
  job_oom: ["jobs.finished.failure"], capacity_saturated: ["slots.used", "slots.limit", "queue.ready", "queue.oldest_wait"],
  warm_target_unmet: ["runners.warm_idle"], github_rate_low: ["github.rate_remaining"], job_conclusion: ["jobs.finished.failure"],
};

const admin = { id: 583231, login: "garden-admin" };

function incident(id: number) {
  const found = incidentsFor().find((candidate) => candidate.id === id);
  if (!found) return undefined;
  const notes = (found.notes ?? []).map((note, i) => ({ id: found.id * 10 + i, author: admin.id, author_login: admin.login, at: iso(note.at), body: note.body }));
  return { ...full(found), notes, series: seriesOfKind[found.kind] ?? [] };
}

// Deliveries: what each incident sent to the two channels. The Slack channel takes warnings and above, the webhook
// channel critical host, GitHub and backup incidents. The webhook failed once, for the backup incident, long ago enough
// that the status band stays calm.
function deliveries(params: URLSearchParams) {
  const rows: Record<string, unknown>[] = [];
  let id = 900;
  for (const each of incidentsFor().sort((a, b) => a.opened - b.opened)) {
    const sends = [{ at: each.opened, event: each.kind }, ...(each.resolved && !["job_failed"].includes(each.kind) ? [{ at: each.resolved, event: each.kind + "_recovered" }] : [])];
    for (const send of sends) {
      const channels = [1, ...(each.severity === "critical" ? [2] : [])];
      for (const channel of channels) {
        const failed = channel === 2 && each.id === 39 && send.event === each.kind;
        rows.push({
          id: ++id, delivery: "00000000-0000-4000-8000-" + String(id).padStart(12, "0"), channel, event: send.event, kind: each.kind,
          severity: each.severity, incident: each.id, status: failed ? "failed" : "sent", attempts: failed ? 3 : 1,
          response_code: failed ? 502 : channel === 1 ? 200 : 204, duration_ms: failed ? 10000 : 180 + (id % 7) * 40,
          ...(failed ? { error: "webhook answered 502 Bad Gateway" } : {}),
          created_at: iso(send.at + 1), updated_at: iso(send.at + (failed ? 34 : 2)),
        });
      }
    }
  }
  const statuses = params.get("status")?.split(",") ?? [];
  const channel = params.get("channel");
  const incident = params.get("incident");
  const limit = Math.min(200, Math.max(1, Number(params.get("limit") || 50)));
  const list = rows.reverse().filter((row) => (!statuses.length || statuses.includes(row.status as string))
    && (channel === null || row.channel === Number(channel)) && (incident === null || row.incident === Number(incident)));
  return { deliveries: list.slice(0, limit), ...(list.length > limit ? { next: list[limit - 1].id } : {}) };
}

// GET /api/silences: one silence in force, for a flaky repository's failures.
function silences() {
  const now = Math.floor(Date.now() / 1000);
  return [{ id: 5, kind: "job_failed", host: "", pool: "", repository: "garden-lab/pattern-kit", comment: "Flaky lint job; fix in review.",
    ends_at: iso(now + 5400), created_by: admin.id, created_at: iso(now - 1800) }];
}

// GET /api/notify/channels: the environment URL and a Slack channel.
function notifyChannels() {
  return [
    { id: 1, name: "Team Slack", kind: "slack", enabled: true, read_only: false, locale: "en", detail: "full", min_severity: "warning", kinds: [],
      format: "blocks", secrets: { webhook_url: { set: true } }, needs_secret: false },
    { id: 2, name: "On-call webhook", kind: "webhook", enabled: true, read_only: false, locale: "en", detail: "codes", min_severity: "critical",
      kinds: ["host_offline", "github_unreachable", "backup_failed"], url: "https://hooks.example.com/runquill", header_names: [],
      secrets: { signing_secret: { set: true } }, needs_secret: false },
  ];
}

/** The answers of this module, or undefined for another path. A refused query throws, like the server's 400. */
export function metricsAnswer(path: string, params: URLSearchParams): unknown {
  if (path === "/api/metrics/query") {
    try {
      return query(params);
    } catch (error) {
      if (error instanceof QueryError) return undefined;
      throw error;
    }
  }
  if (path === "/api/metrics/catalog") return metricsCatalog();
  if (path === "/api/incidents") return incidents(params);
  if (path === "/api/notify/channels") return notifyChannels();
  if (path === "/api/notify/deliveries") return deliveries(params);
  if (path === "/api/silences") return silences();
  const one = /^\/api\/incidents\/(\d+)$/.exec(path);
  if (one) return incident(Number(one[1])) ?? null;
  return undefined;
}
