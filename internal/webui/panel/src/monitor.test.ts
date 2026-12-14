import { describe, expect, it } from "vitest";
import { metricsAnswer } from "./demo/metrics";
import {
  checkDashboards, csv, customDuration, dashboards, previousRange, readExplore, ruleHref, seriesCsv, shiftPoints, silenceBody, silenceMatches,
  type Dashboard,
} from "./monitor";
import { recentFailures } from "./StatusBand";
import type { Incident, MetricCatalog, NotifyDelivery } from "./types";

// The sample catalog mirrors the server's series (metrics_series.go); demo/metrics.test.ts keeps it honest.
const catalog = (metricsAnswer("/api/metrics/catalog", new URLSearchParams()) as MetricCatalog).series;

const incident = (scope: string, detail: Incident["detail"] = {}, kind = "host_offline") => ({ kind, scope, detail });

describe("dashboards", () => {
  it("use only series, aggregations and scopes the catalog has", () => {
    expect(checkDashboards(dashboards, catalog)).toEqual([]);
  });

  it("report what the catalog cannot answer", () => {
    const broken: Dashboard[] = [{ id: "x", title: "X", panels: [
      { id: "a", title: "A", chart: "line", queries: [{ series: "queue.nope" }] },
      { id: "a", title: "B", chart: "line", queries: [{ series: "queue.ready", agg: "p95" }, { series: "github.rate_remaining", scope: "pool:*" }] },
      { id: "c", title: "C", chart: "heatmap", queries: [{ series: "slots.used", scope: "host:local" }] },
    ] }, { id: "explore", title: "E", panels: [] }];
    expect(checkDashboards(broken, catalog)).toEqual([
      "x/a: queue.nope: not in the catalog",
      "x/a: id taken",
      "x/a: queue.ready: no p95 aggregation",
      "x/a: github.rate_remaining: not recorded per pool",
      "x/c: a heat map reads KIND:* scopes",
      "dashboard explore: id taken",
    ]);
  });
});

describe("explorer", () => {
  it("reads its address against the catalog", () => {
    expect(readExplore(new URLSearchParams(), catalog)).toEqual({ series: "queue.ready", scopes: [""], agg: "avg", compare: "none", op: ">", threshold: null });
    const state = readExplore(new URLSearchParams("series=latency.scheduler_wait&scope=pool:build,pool:nope,&agg=p95&compare=week&op=<=&threshold=12.5"), catalog);
    expect(state).toEqual({ series: "latency.scheduler_wait", scopes: ["pool:build", ""], agg: "p95", compare: "week", op: "<=", threshold: 12.5 });
    // A host-only series starts at its first recorded host; an unknown agg falls back to the default.
    expect(readExplore(new URLSearchParams("series=host.cpu_reserved&agg=p95"), catalog)).toMatchObject({ scopes: ["host:agent://edge-1"], agg: "avg" });
  });

  it("compares with the same span a day or a week earlier", () => {
    const range = { from: 1_700_000_000_000, to: 1_700_003_600_000 };
    expect(previousRange(range, "none")).toBeNull();
    expect(previousRange(range, "day")).toEqual({ from: range.from - 86_400_000, to: range.to - 86_400_000 });
    expect(previousRange(range, "week")).toEqual({ from: range.from - 604_800_000, to: range.to - 604_800_000 });
    expect(shiftPoints([[100, 1], [160, null]], "day")).toEqual([[86_500, 1], [86_560, null]]);
  });

  it("writes CSV that spreadsheets read as data", () => {
    expect(csv([["a,b", 'say "hi"', "=SUM(A1)", -2, null], ["line\nbreak", 0, undefined, Infinity, "ok"]]))
      .toBe('"a,b","say ""hi""",\'=SUM(A1),-2,\r\n"line\nbreak",0,,,ok\r\n');
    expect(seriesCsv([{ label: "pool:build", points: [[60, 1], [120, 2]] }, { label: "Whole fleet", points: [[120, 5], [180, null]] }]))
      .toBe("time,pool:build,Whole fleet\r\n1970-01-01T00:01:00.000Z,1,\r\n1970-01-01T00:02:00.000Z,2,5\r\n1970-01-01T00:03:00.000Z,,\r\n");
  });

  it("hands its condition to the alert rules screen", () => {
    expect(ruleHref({ series: "queue.ready", scope: "pool:gpu", agg: "max", op: ">=", threshold: 5 }))
      .toBe("#/alerts/rules?series=queue.ready&scope=pool%3Agpu&agg=max&op=%3E%3D&threshold=5");
    expect(ruleHref({ series: "github.rate_remaining", scope: "", agg: "min", op: "<", threshold: 0.1 }))
      .toBe("#/alerts/rules?series=github.rate_remaining&agg=min&op=%3C&threshold=0.1");
  });
});

describe("silences", () => {
  it("take whole minutes, hours or days from 1 minute to 30 days", () => {
    expect(customDuration(90, "m")).toBe("90m");
    expect(customDuration(2, "h")).toBe("2h");
    expect(customDuration(30, "d")).toBe("720h");
    expect(customDuration(31, "d")).toBeNull();
    expect(customDuration(721, "h")).toBeNull();
    expect(customDuration(0, "m")).toBeNull();
    expect(customDuration(1.5, "h")).toBeNull();
  });

  it("match the incident's kind and what it is about", () => {
    expect(silenceBody(incident("host:ssh://builder-2"), "1h")).toEqual({ kind: "host_offline", host: "ssh://builder-2", duration: "1h" });
    expect(silenceBody(incident("repo:o/r", { repository: "o/r" }, "job_failed"), "30m", " flaky ")).toEqual({ kind: "job_failed", repository: "o/r", duration: "30m", comment: "flaky" });
    expect(silenceBody(incident("rule:3 pool:gpu", { rule: 3 }, "rule"), "4h")).toEqual({ kind: "rule", pool: "gpu", duration: "4h" });
    expect(silenceBody(incident("", {}, "queue_stalled"), "4h")).toEqual({ kind: "queue_stalled", duration: "4h" });
    const silence = { kind: "", host: "", pool: "", repository: "O/R" };
    expect(silenceMatches(silence, incident("repo:o/r", {}, "job_failed"))).toBe(true);
    expect(silenceMatches({ ...silence, kind: "host_offline" }, incident("repo:o/r", {}, "job_failed"))).toBe(false);
    expect(silenceMatches({ ...silence, repository: "", host: "b-1" }, incident("host:b-1 image:x"))).toBe(true);
  });
});

describe("status band", () => {
  it("counts the deliveries that failed or were dropped in the last hour", () => {
    const now = Date.parse("2026-12-14T12:00:00Z");
    const delivery = (status: NotifyDelivery["status"], minutesAgo: number) => ({ status, updated_at: new Date(now - minutesAgo * 60_000).toISOString() }) as NotifyDelivery;
    expect(recentFailures({ deliveries: [delivery("failed", 5), delivery("dropped", 59), delivery("failed", 61), delivery("sent", 1)] }, now)).toBe(2);
    expect(recentFailures(undefined, now)).toBe(0);
  });
});
