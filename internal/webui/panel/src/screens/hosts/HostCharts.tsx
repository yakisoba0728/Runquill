// A host's charts in its detail pane (panel-v3.md §5.3), a chunk of their own: slots in use against the limit with the
// running runners, and the CPU and memory reserved for runners, over the global time range. Dragging across a chart
// makes that span the time range. Only local and ssh:// hosts record the reservation series.
import { TimeSeriesChart, formatTimeRange } from "@yakihyuk0728/stratum-ui";
import { useMemo } from "react";
import { SeriesError } from "../../components";
import { number } from "../../format";
import { t } from "../../i18n";
import { stratumLocale } from "../../i18n/stratum";
import { setParams } from "../../router";
import { useSeries, type SeriesData } from "../../series";
import { absoluteRange, rangeParams, timeRange, useTimeRange } from "../../timerange";

const names = ["slots.used", "slots.limit", "runners.running", "host.cpu_reserved", "host.memory_reserved"] as const;

type Row = { time: number } & Record<string, number | null>;

/** The series joined on their timestamps (ms), oldest first. */
function join(columns: Record<string, SeriesData | undefined>): Row[] {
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

const peak = (rows: Row[], key: string) => rows.reduce((max, row) => Math.max(max, row[key] ?? 0), 0);

export default function HostCharts({ name }: { name: string }) {
  const queries = useMemo(() => names.map((series) => ({ series, scope: "host:" + name })), [name]);
  const series = useSeries(queries);
  const range = useTimeRange();
  const rangeText = formatTimeRange(range, { locale: stratumLocale() });
  const get = (key: (typeof names)[number]) => series.get({ series: key, scope: "host:" + name })?.[0];
  const slots = useMemo(() => join({ used: get("slots.used"), limit: get("slots.limit"), running: get("runners.running") }), [series]);
  const reserved = useMemo(() => join({ cpu: get("host.cpu_reserved"), memory: get("host.memory_reserved") }), [series]);
  const domain: [number, number] = [series.from, series.to];
  const zoom = ({ start, end }: { start: Date; end: Date }) => {
    const next = absoluteRange(start, end);
    timeRange.set(next);
    setParams(rangeParams(next));
  };
  const empty = series.loading ? undefined : t("No data recorded for this range yet.");
  return (
    <section className="host-charts" aria-labelledby="host-charts">
      <h3 id="host-charts">{t("Charts")}</h3>
      <SeriesError error={series.error} />
      <TimeSeriesChart data={slots} height={160} x={{ key: "time", domain }} syncId="host" loading={series.loading && !slots.length} emptyLabel={empty}
        series={[{ key: "used", label: t("Slots used") }, { key: "limit", label: t("Slot limit") }, { key: "running", label: t("Running runners") }]}
        label={t("Slots and runners on {host}", { host: name })} formatValue={(value) => number(Math.round(value * 10) / 10)}
        description={t("{range}: up to {used} of {limit} slots in use, {running} runners running at most.", {
          range: rangeText, used: number(Math.round(peak(slots, "used"))), limit: number(Math.round(peak(slots, "limit"))), running: number(Math.round(peak(slots, "running"))),
        })} onRangeSelect={zoom} />
      {reserved.some((row) => row.cpu != null || row.memory != null) && (
        <TimeSeriesChart data={reserved} height={140} x={{ key: "time", domain }} syncId="host" unit="ratio" y={{ domain: [0, 1] }}
          series={[{ key: "cpu", label: t("Reserved CPU") }, { key: "memory", label: t("Reserved memory") }]}
          label={t("Reserved CPU and memory on {host}", { host: name })}
          description={t("{range}: reserved CPU peaked at {cpu} and reserved memory at {memory} of the host.", {
            range: rangeText, cpu: Math.round(peak(reserved, "cpu") * 100) + "%", memory: Math.round(peak(reserved, "memory") * 100) + "%",
          })} onRangeSelect={zoom} />
      )}
    </section>
  );
}
