import { act, renderHook } from "@testing-library/react";
import { afterEach, describe, expect, it, vi } from "vitest";
import { createSeriesStore, groupQueries, pick, rebucket, seriesKey, useSeries, type MetricsResult, type SeriesQuery } from "./series";
import { defaultRange, timeRange } from "./timerange";

const from = Date.UTC(2026, 11, 14, 8, 0);
const to = Date.UTC(2026, 11, 14, 9, 0);

const answer = (url: string): MetricsResult => {
  const query = new URL(url, "http://panel/").searchParams;
  const asked = query.getAll("scope").length ? query.getAll("scope") : [""];
  const scopes = asked.flatMap((scope) => (scope.endsWith("*") ? ["host:a", "host:b"] : [scope]));
  return {
    from: Number(query.get("from")), to: Number(query.get("to")),
    series: query.getAll("series").flatMap((name) => scopes.map((each) => ({
      name, scope: each, unit: "jobs", agg: query.get("agg") ?? "avg", resolution: 60, step: 60,
      points: [[Number(query.get("from")), 1]] as [number, number | null][],
    }))),
  };
};

afterEach(() => {
  timeRange.set(defaultRange);
  vi.useRealTimers();
});

describe("series", () => {
  it("keys a series by name, scope, aggregation, step and range", () => {
    const key = seriesKey({ series: "queue.ready" }, from, to);
    expect(key).toBe(`queue.ready||||${from}|${to}`);
    expect(seriesKey({ series: "queue.ready", agg: "max" }, from, to)).not.toBe(key);
    expect(seriesKey({ series: "queue.ready", scope: "pool:build" }, from, to)).not.toBe(key);
    expect(seriesKey({ series: "queue.ready" }, from, to + 60_000)).not.toBe(key);
    expect(seriesKey({ series: "queue.ready", step: 300 }, from, to)).not.toBe(key);
  });

  it("asks for series that share scope, aggregation and step in one request, in seconds", () => {
    const groups = groupQueries([
      { series: "queue.ready" }, { series: "runners.running" }, { series: "queue.ready" },
      { series: "latency.scheduler_wait", agg: "p95" }, { series: "slots.used", scope: "host:*", agg: "max" },
    ], from, to);
    expect(groups.map((group) => group.url)).toEqual([
      `./api/metrics/query?series=queue.ready&series=runners.running&from=${from / 1000}&to=${to / 1000}`,
      `./api/metrics/query?series=latency.scheduler_wait&agg=p95&from=${from / 1000}&to=${to / 1000}`,
      `./api/metrics/query?series=slots.used&scope=host%3A*&agg=max&from=${from / 1000}&to=${to / 1000}`,
    ]);
  });

  it("reads shared queries of named scopes that ask for the same series together, 20 series a request", () => {
    const hosts = Array.from({ length: 25 }, (_, i) => ({ series: "slots.used", scope: "host:h" + i, agg: "max", share: true }));
    const groups = groupQueries([...hosts, { series: "slots.used", scope: "host:solo", agg: "max" }, { series: "slots.used", scope: "host:*", agg: "max", share: true }], from, to);
    expect(groups.map((group) => group.queries.length)).toEqual([1, 1, 20, 5]);
    expect(new URL(groups[2].url, "http://panel/").searchParams.getAll("scope")).toEqual(hosts.slice(0, 20).map((query) => query.scope));
    expect(pick(answer(groups[3].url), hosts[21]).map((data) => data.scope)).toEqual(["host:h21"]);
    expect(seriesKey(hosts[0], from, to)).not.toBe(seriesKey({ ...hosts[0], share: undefined }, from, to));
  });

  it("splits more than 20 series into several requests", () => {
    const queries = Array.from({ length: 23 }, (_, i) => ({ series: "s" + i }));
    expect(groupQueries(queries, from, to).map((group) => group.queries.length)).toEqual([20, 3]);
  });

  it("picks a query's series out of an answer, every scope of a KIND:* query", () => {
    const result = answer("./api/metrics/query?series=slots.used&scope=host:*&agg=max&from=1&to=2");
    expect(pick(result, { series: "slots.used", scope: "host:*", agg: "max" }).map((data) => data.scope)).toEqual(["host:a", "host:b"]);
    expect(pick(answer("./api/metrics/query?series=a&series=b&from=1&to=2"), { series: "b" }).map((data) => data.name)).toEqual(["b"]);
  });

  it("sends what several charts ask for in the same turn as one request and shares cached answers", async () => {
    const fetcher = vi.fn(async (url: string) => answer(url));
    const store = createSeriesStore(fetcher);
    store.want([{ series: "queue.ready" }], from, to);
    store.want([{ series: "runners.running" }, { series: "queue.ready" }], from, to);
    await Promise.resolve();
    expect(fetcher).toHaveBeenCalledOnce();
    expect(fetcher.mock.calls[0][0]).toContain("series=queue.ready&series=runners.running");
    await vi.waitFor(() => expect(store.get(seriesKey({ series: "queue.ready" }, from, to))?.state).toBe("ready"));
    store.want([{ series: "queue.ready" }], from, to);
    await Promise.resolve();
    expect(fetcher).toHaveBeenCalledOnce();
  });

  it("aborts a request when every screen that wanted it is gone", async () => {
    let signal: AbortSignal | undefined;
    const store = createSeriesStore((_, given) => {
      signal = given;
      return new Promise(() => {});
    });
    const a: SeriesQuery[] = [{ series: "queue.ready" }];
    store.want(a, from, to);
    store.want(a, from, to);
    await Promise.resolve();
    store.release(a, from, to);
    expect(signal!.aborted).toBe(false);
    store.release(a, from, to);
    expect(signal!.aborted).toBe(true);
    expect(store.get(seriesKey(a[0], from, to))).toBeUndefined();
  });

  it("forgets a query released before it was sent", async () => {
    const fetcher = vi.fn(async (url: string) => answer(url));
    const store = createSeriesStore(fetcher);
    const a: SeriesQuery[] = [{ series: "queue.ready" }];
    store.want(a, from, to);
    store.release(a, from, to);
    await Promise.resolve();
    expect(fetcher).not.toHaveBeenCalled();
  });

  it("tries a failed series again after 30 seconds", async () => {
    let clock = from;
    const fetcher = vi.fn(async () => Promise.reject(Object.assign(new Error("down"), { status: 500 })));
    const store = createSeriesStore(fetcher, () => clock);
    const a: SeriesQuery[] = [{ series: "queue.ready" }];
    store.want(a, from, to);
    await vi.waitFor(() => expect(store.get(seriesKey(a[0], from, to))?.state).toBe("error"));
    store.want(a, from, to);
    await Promise.resolve();
    expect(fetcher).toHaveBeenCalledOnce();
    clock += 31_000;
    store.want(a, from, to);
    await Promise.resolve();
    expect(fetcher).toHaveBeenCalledTimes(2);
  });

  it("reads the global time range and asks again when it changes, keeping the last answer meanwhile", async () => {
    const fetcher = vi.fn(async (url: string) => answer(url));
    const store = createSeriesStore(fetcher);
    const queries: SeriesQuery[] = [{ series: "queue.ready" }];
    timeRange.set({ from: new Date(from).toISOString(), to: new Date(to).toISOString() });
    const { result, unmount } = renderHook(() => useSeries(queries, store));
    await vi.waitFor(() => expect(result.current.get(queries[0])).toHaveLength(1));
    expect([result.current.from, result.current.to]).toEqual([from, to]);
    expect(fetcher.mock.calls[0][0]).toContain(`from=${from / 1000}&to=${to / 1000}`);
    let release!: () => void;
    fetcher.mockImplementationOnce((url: string) => new Promise((resolve) => (release = () => resolve(answer(url)))));
    act(() => timeRange.set({ from: new Date(from - 3600_000).toISOString(), to: new Date(to).toISOString() }));
    await vi.waitFor(() => expect(fetcher).toHaveBeenCalledTimes(2));
    expect(result.current.loading).toBe(true);
    expect(result.current.get(queries[0])?.[0].points[0][0]).toBe(from / 1000);
    await act(async () => release());
    await vi.waitFor(() => expect(result.current.get(queries[0])?.[0].points[0][0]).toBe((from - 3600_000) / 1000));
    unmount();
  });

  it("sums points into wider buckets for bars", () => {
    const points: [number, number | null][] = [[0, 1], [60, 2], [120, null], [180, null], [240, 3]];
    expect(rebucket(points, 3)).toEqual([{ time: 0, value: 3 }, { time: 120_000, value: null }, { time: 240_000, value: 3 }]);
    expect(rebucket([], 3)).toEqual([]);
  });
});
