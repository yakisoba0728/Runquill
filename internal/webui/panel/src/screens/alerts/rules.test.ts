import { describe, expect, it } from "vitest";
import { countChanges, joinHalves, parseDuration, previewHalves, previewOpenings, ruleFromParams, rulesBody, rulesDraft, type AlertRules } from "./rules";

const doc = (): AlertRules => ({
  revision: 7,
  max_rules: 50,
  defaults: [
    { kind: "queue_stalled", enabled: true, severity: "warning", channels: [], cooldown: "30m", thresholds: { after: "10m" } },
    {
      kind: "capacity_saturated", enabled: true, severity: "critical", channels: [2], cooldown: "1h", thresholds: { ratio: 0.95, for: "15m" },
      override: { severity: "critical", channels: [2], cooldown: "1h", thresholds: { ratio: 0.95 } },
    },
    { kind: "job_conclusion", enabled: false, severity: "info", channels: [], cooldown: "30m", thresholds: {} },
  ],
  rules: [{
    id: 3, name: "GPU wait", enabled: true, series: "latency.scheduler_wait", scope: "pool:gpu", agg: "p95", op: ">", threshold: 600,
    for: "15m", severity: "warning", channels: [], cooldown: "",
  }],
  maintenance: [{ name: "patch", days: "sun", from: "23:00", to: "02:00", timezone: "Asia/Seoul", kind: "", host: "", pool: "gpu", repository: "" }],
});

describe("rule preview", () => {
  const rule = { op: ">" as const, threshold: 5, forSeconds: 1200 };
  const points = (values: (number | null)[], step = 600): [number, number | null][] => values.map((value, i) => [1000 + i * step, value]);

  it("opens once the condition holds for the duration, counted to the end of the point", () => {
    // Two 10-minute points over 5 make 20 minutes: it opens on the second, stays open, and the drop resolves it.
    expect(previewOpenings(points([1, 6, 7, 8, 2, 9]), 600, rule)).toEqual([{ start: 1000 + 2 * 600, end: 1000 + 4 * 600 }]);
  });

  it("starts the duration over after a missing point or a gap, and keeps one opening per incident", () => {
    expect(previewOpenings(points([6, null, 6, 6, 1, 6, 6]), 600, rule)).toEqual([
      { start: 1000 + 3 * 600, end: 1000 + 4 * 600 },
      { start: 1000 + 6 * 600 },
    ]);
    expect(previewOpenings([[0, 6], [1800, 6]], 600, rule)).toEqual([]);
  });

  it("opens on the first point with 0s, and reads every operator", () => {
    expect(previewOpenings(points([5, 5, 4]), 600, { op: ">=", threshold: 5, forSeconds: 0 })).toEqual([{ start: 1000, end: 2200 }]);
    expect(previewOpenings(points([5, 4]), 600, { op: "<", threshold: 5, forSeconds: 0 })).toEqual([{ start: 1600 }]);
  });

  it("reads the week in two halves the manager answers at 5 minutes, and joins them", () => {
    const now = Date.parse("2026-12-14T09:31:40Z");
    const [earlier, recent] = previewHalves(now);
    expect(earlier.from).toBe("2026-12-07T09:50:00.000Z");
    expect(recent.to).toBe("2026-12-14T09:31:00.000Z");
    expect(earlier.to).toBe(recent.from);
    for (const half of [earlier, recent]) expect((Date.parse(half.to) - Date.parse(half.from)) / 300_000).toBeLessThanOrEqual(1500);
    const half = (step: number, from: number) => ({ name: "q", scope: "", unit: "jobs", agg: "max", resolution: step, step,
      points: [[from, 1], [from + step, 2]] as [number, number | null][] });
    expect(joinHalves(half(300, 0), half(300, 600))?.points.map(([at]) => at)).toEqual([0, 300, 600, 900]);
    expect(joinHalves(half(3600, 0), half(300, 600))?.points).toHaveLength(2);
    expect(joinHalves(undefined, half(300, 600))).toBeUndefined();
  });

  it("reads Go durations", () => {
    expect(parseDuration("1h30m")).toBe(5400);
    expect(parseDuration("0s")).toBe(0);
    expect(parseDuration("15")).toBeNull();
  });
});

describe("rule document", () => {
  it("sends back the revision and only the changes made, over the saved ones", () => {
    const saved = doc();
    const draft = rulesDraft(saved);
    expect(countChanges(draft, draft)).toBe(0);
    expect(rulesBody(saved, draft)).toEqual({
      revision: 7,
      defaults: { capacity_saturated: { severity: "critical", channels: [2], cooldown: "1h", thresholds: { ratio: 0.95 } } },
      rules: [{ id: 3, name: "GPU wait", enabled: true, series: "latency.scheduler_wait", scope: "pool:gpu", agg: "p95", op: ">", threshold: 600,
        for: "15m", severity: "warning", channels: [] }],
      maintenance: [{ name: "patch", days: "sun", from: "23:00", to: "02:00", timezone: "Asia/Seoul", kind: "", host: "", pool: "gpu", repository: "" }],
    });

    const edited = rulesDraft(saved);
    edited.defaults[0] = { ...edited.defaults[0], enabled: false, thresholds: { after: "20m" } };
    edited.defaults[1] = { ...edited.defaults[1], thresholds: { ratio: "0.9", for: "15m" } };
    edited.defaults[2] = { ...edited.defaults[2], enabled: true, thresholds: { repositories: "Owner/A, owner/b" } };
    edited.rules = [{ ...edited.rules[0], threshold: "900" }, { ...edited.rules[0], key: "new", id: undefined, name: "Queue", threshold: "5" }];
    edited.maintenance = [];
    expect(countChanges(rulesDraft(saved), edited)).toBe(3 + 2 + 1);
    const body = rulesBody(saved, edited);
    expect(body.defaults).toEqual({
      queue_stalled: { enabled: false, thresholds: { after: "20m" } },
      // The channels and cooldown saved before stay.
      capacity_saturated: { severity: "critical", channels: [2], cooldown: "1h", thresholds: { ratio: 0.9 } },
      job_conclusion: { enabled: true, thresholds: { repositories: ["owner/a", "owner/b"] } },
    });
    expect(body.rules.map((rule) => [rule.id, rule.threshold])).toEqual([[3, 900], [undefined, 5]]);
    expect(body.maintenance).toEqual([]);
  });

  it("drops a kind's saved changes to use its built-in rule", () => {
    const draft = rulesDraft(doc());
    draft.defaults[1] = { ...draft.defaults[1], reset: true, severity: "info" };
    expect(rulesBody(doc(), draft).defaults).toEqual({});
  });

  it("refuses what the server would", () => {
    const bad = (change: (draft: ReturnType<typeof rulesDraft>) => void) => {
      const draft = rulesDraft(doc());
      change(draft);
      return () => rulesBody(doc(), draft);
    };
    expect(bad((d) => (d.defaults[0].thresholds.after = "ten"))).toThrow("Queue stalled: write durations such as 10m or 1h30m.");
    expect(bad((d) => (d.defaults[1].thresholds.ratio = "1.5"))).toThrow("the share is a number above 0, up to 1");
    expect(bad((d) => (d.rules[0].threshold = "x"))).toThrow("GPU wait: the threshold is a number.");
    expect(bad((d) => (d.rules[0].for = "25h"))).toThrow("up to 24h");
    expect(bad((d) => (d.maintenance[0].from = "9"))).toThrow("HH:MM");
  });
});

describe("explorer link", () => {
  it("prefills a new rule from the address", () => {
    const params = new URLSearchParams("series=queue.ready&scope=pool%3Agpu&agg=max&op=%3E%3D&threshold=12.5");
    expect(ruleFromParams(params)).toEqual({ series: "queue.ready", scope: "pool:gpu", agg: "max", op: ">=", threshold: "12.5" });
    // The explorer leaves scope out for the whole fleet.
    expect(ruleFromParams(new URLSearchParams("series=github.rate_remaining&agg=min&op=%3C&threshold=0.1")))
      .toEqual({ series: "github.rate_remaining", scope: "", agg: "min", op: "<", threshold: "0.1" });
  });

  it("ignores an address without a series, and values it cannot use", () => {
    expect(ruleFromParams(new URLSearchParams("op=>"))).toBeNull();
    expect(ruleFromParams(new URLSearchParams("series=queue.ready&op=!&threshold=lots"))).toEqual({ series: "queue.ready", scope: "" });
  });
});
