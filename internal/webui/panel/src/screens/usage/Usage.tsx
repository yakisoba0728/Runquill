// Usage (design §3.10, §4.13, panel-v3.md §5.7): finished-job totals over UTC days from GET /api/usage, grouped by day,
// repository, pool or host; cost rates and budgets (CostTab.tsx); and CPU and memory right-sizing from
// GET /api/usage/rightsizing, as three tabs of one screen. Ported from panelweb/views/usage.js.
// Dates are native date inputs: Stratum 0.1.1's DateRangePicker has Korean calendar labels it does not let us replace.
// Cost (usage_cost.go) shows only when an admin or RUNQUILL_USAGE_COST set rates; otherwise the screen is as before.
import { AnimatedNumber, Button, DataTable, EmptyState, Field, Input, SegmentedControl, Select, Skeleton, Tabs, toast, type Column } from "@yakihyuk0728/stratum-ui";
import { useEffect, useMemo, useState, type ReactNode } from "react";
import { send, useBusy } from "../../actions";
import { useScreenCommands, type ScreenCommand } from "../../commands";
import { KeyValue, LoadError, Notice, Page, StatusBadge } from "../../components";
import { Meter, StatTile } from "../../components/metrics";
import { BarChart } from "../../components/BarChart";
import { poolName } from "../../fleet";
import { cpus, day, duration, mib, number, percent } from "../../format";
import { t } from "../../i18n";
import { setParams, type Route } from "../../router";
import { useRequest } from "../../request";
import { confirm } from "../../dialogs";
import { can } from "../../session";
import type { RightsizingGroup, RightsizingReport, RightsizingResource, UsageCost, UsageReport, UsageTotals } from "../../types";
import type { Settings } from "../settings/draft";
import { costText, money, moneyFormat, priced } from "./cost";
import { CostRates } from "./CostRates";
import { CostTab } from "./CostTab";
import { groups, presets, rightsizingQuery, usageGroup, usageQuery, usageRange } from "./params";
import { applyTarget, appliedPolicy, type LimitChange } from "./rightsizing";

type Row = UsageTotals & { key: string };

// Wait fields are 0 when no finished job in the row had a known wait.
const wait = (row: UsageTotals, seconds: number) => (row.wait_count ? duration(seconds) : "—");

type Metric = { label: string; value: (row: Row) => number; text: (row: Row) => string };

const metrics: Record<string, Metric> = {
  jobs: { label: "Finished jobs", value: (row) => row.jobs, text: (row) => number(row.jobs) },
  failed: { label: "Failed", value: (row) => row.failed, text: (row) => number(row.failed) },
  github_succeeded: { label: "Succeeded on GitHub", value: (row) => row.github_succeeded, text: (row) => number(row.github_succeeded) },
  github_failed: { label: "Failed on GitHub", value: (row) => row.github_failed, text: (row) => number(row.github_failed) },
  runner: { label: "Runner time", value: (row) => row.runner_seconds, text: (row) => duration(row.runner_seconds) },
  p50: { label: "Median wait", value: (row) => (row.wait_count ? row.wait_p50_seconds : 0), text: (row) => wait(row, row.wait_p50_seconds) },
  p95: { label: "95th percentile wait", value: (row) => (row.wait_count ? row.wait_p95_seconds : 0), text: (row) => wait(row, row.wait_p95_seconds) },
};
/** The bar's cost choices, for the kinds of rate that are set. */
function costMetrics(rates: UsageCost | undefined): Record<string, Metric> {
  if (!rates) return {};
  const { own, github } = priced(rates);
  const currency = rates.currency;
  return {
    ...(own ? { cost: { label: "Runner cost", value: (row: Row) => row.cost ?? 0, text: (row: Row) => costText(row.cost, row.cost_partial, currency) } } : {}),
    ...(github ? { github_cost: { label: "GitHub-hosted estimate", value: (row: Row) => row.github_cost ?? 0,
      text: (row: Row) => costText(row.github_cost, row.github_cost_partial, currency) } } : {}),
  };
}

// Savings need both amounts in full (usage_cost.go finishCost).
function savingsHelp(totals: UsageTotals) {
  if (totals.savings === undefined) return t("Needs a rate of both kinds for all runner time.");
  return totals.savings < 0 ? t("GitHub-hosted runners would have cost less.") : t("Compared with GitHub-hosted runners.");
}

/** Cost tiles over the totals, in the rates' currency. */
function CostTiles({ totals, rates }: { totals: UsageTotals; rates: UsageCost }) {
  const { own, github } = priced(rates);
  const format = moneyFormat(rates.currency);
  const amount = (value: number | undefined) => (typeof value === "number" ? <AnimatedNumber value={value} format={format} /> : "—");
  const pools = Object.keys(rates.pools ?? {}).length;
  return (
    <section className="stats cost-stats" aria-label={t("Cost")}>
      {own && (
        <StatTile label={t("Runner cost")} value={amount(totals.cost)}>
          {totals.cost_partial ? t("Some runner time ran in a pool without a rate and is left out.")
            : rates.runner_hour !== undefined ? t("{rate} per runner-hour", { rate: money(rates.runner_hour, rates.currency) }) : null}
        </StatTile>
      )}
      {github && (
        <StatTile label={t("GitHub-hosted estimate")} value={amount(totals.github_cost)}>
          {totals.github_cost_partial ? t("Some runner time ran in a pool without a rate and is left out.")
            : t("Each job rounded up to a whole minute, as GitHub bills it.")}
        </StatTile>
      )}
      {own && github && <StatTile label={t("Savings")} value={amount(totals.savings)}>{savingsHelp(totals)}</StatTile>}
      {pools > 0 && <p className="summary-line span-all">{pools === 1 ? t("One pool has its own rates.") : t("{n} pools have their own rates.", { n: number(pools) })}</p>}
    </section>
  );
}

const groupLabels: Record<string, string> = { day: "Day", repository: "Repository", pool: "Pool", host: "Host" };
const groupCommands: Record<string, string> = { day: "Group usage by day", repository: "Group usage by repository", pool: "Group usage by pool", host: "Group usage by host" };
const tableLabels: Record<string, string> = { day: "Usage by day", repository: "Usage by repository", pool: "Usage by pool", host: "Usage by host" };

function keyLabel(group: string, key: string) {
  if (group === "day") return day(key);
  if (group === "pool") return poolName(key);
  return key || t(group === "host" ? "No host" : "Unknown");
}

function UsageTab({ params }: { params: URLSearchParams }) {
  const range = usageRange(params);
  const group = usageGroup(params);
  const path = range.problem ? null : "./api/usage?" + usageQuery(params);
  const loaded = useRequest<UsageReport>(path);
  const data = loaded.data;
  const rates = data?.cost_rates;
  const { own, github } = priced(rates);
  const allMetrics = { ...metrics, ...costMetrics(rates) };
  const metric = allMetrics[params.get("metric") ?? ""] ?? metrics.jobs;
  const [editing, setEditing] = useState(false);
  const admin = can("admin");
  const [repo, setRepo] = useState(params.get("repo") ?? "");
  useEffect(() => setRepo(params.get("repo") ?? ""), [params.get("repo")]);
  const totals = data?.totals;
  const rows = useMemo(() => (data && totals?.jobs ? (data.group === "day" ? [...data.series].reverse() : data.series) : []), [data, totals]);
  const top = Math.max(1, ...rows.map(metric.value));
  // Cells must not read data: the table still draws its leaving rows after a new range drops it.
  const shownGroup = data?.group ?? group;
  const columns: Column<Row>[] = [
    { key: "key", header: t(groupLabels[shownGroup]), sticky: true, width: 170, cell: (row) => keyLabel(shownGroup, row.key) },
    { key: "jobs", header: t("Finished jobs"), align: "end", cell: (row) => number(row.jobs) },
    { key: "failed", header: t("Failed"), align: "end", cell: (row) => number(row.failed) },
    { key: "github_succeeded", header: t("Succeeded on GitHub"), align: "end", cell: (row) => number(row.github_succeeded) },
    { key: "github_failed", header: t("Failed on GitHub"), align: "end", cell: (row) => number(row.github_failed) },
    { key: "runner", header: t("Runner time"), align: "end", cell: (row) => duration(row.runner_seconds) },
    { key: "p50", header: t("Median wait"), align: "end", cell: (row) => wait(row, row.wait_p50_seconds) },
    { key: "p95", header: t("95th percentile wait"), align: "end", cell: (row) => wait(row, row.wait_p95_seconds) },
    ...(rates && own ? [{ key: "cost", header: t("Runner cost"), align: "end", cell: (row) => costText(row.cost, row.cost_partial, rates.currency) } as Column<Row>] : []),
    ...(rates && github ? [{ key: "github_cost", header: t("GitHub-hosted estimate"), align: "end",
      cell: (row) => costText(row.github_cost, row.github_cost_partial, rates.currency) } as Column<Row>] : []),
    ...(rates && own && github ? [{ key: "savings", header: t("Savings"), align: "end", cell: (row) => money(row.savings, rates.currency) } as Column<Row>] : []),
    { key: "bar", header: t("Relative to largest"), width: "minmax(140px, 1fr)", cell: (row) => (
      <Meter value={metric.value(row)} max={top} label={t("{metric} for {key}: {value}", { metric: t(metric.label), key: keyLabel(shownGroup, row.key), value: metric.text(row) })} />
    ) },
  ];
  const totalRows: [ReactNode, ReactNode][] = totals ? [
    [t("Finished jobs"), number(totals.jobs)],
    [t("Failed in Runquill"), <>{number(totals.failed)}{totals.jobs > 0 && <span className="block-sub">{t("{percent} of jobs", { percent: percent(totals.failed / totals.jobs, 1) })}</span>}</>],
    [t("Succeeded on GitHub"), number(totals.github_succeeded)],
    [t("Failed on GitHub"), number(totals.github_failed)],
    [t("Runner time"), <>{duration(totals.runner_seconds)}{totals.jobs > 0 && <span className="block-sub">{t("{time} per job", { time: duration(totals.runner_seconds / totals.jobs) })}</span>}</>],
    [t("Jobs with a known wait"), number(totals.wait_count)],
    [t("Average wait"), wait(totals, totals.wait_avg_seconds)],
    [t("Median wait"), wait(totals, totals.wait_p50_seconds)],
    [t("95th percentile wait"), wait(totals, totals.wait_p95_seconds)],
  ] : [];

  return (
    <>
      <form className="filter-bar" aria-label={t("Usage filters")} onSubmit={(event) => {
        event.preventDefault();
        setParams({ repo: repo.trim() });
      }}>
        <Field label={t("Range")} className="filter-wide">
          <SegmentedControl size="sm" value={range.preset} onValueChange={(value) => setParams(value === "custom"
            ? { range: null, from: range.from, to: range.to } : { range: value === "30" ? null : value, from: null, to: null })}
          options={[...presets.map((value) => ({ value, label: t(value === "2" ? "Yesterday and today" : "Last {n} days", { n: value }) })),
            { value: "custom", label: t("Custom dates") }]} />
        </Field>
        <Field label={t("From (UTC)")}>
          <Input type="date" value={range.from} required onChange={(event) => setParams({ range: null, from: event.currentTarget.value, to: range.to })} />
        </Field>
        <Field label={t("To (UTC)")}>
          <Input type="date" value={range.to} required onChange={(event) => setParams({ range: null, from: range.from, to: event.currentTarget.value })} />
        </Field>
        <Field label={t("Group by")}>
          <Select value={group} onValueChange={(value) => setParams({ group: value === "day" ? null : value })}
            options={groups.map((value) => ({ value, label: t(groupLabels[value]) }))} />
        </Field>
        <Field label={t("Repository")} className="filter-grow">
          <Input type="search" value={repo} onChange={(event) => setRepo(event.currentTarget.value)} placeholder="OWNER/REPO" maxLength={140} />
        </Field>
        <Field label={t("Bar shows")}>
          <Select value={params.get("metric") ?? "jobs"} onValueChange={(value) => setParams({ metric: value === "jobs" ? null : value })}
            options={Object.entries(allMetrics).map(([value, m]) => ({ value, label: t(m.label) }))} />
        </Field>
        <Button type="submit" variant="secondary">{t("Apply filters")}</Button>
      </form>
      {range.problem && <Notice tone="danger" role="alert"><p>{t(range.problem)}</p></Notice>}
      {loaded.error && (
        <LoadError error={loaded.error} retry={loaded.reload} />
      )}
      <section className="block-flat" aria-labelledby="usage-totals">
        <div className="block-head">
          <h2 id="usage-totals">{t("Totals")}</h2>
          {data && <span className="text-sm text-text-hint">{t("{from} to {to}, UTC days", { from: day(data.from, true), to: day(data.to, true) })}</span>}
          {admin && data && (
            <Button className="block-action" variant="secondary" size="sm" onClick={() => setEditing(true)}>{t(rates ? "Edit cost rates" : "Set cost rates")}</Button>
          )}
        </div>
        {totals && rates && <CostTiles totals={totals} rates={rates} />}
        {totals ? <KeyValue label={t("Usage totals")} rows={totalRows} /> : !loaded.error && !range.problem && <Skeleton />}
      </section>
      {admin && <CostRates open={editing} onOpenChange={setEditing} rates={rates} onSaved={loaded.reload} />}
      <section className="block-flat" aria-labelledby="usage-breakdown">
        <h2 id="usage-breakdown">{t("Breakdown")}</h2>
        {data?.truncated && <Notice role="status"><p>{t("Showing the {n} busiest groups. Totals include every group.", { n: number(data.series.length) })}</p></Notice>}
        {data?.group === "day" && totals!.jobs > 0 && <BarChart rows={data.series} value={metric.value} text={metric.text} metric={t(metric.label)} />}
        <DataTable aria-label={t(tableLabels[shownGroup])} columns={columns} rows={rows} getRowId={(row) => row.key || "-"}
          loading={loaded.loading && !data} empty={<EmptyState title={t("No finished jobs in this range.")} />} />
      </section>
      <p className="summary-line">{t("Counts finished jobs by the UTC day they ended. Failed means Runquill gave up on the job or it was cancelled. Succeeded and failed on GitHub count GitHub's own job conclusion: failure includes timed out and startup failure, and cancelled, skipped or unreported jobs count in neither. Runner time runs from provisioning to cleanup. Waits run from queueing to provisioning and are estimated from histogram buckets.")}</p>
    </>
  );
}

// Right-sizing verdicts (job_resources.go rightsizingResource.finish): a tight limit is a problem, an oversized one a waste.
const verdicts: Record<string, [string, string]> = {
  tight: ["FAILED", "Tight"], oversized: ["WAITING", "Oversized"], ok: ["DONE", "Fits"], too_few_jobs: ["", "Too few jobs"], unlimited: ["", "No limit"],
};

function Verdict({ resource, text }: { resource?: RightsizingResource; text: (n: number) => string }) {
  if (!resource) return <span className="text-text-hint">{t("Not sampled")}</span>;
  const [status, label] = verdicts[resource.verdict] ?? ["", resource.verdict];
  return (
    <>
      <StatusBadge status={status} label={t(label)} />
      <span className="block-sub">{resource.limit > 0 ? t("Peak {peak} of {limit}", { peak: text(resource.peak_max), limit: text(resource.limit) })
        : t("Peak {peak}", { peak: text(resource.peak_max) })}</span>
      {typeof resource.peak_ratio === "number" && (
        <span className="block-sub">{t("Highest peak {percent} of its limit", { percent: percent(resource.peak_ratio) })}</span>
      )}
      {typeof resource.suggested === "number" && (
        <span className="block-sub">{t("Suggested limit {value}", { value: text(resource.suggested) })}</span>
      )}
    </>
  );
}

/** A saved limit for the apply dialog: 0 is none. */
const limitText = (change: LimitChange, value: number) => (value > 0 ? (change.resource === "cpu" ? cpus : mib)(value) : t("No limit"));

/** A pool group's name: the pool, and its runner size when it has one. */
function groupName(row: RightsizingGroup) {
  const name = poolName(row.pool ?? row.key);
  return row.size ? t("{pool}, runner size {size}", { pool: name, size: row.size }) : name;
}

function RightsizingTab({ params }: { params: URLSearchParams }) {
  const query = rightsizingQuery(params);
  const loaded = useRequest<RightsizingReport>("./api/usage/rightsizing?" + query);
  const data = loaded.data;
  const pool = (data?.group ?? query.get("group")) === "pool";
  // Admins apply a pool group's suggestions through the Settings screen's save (PUT /api/settings): the same role check
  // and settings.update audit entry. The saved settings say which groups still name a pool or size there is to change.
  const admin = can("admin") && pool;
  const settings = useRequest<Settings>(admin ? "./api/settings" : null);
  const [busy, run, idle] = useBusy<string>();
  const apply = async (row: RightsizingGroup, button: HTMLElement) => {
    if (!idle()) return;
    // Fresh settings, so the dialog shows the limits being replaced and the save carries their revision.
    const current = await send<Settings>("GET", "./api/settings");
    if (!current) return;
    const target = applyTarget(row, current);
    if (!target) {
      toast(t("The saved limits changed since this report. Nothing to apply."), { tone: "warning" });
      settings.reload();
      return;
    }
    const name = poolName(target.pool);
    const yes = await confirm({
      title: target.size ? t("Apply the suggestion to runner size {size} of {pool}?", { size: target.size, pool: name })
        : t("Apply the suggestion to {pool}?", { pool: name }),
      description: (
        <>
          <ul className="limit-changes">
            {target.changes.map((change) => (
              <li key={change.resource}>{t(change.resource === "cpu" ? "CPU limit: {from} to {to}" : "Memory limit: {from} to {to}",
                { from: limitText(change, change.from), to: limitText(change, change.to) })}</li>
            ))}
          </ul>
          <p>{t("Runners started after the save get the new limits. Running runners keep theirs.")}</p>
        </>
      ),
      confirmLabel: t("Apply"),
      returnFocus: button,
    });
    if (!yes) return;
    await run(row.key, async () => {
      const saved = await send<Settings>("PUT", "./api/settings", appliedPolicy(current, target), 10000);
      if (saved === undefined) return;
      toast(t("Saved the new limits for {group}.", { group: groupName(row) }), { tone: "success" });
      settings.reload();
    });
  };
  const columns: Column<RightsizingGroup>[] = [
    // The job group key is "owner/repo runner-label" (one label per workflow job).
    { key: "key", header: t("Group"), sticky: true, width: 220, cell: (row) => pool
      ? <>{poolName(row.pool ?? row.key)}{row.size && <span className="block-sub">{t("Runner size {name}", { name: row.size })}</span>}</>
      : <>{row.key.split(" ")[0]}{row.key.split(" ")[1] && <span className="block-sub font-mono">{row.key.split(" ")[1]}</span>}</> },
    { key: "sampled", header: t("Sampled jobs"), align: "end", cell: (row) => t("{sampled} of {total}", { sampled: number(row.sampled_jobs), total: number(row.jobs) }) },
    { key: "cpu", header: t("CPU"), width: "minmax(180px, 1.5fr)", cell: (row) => <Verdict resource={row.cpu} text={cpus} /> },
    { key: "memory", header: t("Memory"), width: "minmax(180px, 1.5fr)", cell: (row) => <Verdict resource={row.memory} text={mib} /> },
    { key: "oom", header: t("Memory kills"), align: "end", cell: (row) => row.oom_kills ? <StatusBadge status="FAILED" label={number(row.oom_kills)} /> : "0" },
    ...(admin ? [{ key: "action", header: <span className="sr-only">{t("Actions")}</span>, align: "end", width: 110, cell: (row) => applyTarget(row, settings.data) && (
      <Button size="sm" variant="secondary" loading={busy === row.key} aria-label={t("Apply the suggestion to {group}", { group: groupName(row) })}
        onClick={(event) => void apply(row, event.currentTarget)}>{t("Apply")}</Button>
    ) } as Column<RightsizingGroup>] : []),
  ];
  return (
    <>
      <div className="filter-bar" role="group" aria-label={t("Right-sizing filters")}>
        <Field label={t("Group by")}>
          <Select value={query.get("group")!} onValueChange={(value) => setParams({ group: value === "pool" ? null : value })}
            options={[{ value: "pool", label: t("Pool") }, { value: "job", label: t("Workflow job") }]} />
        </Field>
        <Field label={t("Finished in")}>
          <Select value={query.get("days")!} onValueChange={(value) => setParams({ days: value === "7" ? null : value })}
            options={[1, 2, 3, 5, 7].map((n) => ({ value: String(n), label: n === 1 ? t("Last day") : t("Last {n} days", { n }) }))} />
        </Field>
      </div>
      <p className="summary-line">{t("Compares recent jobs' CPU and memory peaks with their limits. Runquill samples runners on the local Docker host only.")}</p>
      {loaded.error && (
        <LoadError error={loaded.error} retry={loaded.reload} />
      )}
      {data?.truncated && <Notice role="status"><p>{t("Showing the {n} groups with the most jobs.", { n: number(data.groups.length) })}</p></Notice>}
      <DataTable className="rows-3" aria-label={t("CPU and memory right-sizing")} columns={columns} rows={data?.groups ?? []} getRowId={(row) => row.key || "-"}
        loading={loaded.loading && !data} empty={<EmptyState title={t("No finished jobs with resource samples in this range.")} />} />
      <p className="summary-line">{t("Tight: a peak above 80% of the limit, or a memory kill. Oversized: every peak below 25% of the limit, over at least 3 sampled jobs.")} {t("A suggested limit puts the highest peak at about 60% of it, and never lowers a tight limit.")}</p>
    </>
  );
}

const usageTabs = ["usage", "cost", "rightsizing"] as const;
type UsageTabName = (typeof usageTabs)[number];

export default function Usage({ route }: { route: Route }) {
  const param = route.params.get("tab");
  const tab: UsageTabName = usageTabs.includes(param as UsageTabName) ? (param as UsageTabName) : "usage";
  const group = usageGroup(route.params);
  const commands = useMemo<ScreenCommand[]>(() => [
    ...([["7", "Show usage for the last 7 days"], ["30", "Show usage for the last 30 days"], ["90", "Show usage for the last 90 days"]] as const)
      .map(([n, label]) => ({ id: "range:" + n, label, run: () => setParams({ tab: null, range: n === "30" ? null : n, from: null, to: null }) })),
    ...groups.filter((value) => tab === "rightsizing" || value !== group).map((value) => ({
      id: "group:" + value, label: groupCommands[value], run: () => setParams({ tab: null, days: null, group: value === "day" ? null : value }),
    })),
  ], [tab, group]);
  useScreenCommands(commands);
  return (
    // The tabs read group differently, so switching drops it.
    <Tabs value={tab} onValueChange={(value) => setParams({ tab: value === "usage" ? null : value, group: null, days: null })}>
      <Page title={t("Usage")} tabs={(
        <Tabs.List aria-label={t("Usage")}>
          <Tabs.Tab value="usage">{t("Usage")}</Tabs.Tab>
          <Tabs.Tab value="cost">{t("Cost")}</Tabs.Tab>
          <Tabs.Tab value="rightsizing">{t("Right-sizing")}</Tabs.Tab>
        </Tabs.List>
      )}>
        <Tabs.Panels>
          <Tabs.Panel value="usage" className="usage-panel">{tab === "usage" && <UsageTab params={route.params} />}</Tabs.Panel>
          <Tabs.Panel value="cost" className="usage-panel">{tab === "cost" && <CostTab />}</Tabs.Panel>
          <Tabs.Panel value="rightsizing" className="usage-panel">{tab === "rightsizing" && <RightsizingTab params={route.params} />}</Tabs.Panel>
        </Tabs.Panels>
      </Page>
    </Tabs>
  );
}
