// The global time range (panel-v3.md §3, §8): one in-memory store that every chart follows, kept in the address of the
// screens that read it so a shared link opens the same view. A relative range ("now-6h" → "now") moves with the clock;
// an absolute one (two moments, from a chart drag or the picker) stays put. Changing screens keeps it.
//
// In the address: ?range=6h for the last 6 hours (the quick ranges), or ?from=…&to=… for anything else, each end as the
// picker writes it (an expression such as now/d, or an ISO moment). The default (the last hour) is left out.
import { resolveTimeRange, type TimeRange } from "@yakihyuk0728/stratum-ui";
import { useSyncExternalStore } from "react";

export type { TimeRange };

export const defaultRange: TimeRange = { from: "now-1h", to: "now" };

/** The quick ranges of the top bar, shortest first (§3). */
export const quickRanges = ["15m", "1h", "6h", "24h", "7d", "30d", "90d"] as const;

/** The earliest moment the manager keeps points for (hourly points, 90 days). */
export const oldest = "now-90d";

const shorthand = /^(\d{1,3})([mhd])$/;

/** The range a ?range=, ?from= and ?to= set stands for, or null when the address names none (or a bad one). */
export function rangeFromParams(params: URLSearchParams): TimeRange | null {
  const short = params.get("range");
  if (short && shorthand.test(short)) return { from: "now-" + short, to: "now" };
  const from = params.get("from");
  const to = params.get("to");
  if (from && to && resolveTimeRange({ from, to })) return { from, to };
  return null;
}

/** The params that write a range: null removes one. The default range writes none. */
export function rangeParams(range: TimeRange): Record<string, string | null> {
  const relative = /^now-(\d{1,3}[mhd])$/.exec(range.from);
  if (relative && range.to === "now") {
    return { range: range.from === defaultRange.from ? null : relative[1], from: null, to: null };
  }
  return { range: null, from: range.from, to: range.to };
}

/** Whether the range moves with the clock (its end is "now"). */
export const isLive = (range: TimeRange) => range.to.trim() === "now";

/** The two ends in ms at `now`; a range that can't be read falls back to the default. */
export function resolveRange(range: TimeRange, now = Date.now()): { from: number; to: number } {
  const resolved = resolveTimeRange(range, new Date(now)) ?? resolveTimeRange(defaultRange, new Date(now))!;
  return { from: resolved.from.getTime(), to: resolved.to.getTime() };
}

/**
 * The ends rounded for caching (§8): a live range ends at the last whole minute, so every chart that asks within the
 * same minute shares one answer, and moves on a minute later. A fixed range is used as it is, in whole seconds.
 */
export function bucketRange(range: TimeRange, now = Date.now()): { from: number; to: number } {
  const { from, to } = resolveRange(range, now);
  if (!isLive(range)) return { from: Math.floor(from / 1000) * 1000, to: Math.floor(to / 1000) * 1000 };
  const minute = 60_000;
  const end = Math.floor(to / minute) * minute;
  return { from: end - Math.round((to - from) / minute) * minute, to: end };
}

/** A range picked by dragging across a chart: the two moments, as absolute values. */
export const absoluteRange = (start: Date | number, end: Date | number): TimeRange =>
  ({ from: new Date(start).toISOString(), to: new Date(end).toISOString() });

// The store.
let current: TimeRange = defaultRange;
const listeners = new Set<() => void>();

export const timeRange = {
  get: () => current,
  set(next: TimeRange) {
    if (next.from === current.from && next.to === current.to) return;
    current = next;
    listeners.forEach((listener) => listener());
  },
  subscribe(listener: () => void) {
    listeners.add(listener);
    return () => void listeners.delete(listener);
  },
};

export const useTimeRange = () => useSyncExternalStore(timeRange.subscribe, timeRange.get);

/**
 * What a timed screen's address should become: the store takes a range named in the address (a shared link wins);
 * otherwise the address takes the store's. Returns the params to write, or null when the address already agrees.
 */
export function syncRange(params: URLSearchParams): Record<string, string | null> | null {
  const named = rangeFromParams(params);
  if (named) {
    timeRange.set(named);
    return null;
  }
  const patch = rangeParams(current);
  const differs = Object.entries(patch).some(([key, value]) => (params.get(key) ?? null) !== value);
  return differs ? patch : null;
}
