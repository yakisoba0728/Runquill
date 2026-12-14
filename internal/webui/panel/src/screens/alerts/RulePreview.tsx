// A threshold rule's preview (panel-v3.md §5.6), a chunk of its own with the chart: the last 7 days of the rule's
// series with the threshold line, and the times the rule would have opened an incident, counted in the browser
// (rules.ts previewOpenings). The range is fixed when the dialog opens, so typing does not read the series again.
// The week is read in two halves: 7 days of 5-minute points are more than the 1500 one answer holds, and the manager
// would widen them to 10 minutes.
import { TimeSeriesChart } from "@yakihyuk0728/stratum-ui";
import { useMemo } from "react";
import { SeriesError } from "../../components";
import { duration, number } from "../../format";
import { t } from "../../i18n";
import { seriesStore, useSeries, type SeriesQuery } from "../../series";
import { joinHalves, parseDuration, previewHalves, previewOpenings, type RuleRow } from "./rules";

/** finest: the series' finest resolution in seconds (the catalog's first), which the manager checks. */
export default function RulePreview({ rule, finest }: { rule: RuleRow; finest?: number }) {
  const halves = useMemo(() => previewHalves(Date.now()), []);
  const query = useMemo<SeriesQuery>(() => ({ series: rule.series, ...(rule.scope ? { scope: rule.scope } : {}), ...(rule.agg ? { agg: rule.agg } : {}) }),
    [rule.series, rule.scope, rule.agg]);
  const queries = useMemo(() => [query], [query]);
  const earlier = useSeries(queries, seriesStore, halves[0]);
  const series = useSeries(queries, seriesStore, halves[1]);
  const error = earlier.error ?? series.error;
  const data = useMemo(() => joinHalves(earlier.get(query)?.[0], series.get(query)?.[0]), [earlier, series, query]);
  const threshold = Number(rule.threshold);
  const forSeconds = parseDuration(rule.for || "0s");
  const valid = rule.threshold.trim() !== "" && Number.isFinite(threshold) && forSeconds !== null;
  const openings = useMemo(() => (data && valid ? previewOpenings(data.points, data.step, { op: rule.op, threshold, forSeconds: forSeconds! }) : []),
    [data, valid, rule.op, threshold, forSeconds]);
  const rows = useMemo(() => (data?.points ?? []).map(([at, value]) => ({ time: at * 1000, value })), [data]);
  const seconds = data?.unit === "seconds";
  const format = (value: number) => (seconds ? duration(value) : number(Math.round(value * 1000) / 1000));
  const lastPoint = rows.at(-1)?.time ?? series.to;
  // The manager checks each point at the series' finest resolution: on those points the count is the manager's own.
  const exact = !!data && finest !== undefined && data.step === finest;

  let summary: string;
  if (error && !data) summary = error.status === 404 ? t("This series has no points in the last 7 days.") : "";
  else if (!data) summary = t("Reading the last 7 days…");
  else if (!rows.some((row) => row.value !== null)) summary = t("This series has no points in the last 7 days.");
  else if (!valid) summary = t("Enter a threshold to see how often the rule would have opened.");
  else if (!openings.length) summary = t("Over the last 7 days, this rule would not have opened an incident.");
  else summary = t("Over the last 7 days, this rule would have opened an incident {n} times.", { n: openings.length });

  return (
    <section className="rule-preview" aria-labelledby="rule-preview-title">
      <h3 id="rule-preview-title">{t("Preview")}</h3>
      <p role="status" className="text-sm">{summary}</p>
      {!data && <SeriesError error={error} />}
      {data && (
        <TimeSeriesChart
          data={rows}
          series={[{ key: "value", label: rule.series }]}
          x={{ key: "time", domain: [earlier.from, series.to] }}
          height={180}
          legend={false}
          label={t("{series} over the last 7 days", { series: rule.series })}
          description={summary}
          formatValue={format}
          thresholds={valid ? [{ value: threshold, label: t("Threshold"), tone: rule.severity === "critical" ? "danger" : "warning" }] : []}
          annotations={openings.map((opening) => ({ start: opening.start * 1000, end: (opening.end ?? lastPoint / 1000) * 1000, label: t("Would open"), tone: "danger" as const }))}
        />
      )}
      <p className="text-xs text-text-hint">{exact ? t("Counted from the same 5-minute points the manager checks.")
        : t("Estimated from 5-minute points; the manager checks each {n}-minute point.", { n: (finest ?? 60) / 60 })}</p>
    </section>
  );
}
