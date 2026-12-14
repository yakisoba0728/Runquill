// Home's four charts (panel-v3.md §5.1), a chunk of their own so the figures draw first (§7): the queue and running
// runners, the scheduler wait p50 and p95, slot use per host, and finished jobs by result. Each has a name, a one-line
// summary for assistive technology and Stratum's table view. Selecting a point opens the jobs queued in that interval,
// a heat map cell opens the host, and dragging across a time chart makes that span the global time range.
import { BarChart, Heatmap, TimeSeriesChart, formatTimeRange, type ChartActive, type ChartThreshold } from "@yakihyuk0728/stratum-ui";
import { useMemo, useRef, type MouseEvent, type PointerEvent, type ReactNode } from "react";
import { duration, number } from "../../format";
import { t } from "../../i18n";
import { stratumLocale } from "../../i18n/stratum";
import { navigate, setParams } from "../../router";
import { rebucket, type SeriesData, type SeriesState } from "../../series";
import { absoluteRange, rangeParams, timeRange, useTimeRange } from "../../timerange";
import type { Snapshot } from "../../types";
import { outcomes } from "./queries";

type Row = { time: number } & Record<string, number | null>;

/** The series joined on their timestamps (ms), oldest first. */
export function join(columns: Record<string, SeriesData | undefined>): Row[] {
  const rows = new Map<number, Row>();
  for (const [key, data] of Object.entries(columns)) {
    for (const [at, value] of data?.points ?? []) {
      const row = rows.get(at) ?? ({ time: at * 1000 } as Row);
      row[key] = value;
      rows.set(at, row);
    }
  }
  return [...rows.values()].sort((a, b) => a.time - b.time);
}

const peak = (rows: Row[], key: string) => rows.reduce<number | null>((max, row) => (row[key] == null ? max : Math.max(max ?? 0, row[key]!)), null);
const latest = (rows: Row[], key: string) => [...rows].reverse().find((row) => row[key] != null)?.[key] ?? null;

/** The most cells a heat map row shows. */
const heatColumns = 30;

/** The stall alert's default (RUNQUILL_NOTIFY_STALL_AFTER): a wait this long opens a queue_stalled incident. */
export const stallSeconds = 600;

/** The interval behind a chart index: from its time to the next point's (or one step on). */
function interval(rows: Row[], index: number) {
  const row = rows[index];
  if (!row) return null;
  const step = rows[1] ? rows[1].time - rows[0].time : 60_000;
  return { from: Math.floor(row.time / 1000), to: Math.floor((rows[index + 1]?.time ?? row.time + step) / 1000) };
}

/** A chart's frame: a heading, the chart, and a hint line. Clicks that are not the end of a drag open the active point. */
function ChartBlock({ id, title, hint, children, onOpen }: { id: string; title: string; hint?: string; children: ReactNode; onOpen?: () => void }) {
  const down = useRef<{ x: number; y: number } | null>(null);
  const press = (event: PointerEvent) => (down.current = { x: event.clientX, y: event.clientY });
  const click = (event: MouseEvent) => {
    const start = down.current;
    down.current = null;
    if (!onOpen || !start || Math.hypot(event.clientX - start.x, event.clientY - start.y) > 4) return;
    if ((event.target as Element).closest("button, a, [role=switch], table")) return;
    onOpen();
  };
  return (
    <section className="block chart-block" aria-labelledby={id}>
      <h2 id={id}>{title}</h2>
      <div className="chart-frame" onPointerDown={press} onClick={click}>{children}</div>
      {hint && <p className="chart-hint text-xs text-text-hint">{hint}</p>}
    </section>
  );
}

export default function Charts({ series, snapshot }: { series: SeriesState; snapshot: Snapshot | null }) {
  const range = useTimeRange();
  const locale = stratumLocale();
  const rangeText = formatTimeRange(range, { locale });
  const domain: [number, number] = [series.from, series.to];
  const zoom = ({ start, end }: { start: Date; end: Date }) => {
    const next = absoluteRange(start, end);
    timeRange.set(next);
    setParams(rangeParams(next));
  };
  const fleet = (name: string, agg?: string) => series.get({ series: name, ...(agg ? { agg } : {}) })?.[0];
  const active = useRef<Record<string, ChartActive | null>>({});
  const track = (key: string) => (next: ChartActive | null) => {
    if (next) active.current[key] = next;
  };
  const openJobs = (rows: Row[], key: string) => () => {
    const span = interval(rows, active.current[key]?.index ?? -1);
    if (span) navigate("#/jobs?tab=history&from=" + span.from + "&to=" + span.to);
  };

  const queue = useMemo(() => join({ ready: fleet("queue.ready"), retry: fleet("queue.retry"), running: fleet("runners.running") }), [series]);
  const waits = useMemo(() => join({ p50: fleet("latency.scheduler_wait", "p50"), p95: fleet("latency.scheduler_wait", "p95") }), [series]);
  const throughput = useMemo(() => {
    const lists = outcomes.map((outcome) => rebucket(fleet("jobs.finished." + outcome)?.points ?? [], 30));
    return lists[0].map((bucket, i) => Object.fromEntries([["time", bucket.time], ...outcomes.map((outcome, j) => [outcome, lists[j][i]?.value ?? null])]) as Row);
  }, [series]);
  const interval30 = throughput[1] ? throughput[1].time - throughput[0].time : undefined;

  // Slot use per host: slots.used from the series over each host's slot limit in the snapshot.
  const hosts = useMemo(() => {
    const limits = new Map((snapshot?.fleet?.hosts ?? []).map((host) => [host.name, host.slot_limit]));
    const list = (series.get({ series: "slots.used", scope: "host:*", agg: "max" }) ?? [])
      .map((data) => ({ name: data.scope.replace(/^host:/, ""), data }))
      .filter((host) => limits.has(host.name) || !snapshot?.fleet?.hosts)
      .sort((a, b) => a.name.localeCompare(b.name));
    // At most heatColumns cells a row, each the highest of the points it covers, so a cell stays wide enough to select.
    const points = list[0]?.data.points ?? [];
    const size = Math.max(1, Math.ceil(points.length / heatColumns));
    const columns = points.filter((_, i) => i % size === 0).map(([at]) => at * 1000);
    return {
      rows: list.map((host) => host.name),
      columns,
      values: list.map((host) => columns.map((_, c) => {
        const known = host.data.points.slice(c * size, (c + 1) * size).flatMap(([, value]) => (value === null ? [] : [value]));
        const limit = limits.get(host.name);
        return !known.length || !limit ? null : Math.min(100, (Math.max(...known) / limit) * 100);
      })),
    };
  }, [series, snapshot]);

  const wantsThreshold = (peak(waits, "p95") ?? 0) >= stallSeconds / 3;
  const thresholds: ChartThreshold[] = wantsThreshold ? [{ value: stallSeconds, label: t("Stall alert"), tone: "warning", fill: "above" }] : [];
  const empty = series.loading ? undefined : t("No data recorded for this range yet.");
  const hint = t("Select a point to list its jobs. Drag across the chart to zoom in.");

  return (
    <div className="home-charts">
      <ChartBlock id="chart-queue" title={t("Queue and runners")} hint={hint} onOpen={openJobs(queue, "queue")}>
        <TimeSeriesChart data={queue} variant="stacked" height={200} x={{ key: "time", domain }} syncId="home" loading={series.loading && !queue.length}
          series={[{ key: "ready", label: t("Ready") }, { key: "retry", label: t("Retrying") }, { key: "running", label: t("Running") }]}
          label={t("Queue and runners")} emptyLabel={empty} formatValue={(value) => number(Math.round(value * 10) / 10)}
          description={t("{range}: waiting jobs peaked at {peak} and are {now} now; running runners peaked at {running}.", {
            range: rangeText, peak: number(Math.round((peak(queue, "ready") ?? 0) + (peak(queue, "retry") ?? 0))),
            now: number(Math.round((latest(queue, "ready") ?? 0) + (latest(queue, "retry") ?? 0))), running: number(Math.round(peak(queue, "running") ?? 0)),
          })}
          onRangeSelect={zoom} onActiveChange={track("queue")} />
      </ChartBlock>
      <ChartBlock id="chart-wait" title={t("Scheduler wait p50 and p95")} hint={hint} onOpen={openJobs(waits, "wait")}>
        <TimeSeriesChart data={waits} height={200} x={{ key: "time", domain }} syncId="home" unit="s" thresholds={thresholds}
          loading={series.loading && !waits.length} emptyLabel={empty}
          series={[{ key: "p50", label: "p50" }, { key: "p95", label: "p95" }]} label={t("Scheduler wait p50 and p95")}
          description={t("{range}: the p95 wait peaked at {peak}; the latest p50 is {p50}.", {
            range: rangeText, peak: duration(Math.round(peak(waits, "p95") ?? 0)), p50: duration(Math.round(latest(waits, "p50") ?? 0)),
          })}
          onRangeSelect={zoom} onActiveChange={track("wait")} />
      </ChartBlock>
      <section className="block chart-block" aria-labelledby="chart-hosts">
        <h2 id="chart-hosts">{t("Slot use per host")}</h2>
        {hosts.rows.length ? (
          <Heatmap rows={hosts.rows} columns={hosts.columns} values={hosts.values} unit="percent" domain={[0, 100]} maxHeight={220}
            label={t("Slot use per host")} description={t("{range}: the share of each host's slots in use, highest per interval.", { range: rangeText })}
            onCellClick={(cell) => navigate("#/infra/hosts/" + encodeURIComponent(String(cell.row.key)))} />
        ) : <p className="chart-empty text-sm text-text-hint">{series.loading ? t("Loading…") : t("No data recorded for this range yet.")}</p>}
        <p className="chart-hint text-xs text-text-hint">{t("Select a cell to open its host.")}</p>
      </section>
      <ChartBlock id="chart-throughput" title={t("Finished jobs by result")} hint={t("Select a bar to list its jobs.")} onOpen={openJobs(throughput, "throughput")}>
        <BarChart data={throughput} stacked height={200} x={{ key: "time", type: "time", domain }} interval={interval30}
          loading={series.loading && !throughput.length} emptyLabel={empty} label={t("Finished jobs by result")}
          series={[{ key: "success", label: t("Succeeded"), color: "var(--color-success)" }, { key: "failure", label: t("Failed"), color: "var(--color-danger)" },
            { key: "cancelled", label: t("Cancelled"), color: "var(--chart-other)" }, { key: "expired", label: t("Expired"), color: "var(--color-warning)" }]}
          formatValue={(value) => number(value)}
          description={t("{range}: {n} jobs finished, {failed} of them failed.", {
            range: rangeText, n: number(throughput.reduce((n, row) => n + outcomes.reduce((m, key) => m + (row[key] ?? 0), 0), 0)),
            failed: number(throughput.reduce((n, row) => n + (row.failure ?? 0), 0)),
          })}
          onActiveChange={track("throughput")} />
      </ChartBlock>
    </div>
  );
}
