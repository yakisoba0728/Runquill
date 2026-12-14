// Alert rules (panel-v3.md §5.6, docs/notifications.md#alert-rules): GET /api/alerts/rules is one document with a
// revision; PUT replaces every saved change. The screen edits a draft of it (built-in rule changes, threshold rules,
// maintenance windows) and sends the whole draft back with the revision it read, so a save made meanwhile fails with
// 409 instead of being overwritten.
//
// A built-in rule's row shows the rule in force. Only the fields changed here are written over its saved changes, so
// the channels and anything else the screen does not edit stay as saved; "use the built-in rule" drops them all.
import { t } from "../../i18n";
import type { SeriesData } from "../../series";
import { absoluteRange } from "../../timerange";
import type { Severity } from "../../types";

export type Op = ">" | ">=" | "<" | "<=";
export const ops: Op[] = [">", ">=", "<", "<="];
export const severities: Severity[] = ["info", "warning", "critical"];

export interface AlertThresholds {
  after?: string;
  for?: string;
  window?: string;
  count?: number;
  ratio?: number;
  factor?: number;
  repositories?: string[];
}

export interface AlertOverride {
  enabled?: boolean;
  severity?: Severity;
  channels?: number[];
  cooldown?: string;
  thresholds?: AlertThresholds;
}

export interface AlertDefaultRule {
  kind: string;
  enabled: boolean;
  severity: Severity;
  channels: number[];
  cooldown: string;
  thresholds: AlertThresholds;
  override?: AlertOverride;
}

export interface AlertUserRule {
  id: number;
  name: string;
  enabled: boolean;
  series: string;
  scope: string;
  agg: string;
  op: Op;
  threshold: number;
  for: string;
  severity: Severity;
  channels: number[];
  cooldown: string;
}

export interface AlertMaintenance {
  name: string;
  days?: string;
  from: string;
  to: string;
  timezone?: string;
  kind: string;
  host: string;
  pool: string;
  repository: string;
}

export interface AlertRules {
  revision: number;
  defaults: AlertDefaultRule[];
  rules: AlertUserRule[];
  max_rules: number;
  maintenance: AlertMaintenance[];
}

/** The incident kinds and their names (the server's titles, translated in ko.server.json). */
export const kindTitles: Record<string, string> = {
  queue_stalled: "Queue stalled",
  host_offline: "Host offline",
  job_failed: "Job failed",
  backup_failed: "Scheduled backup failed",
  github_unreachable: "GitHub unreachable",
  launch_failing: "Runner launches failing",
  job_oom: "Job ran out of memory",
  image_pull_failed: "Runner image pull failed",
  capacity_saturated: "Runner capacity saturated",
  warm_target_unmet: "Warm runners below target",
  github_rate_low: "GitHub rate limit low",
  auth_failures: "Repeated authentication failures",
  backup_stale: "Scheduled backup overdue",
  cost_budget: "Cost over budget",
  job_conclusion: "Job failed on GitHub",
  audit: "Audited change",
  manager_started: "Manager started",
  rule: "Threshold rule",
};

export const kindTitle = (kind: string) => (kindTitles[kind] ? t(kindTitles[kind]) : kind);

/** The thresholds each kind reads (AlertThresholds), in the order the table shows them. */
export const thresholdNames: Record<string, (keyof AlertThresholds)[]> = {
  queue_stalled: ["after"],
  github_unreachable: ["for"],
  launch_failing: ["count", "window"],
  capacity_saturated: ["ratio", "for"],
  warm_target_unmet: ["for"],
  github_rate_low: ["ratio"],
  backup_stale: ["factor"],
  job_conclusion: ["repositories"],
};

/** English i18n keys for the threshold inputs. */
export const thresholdLabels: Record<keyof AlertThresholds, string> = {
  after: "Alert after waiting",
  for: "Lasting for",
  window: "Within",
  count: "Failures in a row",
  ratio: "Share (0 to 1)",
  factor: "Times the backup interval",
  repositories: "Repositories",
};

export interface DefaultRow {
  kind: string;
  enabled: boolean;
  severity: Severity;
  cooldown: string;
  /** Each threshold the kind reads, as text. */
  thresholds: Record<string, string>;
  /** Drop the saved changes: the built-in rule applies after saving. */
  reset: boolean;
}

export interface RuleRow {
  key: string;
  /** A saved rule's ID; absent for a new one. */
  id?: number;
  name: string;
  enabled: boolean;
  series: string;
  /** Empty for the whole fleet. */
  scope: string;
  agg: string;
  op: Op;
  threshold: string;
  for: string;
  severity: Severity;
  channels: number[];
  cooldown: string;
}

export interface WindowRow {
  key: string;
  name: string;
  days: string;
  from: string;
  to: string;
  timezone: string;
  kind: string;
  host: string;
  pool: string;
  repository: string;
}

export interface RulesDraft {
  defaults: DefaultRow[];
  rules: RuleRow[];
  maintenance: WindowRow[];
}

let added = 0;
export const newKey = (prefix: string) => prefix + "new" + ++added;

export function thresholdText(value: AlertThresholds[keyof AlertThresholds]): string {
  if (value === undefined || value === null) return "";
  return Array.isArray(value) ? value.join(", ") : String(value);
}

export function rulesDraft(doc: AlertRules): RulesDraft {
  return {
    defaults: doc.defaults.map((rule) => ({
      kind: rule.kind,
      enabled: rule.enabled,
      severity: rule.severity,
      cooldown: rule.cooldown,
      thresholds: Object.fromEntries((thresholdNames[rule.kind] ?? []).map((name) => [name, thresholdText(rule.thresholds?.[name])])),
      reset: false,
    })),
    rules: doc.rules.map((rule) => ({
      key: "r" + rule.id,
      id: rule.id,
      name: rule.name,
      enabled: rule.enabled,
      series: rule.series,
      scope: rule.scope,
      agg: rule.agg,
      op: rule.op,
      threshold: String(rule.threshold),
      for: rule.for,
      severity: rule.severity,
      channels: rule.channels ?? [],
      cooldown: rule.cooldown ?? "",
    })),
    maintenance: doc.maintenance.map((entry, i) => ({
      key: "m" + i,
      name: entry.name,
      days: entry.days ?? "",
      from: entry.from,
      to: entry.to,
      timezone: entry.timezone ?? "",
      kind: entry.kind ?? "",
      host: entry.host ?? "",
      pool: entry.pool ?? "",
      repository: entry.repository ?? "",
    })),
  };
}

const same = (a: unknown, b: unknown) => JSON.stringify(a) === JSON.stringify(b);

/** Rows added, removed or changed, matched by key. */
function listChanges<T extends { key: string }>(saved: T[], current: T[]) {
  const before = new Map(saved.map((row) => [row.key, row]));
  let count = saved.filter((row) => !current.some((other) => other.key === row.key)).length;
  for (const row of current) {
    const old = before.get(row.key);
    if (!old || !same(old, row)) count++;
  }
  return count;
}

/** How many rows differ from the saved document: the SaveBar's count. */
export function countChanges(saved: RulesDraft, draft: RulesDraft) {
  const defaults = draft.defaults.filter((row, i) => !same(row, saved.defaults[i])).length;
  return defaults + listChanges(saved.rules, draft.rules) + listChanges(saved.maintenance, draft.maintenance);
}

/** Go-style durations ("15m", "1h30m", "0s", "90s") in seconds; null when it is not one. */
export function parseDuration(text: string): number | null {
  const value = text.trim();
  if (value === "0") return 0;
  if (!/^(\d+(\.\d+)?(h|m|s))+$/.test(value)) return null;
  let seconds = 0;
  for (const [, amount, , unit] of value.matchAll(/(\d+(\.\d+)?)(h|m|s)/g)) seconds += Number(amount) * { h: 3600, m: 60, s: 1 }[unit]!;
  return seconds;
}

const clock = /^([01]\d|2[0-3]):[0-5]\d$/;

class DraftError extends Error {}

function thresholdValue(kind: string, name: keyof AlertThresholds, text: string): AlertThresholds[keyof AlertThresholds] {
  const value = text.trim();
  const what = { kind: kindTitle(kind) };
  switch (name) {
    case "count":
      if (!/^\d+$/.test(value) || Number(value) < 1 || Number(value) > 100) throw new DraftError(t("{kind}: failures in a row is a whole number from 1 to 100.", what));
      return Number(value);
    case "ratio":
      if (!(Number(value) > 0 && Number(value) <= 1)) throw new DraftError(t("{kind}: the share is a number above 0, up to 1.", what));
      return Number(value);
    case "factor":
      if (!(Number(value) >= 1 && Number(value) <= 100)) throw new DraftError(t("{kind}: the factor is a number from 1 to 100.", what));
      return Number(value);
    case "repositories":
      return value.split(/[\s,]+/).map((repo) => repo.toLowerCase()).filter(Boolean);
    default:
      if (parseDuration(value) === null) throw new DraftError(t("{kind}: write durations such as 10m or 1h30m.", what));
      return value;
  }
}

/** The changes a built-in rule's row makes, written over its saved ones; null when there are none. */
function overrideOf(rule: AlertDefaultRule, row: DefaultRow): AlertOverride | null {
  if (row.reset) return null;
  const override: AlertOverride = structuredClone(rule.override ?? {});
  if (row.enabled !== rule.enabled) override.enabled = row.enabled;
  if (row.severity !== rule.severity) override.severity = row.severity;
  if (row.cooldown.trim() !== rule.cooldown) {
    if (parseDuration(row.cooldown) === null) throw new DraftError(t("{kind}: write the cooldown as a duration such as 30m.", { kind: kindTitle(rule.kind) }));
    override.cooldown = row.cooldown.trim();
  }
  for (const name of thresholdNames[rule.kind] ?? []) {
    const text = row.thresholds[name] ?? "";
    if (text.trim() === thresholdText(rule.thresholds?.[name])) continue;
    override.thresholds = { ...override.thresholds, [name]: thresholdValue(rule.kind, name, text) };
  }
  return Object.keys(override).length ? override : null;
}

/**
 * The PUT /api/alerts/rules body for the draft, or a DraftError (its message in the page language) for the first
 * field the server would refuse.
 */
export function rulesBody(doc: AlertRules, draft: RulesDraft) {
  const defaults: Record<string, AlertOverride> = {};
  draft.defaults.forEach((row) => {
    const rule = doc.defaults.find((entry) => entry.kind === row.kind);
    const override = rule && overrideOf(rule, row);
    if (override) defaults[row.kind] = override;
  });
  const rules = draft.rules.map((row) => {
    const name = row.name.trim();
    if (!name || name.length > 100) throw new DraftError(t("Give each threshold rule a name of at most 100 characters."));
    const threshold = Number(row.threshold.trim());
    if (row.threshold.trim() === "" || !Number.isFinite(threshold)) throw new DraftError(t("{name}: the threshold is a number.", { name }));
    if (!row.series || !row.agg) throw new DraftError(t("{name}: choose a series and an aggregation.", { name }));
    const forSeconds = parseDuration(row.for || "0s");
    if (forSeconds === null || forSeconds > 86400) throw new DraftError(t("{name}: write how long it lasts as a duration up to 24h, such as 15m.", { name }));
    if (row.cooldown.trim() && parseDuration(row.cooldown) === null) throw new DraftError(t("{name}: write the cooldown as a duration such as 30m.", { name }));
    return {
      ...(row.id !== undefined ? { id: row.id } : {}),
      name,
      enabled: row.enabled,
      series: row.series,
      scope: row.scope,
      agg: row.agg,
      op: row.op,
      threshold,
      for: row.for.trim() || "0s",
      severity: row.severity,
      channels: row.channels,
      ...(row.cooldown.trim() ? { cooldown: row.cooldown.trim() } : {}),
    };
  });
  const maintenance = draft.maintenance.map((row) => {
    if (!row.name.trim() || !clock.test(row.from) || !clock.test(row.to)) {
      throw new DraftError(t("Give each maintenance window a name, and its start and end as HH:MM."));
    }
    return {
      name: row.name.trim(), days: row.days.trim(), from: row.from, to: row.to, timezone: row.timezone.trim(),
      kind: row.kind, host: row.host.trim(), pool: row.pool.trim(), repository: row.repository.trim(),
    };
  });
  return { revision: doc.revision, defaults, rules, maintenance };
}

export const met = (op: Op, value: number, threshold: number) =>
  op === ">" ? value > threshold : op === ">=" ? value >= threshold : op === "<" ? value < threshold : value <= threshold;

export interface Opening {
  /** Unix seconds of the point that opened it. */
  start: number;
  /** Unix seconds of the point that resolved it; absent while still open at the end. */
  end?: number;
}

/**
 * How often a rule would have opened over these points (MetricSeriesData points, `step` seconds apart), the way the
 * manager evaluates it (alert_eval.go): the condition must hold over consecutive points for `forSeconds`, counted to
 * the end of the last point; a missing point starts the duration over; the first point that fails resolves it.
 * The manager checks each point at the series' finest resolution, so on coarser points this is an estimate.
 */
export function previewOpenings(points: [number, number | null][], step: number, rule: { op: Op; threshold: number; forSeconds: number }): Opening[] {
  const openings: Opening[] = [];
  let since: number | null = null;
  let open = false;
  let last: number | null = null;
  for (const [at, value] of points) {
    if (value === null || value === undefined) {
      since = null;
      continue;
    }
    if (last !== null && at !== last + step) since = null;
    last = at;
    if (!met(rule.op, value, rule.threshold)) {
      since = null;
      if (open) {
        open = false;
        openings[openings.length - 1].end = at;
      }
      continue;
    }
    since ??= at;
    if (open || at + step - since < rule.forSeconds) continue;
    open = true;
    openings.push({ start: at });
  }
  return openings;
}

const previewWeek = 7 * 86400_000;
const fiveMinutes = 300_000;

/**
 * The last 7 days as two halves on 5-minute boundaries. The first starts a quarter of an hour late, so the manager's
 * 5-minute points, kept for 7 days, still reach it on its clock.
 */
export function previewHalves(now: number) {
  const to = Math.floor(now / 60_000) * 60_000;
  const from = Math.ceil((to - previewWeek + 15 * 60_000) / fiveMinutes) * fiveMinutes;
  const middle = from + Math.round((to - from) / 2 / fiveMinutes) * fiveMinutes;
  return [absoluteRange(from, middle), absoluteRange(middle, to)] as const;
}

/** The halves as one series; the recent half alone if they came at different steps. */
export function joinHalves(first?: SeriesData, second?: SeriesData): SeriesData | undefined {
  if (!first || !second) return undefined;
  return first.step === second.step ? { ...second, points: [...first.points, ...second.points] } : second;
}

/**
 * A new rule from the monitoring explorer's link: #/alerts/rules?series=&scope=&agg=&op=&threshold=. null when the
 * address names no series.
 */
export function ruleFromParams(params: URLSearchParams): Partial<RuleRow> | null {
  const series = params.get("series")?.trim();
  if (!series) return null;
  const op = params.get("op") as Op;
  const threshold = params.get("threshold")?.trim() ?? "";
  return {
    series,
    scope: params.get("scope")?.trim() ?? "",
    ...(params.get("agg") ? { agg: params.get("agg")!.trim() } : {}),
    ...(ops.includes(op) ? { op } : {}),
    ...(threshold !== "" && Number.isFinite(Number(threshold)) ? { threshold } : {}),
  };
}

/** The explorer params ruleFromParams reads, for removing them from the address once the dialog opens. */
export const explorerParams = { series: null, scope: null, agg: null, op: null, threshold: null };

export const blankRule = (): RuleRow => ({
  key: newKey("r"), name: "", enabled: true, series: "", scope: "", agg: "", op: ">", threshold: "", for: "15m",
  severity: "warning", channels: [], cooldown: "",
});
