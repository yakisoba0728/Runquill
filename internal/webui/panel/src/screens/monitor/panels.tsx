// Chart parts shared by the monitoring screen and an incident's related charts: series names, scope names, the join of
// several series on their times, and one dashboard panel as a chart, bars or a heat map. Charts with the same syncId
// move their crosshairs together, and dragging across a time chart makes that span the global time range.
import { BarChart, Heatmap, TimeSeriesChart, type ChartThreshold, type ChartUnit } from "@yakihyuk0728/stratum-ui";
import { useMemo } from "react";
import { duration, number, percent } from "../../format";
import { t } from "../../i18n";
import { exploreHref, type DashboardPanel } from "../../monitor";
import { navigate, setParams } from "../../router";
import { rebucket, type SeriesState } from "../../series";
import { absoluteRange, rangeParams, timeRange } from "../../timerange";
import type { NotifyChannelBrief } from "../../types";

/** English i18n keys for the built-in series. */
export const seriesLabels: Record<string, string> = {
  "queue.ready": "Ready jobs", "queue.retry": "Retrying jobs", "queue.oldest_wait": "Longest wait",
  "runners.running": "Running runners", "runners.warm_idle": "Idle warm runners",
  "slots.used": "Slots in use", "slots.limit": "Slot limit", "slots.reserved": "Reserved slots", "hosts.offline": "Offline hosts",
  "host.cpu_reserved": "CPU reserved", "host.memory_reserved": "Memory reserved",
  "jobs.finished": "Finished jobs", "jobs.finished.success": "Succeeded", "jobs.finished.failure": "Failed",
  "jobs.finished.cancelled": "Cancelled", "jobs.finished.expired": "Expired",
  "latency.scheduler_wait": "Scheduler wait", "latency.github_assign": "GitHub assignment", "latency.execution": "Execution",
  "github.rate_remaining": "GitHub rate limit left", "freshness.webhook": "Since last webhook", "freshness.poll": "Since last poll",
  "notify.sent": "Notifications delivered", "notify.failed": "Notifications failed", "incidents.open": "Open incidents",
};

export const seriesName = (name: string) => (seriesLabels[name] ? t(seriesLabels[name]) : name);

/** A scope in words: the fleet, the environment URL channel, a channel's name, or the scope itself (pool:build). */
export function scopeLabel(scope: string, channels?: NotifyChannelBrief[]) {
  if (!scope) return t("Whole fleet");
  if (scope === "channel:env") return "RUNQUILL_NOTIFY_URL";
  const channel = /^channel:(\d+)$/.exec(scope);
  if (channel) return channels?.find((each) => each.id === Number(channel[1]))?.name ?? t("Channel {id}", { id: channel[1] });
  return scope;
}

/** The chart unit for a catalog unit: seconds and shares have their own; counts are plain numbers. */
export const chartUnit = (unit?: string): ChartUnit | undefined => (unit === "seconds" ? "s" : unit === "ratio" ? "ratio" : undefined);

/** A value in words, for summaries. */
export function valueText(unit: string | undefined, value: number | null) {
  if (value === null) return "—";
  if (unit === "seconds") return duration(Math.round(value));
  if (unit === "ratio") return percent(value, 1);
  return number(Math.round(value * 10) / 10);
}

export type Row = { time: number } & Record<string, number | null>;

export interface Column {
  key: string;
  label: string;
  points: [number, number | null][];
  color?: string | number;
}

/** The columns joined on their times (ms), oldest first. */
export function join(columns: Column[]): Row[] {
  const rows = new Map<number, Row>();
  for (const column of columns) {
    for (const [at, value] of column.points) {
      const row = rows.get(at) ?? ({ time: at * 1000 } as Row);
      row[column.key] = value;
      rows.set(at, row);
    }
  }
  return [...rows.values()].sort((a, b) => a.time - b.time);
}

export const peak = (points: [number, number | null][]) => points.reduce<number | null>((max, [, value]) => (value === null ? max : Math.max(max ?? value, value)), null);
export const latest = (points: [number, number | null][]) => [...points].reverse().find(([, value]) => value !== null)?.[1] ?? null;

/** A drag across a chart: that span becomes the global time range, in the store and the address. */
export function zoom({ start, end }: { start: Date | number; end: Date | number }) {
  const next = absoluteRange(start, end);
  timeRange.set(next);
  setParams(rangeParams(next));
}

/** The panel's columns: one per query, or one per scope of a KIND:* query. */
export function panelColumns(panel: DashboardPanel, series: SeriesState, channels?: NotifyChannelBrief[]): Column[] {
  let n = 0;
  return panel.queries.flatMap((query) => {
    const list = series.get(query) ?? [];
    if (query.scope?.endsWith("*")) return list.map((data) => ({ key: "c" + n++, label: scopeLabel(data.scope, channels), points: data.points }));
    return [{ key: "c" + n++, label: query.label ? t(query.label) : seriesName(query.series), points: list[0]?.points ?? [] }];
  });
}

/** The most cells a heat map row shows. */
const heatColumns = 30;

/** A heat map's rows by scope: each cell the highest value it covers, as a share of the limit series when there is one. */
export function heat(panel: DashboardPanel, series: SeriesState, unit?: string) {
  const [values, limits] = panel.queries.map((query) => series.get(query) ?? []);
  const list = [...values].sort((a, b) => a.scope.localeCompare(b.scope));
  const points = list[0]?.points ?? [];
  const size = Math.max(1, Math.ceil(points.length / heatColumns));
  const columns = points.filter((_, i) => i % size === 0).map(([at]) => at * 1000);
  const highest = (data: { points: [number, number | null][] } | undefined, c: number) => {
    const known = (data?.points ?? []).slice(c * size, (c + 1) * size).flatMap(([, value]) => (value === null ? [] : [value]));
    return known.length ? Math.max(...known) : null;
  };
  const share = !!limits || unit === "ratio";
  return {
    rows: list.map((data) => ({ key: data.scope, label: data.scope.replace(/^[a-z]+:/, "") })),
    columns,
    share,
    values: list.map((data) => columns.map((_, c) => {
      const value = highest(data, c);
      if (value === null) return null;
      if (limits) {
        const limit = highest(limits?.find((each) => each.scope === data.scope), c);
        return limit ? Math.min(100, (value / limit) * 100) : null;
      }
      return unit === "ratio" ? value * 100 : value;
    })),
  };
}

/** One dashboard panel: a heading with a link to the explorer, and its chart. */
export function Panel({ panel, series, unit, channels, rangeText, syncId }: {
  panel: DashboardPanel; series: SeriesState; unit?: string; channels?: NotifyChannelBrief[]; rangeText: string; syncId: string;
}) {
  const id = "panel-" + panel.id;
  const title = t(panel.title);
  const columns = useMemo(() => panelColumns(panel, series, channels), [panel, series, channels]);
  const domain: [number, number] = [series.from, series.to];
  const empty = series.loading ? undefined : t("No data recorded for this range yet.");
  const loading = series.loading && !columns.some((column) => column.points.length);
  const thresholds: ChartThreshold[] = panel.threshold ? [{ value: panel.threshold.value, label: t(panel.threshold.label), tone: "warning", fill: panel.threshold.fill }] : [];
  const first = columns[0];
  const description = first ? t("{range}: {series} peaked at {peak}; the latest value is {latest}.", {
    range: rangeText, series: first.label, peak: valueText(unit, peak(first.points)), latest: valueText(unit, latest(first.points)),
  }) : rangeText;

  let chart;
  if (panel.chart === "heatmap") {
    const grid = heat(panel, series, unit);
    chart = grid.rows.length ? (
      <Heatmap rows={grid.rows} columns={grid.columns} values={grid.values} unit={grid.share ? "percent" : chartUnit(unit)}
        domain={grid.share ? [0, 100] : undefined} maxHeight={260} label={title} description={t("{range}: the highest value per interval and scope.", { range: rangeText })}
        onCellClick={(cell) => {
          const host = /^host:(.+)$/.exec(String(cell.row.key));
          if (host) navigate("#/infra/hosts/" + encodeURIComponent(host[1]));
        }} />
    ) : <p className="chart-empty text-sm text-text-hint">{series.loading ? t("Loading…") : t("No data recorded for this range yet.")}</p>;
  } else if (panel.chart === "bars") {
    const lists = columns.map((column) => rebucket(column.points, 30));
    const rows = (lists[0] ?? []).map((bucket, i) => Object.fromEntries([["time", bucket.time], ...columns.map((column, j) => [column.key, lists[j][i]?.value ?? null])]) as Row);
    chart = (
      <BarChart data={rows} stacked height={200} x={{ key: "time", type: "time", domain }} interval={rows[1] ? rows[1].time - rows[0].time : undefined}
        loading={loading} emptyLabel={empty} label={title} description={description} syncId={syncId}
        series={columns.map((column) => ({ key: column.key, label: column.label }))} formatValue={(value) => number(value)} />
    );
  } else {
    chart = (
      <TimeSeriesChart data={join(columns)} variant={panel.chart === "stacked" ? "stacked" : "line"} height={200} x={{ key: "time", domain }} syncId={syncId}
        unit={chartUnit(unit)} thresholds={thresholds} loading={loading} emptyLabel={empty} label={title} description={description}
        series={columns.map((column) => ({ key: column.key, label: column.label }))}
        formatValue={unit === "seconds" || unit === "ratio" ? undefined : (value) => number(Math.round(value * 10) / 10)}
        onRangeSelect={zoom} />
    );
  }
  return (
    <section className="block chart-block" aria-labelledby={id}>
      <div className="block-head">
        <h2 id={id}>{title}</h2>
        <a className="text-sm" href={exploreHref(panel.queries[0])} aria-label={t("Explore {name}", { name: title })}>{t("Explore")}</a>
      </div>
      <div className="chart-frame">{chart}</div>
    </section>
  );
}
