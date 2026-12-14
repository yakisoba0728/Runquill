// A threshold rule's preview (panel-v3.md §5.6), a chunk of its own with the chart: the last 7 days of the rule's
// series with the threshold line, and the times the rule would have opened an incident, counted in the browser
// (rules.ts previewOpenings). The range is fixed when the dialog opens, so typing does not read the series again.
import { TimeSeriesChart } from "@yakihyuk0728/stratum-ui";
import { useMemo } from "react";
import { duration, number } from "../../format";
import { t } from "../../i18n";
import { seriesStore, useSeries, type SeriesQuery } from "../../series";
import { parseDuration, previewOpenings, type RuleRow } from "./rules";

const week = 7 * 86400_000;

export default function RulePreview({ rule }: { rule: RuleRow }) {
  const range = useMemo(() => {
    const now = Math.floor(Date.now() / 60_000) * 60_000;
    return { from: new Date(now - week).toISOString(), to: new Date(now).toISOString() };
  }, []);
  const query = useMemo<SeriesQuery>(() => ({ series: rule.series, ...(rule.scope ? { scope: rule.scope } : {}), ...(rule.agg ? { agg: rule.agg } : {}) }),
    [rule.series, rule.scope, rule.agg]);
  const queries = useMemo(() => [query], [query]);
  const series = useSeries(queries, seriesStore, range);
  const data = series.get(query)?.[0];
  const threshold = Number(rule.threshold);
  const forSeconds = parseDuration(rule.for || "0s");
  const valid = rule.threshold.trim() !== "" && Number.isFinite(threshold) && forSeconds !== null;
  const openings = useMemo(() => (data && valid ? previewOpenings(data.points, data.step, { op: rule.op, threshold, forSeconds: forSeconds! }) : []),
    [data, valid, rule.op, threshold, forSeconds]);
  const rows = useMemo(() => (data?.points ?? []).map(([at, value]) => ({ time: at * 1000, value })), [data]);
  const seconds = data?.unit === "seconds";
  const format = (value: number) => (seconds ? duration(value) : number(Math.round(value * 1000) / 1000));
  const lastPoint = rows.at(-1)?.time ?? series.to;

  let summary: string;
  if (series.error && !data) summary = series.error.message;
  else if (!data) summary = t("Reading the last 7 days…");
  else if (!rows.some((row) => row.value !== null)) summary = t("This series has no points in the last 7 days.");
  else if (!valid) summary = t("Enter a threshold to see how often the rule would have opened.");
  else if (!openings.length) summary = t("Over the last 7 days, this rule would not have opened an incident.");
  else summary = t("Over the last 7 days, this rule would have opened an incident {n} times.", { n: openings.length });

  return (
    <section className="rule-preview" aria-labelledby="rule-preview-title">
      <h3 id="rule-preview-title">{t("Preview")}</h3>
      <p role="status" className="text-sm">{summary}</p>
      {data && (
        <TimeSeriesChart
          data={rows}
          series={[{ key: "value", label: rule.series }]}
          x={{ key: "time", domain: [series.from, series.to] }}
          height={180}
          legend={false}
          label={t("{series} over the last 7 days", { series: rule.series })}
          description={summary}
          formatValue={format}
          thresholds={valid ? [{ value: threshold, label: t("Threshold"), tone: rule.severity === "critical" ? "danger" : "warning" }] : []}
          annotations={openings.map((opening) => ({ start: opening.start * 1000, end: (opening.end ?? lastPoint / 1000) * 1000, label: t("Would open"), tone: "danger" as const }))}
        />
      )}
      <p className="text-xs text-text-hint">{t("Estimated from the stored points; the manager checks each 1- or 5-minute point.")}</p>
    </section>
  );
}
