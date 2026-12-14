import { describe, expect, it } from "vitest";
import { activeWindow, instantToWall, parseDays, wallWeek, warmItems, wallToInstant, windowMinutes, zoneOffset } from "./warm";

const iso = (ms: number) => new Date(ms).toISOString();
const label = (warm: number) => warm + " warm";

describe("warm schedules", () => {
  it("reads days like the server: ranges, wrapping ranges, lists and every day", () => {
    expect(parseDays("mon-fri")).toEqual([1, 2, 3, 4, 5]);
    expect(parseDays("fri-mon")).toEqual([0, 1, 5, 6]);
    expect(parseDays("sat, sun")).toEqual([0, 6]);
    expect(parseDays("")).toEqual([0, 1, 2, 3, 4, 5, 6]);
    expect(parseDays("weekdays")).toBeNull();
  });

  it("ends a window the next day when to is before from, and lasts a day when they match", () => {
    expect(windowMinutes(9 * 60, 18 * 60)).toBe(540);
    expect(windowMinutes(22 * 60, 6 * 60)).toBe(480);
    expect(windowMinutes(0, 0)).toBe(1440);
  });

  it("moves wall-clock times in the pool's zone to real time, across daylight saving", () => {
    expect(zoneOffset(Date.UTC(2026, 11, 14), "Asia/Seoul")).toBe(9 * 3600_000);
    expect(zoneOffset(Date.UTC(2026, 6, 1), "America/New_York")).toBe(-4 * 3600_000);
    expect(zoneOffset(Date.UTC(2026, 0, 1), "America/New_York")).toBe(-5 * 3600_000);
    expect(iso(wallToInstant(Date.UTC(2026, 11, 14, 9), "Asia/Seoul"))).toBe("2026-12-14T00:00:00.000Z");
    expect(zoneOffset(0, "Not/AZone")).toBe(0);
  });

  it("spreads a week of windows in the pool's zone, overnight windows included", () => {
    const pool = {
      name: "build", warm: 1, warm_timezone: "Asia/Seoul",
      warm_schedule: [{ days: "mon-fri", from: "09:00", to: "18:00", warm: 3 }, { days: "sun", from: "22:00", to: "02:00", warm: 0 }],
    };
    // Monday 2026-12-14 00:00 Seoul to the next Monday.
    const start = Date.UTC(2026, 11, 13, 15);
    const items = warmItems(pool, { start, end: start + 7 * 86400_000 }, label);
    const day = items.filter((item) => item.warm === 3);
    expect(day).toHaveLength(5);
    expect(iso(day[0].start)).toBe("2026-12-14T00:00:00.000Z");
    expect(iso(day[0].end)).toBe("2026-12-14T09:00:00.000Z");
    expect(day[0]).toMatchObject({ row: "build", label: "3 warm", tone: "accent" });
    const night = items.filter((item) => item.warm === 0);
    // Sunday 22:00 to Monday 02:00 Seoul: the one that started the Sunday before reaches into the range, and the last
    // Sunday's starts before it ends.
    expect(night.map((item) => iso(item.start))).toEqual(["2026-12-13T13:00:00.000Z", "2026-12-20T13:00:00.000Z"]);
    expect(night[0].tone).toBe("neutral");
    expect(activeWindow(items, Date.UTC(2026, 11, 15, 3))?.warm).toBe(3);
    expect(activeWindow(items, Date.UTC(2026, 11, 15, 12))).toBeUndefined();
  });

  it("keeps the windows on the pool's wall clock for a Gantt that draws the pool's own week", () => {
    const pool = { name: "build", warm: 1, warm_timezone: "America/New_York", warm_schedule: [{ days: "sun", from: "01:00", to: "04:00", warm: 2 }] };
    // Sunday 2026-03-08 03:30 in New York, just after clocks moved forward; the browser's zone plays no part.
    const now = instantToWall(Date.parse("2026-03-08T07:30:00Z"), "America/New_York");
    expect(iso(now)).toBe("2026-03-08T03:30:00.000Z");
    const week = wallWeek(now);
    expect([iso(week.start.getTime()), iso(week.end.getTime())]).toEqual(["2026-03-08T00:00:00.000Z", "2026-03-15T00:00:00.000Z"]);
    const items = warmItems(pool, { start: week.start.getTime(), end: week.end.getTime() }, label, undefined, "wall");
    // 01:00 to 04:00 as written, though the day skipped 02:00 to 03:00.
    expect(items.map((item) => [iso(item.start), iso(item.end)])).toEqual([["2026-03-08T01:00:00.000Z", "2026-03-08T04:00:00.000Z"]]);
    // A Saturday's week starts the Sunday before.
    expect(iso(wallWeek(Date.UTC(2026, 11, 19, 23, 59)).start.getTime())).toBe("2026-12-13T00:00:00.000Z");
  });

  it("draws nothing for a pool without a schedule or with a window it cannot read", () => {
    expect(warmItems({ name: "default", warm: 2 }, { start: 0, end: 7 * 86400_000 }, label)).toEqual([]);
    expect(warmItems({ name: "x", warm_schedule: [{ days: "someday", from: "09:00", to: "10:00", warm: 1 }] }, { start: 0, end: 86400_000 }, label)).toEqual([]);
  });
});
