// The job detail pane (panel-v3.md §5.2): state, the stage timeline on top, then tabs for the overview (labels, OS,
// image, reason, moments), resources (CPU and memory peaks, OOM), the runner's log while it has one, and the incidents
// of the job's repository, host and pool around its time. A job in the live snapshot shows its live fields;
// GET /api/jobs/{id} adds resources and execution time, and stands in once the job has left the snapshot. Operators
// retry or cancel a job waiting without a runner from the footer or the palette.
import { Button, Skeleton, SplitView, StageBar, StatusDot, Tabs, toast, type StageBarStage } from "@yakihyuk0728/stratum-ui";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { post, useBusy } from "../../actions";
import { isSample, type ApiError } from "../../api";
import { useScreenCommands, type ScreenCommand } from "../../commands";
import { Ago, KeyValue, LoadError, Notice, StatusBadge } from "../../components";
import { ResourceMeters } from "../../components/ResourceMeters";
import { confirm } from "../../dialogs";
import { isGitHubJobURL, jobReason, jobStatus, pendingJob, poolName } from "../../fleet";
import { timeOfDay, date, duration, useNow } from "../../format";
import { serverText, t } from "../../i18n";
import { incidentHref, incidentTitle, severityLabel, severityTone } from "../../incidents";
import { useRequest } from "../../request";
import { useSeries, type SeriesQuery } from "../../series";
import { can } from "../../session";
import type { HistoryJob, Incident, IncidentPage, Job, JobTiming } from "../../types";
import { RunnerLogs, unreadable } from "../runners/RunnerLogs";
import { jobStages, stageKeys, stageLabels, stageSeries, typicalP95 } from "./stages";

const enc = encodeURIComponent;

/** A history row's outcome as a status code. */
export const outcomeStatus = (job: HistoryJob) => (job.outcome === "waiting" ? (job.retry_at ? "RETRY" : "WAITING") : job.outcome.toUpperCase());

/** The history's reason: why it failed, or why a waiting job last retried. */
export const historyReason = (job: HistoryJob) =>
  serverText(job.failure || job.diagnostic?.message || (job.outcome === "waiting" ? job.retry_reason : "") || "");

// GitHub's job conclusion: the failure set matches usage.go's github_failed. Other values show as GitHub sends them.
const conclusions: Record<string, [string, string]> = {
  success: ["DONE", "Success"], failure: ["FAILED", "Failure"], timed_out: ["FAILED", "Timed out"],
  startup_failure: ["FAILED", "Startup failure"], cancelled: ["", "Cancelled"], skipped: ["", "Skipped"],
};

/** GitHub's conclusion as a badge, or a dash until GitHub reports one. */
export function Conclusion({ value }: { value?: string }) {
  if (!value) return "—";
  const [status, label] = conclusions[value] ?? ["", value];
  return <StatusBadge status={status} label={t(label)} />;
}

export type Action = "retry" | "cancel";

export const actionText: Record<Action, { label: string; command: string; question: string; done: string }> = {
  retry: {
    label: "Retry now", command: "Retry job #{id} now", done: "The job will be retried on the next scheduler pass.",
    question: "Retry job #{id} now? Runquill tries to start a runner on its next pass.",
  },
  cancel: {
    label: "Cancel job", command: "Cancel job #{id}", done: "Job cancelled.",
    question: "Cancel job #{id} in Runquill? It is marked failed and no runner starts for it. The run stays queued on GitHub until you cancel it there.",
  },
};

/**
 * Retry and cancel for operators (v1 jobActionButtons): only for a job waiting without a runner, retry only while it
 * has a retry delay still to run (the server refuses a retry once retry_at has passed). The pane footer, the palette
 * and the waiting tab's row menu offer the same.
 */
export function jobActions(live?: Job, history?: HistoryJob, now = Date.now()): Action[] {
  const waiting = live ? pendingJob(live) && !live.runner : history?.outcome === "waiting";
  const retryAt = Date.parse((live ?? history)?.retry_at ?? "");
  return !can("operator") || !waiting ? [] : retryAt > now ? ["retry", "cancel"] : ["cancel"];
}

/** Asks first (cancel as a danger); returnFocus takes focus after the dialog when its opener is gone. */
export const askJobAction = (kind: Action, id: number, returnFocus?: HTMLElement | null) => confirm({
  title: t("Job #{id}", { id }), description: t(actionText[kind].question, { id }), confirmLabel: t(actionText[kind].label),
  danger: kind === "cancel", returnFocus,
});

/** Sends the action; true once the server applied it (a failure is a toast). */
export async function applyJobAction(kind: Action, id: number) {
  if ((await post("./api/jobs/" + id + "/" + kind)) === undefined) return false;
  toast(t(actionText[kind].done), { tone: "success" });
  return true;
}

/** The pane footer's buttons; onDone runs after the server applied the change. */
function JobActions({ id, live, history, open, onDone }: {
  id: number; live?: Job; history?: HistoryJob; open: boolean; onDone: () => void;
}) {
  const kinds = jobActions(live, history, useNow());
  const [busy, run, idle] = useBusy<Action>();
  const buttons = useRef<Partial<Record<Action, HTMLButtonElement | null>>>({});
  const act = async (kind: Action) => {
    if (!idle() || !(await askJobAction(kind, id, buttons.current[kind]))) return;
    await run(kind, async () => {
      if (await applyJobAction(kind, id)) onDone();
    });
  };
  const latest = useRef(act);
  latest.current = act;
  const commands = useMemo<ScreenCommand[]>(() => (open ? kinds : []).map((kind) => (
    { id: "job-" + kind, label: actionText[kind].command, values: { id: String(id) }, run: () => void latest.current(kind) }
  )), [open, kinds.join(), id]);
  useScreenCommands(commands);
  if (!kinds.length) return null;
  return (
    <SplitView.PaneFooter className="pane-actions">
      {kinds.map((kind) => (
        <Button key={kind} ref={(button) => void (buttons.current[kind] = button)} variant={kind === "cancel" ? "danger" : "secondary"} size="sm" loading={busy === kind} onClick={() => void act(kind)}
          aria-label={t("{action} for job {id}", { action: t(actionText[kind].label), id })}>{t(actionText[kind].label)}</Button>
      ))}
    </SplitView.PaneFooter>
  );
}

export function JobPane({ id, live, refresh, open, onDone }: { id: number; live?: Job; refresh: number; open: boolean; onDone: () => void }) {
  const status = live ? jobStatus(live) : "";
  const loaded = useRequest<HistoryJob>("./api/jobs/" + id);
  // Load again when the live state moves on (v1 loadInsight keyed by id and state) or on Refresh.
  const first = useRef(true);
  useEffect(() => {
    if (first.current) first.current = false;
    else loaded.reload();
  }, [status, refresh]);
  // A job not in the history yet has nothing recorded: 404 is "no record", not an error.
  const missing = loaded.error?.status === 404;
  const error = missing ? undefined : loaded.error;
  const history = loaded.data;
  const repository = live?.repository ?? history?.repository;

  let body: ReactNode;
  if (!live && !history) {
    body = loaded.loading ? <Skeleton /> : error ? <LoadError error={error} retry={loaded.reload} />
      : <p className="text-sm text-text-hint">{t("Job #{id} is not in the queue or the 7-day job history.", { id })}</p>;
  } else {
    body = <Facts id={id} live={live} history={history} loading={loaded.loading && !history} error={error} reload={loaded.reload} open={open} />;
  }
  return (
    <>
      <SplitView.PaneHeader title={t("Job #{id}", { id })} subtitle={repository} />
      <SplitView.PaneBody>{body}</SplitView.PaneBody>
      <JobActions id={id} live={live} history={history} open={open} onDone={onDone} />
    </>
  );
}

type PaneTab = "overview" | "resources" | "logs" | "incidents";

/** A job not over yet: in the live queue with a state, or waiting or running in the history. */
const unfinished = (live?: Job, history?: HistoryJob) => (live ? !!live.status : history?.outcome === "waiting" || history?.outcome === "running");

/** The job's timing: the live fields win, the history adds what only it records (execution, GitHub's completion). */
const mergedTiming = (live?: Job, history?: HistoryJob): JobTiming | undefined =>
  live ? { ...history?.timing, ...live.timing } : history?.timing;

function Facts({ id, live, history, loading, error, reload, open }: {
  id: number; live?: Job; history?: HistoryJob; loading: boolean; error?: ApiError; reload: () => void; open: boolean;
}) {
  const url = live?.url ?? history?.url;
  const [tab, setTab] = useState<PaneTab>("overview");
  // Runner logs: operators and admins (and the sample panel), for a runner Runquill can read (RunnerLogs.tsx).
  const runner = live?.runner;
  const logs = !!runner && (isSample() || can("operator")) && !unreadable({ host: live?.runner_host, job_id: live?.id });
  const shown = tab === "logs" && !logs ? "overview" : tab;
  return (
    <div className="pane-sections">
      <div className="pane-lead">
        <StatusBadge status={live ? jobStatus(live) : outcomeStatus(history!)} />
        {isGitHubJobURL(url) && <a href={url} target="_blank" rel="noopener noreferrer">{t("Open in GitHub")}</a>}
      </div>
      <section aria-labelledby="job-stages">
        <h3 id="job-stages">{t("Stage timeline")}</h3>
        <StageTimeline live={live} history={history} />
      </section>
      <Tabs value={shown} onValueChange={(value) => setTab(value as PaneTab)}>
        <Tabs.List aria-label={t("Job details")}>
          <Tabs.Tab value="overview">{t("Overview")}</Tabs.Tab>
          <Tabs.Tab value="resources">{t("Resources")}</Tabs.Tab>
          {logs && <Tabs.Tab value="logs">{t("Logs")}</Tabs.Tab>}
          <Tabs.Tab value="incidents">{t("Incidents")}</Tabs.Tab>
        </Tabs.List>
        <Tabs.Panels>
          <Tabs.Panel value="overview" className="pane-tab">{shown === "overview" && <Overview live={live} history={history} />}</Tabs.Panel>
          <Tabs.Panel value="resources" className="pane-tab">
            {shown === "resources" && (loading ? <p className="text-sm text-text-hint">{t("Loading resource samples…")}</p>
              : error ? <LoadError error={error} retry={reload} /> : <ResourceMeters resources={history?.resources} />)}
          </Tabs.Panel>
          {logs && (
            <Tabs.Panel value="logs" className="pane-tab">
              {shown === "logs" && (
                <>
                  <p className="summary-line"><a href={"#/infra/runners/" + enc(runner!) + "/logs"}>{t("Open the runner's log screen")}</a></p>
                  <RunnerLogs name={runner!} active={open} gone={false} />
                </>
              )}
            </Tabs.Panel>
          )}
          <Tabs.Panel value="incidents" className="pane-tab">
            {shown === "incidents" && <RelatedIncidents id={id} live={live} history={history} />}
          </Tabs.Panel>
        </Tabs.Panels>
      </Tabs>
    </div>
  );
}

/** The window the pane reads usual stage times over: the 7 days before it opened, to the minute (shared by panes). */
function usualWindow() {
  const end = Math.floor(Date.now() / 60_000) * 60_000;
  return { from: new Date(end - 7 * 86_400_000).toISOString(), to: new Date(end).toISOString() };
}

/**
 * Stratum StageBar of the job's stages. A stage with a p95 series is marked against the pool's usual p95 (the mean of
 * its 7-day points), so a stage that took longer than usual is flagged.
 */
function StageTimeline({ live, history }: { live?: Job; history?: HistoryJob }) {
  const going = unfinished(live, history);
  const now = useNow();
  const timing = mergedTiming(live, history);
  const result = jobStages({
    timing, finishedAt: live?.finished_at ?? history?.finished_at, cleanedAt: live?.cleaned_at ?? history?.cleaned_at,
    now: going ? now : undefined,
  });
  const pool = live?.pool ?? history?.pool;
  const window = useMemo(usualWindow, []);
  const queries = useMemo<SeriesQuery[]>(() => Object.values(stageSeries).map((series) =>
    ({ series, scope: "pool:" + (pool || "default"), agg: "p95" })), [pool]);
  const usual = useSeries(queries, undefined, window);
  if (!result?.stages.length) return <p className="text-sm text-text-hint">{t("No stage was recorded for this job yet.")}</p>;
  const ongoing = result.stages.find((stage) => stage.ongoing);
  const stages: StageBarStage[] = stageKeys.map((key, i) => {
    const series = stageSeries[key];
    const usualMs = series ? typicalP95(usual.get({ series, scope: "pool:" + (pool || "default"), agg: "p95" })?.[0]?.points) : undefined;
    // A stage still going is compared once it is past its p95; before that the mark would only stretch the axis.
    const p95 = key === ongoing?.key && usualMs !== undefined && ongoing.duration < usualMs ? undefined : usualMs;
    const label = t(stageLabels[key]);
    return { key, label: key === ongoing?.key ? t("{stage} (in progress)", { stage: label }) : label, color: i + 1, ...(p95 ? { p95 } : {}) };
  });
  const id = String(live?.id ?? history?.id);
  // The pane is narrow: the run's name stays short, and its overall time goes under the bar instead of beside it.
  const span = Math.max(...result.stages.map((stage) => stage.start + stage.duration));
  return (
    <>
      <StageBar className="job-stages" stages={stages} label={t("Stage timeline")} totals={false}
        description={t("Each bar is one stage, from the moments Runquill recorded. A mark shows the pool's usual p95 over the last 7 days.")}
        runs={[{ id, label: "#" + id, stages: result.stages.map(({ key, start, duration }) => ({ key, start, duration })) }]} />
      <p className="text-sm text-text-hint">{t("{time} across the observed stages", { time: duration(span / 1000) })}</p>
    </>
  );
}

function Overview({ live, history }: { live?: Job; history?: HistoryJob }) {
  // v1: the reason, then the retry reason when it says something else.
  const retry = live?.retry_reason ? serverText(live.retry_reason) : "";
  const why = live ? jobReason(live) : historyReason(history!);
  const reason = [why, retry !== why ? retry : ""].filter(Boolean).join(" ");
  const timing = mergedTiming(live, history);
  const pool = live?.pool ?? history?.pool;
  const host = live?.runner_host ?? history?.host;
  const label = live?.runner_label ?? history?.runner_label;
  const os = live?.runner_os ?? history?.runner_os;
  const size = live?.runner_size ?? history?.runner_size;
  const workflow = live?.workflow_name ?? history?.workflow_name;
  const source = timing?.discovery_source;
  const rows: [ReactNode, ReactNode][] = [];
  if (workflow) rows.push([t("Workflow"), history?.head_branch ? t("{workflow} on {branch}", { workflow, branch: history.head_branch }) : workflow]);
  rows.push(
    [t("Discovered by"), source ? t(source === "poll" ? "GitHub API polling" : "Webhook") : "—"],
    [t("Pool"), pool ? poolName(pool) : "—"],
    [t("Host"), host ? <a href={"#/infra/hosts/" + enc(host)}>{host}</a> : "—"],
  );
  if (live) rows.push([t("Runner"), live.runner ? <a className="font-mono" href={"#/infra/runners/" + enc(live.runner)}>{live.runner}</a> : "—"]);
  rows.push([t("Runner label"), label ? <code>{label}</code> : "—"], [t("Runner OS"), os || "—"]);
  if (size) rows.push([t("Runner size"), size]);
  if (live) rows.push([t("Runner image"), live.runner_image ? <span className="font-mono">{live.runner_image}</span> : "—"]);
  const retryAt = live?.retry_at ?? (history?.outcome === "waiting" ? history.retry_at : undefined);
  if (retryAt) rows.push([t("Retry time"), timeOfDay(retryAt)]);
  // A live job's own fields are current; the history's outcome and times stand in once it has left the snapshot.
  if (history && !live) {
    rows.push([t("Outcome"), <StatusBadge status={outcomeStatus(history)} />], [t("Queued"), date(history.queued_at)],
      [t("Started"), date(history.started_at)], [t("Finished"), date(history.finished_at)]);
  }
  if (history?.github_conclusion) rows.push([t("GitHub conclusion"), <Conclusion value={history.github_conclusion} />]);
  const events = ([
    ["Created on GitHub", timing?.github_created_at],
    ["Discovered", timing?.discovered_at],
    ["JIT requested", timing?.jit_requested_at],
    ["Runner provisioned", timing?.jit_registered_at || timing?.provisioned_at],
    ["Runtime accepted launch", timing?.runner_launch_at],
    ["Job started on GitHub", timing?.github_started_at],
    ["Completion observed", live?.finished_at ?? history?.finished_at],
    ["Runner cleaned up", live?.cleaned_at ?? history?.cleaned_at],
  ] as const).filter(([, at]) => at);
  return (
    <div className="pane-sections">
      {reason && <Notice role="status"><p>{reason}</p></Notice>}
      <section aria-labelledby="job-details">
        <h3 id="job-details">{t("Details")}</h3>
        <KeyValue rows={rows} />
      </section>
      {events.length > 0 && (
        <section aria-labelledby="job-timeline">
          <h3 id="job-timeline">{t("Timeline")}</h3>
          <KeyValue rows={events.map(([label, at]) => [t(label), <time dateTime={at!}>{timeOfDay(at)}</time>])} />
        </section>
      )}
    </div>
  );
}

/** Incidents of the job's repository, host and pool open during its time (15 minutes either side), newest first. */
function RelatedIncidents({ id, live, history }: { id: number; live?: Job; history?: HistoryJob }) {
  const repository = live?.repository ?? history?.repository;
  const host = live?.runner_host ?? history?.host;
  const pool = live?.pool ?? history?.pool;
  const timing = mergedTiming(live, history);
  // Whole minutes, read once when the tab opens, so the requests do not change on every render.
  const window = useMemo(() => {
    const seconds = (value?: string | null) => (value ? Math.floor(Date.parse(value) / 1000) : NaN);
    const start = [timing?.github_created_at, timing?.discovered_at, history?.queued_at].map(seconds).find(Number.isFinite);
    const end = [live?.cleaned_at ?? history?.cleaned_at, live?.finished_at ?? history?.finished_at].map(seconds).find(Number.isFinite)
      ?? Math.floor(Date.now() / 60_000) * 60;
    const margin = 15 * 60;
    return start === undefined ? null : { since: start - margin, until: end + margin };
  }, []);
  const path = (scope: string | undefined) => !scope || !window ? null
    : "./api/incidents?" + new URLSearchParams({ scope, since: String(window.since), until: String(window.until), limit: "20" });
  const lists = [
    useRequest<IncidentPage>(path(repository && "repo:" + repository)),
    useRequest<IncidentPage>(path(host && "host:" + host)),
    useRequest<IncidentPage>(path(window ? "pool:" + (pool || "default") : undefined)),
  ];
  const failed = lists.find((list) => list.error);
  if (failed?.error) return <LoadError lead={t("Incidents are unavailable.")} error={failed.error} retry={() => lists.forEach((list) => list.reload())} />;
  if (lists.some((list) => list.loading)) return <Skeleton />;
  const seen = new Set<number>();
  const incidents = lists.flatMap((list) => list.data?.incidents ?? [])
    .filter((incident) => !seen.has(incident.id) && !!seen.add(incident.id))
    .sort((a, b) => b.opened_at.localeCompare(a.opened_at));
  if (!incidents.length) {
    return <p className="text-sm text-text-hint">{t("No incidents for this job's repository, host or pool around its time.")}</p>;
  }
  return (
    <ul className="related-incidents" aria-label={t("Incidents related to job #{id}", { id })}>
      {incidents.map((incident: Incident) => (
        <li key={incident.id}>
          <StatusDot tone={severityTone[incident.severity]} mark="shape">{t(severityLabel[incident.severity])}</StatusDot>
          <a href={incidentHref(incident.id)}>{incidentTitle(incident)}</a>
          <span className="block-sub">
            {incident.status === "open" ? t("Ongoing") : t("Resolved")} · <Ago at={incident.opened_at} />
            {incident.detail?.job_id === id ? " · " + t("This job") : ""}
          </span>
        </li>
      ))}
    </ul>
  );
}
