import { afterEach, describe, expect, it } from "vitest";
import { absoluteRange, bucketRange, defaultRange, isLive, rangeFromParams, rangeParams, resolveRange, syncRange, timeRange } from "./timerange";

const now = Date.UTC(2026, 11, 14, 9, 41, 37, 250);
const params = (query: string) => new URLSearchParams(query);

afterEach(() => timeRange.set(defaultRange));

describe("time range", () => {
  it("reads ?range= and ?from=&to= from the address", () => {
    expect(rangeFromParams(params("range=6h"))).toEqual({ from: "now-6h", to: "now" });
    expect(rangeFromParams(params("from=now-2d&to=now-1d"))).toEqual({ from: "now-2d", to: "now-1d" });
    expect(rangeFromParams(params("from=2026-12-01T00:00:00.000Z&to=2026-12-02T00:00:00.000Z")))
      .toEqual({ from: "2026-12-01T00:00:00.000Z", to: "2026-12-02T00:00:00.000Z" });
    expect(rangeFromParams(params(""))).toBeNull();
    expect(rangeFromParams(params("range=6 hours"))).toBeNull();
    expect(rangeFromParams(params("from=now-1h"))).toBeNull();
  });

  it("writes a quick range as ?range=, leaves the default out and writes other ranges as from and to", () => {
    expect(rangeParams({ from: "now-6h", to: "now" })).toEqual({ range: "6h", from: null, to: null });
    expect(rangeParams(defaultRange)).toEqual({ range: null, from: null, to: null });
    expect(rangeParams({ from: "now/d", to: "now" })).toEqual({ range: null, from: "now/d", to: "now" });
    const fixed = absoluteRange(Date.UTC(2026, 11, 1), Date.UTC(2026, 11, 2));
    expect(rangeParams(fixed)).toEqual({ range: null, from: "2026-12-01T00:00:00.000Z", to: "2026-12-02T00:00:00.000Z" });
    expect(rangeFromParams(new URLSearchParams({ from: fixed.from, to: fixed.to }))).toEqual(fixed);
  });

  it("moves a relative range with the clock and keeps an absolute one", () => {
    expect(isLive({ from: "now-6h", to: "now" })).toBe(true);
    expect(isLive(absoluteRange(0, 1000))).toBe(false);
    expect(resolveRange({ from: "now-6h", to: "now" }, now)).toEqual({ from: now - 6 * 3600_000, to: now });
    const fixed = absoluteRange(Date.UTC(2026, 11, 1), Date.UTC(2026, 11, 2));
    expect(resolveRange(fixed, now)).toEqual(resolveRange(fixed, now + 86400_000));
  });

  it("falls back to the last hour for a range it cannot read", () => {
    expect(resolveRange({ from: "yesterday-ish", to: "now" }, now)).toEqual({ from: now - 3600_000, to: now });
  });

  it("rounds a live range to whole minutes, so reads within a minute share one answer", () => {
    const a = bucketRange({ from: "now-6h", to: "now" }, now);
    const b = bucketRange({ from: "now-6h", to: "now" }, now + 20_000);
    expect(a).toEqual(b);
    expect(a.to).toBe(Date.UTC(2026, 11, 14, 9, 41));
    expect(a.to - a.from).toBe(6 * 3600_000);
    expect(bucketRange({ from: "now-6h", to: "now" }, now + 30_000).to).toBe(Date.UTC(2026, 11, 14, 9, 42));
    const fixed = absoluteRange(Date.UTC(2026, 11, 1, 0, 0, 0, 400), Date.UTC(2026, 11, 2, 0, 0, 0, 900));
    expect(bucketRange(fixed, now)).toEqual({ from: Date.UTC(2026, 11, 1), to: Date.UTC(2026, 11, 2) });
  });

  it("lets a shared address win, and otherwise writes the store's range into the address", () => {
    expect(syncRange(params("range=24h"))).toBeNull();
    expect(timeRange.get()).toEqual({ from: "now-24h", to: "now" });
    // Another screen without a range in its address takes the one chosen before.
    expect(syncRange(params("status=all"))).toEqual({ range: "24h", from: null, to: null });
    expect(syncRange(params("status=all&range=24h"))).toBeNull();
    timeRange.set(defaultRange);
    expect(syncRange(params(""))).toBeNull();
  });

  it("tells subscribers only about a real change", () => {
    let calls = 0;
    const stop = timeRange.subscribe(() => calls++);
    timeRange.set({ from: "now-7d", to: "now" });
    timeRange.set({ from: "now-7d", to: "now" });
    stop();
    expect(calls).toBe(1);
  });
});
