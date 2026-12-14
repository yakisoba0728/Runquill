// Time series for charts (panel-v3.md §8): useSeries(queries) reads GET /api/metrics/query for the global time range.
//
// - Each series is cached by (series, scope, agg, step, range bucket). A live range is bucketed to the minute
//   (timerange.ts bucketRange), so the charts of a screen, and a screen opened again within the minute, share answers.
// - The series a screen asks for in one render are sent together: one request per (scope, agg, step) with up to 20
//   series, the most the API takes. The API applies scope and agg to the whole request, so series that differ there
//   cannot share one. Queries marked `share` (each host card's sparkline) are the exception: the API reads every series
//   in every scope it is given, so named scopes that ask for the same series share requests, and their points budget.
// - A live range is read again every minute; a hidden tab reads nothing and catches up when it shows.
// - Leaving the screen aborts what it still waits for, unless another screen waits for the same series.
import { useEffect, useMemo, useRef, useState, useSyncExternalStore } from "react";
import { request, type ApiError } from "./api";
import { bucketRange, isLive, useTimeRange, type TimeRange } from "./timerange";

export interface SeriesQuery {
  series: string;
  /** Omitted for the fleet; pool:NAME, host:NAME, or pool:* / host:* for every recorded scope of the kind. */
  scope?: string;
  /** Omitted for the series' own default (its first aggregation). */
  agg?: string;
  /** Seconds per point; omitted to let the manager pick the finest that fits. */
  step?: number;
  /**
   * May share a request with other named scopes that ask for the same series, and so the 1500 points the manager
   * returns at most: for small charts such as sparklines.
   */
  share?: boolean;
}

/** One series of GET /api/metrics/query (MetricSeriesData). */
export interface SeriesData {
  name: string;
  scope: string;
  unit: string;
  agg: string;
  resolution: number;
  step: number;
  /** [unix seconds, value or null], one per step from the range's start. */
  points: [number, number | null][];
}

export interface MetricsResult {
  from: number;
  to: number;
  series: SeriesData[];
  truncated?: boolean;
}

/** The API takes at most this many series in one request. */
export const maxSeries = 20;

/** The cache key of one series over one range (ms). */
export const seriesKey = (query: SeriesQuery, from: number, to: number) =>
  [query.series, query.scope ?? "", query.agg ?? "", query.step ?? "", from, to].join("|") + (query.share ? "|share" : "");

/** A named scope (pool:NAME, host:NAME…): not the fleet, not KIND:*. */
const named = (scope = "") => scope.includes(":") && !scope.endsWith("*");

/**
 * The requests that read these series: one per (scope, agg, step), in chunks of maxSeries names. Shared queries in named
 * scopes that ask for the same series with the same agg and step go together, as many scopes a request as keep it within
 * maxSeries series.
 */
export function groupQueries(queries: SeriesQuery[], from: number, to: number): { url: string; queries: SeriesQuery[] }[] {
  const groups = new Map<string, SeriesQuery[]>();
  for (const query of queries) {
    const key = [query.scope ?? "", query.agg ?? "", query.step ?? "", query.share ? "share" : ""].join("|");
    const list = groups.get(key) ?? [];
    if (!list.some((other) => other.series === query.series)) list.push(query);
    groups.set(key, list);
  }
  // Each request: its scopes (none for the fleet) and, per scope, the queries it answers.
  const requests: SeriesQuery[][][] = [];
  const shared = new Map<string, SeriesQuery[][]>();
  for (const list of groups.values()) {
    if (list[0].share && named(list[0].scope) && list.length <= maxSeries / 2) {
      const { agg, step } = list[0];
      const key = [agg ?? "", step ?? "", ...list.map((query) => query.series).sort()].join("|");
      shared.set(key, [...(shared.get(key) ?? []), list]);
      continue;
    }
    for (let i = 0; i < list.length; i += maxSeries) requests.push([list.slice(i, i + maxSeries)]);
  }
  for (const lists of shared.values()) {
    const per = Math.floor(maxSeries / lists[0].length);
    for (let i = 0; i < lists.length; i += per) requests.push(lists.slice(i, i + per));
  }
  return requests.map((lists) => {
    const params = new URLSearchParams();
    for (const query of lists[0]) params.append("series", query.series);
    for (const list of lists) if (list[0].scope) params.append("scope", list[0].scope);
    const { agg, step } = lists[0][0];
    if (agg) params.set("agg", agg);
    if (step) params.set("step", String(step));
    params.set("from", String(Math.floor(from / 1000)));
    params.set("to", String(Math.floor(to / 1000)));
    return { url: "./api/metrics/query?" + params, queries: lists.flat() };
  });
}

/** The series of an answer that belong to one query: its scope, or every scope of a KIND:* query. */
export function pick(result: MetricsResult, query: SeriesQuery): SeriesData[] {
  const scope = query.scope ?? "";
  const prefix = scope.endsWith("*") ? scope.slice(0, -1) : null;
  return result.series.filter((data) => data.name === query.series && (prefix === null ? data.scope === scope : data.scope.startsWith(prefix)));
}

interface Entry {
  state: "loading" | "ready" | "error";
  data?: SeriesData[];
  error?: ApiError;
  /** Mounted hooks that want it. */
  waiters: number;
  at: number;
  batch?: AbortController;
}

const keep = 5 * 60_000; // an answer nobody waits for is kept this long, for a screen opened again
const retryAfter = 30_000;

export type Fetcher = (url: string, signal: AbortSignal) => Promise<MetricsResult>;

export function createSeriesStore(fetcher: Fetcher, now = () => Date.now()) {
  const entries = new Map<string, Entry>();
  const listeners = new Set<() => void>();
  let pending: { query: SeriesQuery; from: number; to: number }[] = [];
  let scheduled = false;
  let version = 0;
  const emit = () => {
    version++;
    listeners.forEach((listener) => listener());
  };

  function prune() {
    for (const [key, entry] of entries) {
      if (!entry.waiters && entry.state !== "loading" && now() - entry.at > keep) entries.delete(key);
    }
  }

  // Sends what the hooks asked for since the last flush: one request per group and range.
  function flush() {
    scheduled = false;
    const asked = pending;
    pending = [];
    const ranges = new Map<string, { from: number; to: number; queries: SeriesQuery[] }>();
    for (const { query, from, to } of asked) {
      const entry = entries.get(seriesKey(query, from, to));
      if (!entry || entry.state !== "loading" || entry.batch) continue; // released before the flush, or already sent
      const range = ranges.get(from + "-" + to) ?? { from, to, queries: [] };
      range.queries.push(query);
      ranges.set(from + "-" + to, range);
    }
    for (const { from, to, queries } of ranges.values()) {
      for (const group of groupQueries(queries, from, to)) {
        const controller = new AbortController();
        const keys = group.queries.map((query) => seriesKey(query, from, to));
        keys.forEach((key) => (entries.get(key)!.batch = controller));
        fetcher(group.url, controller.signal).then((result) => {
          group.queries.forEach((query, i) => {
            const entry = entries.get(keys[i]);
            if (entry?.batch === controller) entries.set(keys[i], { state: "ready", data: pick(result, query), waiters: entry.waiters, at: now() });
          });
          emit();
        }, (error: ApiError) => {
          if (controller.signal.aborted) return;
          keys.forEach((key) => {
            const entry = entries.get(key);
            if (entry?.batch === controller) entries.set(key, { state: "error", error, waiters: entry.waiters, at: now() });
          });
          emit();
        });
      }
    }
  }

  return {
    subscribe(listener: () => void) {
      listeners.add(listener);
      return () => void listeners.delete(listener);
    },
    /** Moves whenever an answer arrives. */
    version: () => version,
    get: (key: string) => entries.get(key),
    /** Marks the series wanted and sends what is missing on the next microtask, with everything else asked by then. */
    want(queries: SeriesQuery[], from: number, to: number) {
      prune();
      let added = false;
      for (const query of queries) {
        const key = seriesKey(query, from, to);
        const entry = entries.get(key);
        if (entry && !(entry.state === "error" && now() - entry.at > retryAfter)) {
          entry.waiters++;
          continue;
        }
        entries.set(key, { state: "loading", waiters: (entry?.waiters ?? 0) + 1, at: now() });
        pending.push({ query, from, to });
        added = true;
      }
      if (added && !scheduled) {
        scheduled = true;
        queueMicrotask(flush);
      }
      if (added) emit();
    },
    /** The hook is gone: a request nobody waits for any more is aborted and forgotten. */
    release(queries: SeriesQuery[], from: number, to: number) {
      const batches = new Set<AbortController>();
      for (const query of queries) {
        const entry = entries.get(seriesKey(query, from, to));
        if (!entry) continue;
        entry.waiters = Math.max(0, entry.waiters - 1);
        if (entry.batch) batches.add(entry.batch);
        if (!entry.waiters && entry.state === "loading" && !entry.batch) entries.delete(seriesKey(query, from, to));
      }
      for (const batch of batches) {
        const keys = [...entries].filter(([, entry]) => entry.batch === batch && entry.state === "loading");
        if (keys.some(([, entry]) => entry.waiters)) continue;
        batch.abort();
        keys.forEach(([key]) => entries.delete(key));
      }
    },
  };
}

export type SeriesStore = ReturnType<typeof createSeriesStore>;

export const seriesStore = createSeriesStore((url, signal) => request<MetricsResult>(url, { signal, timeout: 15_000 }));

/** Ticks once a minute while the range is live and the tab shows; at once when the tab comes back. */
function useMinute(live: boolean) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    if (!live) return;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const schedule = () => {
      clearTimeout(timer);
      if (document.hidden) return;
      // Just after the next minute, when the manager has stored that minute's point.
      timer = setTimeout(() => {
        setNow(Date.now());
        schedule();
      }, 60_000 - (Date.now() % 60_000) + 2_000);
    };
    const visibility = () => {
      if (!document.hidden) setNow(Date.now());
      schedule();
    };
    schedule();
    document.addEventListener("visibilitychange", visibility);
    return () => {
      clearTimeout(timer);
      document.removeEventListener("visibilitychange", visibility);
    };
  }, [live]);
  return now;
}

export interface SeriesState {
  /** The range read, in ms. */
  from: number;
  to: number;
  /**
   * A query's series (several for a KIND:* scope): the answer for this range, or the previous range's while this one
   * loads; undefined before the first answer and after a failure.
   */
  get(query: SeriesQuery): SeriesData[] | undefined;
  loading: boolean;
  /** The first failure, if any query failed. */
  error: ApiError | null;
}

/**
 * Reads the queries over the global time range, or over `fixed` (an incident's window, a compared period, a rule's
 * 7-day preview, the job pane's usual stage times, a host card's last 24 hours). Pass a stable array (useMemo or a
 * constant) and a stable `fixed`.
 */
export function useSeries(queries: SeriesQuery[], store: SeriesStore = seriesStore, fixed?: TimeRange): SeriesState {
  const global = useTimeRange();
  const range = fixed ?? global;
  const live = isLive(range);
  const now = useMinute(live);
  const { from, to } = useMemo(() => bucketRange(range, now), [range, now]);
  useEffect(() => {
    store.want(queries, from, to);
    return () => store.release(queries, from, to);
  }, [store, queries, from, to]);
  const version = useSyncExternalStore(store.subscribe, store.version);
  // The last answer of each query, shown while the next range loads, so a chart does not blank every minute.
  const shown = useRef(new Map<string, SeriesData[]>());
  return useMemo(() => {
    void version;
    const entries = queries.map((query) => store.get(seriesKey(query, from, to)));
    queries.forEach((query, i) => {
      if (entries[i]?.state === "ready") shown.current.set(seriesKey(query, 0, 0), entries[i]!.data!);
    });
    return {
      from,
      to,
      get: (query: SeriesQuery) => {
        const entry = store.get(seriesKey(query, from, to));
        if (entry?.state === "ready") return entry.data;
        return entry?.state === "error" ? undefined : shown.current.get(seriesKey(query, 0, 0));
      },
      loading: entries.some((entry) => !entry || entry.state === "loading"),
      error: entries.find((entry) => entry?.state === "error")?.error ?? null,
    };
  }, [store, queries, from, to, version]);
}

/** A series' values in point order (a sparkline's data). */
export const values = (data?: SeriesData) => data?.points.map(([, value]) => value) ?? [];

/**
 * Points summed into `count` wider buckets (a counter's bars), each at its first point's time (ms). Null where none
 * of a bucket's points has a value.
 */
export function rebucket(points: [number, number | null][], count: number): { time: number; value: number | null }[] {
  if (!points.length) return [];
  const size = Math.max(1, Math.ceil(points.length / count));
  const out: { time: number; value: number | null }[] = [];
  for (let i = 0; i < points.length; i += size) {
    const slice = points.slice(i, i + size);
    const known = slice.filter(([, value]) => value !== null);
    out.push({ time: slice[0][0] * 1000, value: known.length ? known.reduce((sum, [, value]) => sum + value!, 0) : null });
  }
  return out;
}
