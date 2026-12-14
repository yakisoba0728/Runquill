// Incidents (panel-v3.md §5.5): open and resolved tabs from GET /api/incidents for the global time range, newest first,
// 50 a page, filtered by severity, kind and scope; above the table, bars of when each was open show which overlapped.
// #/incidents/ID is one incident (IncidentDetail): links in notifications land there.
import { Button, DataTable, EmptyState, Gantt, Input, Select, Tabs, type Column, type GanttItem } from "@yakihyuk0728/stratum-ui";
import { useMemo, useRef, useState } from "react";
import { Ago, LoadError, Page } from "../../components";
import { useGanttDayLabels } from "../../components/gantt";
import { duration } from "../../format";
import { t } from "../../i18n";
import { ackLabel, incidentHref, incidentTitle, severityLabel } from "../../incidents";
import { phoneColumns, useNarrow } from "../../narrow";
import { navigate, setParams, type Route } from "../../router";
import { useOlder, useRequest } from "../../request";
import { useTimeRange, resolveRange } from "../../timerange";
import type { Incident, IncidentPage, Severity as Level } from "../../types";
import IncidentDetail, { seconds, Severity } from "./IncidentDetail";

const pageSize = 50;
const statuses = ["open", "resolved"] as const;
type Status = (typeof statuses)[number];
const statusLabels: Record<Status, string> = { open: "Open incidents", resolved: "Resolved" };
const severities: Level[] = ["critical", "warning", "info"];

/** The incident kinds (IncidentKind), for the filter. */
export const kinds = ["queue_stalled", "host_offline", "job_failed", "backup_failed", "github_unreachable", "launch_failing", "job_oom",
  "image_pull_failed", "capacity_saturated", "warm_target_unmet", "github_rate_low", "auth_failures", "backup_stale", "cost_budget",
  "job_conclusion", "audit", "manager_started", "rule"] as const;

const ganttTone = { critical: "danger", warning: "warning", info: "accent" } as const;

/** When each listed incident was open, one row each (the newest 20), over the time range. */
function Overlap({ incidents, from, to }: { incidents: Incident[]; from: number; to: number }) {
  const shown = incidents.slice(0, 20);
  const section = useRef<HTMLElement>(null);
  useGanttDayLabels(section);
  const items: GanttItem[] = shown.map((incident) => ({
    id: String(incident.id), row: String(incident.id), label: incidentTitle(incident), tone: ganttTone[incident.severity],
    start: Math.max(from, Date.parse(incident.opened_at)), end: Math.min(to, incident.resolved_at ? Date.parse(incident.resolved_at) : Date.now()),
    description: t(severityLabel[incident.severity]) + " · " + duration(seconds(incident.opened_at, incident.resolved_at)),
  }));
  return (
    <section ref={section} className="block" aria-labelledby="overlap-title">
      <h2 id="overlap-title">{t("When they were open")}</h2>
      <Gantt rows={shown.map((incident) => ({ key: String(incident.id), label: incidentTitle(incident) }))} items={items}
        range={{ start: from, end: to }} toolbar={false} laneHeight={28} maxHeight={320} rowHeader={t("Incident")}
        label={t("When they were open")} onItemClick={(item) => navigate(incidentHref(Number(item.id)))} />
    </section>
  );
}

function ScopeFilter({ value }: { value: string }) {
  const [draft, setDraft] = useState(value);
  const apply = () => setParams({ scope: draft.trim() || null });
  return (
    <form className="incident-scope" onSubmit={(event) => {
      event.preventDefault();
      apply();
    }}>
      <Input size="sm" aria-label={t("Affected scope")} placeholder={t("Scope, such as host:builder-1")} value={draft} maxLength={300}
        onChange={(event) => setDraft(event.currentTarget.value)} onBlur={apply} />
    </form>
  );
}

function List({ route }: { route: Route }) {
  const params = route.params;
  const status: Status = params.get("status") === "resolved" ? "resolved" : "open";
  const severity = severities.includes(params.get("severity") as Level) ? params.get("severity")! : "";
  const kind = (kinds as readonly string[]).includes(params.get("kind") ?? "") ? params.get("kind")! : "";
  const scope = params.get("scope")?.trim() ?? "";
  const range = useTimeRange();
  // Whole minutes, so the list does not reload on every render.
  const { from, to } = useMemo(() => resolveRange(range, Math.floor(Date.now() / 60_000) * 60_000), [range]);
  const query = new URLSearchParams({ limit: String(pageSize), since: String(Math.floor(from / 1000)), until: String(Math.floor(to / 1000)), status });
  if (severity) query.set("severity", severity);
  if (kind) query.set("kind", kind);
  if (scope) query.set("scope", scope);
  const first = useRequest<IncidentPage>("./api/incidents?" + query, { poll: () => 30_000 });
  const firstRows = first.data?.incidents;
  const older = useOlder(firstRows, pageSize, (before) => {
    const next = new URLSearchParams(query);
    next.set("before", String(before));
    return "./api/incidents?" + next;
  });
  const rows = useMemo(() => [...(firstRows ?? []), ...older.rows], [firstRows, older.rows]);
  const narrow = useNarrow();
  const columns: Column<Incident>[] = [
    { key: "title", header: t("Incident"), width: "minmax(200px, 3fr)", cell: (incident) => (
      <><a href={incidentHref(incident.id)}>{incidentTitle(incident)}</a><span className="block-sub phone-only"><Ago at={incident.opened_at} /></span></>
    ) },
    { key: "severity", header: t("Severity"), width: 120, cell: (incident) => <Severity incident={incident} /> },
    { key: "opened", header: t("Opened"), cell: (incident) => <Ago at={incident.opened_at} /> },
    { key: "duration", header: t("Duration"), align: "end", cell: (incident) => duration(seconds(incident.opened_at, incident.resolved_at)) },
    { key: "count", header: t("Occurrences"), align: "end", width: 110, cell: (incident) => String(incident.occurrences) },
    { key: "state", header: t("State"), cell: (incident) => incident.status === "open" ? ackLabel(!!incident.acked_at) : t("Resolved") },
  ];
  return (
    <Tabs value={status} onValueChange={(value) => setParams({ status: value === "open" ? null : value })}>
      <Page title={t("Incidents")} description={t("Problems Runquill detected, opened and resolved on their own. The list follows the time range.")} tabs={(
        <Tabs.List aria-label={t("Incidents")}>
          {statuses.map((value) => <Tabs.Tab key={value} value={value}>{t(statusLabels[value])}</Tabs.Tab>)}
        </Tabs.List>
      )}>
        <div className="filter-bar">
          <Select size="sm" aria-label={t("Severity")} value={severity || "all"} onValueChange={(value) => setParams({ severity: value === "all" ? null : value })}
            options={[{ value: "all", label: t("Every severity") }, ...severities.map((value) => ({ value, label: t(severityLabel[value]) }))]} />
          <Select size="sm" aria-label={t("Kind")} value={kind || "all"} onValueChange={(value) => setParams({ kind: value === "all" ? null : value })}
            options={[{ value: "all", label: t("Every kind") }, ...kinds.map((value) => ({ value, label: value }))]} />
          <ScopeFilter key={scope} value={scope} />
        </div>
        {!narrow && rows.length > 0 && <Overlap incidents={rows} from={from} to={to} />}
        {first.error ? <LoadError error={first.error} retry={first.reload} lead={t("Incidents are unavailable.")} /> : (
          <DataTable
            aria-label={t("Incidents")}
            columns={phoneColumns(columns, { title: 0, severity: 110 }, narrow)}
            rows={rows}
            getRowId={(incident) => incident.id}
            density="compact"
            loading={first.loading && !first.data}
            empty={<EmptyState title={status === "open" ? t("No open incidents") : t("No incidents in this time range.")} />}
          />
        )}
        {older.more && <Button variant="secondary" onClick={older.load} loading={older.loading}>{t("Load older incidents")}</Button>}
      </Page>
    </Tabs>
  );
}

export default function Incidents({ route }: { route: Route }) {
  if (route.id) {
    return (
      <Page title={t("Incidents")}>
        <p className="text-sm"><a href="#/incidents">{t("All incidents")}</a></p>
        <IncidentDetail key={route.id} id={route.id} />
      </Page>
    );
  }
  return <List route={route} />;
}
