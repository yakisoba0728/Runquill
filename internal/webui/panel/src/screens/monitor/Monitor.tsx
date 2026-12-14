// Monitoring (panel-v3.md §5.4): the built-in dashboards (#/monitor, #/monitor/DASHBOARD) and the series explorer
// (#/monitor/explore). Every chart follows the global time range; the charts of a tab move their crosshairs together,
// and dragging across one makes that span the range. Only series the manager's catalog lists are drawn, so an older
// manager shows the panels it can answer.
import { Button, Checkbox, CheckboxGroup, EmptyState, Field, Input, Select, Skeleton, Tabs, TimeSeriesChart, formatTimeRange, type ChartThreshold } from "@yakihyuk0728/stratum-ui";
import { useMemo } from "react";
import { isSample } from "../../api";
import { saveFile } from "../../actions";
import { LoadError, Page, SeriesError } from "../../components";
import { t } from "../../i18n";
import { stratumLocale } from "../../i18n/stratum";
import {
  available, compares, dashboards, explorerId, maxOverlay, ops, previousRange, readExplore, ruleHref, scopesOf, seriesCsv, shiftPoints,
  type Compare, type Dashboard, type Explore,
} from "../../monitor";
import { useRequest } from "../../request";
import { format, navigate, setParams, type Route } from "../../router";
import { hasRole } from "../../routes";
import { seriesStore, useSeries } from "../../series";
import { useUser } from "../../session";
import { absoluteRange, useTimeRange } from "../../timerange";
import type { MetricCatalog, MetricCatalogSeries, NotifyChannelBrief } from "../../types";
import { chartUnit, join, latest, Panel, peak, scopeLabel, seriesName, valueText, zoom, type Column } from "./panels";

const compareLabels: Record<Compare, string> = { none: "No comparison", day: "Yesterday", week: "Last week" };

/** The channel names for the notification charts: administrators (and the sample panel) can read them. */
function useChannels() {
  const user = useUser();
  return useRequest<NotifyChannelBrief[]>(isSample() || hasRole(user, "admin") ? "./api/notify/channels" : null).data;
}

function DashboardView({ dashboard, catalog }: { dashboard: Dashboard; catalog: MetricCatalogSeries[] }) {
  const shown = useMemo(() => available(dashboard, catalog), [dashboard, catalog]);
  const queries = useMemo(() => shown.panels.flatMap((panel) => panel.queries.map(({ label: _, ...query }) => query)), [shown]);
  const series = useSeries(queries);
  const channels = useChannels();
  const range = useTimeRange();
  const rangeText = formatTimeRange(range, { locale: stratumLocale() });
  if (!shown.panels.length) return <EmptyState title={t("This manager records none of these series yet.")} />;
  return (
    <>
      <SeriesError error={series.error} />
      <div className="monitor-grid">
        {shown.panels.map((panel) => (
          <Panel key={panel.id} panel={panel} series={series} channels={channels} rangeText={rangeText} syncId={"monitor-" + dashboard.id}
            unit={catalog.find((each) => each.name === panel.queries[0].series)?.unit} />
        ))}
      </div>
    </>
  );
}

/** A compared period's colour: its scope's palette slot faded toward the background. panel.css dashes its line. */
const comparedColor = (slot: number) => `color-mix(in oklab, var(--chart-${slot}) 55%, var(--color-surface))`;

const csvName = (state: Explore, from: number) => "runquill-" + state.series + "-" + new Date(from).toISOString().slice(0, 16).replace(/[-:T]/g, "") + ".csv";

function Explorer({ route, catalog }: { route: Route; catalog: MetricCatalogSeries[] }) {
  const state = readExplore(route.params, catalog);
  const def = catalog.find((each) => each.name === state?.series);
  const key = state ? [state.series, state.agg, ...state.scopes].join("|") : "";
  const queries = useMemo(() => state ? state.scopes.map((scope) => ({ series: state.series, agg: state.agg, ...(scope ? { scope } : {}) })) : [], [key]);
  const series = useSeries(queries);
  const previous = state ? previousRange(series, state.compare) : null;
  const fixed = useMemo(() => previous ? absoluteRange(previous.from, previous.to) : undefined, [previous?.from, previous?.to]);
  const before = useSeries(fixed ? queries : none, seriesStore, fixed);
  const channels = useChannels();
  const user = useUser();
  const range = useTimeRange();
  const rangeText = formatTimeRange(range, { locale: stratumLocale() });
  if (!state || !def) return <EmptyState title={t("This manager records no series yet.")} />;

  const columns: Column[] = queries.flatMap((query, i) => {
    const label = scopeLabel(query.scope ?? "", channels);
    // Each scope keeps its palette slot (maxOverlay is at most 8), and its compared period (key p…) a faded, dashed shade of it.
    const now: Column = { key: "s" + i, label, points: series.get(query)?.[0]?.points ?? [], color: i + 1 };
    if (!fixed) return [now];
    const then = before.get(query)?.[0]?.points ?? [];
    return [now, { key: "p" + i, label: t("{name}, {period}", { name: label, period: t(compareLabels[state.compare]) }), points: shiftPoints(then, state.compare), color: comparedColor(i + 1) }];
  });
  const offered = scopesOf(def);
  const unit = def.unit;
  const thresholds: ChartThreshold[] = state.threshold === null ? [] : [{ value: state.threshold, label: state.op, tone: "warning",
    fill: state.op.startsWith(">") ? "above" : "below" }];
  const empty = series.loading ? undefined : t("No data recorded for this range yet.");
  const loading = series.loading && !columns.some((column) => column.points.length);
  const first = columns[0];
  const admin = !isSample() && hasRole(user, "admin");
  const download = () => saveFile(new Blob([seriesCsv(columns.filter((column) => column.points.length))], { type: "text/csv" }), csvName(state, series.from));
  const scopeValue = (scopes: string[]) => (scopes.length === 1 && scopes[0] === offered[0] && offered[0] === "" ? null : scopes.join(","));

  return (
    <div className="explorer">
      <div className="filter-bar explorer-controls">
        <Field label={t("Series")}>
          <Select size="sm" value={state.series} onValueChange={(value) => setParams({ series: value, scope: null, agg: null, threshold: null })}
            options={catalog.map((each) => ({ value: each.name, label: seriesName(each.name) + " · " + each.name }))} />
        </Field>
        <Field label={t("Aggregation")}>
          <Select size="sm" value={state.agg} onValueChange={(value) => setParams({ agg: value === def.aggs[0] ? null : value })}
            options={def.aggs.map((agg) => ({ value: agg, label: agg }))} />
        </Field>
        <Field label={t("Compare with")}>
          <Select size="sm" value={state.compare} onValueChange={(value) => setParams({ compare: value === "none" ? null : value })}
            options={compares.map((value) => ({ value, label: t(compareLabels[value]) }))} />
        </Field>
        <Field label={t("Condition")}>
          <div className="explorer-condition">
            <Select size="sm" aria-label={t("Comparison")} value={state.op} fitContent onValueChange={(value) => setParams({ op: value === ">" ? null : value })}
              options={ops.map((op) => ({ value: op, label: op }))} />
            <Input size="sm" type="number" inputMode="decimal" step="any" aria-label={t("Threshold")} placeholder={t("Threshold")} defaultValue={state.threshold ?? ""}
              key={state.series} onChange={(event) => setParams({ threshold: event.currentTarget.value.trim() || null })} />
          </div>
        </Field>
      </div>
      {offered.length > 1 && (
        <CheckboxGroup label={t("Scopes")} orientation="horizontal" className="explorer-scopes"
          description={t("Lay up to {n} scopes over each other.", { n: maxOverlay })}
          value={state.scopes} onValueChange={(next) => next.length && setParams({ scope: scopeValue(next.slice(0, maxOverlay)) })}>
          {offered.map((scope) => (
            <Checkbox key={scope} value={scope} disabled={!state.scopes.includes(scope) && state.scopes.length >= maxOverlay} label={scopeLabel(scope, channels)} />
          ))}
        </CheckboxGroup>
      )}
      <section className="block chart-block" aria-labelledby="explorer-title">
        <div className="block-head">
          <h2 id="explorer-title">{seriesName(state.series) + " · " + state.agg}</h2>
          <div className="explorer-actions">
            <Button variant="secondary" size="sm" onClick={download} disabled={!columns.some((column) => column.points.length)}>{t("Download CSV")}</Button>
            {admin && (state.threshold !== null
              ? <a className="text-sm" href={ruleHref({ series: state.series, scope: state.scopes[0], agg: state.agg, op: state.op, threshold: state.threshold })}>{t("Create an alert rule from this")}</a>
              : <span className="text-sm text-text-hint">{t("Enter a threshold to create an alert rule.")}</span>)}
          </div>
        </div>
        <SeriesError error={series.error} />
        <div className="chart-frame">
          <TimeSeriesChart data={join(columns)} height={320} x={{ key: "time", domain: [series.from, series.to] }} syncId="monitor-explore"
            unit={chartUnit(unit)} thresholds={thresholds} loading={loading} emptyLabel={empty} label={seriesName(state.series)}
            series={columns.map((column) => ({ key: column.key, label: column.label, ...(column.color ? { color: column.color } : {}) }))}
            formatValue={unit === "seconds" || unit === "ratio" ? undefined : (value) => String(Math.round(value * 100) / 100)}
            description={first ? t("{range}: {series} peaked at {peak}; the latest value is {latest}.", {
              range: rangeText, series: first.label, peak: valueText(unit, peak(first.points)), latest: valueText(unit, latest(first.points)),
            }) : rangeText}
            onRangeSelect={zoom} />
        </div>
        <p className="chart-hint text-xs text-text-hint">{t("Drag across the chart to zoom in. A compared period is dashed, in a lighter shade of its scope's colour.")}</p>
      </section>
    </div>
  );
}

const none: never[] = [];

export default function Monitor({ route }: { route: Route }) {
  const tab = route.id === explorerId || dashboards.some((dashboard) => dashboard.id === route.id) ? route.id! : dashboards[0].id;
  const catalog = useRequest<MetricCatalog>("./api/metrics/catalog");
  // A tab keeps the time range and drops the explorer's choices.
  const open = (id: string) => {
    const params = new URLSearchParams([...route.params].filter(([key]) => ["range", "from", "to"].includes(key)));
    navigate(format({ screen: "monitor", id: id === dashboards[0].id ? undefined : id, params }));
  };
  const list = catalog.data?.series;
  return (
    <Tabs value={tab} onValueChange={open}>
      <Page title={t("Monitoring")} description={t("The built-in time series of this manager, for the selected time range.")} tabs={(
        <Tabs.List aria-label={t("Dashboards")}>
          {dashboards.map((dashboard) => <Tabs.Tab key={dashboard.id} value={dashboard.id}>{t(dashboard.title)}</Tabs.Tab>)}
          <Tabs.Tab value={explorerId}>{t("Explorer")}</Tabs.Tab>
        </Tabs.List>
      )}>
        {catalog.error ? <LoadError error={catalog.error} retry={catalog.reload} lead={t("The series catalog is unavailable.")} /> : (
          <Tabs.Panels>
            {[...dashboards.map((dashboard) => dashboard.id), explorerId].map((id) => (
              <Tabs.Panel key={id} value={id} className="tab-content">
                {id !== tab ? null : !list ? <Skeleton variant="rect" className="chart-skeleton" />
                  : id === explorerId ? <Explorer route={route} catalog={list} />
                    : <DashboardView dashboard={dashboards.find((dashboard) => dashboard.id === id)!} catalog={list} />}
              </Tabs.Panel>
            ))}
          </Tabs.Panels>
        )}
      </Page>
    </Tabs>
  );
}
