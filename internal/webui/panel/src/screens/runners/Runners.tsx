// Runners (design §4.5): every runner container or Pod Runquill observes, and the leases it holds without an
// observation, with a detail pane. Ported from panelweb/views/runners.js. The pane has Details and, for operators and
// admins (and the sample panel, as in v1), Logs: #/runners/NAME/logs (v1 views/logs.js, RunnerLogs.tsx). A failed job's
// stopped runner kept for debugging (kept_runners.go) shows how to read it and, for admins, a button that removes it.
import { Button, DataTable, EmptyState, SplitView, Tabs, toast, useSplitViewNavigation, type Column } from "@yakihyuk0728/stratum-ui";
import { useMemo, useRef, useState, type ReactNode } from "react";
import { send, useBusy } from "../../actions";
import { isSample } from "../../api";
import { useScreenCommands, type ScreenCommand } from "../../commands";
import { Clip, KeyValue, Notice, Page, StatusBadge } from "../../components";
import { CopyField } from "../../components/CopyField";
import { confirm } from "../../dialogs";
import { isGitHubJobURL, poolName, runnerKey, runnerRows, runnerStatus, type RunnerRow } from "../../fleet";
import { date } from "../../format";
import { t } from "../../i18n";
import { live, useLive } from "../../live";
import { phoneColumns, useNarrow } from "../../narrow";
import { format, navigate, type Route } from "../../router";
import { can } from "../../session";
import type { Job, KeptRunner } from "../../types";
import { RunnerLogs, unreadable } from "./RunnerLogs";

const enc = encodeURIComponent;

function RunnerState({ runner }: { runner: RunnerRow }) {
  return runner.runtime_state ? <StatusBadge status={runnerStatus(runner)} /> : <StatusBadge status="UNKNOWN" label={t("Lease not observed")} />;
}

const image = (runner: RunnerRow) => runner.runner_image || runner.job?.runner_image;
const os = (runner: RunnerRow) => runner.runner_os || runner.job?.runner_os;

function JobLink({ runner }: { runner: RunnerRow }) {
  // A kept runner's job has left the live jobs; its history page still opens.
  const job = runner.job ?? (runner.kept && { id: runner.kept.job_id, repository: runner.kept.repository });
  if (!job) return <span className="text-text-hint">{t("Untracked runner")}</span>;
  const text = job.repository + " #" + job.id;
  return <a href={"#/jobs/" + job.id} title={text}>{text}</a>;
}

// What an inspection command (inspectKept) shows.
const commandLabel = (command: string) => / logs /.test(command) ? "Read its log" : / cp /.test(command) ? "Copy its files" : "Show its details";

// The GitHub results that keep a runner (keepFailedConclusions).
const keptConclusions: Record<string, string> = { failure: "Failure", timed_out: "Timed out" };

/** A kept runner's expiry, result and inspection commands, with the files it still holds. */
function KeptSection({ kept, until }: { kept?: KeptRunner; until: string }) {
  const [copied, setCopied] = useState("");
  const commands = kept?.inspect_commands ?? [];
  return (
    <section aria-labelledby="kept-runner" className="pane-sections">
      <h3 id="kept-runner">{t("Kept for debugging")}</h3>
      <KeyValue rows={[
        [t("Kept until"), date(until)],
        ...(kept ? [[t("GitHub conclusion"), <StatusBadge status="FAILED" label={t(keptConclusions[kept.conclusion] ?? kept.conclusion)} />] as [ReactNode, ReactNode]] : []),
      ]} />
      <Notice tone="warning">
        <p>{t("This stopped runner still holds the job's workspace and build output, including files written from secrets. Runquill removes it when the time runs out.")}</p>
      </Notice>
      {commands.length > 0 && (
        <>
          <p className="text-sm">{t("Run these commands where you can reach its host.")}</p>
          {commands.map((command) => (
            <CopyField key={command} label={t(commandLabel(command))} value={command} copyLabel={t("Copy")} report={setCopied} />
          ))}
          <p className="text-sm text-text-hint" role="status">{copied}</p>
        </>
      )}
    </section>
  );
}

/** Admins remove a kept runner before its time runs out. The sample panel has nothing to remove. */
function RemoveKept({ runner }: { runner: RunnerRow }) {
  const [busy, run, idle] = useBusy<"remove">();
  if (!runner.kept_until || isSample() || !can("admin")) return null;
  const remove = async (button: HTMLElement) => {
    if (!idle() || !await confirm({
      title: t("Remove the kept runner {name}?", { name: runner.name }),
      description: t("Its workspace, build output and logs are deleted."),
      confirmLabel: t("Remove"), danger: true, returnFocus: button,
    })) return;
    await run("remove", async () => {
      if (await send("DELETE", "./api/runners/" + enc(runner.name) + "/kept") === undefined) return;
      toast(t("Kept runner removed."), { tone: "success" });
      await live.refresh();
    });
  };
  return (
    <SplitView.PaneFooter className="pane-actions">
      <Button variant="danger" size="sm" loading={busy === "remove"} onClick={(event) => void remove(event.currentTarget)}>{t("Remove now")}</Button>
    </SplitView.PaneFooter>
  );
}

/** Runner logs: operators and admins with a session; the sample panel shows its fixed lines to everyone (v1). */
const logsAllowed = () => isSample() || can("operator");
const logsHref = (name: string) => "#/infra/runners/" + enc(name) + "/logs";

const columns: Column<RunnerRow>[] = [
  // The image and OS sit under the name, so every column fits a 1366px window with the navigation open.
  { key: "name", header: t("Runner"), sticky: true, width: 200, cell: (runner) => {
    const sub = [image(runner), os(runner) && t("Runner OS {name}", { name: os(runner)! })].filter(Boolean).join(" · ");
    return <><Clip className="font-mono" text={runner.name} />{sub && <Clip className="block-sub" text={sub} />}</>;
  } },
  { key: "host", header: t("Host"), cell: (runner) => runner.host || "—" },
  { key: "pool", header: t("Pool"), cell: (runner) => poolName(runner.pool || runner.job?.pool) },
  { key: "state", header: t("Runtime state"), width: 170, cell: (runner) => <RunnerState runner={runner} /> },
  // A start time, not a running duration, so rows stay unchanged between snapshots.
  { key: "provisioned", header: t("Provisioned"), align: "end", width: 170, cell: (runner) => <Clip text={date(runner.job?.timing?.provisioned_at)} /> },
  { key: "job", header: t("GitHub job"), width: "minmax(150px, 2fr)", cell: (runner) => <JobLink runner={runner} /> },
];

const logsColumn: Column<RunnerRow> = {
  key: "logs", header: t("Logs"), width: 100, cell: (runner) => unreadable(runner) ? null
    : <a href={logsHref(runner.name)} aria-label={t("View logs for {runner}", { runner: runner.name })}>{t("View logs")}</a>,
};

/** Which job the log belongs to, and where its step logs are (v1 logs pane head): the runner log is not the job log. */
function StepLogs({ job, host }: { job: Job; host?: string }) {
  return (
    <p className="summary-line">
      {job.repository + " #" + job.id + " · " + (host || "—") + " · "}
      {isGitHubJobURL(job.url)
        ? <a href={job.url} target="_blank" rel="noopener noreferrer" aria-label={t("Step logs for {repo} job {id} on GitHub", { repo: job.repository, id: job.id })}>{t("Step logs on GitHub")}</a>
        : t("Step logs are on GitHub.")}
    </p>
  );
}

function RunnerPane({ name, runner, tab, open }: { name: string; runner?: RunnerRow; tab: "details" | "logs"; open: boolean }) {
  // Logs keep their last lines once the runner has gone, so the tab stays for a runner that had them.
  const reason = runner ? unreadable(runner) : "";
  const hadLogs = useRef(false);
  if (runner && !reason) hadLogs.current = true;
  const logs = logsAllowed() && (hadLogs.current || !!reason);
  const shownTab = logs ? tab : "details";
  let body: ReactNode = <p className="text-sm text-text-hint">{t("The runner {name} is no longer listed.", { name })}</p>;
  if (runner) {
    const job = runner.job;
    const rows: [ReactNode, ReactNode][] = [
      [t("Host"), runner.host ? <a href={"#/infra/hosts/" + enc(runner.host)}>{runner.host}</a> : "—"],
      [t("Pool"), poolName(runner.pool || job?.pool)],
      [t("Runtime state"), <RunnerState runner={runner} />],
      [t("Provisioned"), date(job?.timing?.provisioned_at)],
      [t("Runner image"), image(runner) ? <span className="font-mono">{image(runner)}</span> : "—"],
      [t("Runner OS"), os(runner) || "—"],
      [t("GitHub job"), <JobLink runner={runner} />],
    ];
    body = (
      <div className="pane-sections">
        <KeyValue rows={rows} />
        {isGitHubJobURL(job?.url) && <p className="m-0"><a href={job.url} target="_blank" rel="noopener noreferrer">{t("Open in GitHub")}</a></p>}
        {!job && isGitHubJobURL(runner.kept?.url) && <p className="m-0"><a href={runner.kept.url} target="_blank" rel="noopener noreferrer">{t("Open in GitHub")}</a></p>}
        {runner.kept_until && <KeptSection kept={runner.kept} until={runner.kept_until} />}
      </div>
    );
  }
  if (!logs) {
    return (
      <>
        <SplitView.PaneHeader title={name} />
        <SplitView.PaneBody>{body}</SplitView.PaneBody>
        {runner && <RemoveKept runner={runner} />}
      </>
    );
  }
  const select = (value: string) => navigate(value === "logs" ? logsHref(name) : "#/infra/runners/" + enc(name), { replace: true });
  return (
    <Tabs value={shownTab} onValueChange={select} className="pane-tabs">
      <SplitView.PaneHeader title={name} />
      <Tabs.List aria-label={t("Runner")}>
        <Tabs.Tab value="details">{t("Details")}</Tabs.Tab>
        <Tabs.Tab value="logs">{t("Logs")}</Tabs.Tab>
      </Tabs.List>
      <SplitView.PaneBody>
        <Tabs.Panels>
          <Tabs.Panel value="details">{shownTab === "details" && body}</Tabs.Panel>
          <Tabs.Panel value="logs">
            {shownTab === "logs" && (reason ? <Notice role="status"><p>{t(reason)}</p></Notice>
              : <>{runner?.job && <StepLogs job={runner.job} host={runner.host} />}<RunnerLogs name={name} active={open} gone={!runner} /></>)}
          </Tabs.Panel>
        </Tabs.Panels>
      </SplitView.PaneBody>
      {runner && <RemoveKept runner={runner} />}
    </Tabs>
  );
}

/** The row a runner address shows: the one tracking a job when its name is on more than one host. */
export const pick = (rows: RunnerRow[], name: string) =>
  rows.find((runner) => runner.name === name && (runner.job || runner.kept_until)) ?? rows.find((runner) => runner.name === name);

export default function Runners({ route }: { route: Route }) {
  const snapshot = useLive((s) => s.snapshot);
  const rows = useMemo(() => runnerRows(snapshot), [snapshot]);
  const name = route.id ?? null;
  const observed = rows.filter((runner) => runner.runtime_state).length;
  const kept = rows.filter((runner) => runner.kept_until).length;
  const open = (next: string, replace = false) => navigate(format({ screen: "infra/runners", id: next, params: new URLSearchParams() }), { replace });
  // The address is the name; a name on two hosts opens its first row, the one tracking a job if any.
  const names = useMemo(() => [...new Set(rows.map((runner) => runner.name))], [rows]);
  const navigation = useSplitViewNavigation(names, name, (next) => open(next, true));
  const shown = useRef(name);
  if (name !== null) shown.current = name;
  const fleet = snapshot?.fleet;
  const allowed = logsAllowed();
  const narrow = useNarrow();
  const commands = useMemo<ScreenCommand[]>(() => (allowed ? rows : [])
    .filter((runner, index, all) => !unreadable(runner) && !(runner.name === name && route.sub === "logs")
      && all.findIndex((other) => other.name === runner.name) === index)
    .map((runner) => ({ id: "logs:" + runner.name, label: "View logs for {runner}", values: { runner: runner.name }, run: () => navigate(logsHref(runner.name)) })),
  [rows, name, route.sub, allowed]);
  useScreenCommands(commands);
  return (
    <Page title={t("Runners")} description={fleet ? t("{observed} observed, {leases} unobserved leases", { observed, leases: rows.length - observed })
      + (kept ? ", " + t("{n} kept for debugging", { n: kept }) : "") : undefined}>
      <SplitView className="page-split" open={name !== null} onOpenChange={(next) => !next && navigate("#/infra/runners")} navigation={navigation}>
        <SplitView.List>
          <div className="tab-content">
            <DataTable
              className="rows-2"
              aria-label={t("Runner inventory")}
              columns={phoneColumns(allowed ? [...columns, logsColumn] : columns, { name: 0, state: 140 }, narrow)}
              rows={rows}
              getRowId={runnerKey}
              onRowAction={(runner) => open(runner.name)}
              loading={!fleet}
              empty={<EmptyState title={t(fleet?.docker_error ? "Runner observations are unavailable." : "No runners or retained leases.")} />}
            />
          </div>
        </SplitView.List>
        <SplitView.Pane>
          {shown.current !== null && (
            <RunnerPane key={shown.current} name={shown.current} runner={pick(rows, shown.current)}
              tab={route.sub === "logs" ? "logs" : "details"} open={name !== null} />
          )}
        </SplitView.Pane>
      </SplitView>
    </Page>
  );
}
