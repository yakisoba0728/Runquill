// Warm schedules (panel-v3.md §5.3): a pool's warm_schedule windows (warm_schedule.go) spread over a span as Gantt items.
// The windows are wall-clock times in the pool's warm_timezone, so each is expanded with Stratum's expandRecurrence on
// that zone's wall clock (read as UTC), and its ends are then moved to real time with the zone's offset, or kept on the
// wall clock for a Gantt that draws the pool's own days with `utc`. Like the server, a window whose to is earlier than
// its from ends the next day, and one whose to equals its from lasts a day.
import { expandRecurrence, type GanttItem } from "@yakihyuk0728/stratum-ui";
import type { StatusPool } from "../../types";

const dayNames = ["sun", "mon", "tue", "wed", "thu", "fri", "sat"];
const day = 86_400_000;

/** The weekdays (0 is Sunday) a window starts on: "mon-fri", "fri-mon", "sat,sun"; empty is every day. null when unreadable. */
export function parseDays(raw = ""): number[] | null {
  if (!raw.trim()) return [0, 1, 2, 3, 4, 5, 6];
  const days = new Set<number>();
  for (const part of raw.toLowerCase().split(",")) {
    const [first, last] = part.split("-");
    const start = dayNames.indexOf(first.trim());
    const end = last === undefined ? start : dayNames.indexOf(last.trim());
    if (start < 0 || end < 0) return null;
    for (let d = start; ; d = (d + 1) % 7) {
      days.add(d);
      if (d === end) break;
    }
  }
  return [...days].sort((a, b) => a - b);
}

/** HH:MM as minutes after midnight, or null. */
export function parseClock(raw: string): number | null {
  const match = /^(\d{1,2}):(\d{2})$/.exec(raw.trim());
  if (!match || Number(match[1]) > 23 || Number(match[2]) > 59) return null;
  return Number(match[1]) * 60 + Number(match[2]);
}

/** Minutes a window lasts: past midnight when to is before from, a whole day when they are equal. */
export const windowMinutes = (from: number, to: number) => ((to - from + 1440) % 1440) || 1440;

const formats = new Map<string, Intl.DateTimeFormat | null>();

/** How far the zone's wall clock is ahead of UTC at an instant, in ms (Asia/Seoul: 9 hours). 0 for a zone this browser cannot read. */
export function zoneOffset(at: number, zone: string): number {
  if (!zone || zone === "UTC") return 0;
  if (!formats.has(zone)) {
    try {
      formats.set(zone, new Intl.DateTimeFormat("en-US", { timeZone: zone, hourCycle: "h23", year: "numeric", month: "numeric", day: "numeric",
        hour: "numeric", minute: "numeric", second: "numeric" }));
    } catch {
      formats.set(zone, null);
    }
  }
  const format = formats.get(zone);
  if (!format) return 0;
  const parts = Object.fromEntries(format.formatToParts(new Date(at)).map((part) => [part.type, Number(part.value)]));
  const wall = Date.UTC(parts.year, parts.month - 1, parts.day, parts.hour % 24, parts.minute, parts.second);
  return wall - Math.floor(at / 1000) * 1000;
}

/** The instant a wall-clock time in the zone (given as if it were UTC, in ms) happens. */
export function wallToInstant(wall: number, zone: string) {
  const guess = wall - zoneOffset(wall, zone);
  return wall - zoneOffset(guess, zone);
}

/** An instant on the zone's wall clock, given as if it were UTC (ms). */
export const instantToWall = (at: number, zone: string) => at + zoneOffset(at, zone);

/** The week, Sunday to Sunday, that holds a wall-clock time given as if it were UTC: Gantt's week view with `utc`. */
export function wallWeek(wall: number) {
  const date = new Date(wall);
  const start = Date.UTC(date.getUTCFullYear(), date.getUTCMonth(), date.getUTCDate() - date.getUTCDay());
  return { start: new Date(start), end: new Date(start + 7 * day) };
}

export interface WarmItem extends GanttItem {
  start: number;
  end: number;
  warm: number;
}

/**
 * The pool's warm windows that touch [start, end) (ms), as Gantt items on the pool's row, earliest first. label names a
 * window by its warm count, and describe (the tooltip) too. Windows above the pool's own warm count are accent bars,
 * the others neutral. On the "wall" clock, the range and the items are the pool's wall-clock times given as if they
 * were UTC.
 */
export function warmItems(pool: StatusPool, range: { start: number; end: number }, label: (warm: number) => string,
  describe?: (warm: number) => string, clock: "instant" | "wall" = "instant"): WarmItem[] {
  const zone = pool.warm_timezone || "UTC";
  const onWall = clock === "wall";
  const wall = onWall ? { start: range.start - 2 * day, end: range.end + 2 * day }
    : { start: instantToWall(range.start, zone) - 2 * day, end: instantToWall(range.end, zone) + 2 * day };
  const items: WarmItem[] = [];
  (pool.warm_schedule ?? []).forEach((window, i) => {
    const weekdays = parseDays(window.days);
    const from = parseClock(window.from);
    const to = parseClock(window.to);
    if (!weekdays || from === null || to === null) return;
    // 2000-01-02 was a Sunday; expandRecurrence takes the time of day from this first start.
    const rule = { id: pool.name + "-" + i, start: Date.UTC(2000, 0, 2) + from * 60_000, duration: windowMinutes(from, to) * 60_000,
      every: "week" as const, weekdays, utc: true, item: {} };
    for (const occurrence of expandRecurrence(rule, wall)) {
      const start = onWall ? occurrence.start : wallToInstant(occurrence.start, zone);
      const end = onWall ? occurrence.end : wallToInstant(occurrence.end, zone);
      if (end <= range.start || start >= range.end) continue;
      items.push({ id: occurrence.id, row: pool.name, start, end, warm: window.warm, label: label(window.warm),
        tone: window.warm > (pool.warm ?? 0) ? "accent" : "neutral", ...(describe ? { description: describe(window.warm) } : {}) });
    }
  });
  return items.sort((a, b) => a.start - b.start);
}

/** The window covering an instant, if any. */
export const activeWindow = (items: WarmItem[], at: number) => items.find((item) => item.start <= at && at < item.end);
