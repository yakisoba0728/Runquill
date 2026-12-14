// The sample series behave like the manager's: the same resolution and step choice, the 1500-point limit, null before
// the sample manager started, and the same numbers when read again.
import { afterEach, describe, expect, it, vi } from "vitest";
import { answer, sample } from ".";
import type { MetricsResult } from "../series";
import type { IncidentPage } from "../types";

const now = Date.UTC(2026, 11, 14, 12, 30, 20);
const get = <T,>(path: string) => {
  const url = new URL(path, "http://panel/");
  return answer(url.pathname, url.searchParams) as T;
};
const seconds = (ms: number) => Math.floor(ms / 1000);

afterEach(() => {
  vi.useRealTimers();
  sample("first");
});

describe("sample series", () => {
  it("reads an hour at one-minute resolution, the same numbers each time", () => {
    vi.useFakeTimers({ now });
    const path = `/api/metrics/query?series=queue.ready&series=runners.running&from=${seconds(now) - 3600}&to=${seconds(now)}`;
    const result = get<MetricsResult>(path);
    expect(result.series.map((series) => [series.name, series.agg, series.resolution, series.step]))
      .toEqual([["queue.ready", "avg", 60, 60], ["runners.running", "avg", 60, 60]]);
    expect(result.series[0].points).toHaveLength(61);
    expect(result.series[0].points.some(([, value]) => value !== null)).toBe(true);
    expect(get<MetricsResult>(path)).toEqual(result);
  });

  it("keeps a long range within the manager's point limit and has no points before the sample manager started", () => {
    vi.useFakeTimers({ now });
    const names = ["queue.ready", "queue.retry", "queue.oldest_wait", "runners.running", "slots.used", "slots.limit",
      "jobs.finished.success", "jobs.finished.failure", "jobs.finished.cancelled", "jobs.finished.expired"];
    const result = get<MetricsResult>("/api/metrics/query?" + names.map((name) => "series=" + name).join("&") +
      `&from=${seconds(now) - 30 * 86400}&to=${seconds(now)}`);
    const points = result.series.flatMap((series) => series.points);
    expect(points.length).toBeLessThanOrEqual(1500);
    expect(result.series[0].resolution).toBe(3600);
    const week = seconds(now) - 7 * 86400 - result.series[0].step;
    expect(points.filter(([at, value]) => at < week && value !== null)).toEqual([]);
  });

  it("reads latency at five minutes at the finest and expands a host:* scope", () => {
    vi.useFakeTimers({ now });
    const latency = get<MetricsResult>(`/api/metrics/query?series=latency.scheduler_wait&agg=p95&from=${seconds(now) - 3600}&to=${seconds(now)}`);
    expect(latency.series[0].resolution).toBe(300);
    const hosts = get<MetricsResult>("/api/metrics/query?series=slots.used&scope=host:*&agg=max");
    expect(hosts.series.map((series) => series.scope)).toEqual(["host:agent://edge-1", "host:builder-east", "host:builder-west", "host:local"]);
    sample("missed");
    expect(get<MetricsResult>("/api/metrics/query?series=slots.used&scope=host:*&agg=max").series.map((series) => series.scope))
      .toEqual(["host:builder-west", "host:local"]);
  });

  it("refuses what the manager refuses", () => {
    expect(get("/api/metrics/query?series=nope")).toBeUndefined();
    expect(get("/api/metrics/query?series=queue.ready&agg=p95")).toBeUndefined();
    expect(get("/api/metrics/query?series=hosts.offline&scope=host:*")).toBeUndefined();
  });
});

describe("sample incidents", () => {
  it("opens each scenario's incident", () => {
    expect(sample("first").snapshot.incidents).toMatchObject({ open: 1, severity: "warning", recent: [{ kind: "job_failed", scope: "repo:garden-lab/forecast" }] });
    expect(sample("missed").snapshot.incidents).toMatchObject({ open: 0, recent: [] });
    expect(sample("offline").snapshot.incidents).toMatchObject({ open: 1, severity: "critical", recent: [{ kind: "host_offline", scope: "host:builder-west" }] });
  });

  it("filters by status and pages like the manager", () => {
    sample("missed");
    const resolved = get<IncidentPage>("/api/incidents?status=resolved&limit=1");
    expect(resolved.incidents).toHaveLength(1);
    expect(resolved.incidents[0]).toMatchObject({ kind: "github_unreachable", status: "resolved" });
    expect(resolved.next).toBe(resolved.incidents[0].id);
    const older = get<IncidentPage>("/api/incidents?status=resolved&limit=50&before=" + resolved.next);
    expect(older.incidents.every((incident) => incident.id < resolved.incidents[0].id)).toBe(true);
    expect(get<IncidentPage>("/api/incidents?status=open").incidents).toEqual([]);
    expect(get("/api/incidents/999")).toBeNull();
  });
});
