// Home (panel-v3.md §5.1): what is wrong now (open incidents and the items that need attention), six figures with
// their trend, four charts over the global time range, the jobs that failed lately and the activity feed. Everything
// the v2 overview had stays: first-job setup, the GitHub connection, host states and the jobs waiting longest.
//
// The figures come from the snapshot and draw at once; the trends come from GET /api/metrics/query, all of the
// screen's series in one useSeries call (one request per scope and aggregation). The charts are a lazy chunk with a
// skeleton while it loads (§7).
import { ActivityFeed, Badge, DataTable, Disclosure, EmptyState, IncidentBanner, Skeleton, Sparkline, Stat, Stepper, type Column } from "@yakihyuk0728/stratum-ui";
import { lazy, Suspense, useEffect, useMemo, type ReactNode } from "react";
import { useActivity } from "../../activity";
import { attention, type AttentionItem } from "../../attention";
import { Ago, Clip, KeyValue, LoadError, Page, StatusBadge } from "../../components";
import { isGitHubJobURL, jobStatus, pendingJob, poolName, summary, type Summary } from "../../fleet";
import { duration, number, percent } from "../../format";
import { fill, serverText, t } from "../../i18n";
import { byUrgency, incidentHref, incidentTitle } from "../../incidents";
import { useLive } from "../../live";
import { phoneColumns, useNarrow } from "../../narrow";
import { useRequest } from "../../request";
import { setParams, type Route } from "../../router";
import { rebucket, useSeries, values, type SeriesState } from "../../series";
import { exploreHref } from "../../monitor";
import { homeQueries, outcomes } from "./queries";
import type { HistoryJob, IncidentPage, Job, Snapshot } from "../../types";

const Charts = lazy(() => import("./Charts"));


const jump = (id: string) => {
  const target = document.getElementById(id);
  target?.focus({ preventScroll: true });
  target?.scrollIntoView({ block: "start" });
};

const fleet = (series: SeriesState, name: string) => series.get({ series: name })?.[0];

/** Sums of two series point by point (null where both are null). */
const sum = (a: (number | null)[], b: (number | null)[]) => a.map((value, i) => (value === null && (b[i] ?? null) === null ? null : (value ?? 0) + (b[i] ?? 0)));
const lastValue = (list: (number | null)[]) => [...list].reverse().find((value) => value !== null) ?? null;

/** The share of finished jobs that succeeded, overall and per bar, from the result counters. */
export function successRate(series: SeriesState, bars = 24) {
  const lists = outcomes.map((outcome) => fleet(series, "jobs.finished." + outcome)?.points ?? []);
  if (!lists[0].length) return null;
  const buckets = lists.map((points) => rebucket(points, bars));
  const rate = buckets[0].map((bucket, i) => {
    const total = buckets.reduce((n, list) => n + (list[i]?.value ?? 0), 0);
    return total ? (bucket.value ?? 0) / total : null;
  });
  const totals = lists.map((points) => points.reduce((n, [, value]) => n + (value ?? 0), 0));
  const all = totals.reduce((a, b) => a + b, 0);
  return { value: all ? totals[0] / all : null, finished: all, failed: all - totals[0], trend: rate };
}

function IncidentBand() {
  const summary = useLive((s) => s.snapshot?.incidents);
  const open = summary?.open ?? 0;
  const incidents = useMemo(() => byUrgency(summary?.recent ?? []).map((incident) => ({
    id: String(incident.id),
    title: incidentTitle(incident),
    severity: incident.severity === "critical" ? "critical" as const : incident.severity === "warning" ? "minor" as const : "maintenance" as const,
    status: incident.acked ? "identified" as const : "investigating" as const,
    startedAt: incident.opened_at,
    action: <a href={incidentHref(incident.id)} aria-label={t("Open incident: {title}", { title: incidentTitle(incident) })}>{t("Open")}</a>,
  })), [summary]);
  // The last resolved incident, for the calm line.
  const resolved = useRequest<IncidentPage>(summary && !open ? "./api/incidents?status=resolved&limit=1" : null);
  const last = resolved.data?.incidents[0];
  if (open) {
    return <IncidentBanner className="home-incidents" incidents={incidents} dismissible={false} aria-label={t("Open incidents")} />;
  }
  return (
    <p className="home-calm" role="status">
      <span className="home-calm-mark" aria-hidden />
      {t("No open incidents")}
      {last?.resolved_at && <span className="text-text-hint"> · {fill("last resolved {time}", { time: <Ago at={last.resolved_at} /> })}</span>}
    </p>
  );
}

function Attention({ items }: { items: AttentionItem[] }) {
  if (!items.length) return null;
  return (
    <section className="block" aria-labelledby="attention-title">
      <h2 id="attention-title">{t("Needs attention ({n})", { n: items.length })}</h2>
      <ul className="attention">
        {items.map((item) => {
          const title = t(item.title, item.values);
          const detail = item.detail ?? (item.seen ? fill("Last seen {time}", { time: <Ago at={item.seen} /> }) : null);
          const body = <><Badge tone={item.tone} dot>{title}</Badge>{detail && <span className="attention-detail">{detail}</span>}</>;
          return (
            <li key={item.key}>
              {item.href ? <a href={item.href}>{body}</a>
                : <button type="button" onClick={() => jump(item.section!)}>{body}</button>}
            </li>
          );
        })}
      </ul>
    </section>
  );
}

function Kpi({ label, href, value, help, trend, tone, unit }: {
  label: string; href: string; value: ReactNode; help?: ReactNode; trend?: (number | null)[]; tone?: "warning" | "danger"; unit?: string;
}) {
  return (
    <Stat className="kpi" tone={tone}>
      <Stat.Label><a className="kpi-link" href={href}>{label}</a></Stat.Label>
      <Stat.Value className="tabular-nums">{value}</Stat.Value>
      {help && <Stat.Help>{help}</Stat.Help>}
      <Stat.Chart>{trend?.some((point) => point !== null) ? <Sparkline data={trend} variant="area" unit={unit} /> : <span className="kpi-empty" aria-hidden />}</Stat.Chart>
    </Stat>
  );
}

function Kpis({ counts, series }: { counts: Summary | null; series: SeriesState }) {
  const wait = <Skeleton className="w-16" />;
  const ready = values(fleet(series, "queue.ready"));
  const queued = sum(ready, values(fleet(series, "queue.retry")));
  const p95 = values(series.get({ series: "latency.scheduler_wait", agg: "p95" })?.[0]);
  const latest = lastValue(p95);
  const rate = successRate(series);
  const usedShare = counts && counts.limit ? counts.used / counts.limit : 0;
  return (
    <section className="kpis" aria-label={t("Fleet figures")}>
      <Kpi label={t("Queued jobs")} href={exploreHref({ series: "queue.ready" })} value={counts ? number(counts.queued) : wait} trend={queued}
        help={counts && t("{ready} ready, {retrying} retrying", { ready: counts.ready, retrying: counts.retrying })} />
      <Kpi label={t("Longest wait")} href={exploreHref({ series: "queue.oldest_wait" })} value={counts ? (counts.oldestWait >= 0 ? duration(counts.oldestWait) : "—") : wait}
        trend={values(fleet(series, "queue.oldest_wait"))} unit="s" tone={counts && counts.oldestWait >= 600 ? "warning" : undefined} />
      <Kpi label={t("Running")} href={exploreHref({ series: "runners.running" })} value={counts ? number(counts.running) : wait} trend={values(fleet(series, "runners.running"))} />
      <Kpi label={t("Slots in use")} href={exploreHref({ series: "slots.used" })} value={counts ? t("{used} of {limit}", { used: number(counts.used), limit: number(counts.limit) }) : wait}
        help={counts && [percent(usedShare), t("{n} free", { n: counts.free }), counts.reserved ? t("{n} reserved", { n: counts.reserved }) : ""].filter(Boolean).join(" · ")}
        trend={values(fleet(series, "slots.used"))} tone={usedShare >= 0.9 ? "warning" : undefined} />
      <Kpi label={t("Success rate")} href={exploreHref({ series: "jobs.finished.failure" })} value={rate?.value != null ? percent(rate.value, 1) : "—"} trend={rate?.trend}
        help={rate && rate.finished ? t("{n} finished, {failed} not successful", { n: number(rate.finished), failed: number(rate.failed) }) : t("No jobs finished in this range")}
        tone={rate?.value != null && rate.finished >= 10 && rate.value < 0.9 ? "danger" : undefined} />
      <Kpi label={t("Wait p95")} href={exploreHref({ series: "latency.scheduler_wait", agg: "p95" })} value={latest !== null ? duration(Math.round(latest)) : "—"} trend={p95} unit="s"
        help={t("Scheduler wait of finished jobs")} tone={latest !== null && latest >= 600 ? "warning" : undefined} />
    </section>
  );
}

function ChartsSkeleton() {
  return (
    <div className="home-charts" aria-busy="true">
      {[0, 1, 2, 3].map((i) => <section key={i} className="block chart-block"><Skeleton className="w-32" /><Skeleton variant="rect" className="chart-skeleton" /></section>)}
    </div>
  );
}

function RecentFailures() {
  const loaded = useRequest<{ jobs: HistoryJob[] }>("./api/jobs?limit=50", { poll: () => 60_000 });
  const failed = useMemo(() => (loaded.data?.jobs ?? [])
    .filter((job) => job.outcome === "failed" || job.github_conclusion === "failure").slice(0, 6), [loaded.data]);
  return (
    <section className="block" aria-labelledby="failures-title">
      <div className="block-head">
        <h2 id="failures-title">{t("Recent failed jobs")}</h2>
        <a className="text-sm" href="#/jobs?tab=history">{t("Open job history")}</a>
      </div>
      {loaded.error ? <LoadError error={loaded.error} retry={loaded.reload} /> : !loaded.data ? <Skeleton /> : !failed.length
        ? <p className="text-sm text-text-hint">{t("No failed jobs among the latest 50.")}</p> : (
          <ul className="failure-list">
            {failed.map((job) => {
              const reason = serverText(job.failure || job.diagnostic?.message || "");
              return (
                <li key={job.id}>
                  <a href={"#/jobs/" + job.id}><span className="font-mono">#{job.id}</span> {job.repository}</a>
                  <span className="failure-meta">
                    <StatusBadge status="FAILED" label={job.github_conclusion === "failure" ? t("Failed on GitHub") : job.github_conclusion === "cancelled" ? t("Cancelled") : t("Failed")} />
                    {job.finished_at && <Ago at={job.finished_at} />}
                  </span>
                  {reason && <Clip className="block-sub" text={reason} />}
                </li>
              );
            })}
          </ul>
        )}
    </section>
  );
}

function Activity() {
  const items = useActivity();
  const feed = useMemo(() => items.map((item) => ({
    id: item.id,
    time: item.at,
    tone: item.tone,
    summary: item.values.title !== undefined
      ? t(item.text, { title: incidentTitle({ title: String(item.values.title), scope: String(item.values.scope ?? "") }) })
      : t(item.text, item.values),
    target: item.href ? { label: t("Open"), href: item.href } : undefined,
  })), [items]);
  return (
    <section className="block home-activity" aria-labelledby="activity-title">
      <h2 id="activity-title">{t("Activity")}</h2>
      <ActivityFeed items={feed} aria-labelledby="activity-title" estimateSize={52} empty={<p className="text-sm text-text-hint">{t("Changes appear here as they happen.")}</p>} />
    </section>
  );
}

function GitHub({ snapshot }: { snapshot: Snapshot | null }) {
  const scope = snapshot?.fleet?.repository_scope;
  const connected = !!(snapshot?.last_webhook || snapshot?.last_poll);
  const rows: [string, ReactNode][] = [];
  if (scope === "selected" || scope === "all") rows.push([t("Configured access"), t(scope === "selected" ? "Only selected repositories" : "All repositories")]);
  // RUNQUILL_ALLOW_PUBLIC_REPOSITORIES is a deployment setting, so the panel only reports it.
  if (snapshot?.fleet?.public_repositories) rows.push([t("Public repositories"), t("Allowed, fork runs refused")]);
  rows.push(
    [t("App connection"), <Badge tone={connected ? "success" : "neutral"} dot>{t(connected ? "Activity verified" : "Awaiting evidence")}</Badge>],
    [t("Last matched webhook"), snapshot?.webhook ? <Ago at={snapshot.last_webhook} /> : t("Disabled")],
    [t("Last successful poll"), !snapshot?.polling ? t("Disabled") : snapshot.poll_failed
      ? <Badge tone="danger" dot>{fill("Failed, last success {time}", { time: <Ago at={snapshot.last_poll} /> })}</Badge> : <Ago at={snapshot.last_poll} />],
  );
  return (
    <section className="block" aria-labelledby="github-connection">
      <h2 id="github-connection" tabIndex={-1}>{t("GitHub connection")}</h2>
      {snapshot ? <KeyValue rows={rows} /> : <Skeleton />}
    </section>
  );
}

function FirstJob({ snapshot }: { snapshot: Snapshot }) {
  const connected = !!(snapshot.last_webhook || snapshot.last_poll);
  const clean = snapshot.first_job_clean;
  const steps = [
    { title: t("Connect the GitHub App"), done: connected,
      note: t(connected ? "Runquill observed a GitHub delivery or a successful poll." : "Run setup and install the App on your personal account.") },
    { title: t("Run the first workflow"), done: !!snapshot.first_job_seen,
      note: snapshot.first_job_seen ? t("Runquill discovered the first-job workflow.")
        : fill("In a private repository, run {command}, commit the workflow, then select Run workflow on GitHub.", { command: <code>runquill workflow init</code> }) },
    { title: t("Confirm cleanup"), done: !!clean,
      note: clean ? t("Runner cleanup confirmed for job #{id}.", { id: clean.id }) : t("When the job finishes, Runquill removes its runner. Check the job result on GitHub.") },
  ];
  const links = (
    <p className="links text-sm">
      <a href="https://github.com/yakisoba0728/Runquill#verify-your-first-job" target="_blank" rel="noopener noreferrer">{t("Setup guide")}</a>
      {isGitHubJobURL(clean?.url) && <a href={clean.url} target="_blank" rel="noopener noreferrer">{t("View first job on GitHub")}</a>}
    </p>
  );
  const done = steps.every((step) => step.done);
  // The first step not done is the current one; once all are done the last one is, shown complete.
  const current = done ? steps.length - 1 : steps.findIndex((step) => !step.done);
  const stepper = (
    <Stepper orientation="vertical" label={t("First job setup")} value={current}
      steps={steps.map((step) => ({ title: step.title, description: step.note, status: step.done ? "complete" as const : undefined }))} />
  );
  return (
    <section className="block" aria-labelledby="first-job">
      {done ? (
        <Disclosure>
          <Disclosure.Trigger level={2} id="first-job">{t("First job setup complete")}</Disclosure.Trigger>
          <Disclosure.Content>{stepper}{links}</Disclosure.Content>
        </Disclosure>
      ) : (
        <>
          <h2 id="first-job" tabIndex={-1}>{t("First job setup")}</h2>
          {stepper}
          {links}
        </>
      )}
    </section>
  );
}

const setupDone = (snapshot: Snapshot) => !!((snapshot.last_webhook || snapshot.last_poll) && snapshot.first_job_seen && snapshot.first_job_clean);

function Waiting({ snapshot }: { snapshot: Snapshot | null }) {
  const pending = useMemo(() => (snapshot?.fleet?.jobs ?? []).filter(pendingJob)
    .sort((a, b) => (a.queue_position || Infinity) - (b.queue_position || Infinity)), [snapshot]);
  const shown = pending.slice(0, 8);
  const narrow = useNarrow();
  const columns: Column<Job>[] = [
    { key: "position", header: t("Position"), align: "end", width: 90, cell: (job) => job.queue_position ?? "—" },
    { key: "repository", header: t("Repository"), width: "minmax(180px, 2fr)", cell: (job) => (
      <><a href={"#/jobs/" + job.id} aria-label={t("{repo} job {id}", { repo: job.repository, id: job.id })}>{job.repository}</a>
        <span className="block-sub phone-only">{"#" + job.id}</span></>
    ) },
    { key: "id", header: t("Job"), width: 90, cell: (job) => "#" + job.id },
    { key: "pool", header: t("Pool"), cell: (job) => poolName(job.pool) },
    { key: "status", header: t("State"), cell: (job) => <StatusBadge status={jobStatus(job)} /> },
    { key: "reason", header: t("Reason"), width: "minmax(200px, 3fr)", cell: (job) => {
      const reason = serverText(job.diagnostic?.message || job.retry_reason || "");
      return reason ? <Clip text={reason} /> : "—";
    } },
    { key: "wait", header: t("Queue time"), align: "end", cell: (job) => duration(job.timing?.runquill_queue_seconds) },
  ];
  return (
    <section className="block" aria-labelledby="waiting-title">
      <div className="block-head">
        <h2 id="waiting-title">{t("Waiting jobs")}</h2>
        <a className="text-sm" href="#/jobs">{t("Open jobs")}</a>
      </div>
      <DataTable
        aria-labelledby="waiting-title"
        columns={phoneColumns(columns, { repository: 0, status: 140 }, narrow)}
        rows={shown}
        getRowId={(job) => job.id}
        density="compact"
        loading={!snapshot}
        empty={<EmptyState title={t("The queue is empty.")} />}
      />
      {pending.length > shown.length && (
        <p className="text-sm text-text-hint">{t("Showing {shown} of {total} waiting jobs. Open the queue for the rest.", { shown: shown.length, total: pending.length })}</p>
      )}
    </section>
  );
}

export default function Home({ route }: { route: Route }) {
  const snapshot = useLive((s) => s.snapshot);
  const counts = useMemo(() => summary(snapshot), [snapshot]);
  const items = useMemo(() => attention(snapshot), [snapshot]);
  const series = useSeries(homeQueries);
  // The status band links to a block here (?section=github-connection): go there once, then drop the param.
  const section = route.params.get("section");
  useEffect(() => {
    if (!section) return;
    const timer = setTimeout(() => {
      jump(section);
      setParams({ section: null });
    });
    return () => clearTimeout(timer);
  }, [section]);
  const setup = snapshot && !setupDone(snapshot);
  return (
    <Page title={t("Home")}>
      <IncidentBand />
      <Attention items={items} />
      {setup && <FirstJob snapshot={snapshot} />}
      <Kpis counts={counts} series={series} />
      {series.error && series.error.status !== 404 && <LoadError error={series.error} lead={t("Charts are unavailable.")} />}
      <Suspense fallback={<ChartsSkeleton />}><Charts series={series} snapshot={snapshot} /></Suspense>
      <div className="pair">
        <RecentFailures />
        <Activity />
      </div>
      <Waiting snapshot={snapshot} />
      <div className="pair">
        <GitHub snapshot={snapshot} />
        {snapshot && !setup ? <FirstJob snapshot={snapshot} /> : null}
      </div>
    </Page>
  );
}

