// Monitoring and incident actions (panel-v3.md §5.4, §5.5), the parts without React: the default dashboards and their
// check against GET /api/metrics/catalog, the explorer's address, the compared period, the CSV, the link that hands a
// condition to the alert rules screen, and the silence an incident's buttons send.
import type { SeriesQuery } from "./series";
import type { Incident, MetricCatalogSeries } from "./types";

export type PanelChart = "line" | "stacked" | "bars" | "heatmap";

export interface PanelQuery extends SeriesQuery {
  /** English i18n key for the legend; a KIND:* query names each line by its scope instead. */
  label?: string;
}

export interface DashboardPanel {
  id: string;
  /** English i18n key. */
  title: string;
  chart: PanelChart;
  /** A heat map reads the first query's scopes, each over the same scope of the second (the limit) when there is one. */
  queries: PanelQuery[];
  /** A limit line, in the series' unit. */
  threshold?: { value: number; label: string; fill: "above" | "below" };
}

export interface Dashboard {
  id: string;
  /** English i18n key. */
  title: string;
  panels: DashboardPanel[];
}

/** The stall alert's default (RUNQUILL_NOTIFY_STALL_AFTER). */
const stallSeconds = 600;

const percentiles = (series: string): PanelQuery[] => [{ series, agg: "p50", label: "p50" }, { series, agg: "p95", label: "p95" }];

/** The built-in dashboards (§5.4). Every query names a series, aggregation and scope kind of the catalog. */
export const dashboards: Dashboard[] = [
  { id: "fleet", title: "Fleet overview", panels: [
    { id: "queue", title: "Queued jobs", chart: "stacked", queries: [{ series: "queue.ready", label: "Ready" }, { series: "queue.retry", label: "Retrying" }] },
    { id: "runners", title: "Runners", chart: "line", queries: [{ series: "runners.running", label: "Running" }, { series: "runners.warm_idle", label: "Idle warm runners" }] },
    { id: "slots", title: "Slots", chart: "line", queries: [{ series: "slots.used", label: "In use" }, { series: "slots.reserved", label: "Reserved" },
      { series: "slots.limit", label: "Limit" }] },
    { id: "throughput", title: "Finished jobs by result", chart: "bars", queries: [{ series: "jobs.finished.success", label: "Succeeded" },
      { series: "jobs.finished.failure", label: "Failed" }, { series: "jobs.finished.cancelled", label: "Cancelled" }, { series: "jobs.finished.expired", label: "Expired" }] },
  ] },
  { id: "latency", title: "Wait times", panels: [
    { id: "scheduler", title: "Scheduler wait p50 and p95", chart: "line", queries: percentiles("latency.scheduler_wait"),
      threshold: { value: stallSeconds, label: "Stall alert", fill: "above" } },
    { id: "assign", title: "GitHub assignment p50 and p95", chart: "line", queries: percentiles("latency.github_assign") },
    { id: "execution", title: "Execution p50 and p95", chart: "line", queries: percentiles("latency.execution") },
    { id: "pools", title: "Scheduler wait p95 by pool", chart: "line", queries: [{ series: "latency.scheduler_wait", scope: "pool:*", agg: "p95" }],
      threshold: { value: stallSeconds, label: "Stall alert", fill: "above" } },
    { id: "oldest", title: "Longest wait by pool", chart: "line", queries: [{ series: "queue.oldest_wait", scope: "pool:*" }] },
  ] },
  { id: "hosts", title: "Hosts", panels: [
    { id: "slots", title: "Slot use per host", chart: "heatmap", queries: [{ series: "slots.used", scope: "host:*", agg: "max" }, { series: "slots.limit", scope: "host:*", agg: "max" }] },
    { id: "cpu", title: "CPU reserved per host", chart: "heatmap", queries: [{ series: "host.cpu_reserved", scope: "host:*", agg: "max" }] },
    { id: "offline", title: "Offline hosts", chart: "line", queries: [{ series: "hosts.offline", label: "Offline hosts" }] },
  ] },
  { id: "github", title: "GitHub", panels: [
    { id: "rate", title: "GitHub rate limit left", chart: "line", queries: [{ series: "github.rate_remaining", label: "Lowest share left" }],
      threshold: { value: 0.1, label: "Rate alert", fill: "below" } },
    { id: "freshness", title: "Webhook and poll freshness", chart: "line", queries: [{ series: "freshness.webhook", label: "Since last webhook" },
      { series: "freshness.poll", label: "Since last poll" }] },
  ] },
  { id: "notifications", title: "Notifications", panels: [
    { id: "sent", title: "Notifications delivered per channel", chart: "bars", queries: [{ series: "notify.sent", scope: "channel:*" }] },
    { id: "failed", title: "Notifications failed per channel", chart: "bars", queries: [{ series: "notify.failed", scope: "channel:*" }] },
    { id: "open", title: "Open incidents", chart: "line", queries: [{ series: "incidents.open", label: "Open incidents" }] },
  ] },
];

/** The explorer's tab, next to the dashboards: #/monitor/explore. */
export const explorerId = "explore";

/** "" (the fleet) → fleet, pool:build → pool, pool:* → pool. */
export const scopeKind = (scope = "") => (scope ? scope.split(":")[0] : "fleet");

/** Why the catalog cannot answer a query, or null when it can. */
export function checkQuery(query: SeriesQuery, catalog: readonly MetricCatalogSeries[]): string | null {
  const series = catalog.find((each) => each.name === query.series);
  if (!series) return query.series + ": not in the catalog";
  if (query.agg && !series.aggs.includes(query.agg)) return query.series + ": no " + query.agg + " aggregation";
  if (!(series.scope_kinds as string[]).includes(scopeKind(query.scope))) return query.series + ": not recorded per " + scopeKind(query.scope);
  return null;
}

/** Everything wrong with a set of dashboards: unknown series, aggregations or scopes, empty panels, repeated ids. */
export function checkDashboards(list: readonly Dashboard[], catalog: readonly MetricCatalogSeries[]): string[] {
  const problems: string[] = [];
  const ids = new Set<string>();
  for (const dashboard of list) {
    if (ids.has(dashboard.id) || dashboard.id === explorerId) problems.push("dashboard " + dashboard.id + ": id taken");
    ids.add(dashboard.id);
    const panels = new Set<string>();
    for (const panel of dashboard.panels) {
      const where = dashboard.id + "/" + panel.id;
      if (panels.has(panel.id)) problems.push(where + ": id taken");
      panels.add(panel.id);
      if (!panel.queries.length) problems.push(where + ": no queries");
      if (panel.chart === "heatmap" && panel.queries.some((query) => !query.scope?.endsWith(":*"))) problems.push(where + ": a heat map reads KIND:* scopes");
      for (const query of panel.queries) {
        const problem = checkQuery(query, catalog);
        if (problem) problems.push(where + ": " + problem);
      }
    }
  }
  return problems;
}

/** The dashboard with only the panels this manager's catalog can answer (an older manager may lack a series). */
export const available = (dashboard: Dashboard, catalog: readonly MetricCatalogSeries[]): Dashboard =>
  ({ ...dashboard, panels: dashboard.panels.filter((panel) => panel.queries.every((query) => !checkQuery(query, catalog))) });

// The explorer's address: #/monitor/explore?series=…&scope=a,b&agg=…&compare=day&op=>&threshold=…

export const compares = ["none", "day", "week"] as const;
export type Compare = (typeof compares)[number];
export const ops = [">", ">=", "<", "<="] as const;
export type Op = (typeof ops)[number];

/** The most scopes the explorer lays over each other. */
export const maxOverlay = 6;

export interface Explore {
  series: string;
  /** "" is the fleet. */
  scopes: string[];
  agg: string;
  compare: Compare;
  op: Op;
  threshold: number | null;
}

export const defaultSeries = "queue.ready";

/** The explorer's state from its address, every value checked against the catalog. */
export function readExplore(params: URLSearchParams, catalog: readonly MetricCatalogSeries[]): Explore | null {
  const series = catalog.find((each) => each.name === params.get("series")) ?? catalog.find((each) => each.name === defaultSeries) ?? catalog[0];
  if (!series) return null;
  const offered = scopesOf(series);
  const asked = params.get("scope");
  let scopes = asked === null ? [] : [...new Set(asked.split(","))].filter((scope) => offered.includes(scope)).slice(0, maxOverlay);
  if (!scopes.length) scopes = [offered[0] ?? ""];
  const agg = series.aggs.includes(params.get("agg") ?? "") ? params.get("agg")! : series.aggs[0] ?? "";
  const compare = (compares as readonly string[]).includes(params.get("compare") ?? "") ? params.get("compare") as Compare : "none";
  const op = (ops as readonly string[]).includes(params.get("op") ?? "") ? params.get("op") as Op : ">";
  const raw = params.get("threshold");
  const threshold = raw !== null && raw.trim() !== "" && Number.isFinite(Number(raw)) ? Number(raw) : null;
  return { series: series.name, scopes, agg, compare, op, threshold };
}

/** The scopes the explorer offers for a series: the fleet first when it is recorded there, then the recorded scopes. */
export function scopesOf(series: MetricCatalogSeries): string[] {
  const recorded = series.scopes.filter((scope) => scope !== "");
  return series.scope_kinds.includes("fleet") ? ["", ...recorded] : recorded;
}

/** The explorer for one series, as a KPI tile or a dashboard panel opens it. */
export function exploreHref(query: SeriesQuery) {
  const params = new URLSearchParams({ series: query.series });
  if (query.scope && !query.scope.endsWith("*")) params.set("scope", query.scope);
  if (query.agg) params.set("agg", query.agg);
  return "#/monitor/" + explorerId + "?" + params;
}

/** How far back the compared period lies, in ms. */
export const compareOffset: Record<Compare, number> = { none: 0, day: 86_400_000, week: 7 * 86_400_000 };

/** The compared period of a range (ms): the same span, `compare` earlier. Null without a comparison. */
export function previousRange(range: { from: number; to: number }, compare: Compare): { from: number; to: number } | null {
  const offset = compareOffset[compare];
  return offset ? { from: range.from - offset, to: range.to - offset } : null;
}

/** A compared period's points moved onto the current range's times. */
export const shiftPoints = (points: [number, number | null][], compare: Compare): [number, number | null][] =>
  points.map(([at, value]) => [at + compareOffset[compare] / 1000, value]);

/** The alert rules screen with the explorer's condition filled in (P4b reads it). The fleet leaves scope out. */
export function ruleHref(rule: { series: string; scope: string; agg: string; op: Op; threshold: number }) {
  const params = new URLSearchParams({ series: rule.series });
  if (rule.scope) params.set("scope", rule.scope);
  params.set("agg", rule.agg);
  params.set("op", rule.op);
  params.set("threshold", String(rule.threshold));
  return "#/alerts/rules?" + params;
}

// CSV (RFC 4180): a field with a comma, quote or line break is quoted, quotes doubled. Text a spreadsheet would run as a
// formula (=, +, -, @ first) is prefixed with an apostrophe; numbers are written as they are.
function field(value: string | number | null | undefined) {
  if (value === null || value === undefined) return "";
  if (typeof value === "number") return Number.isFinite(value) ? String(value) : "";
  const text = /^[=+\-@\t\r]/.test(value) ? "'" + value : value;
  return /[",\r\n]/.test(text) ? '"' + text.replace(/"/g, '""') + '"' : text;
}

export const csv = (rows: (string | number | null | undefined)[][]) => rows.map((row) => row.map(field).join(",")).join("\r\n") + "\r\n";

/** One row per time (ISO, UTC) with a column per series, empty where a series has no value. */
export function seriesCsv(columns: { label: string; points: [number, number | null][] }[]): string {
  const times = [...new Set(columns.flatMap((column) => column.points.map(([at]) => at)))].sort((a, b) => a - b);
  const byTime = columns.map((column) => new Map(column.points));
  return csv([
    ["time", ...columns.map((column) => column.label)],
    ...times.map((at) => [new Date(at * 1000).toISOString(), ...byTime.map((values) => values.get(at) ?? null)]),
  ]);
}

// Incidents.

/** The values an incident scope names: "host:b-1 image:ref" → { host: "b-1", image: "ref" }. The first of each wins. */
export function scopeParts(scope: string): Record<string, string> {
  const parts: Record<string, string> = {};
  for (const token of scope.split(/\s+/)) {
    const at = token.indexOf(":");
    if (at > 0 && !(token.slice(0, at) in parts)) parts[token.slice(0, at)] = token.slice(at + 1);
  }
  return parts;
}

/** What an incident is about, as the server matches silences: the detail's host, pool and repository, else the scope's. */
export function incidentTarget(incident: Pick<Incident, "scope" | "detail">) {
  const parts = scopeParts(incident.scope);
  return {
    host: incident.detail.host || parts.host || "",
    pool: incident.detail.pool || parts.pool || "",
    repository: incident.detail.repository || parts.repo || "",
  };
}

/** The silence buttons (§5.5): English i18n keys and the duration sent. */
export const silencePresets = [
  { duration: "30m", label: "30 minutes" },
  { duration: "1h", label: "1 hour" },
  { duration: "4h", label: "4 hours" },
] as const;

/** The API's bounds: 1 minute to 720 hours (30 days). */
const maxSilenceMinutes = 720 * 60;

/** A duration the API takes for an amount of minutes, hours or days, or null when it is not a whole amount in bounds. */
export function customDuration(amount: number, unit: "m" | "h" | "d"): string | null {
  if (!Number.isInteger(amount) || amount < 1) return null;
  const minutes = amount * (unit === "m" ? 1 : unit === "h" ? 60 : 1440);
  if (minutes > maxSilenceMinutes) return null;
  return unit === "m" ? amount + "m" : (unit === "h" ? amount : amount * 24) + "h";
}

/** POST /api/silences for one incident: its kind and what it is about, so its repeats (and only alike ones) wait. */
export function silenceBody(incident: Pick<Incident, "kind" | "scope" | "detail">, duration: string, comment = "") {
  const target = incidentTarget(incident);
  return {
    kind: incident.kind,
    ...(target.host ? { host: target.host } : {}),
    ...(target.pool ? { pool: target.pool } : {}),
    ...(target.repository ? { repository: target.repository } : {}),
    duration,
    ...(comment.trim() ? { comment: comment.trim() } : {}),
  };
}

/** Whether a silence holds the incident back, as the server decides (alertMatcher.matches). */
export function silenceMatches(silence: { kind: string; host: string; pool: string; repository: string }, incident: Pick<Incident, "kind" | "scope" | "detail">) {
  const target = incidentTarget(incident);
  return (!silence.kind || silence.kind === incident.kind) && (!silence.host || silence.host === target.host) &&
    (!silence.pool || silence.pool === target.pool) && (!silence.repository || silence.repository.toLowerCase() === target.repository.toLowerCase());
}

/** The span an incident's charts show: from before it opened to after it ended (or now), at least 30 minutes each side. */
export function incidentWindow(incident: Pick<Incident, "opened_at" | "resolved_at">, now: number) {
  const opened = Date.parse(incident.opened_at);
  const end = incident.resolved_at ? Date.parse(incident.resolved_at) : now;
  const pad = Math.max(30 * 60_000, (end - opened) / 4);
  return { from: opened - pad, to: Math.min(now, end + pad) };
}

/** The query that charts one of an incident's series: at the incident's host, pool or repository when recorded there. */
export function incidentQuery(name: string, incident: Pick<Incident, "scope" | "detail">, catalog: readonly MetricCatalogSeries[]): SeriesQuery | null {
  const series = catalog.find((each) => each.name === name);
  if (!series) return null;
  const target = incidentTarget(incident);
  const kinds = series.scope_kinds as string[];
  if (target.host && kinds.includes("host")) return { series: name, scope: "host:" + target.host };
  if (target.pool && kinds.includes("pool")) return { series: name, scope: "pool:" + target.pool };
  if (target.repository && kinds.includes("repo") && series.scopes.includes("repo:" + target.repository)) return { series: name, scope: "repo:" + target.repository };
  if (kinds.includes("fleet")) return { series: name };
  if (kinds.includes("channel")) return { series: name, scope: "channel:*" };
  return null;
}
