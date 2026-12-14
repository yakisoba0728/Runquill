// Incidents (panel-v3.md §5.5), the P1 version: the list from GET /api/incidents for the global time range, open or
// resolved, newest first, 50 a page. #/incidents/ID shows one incident's facts above the list (links in notifications
// land there). Acknowledging, notes and the related charts come with the full screen (P4).
import { Button, DataTable, EmptyState, Select, StatusDot, type Column } from "@yakihyuk0728/stratum-ui";
import { useMemo, type ReactNode } from "react";
import { Ago, KeyValue, LoadError, Page } from "../../components";
import { date, duration } from "../../format";
import { serverText, t } from "../../i18n";
import { ackLabel, incidentHref, incidentTitle, scopeHref, scopeName, severityLabel, severityTone } from "../../incidents";
import { phoneColumns, useNarrow } from "../../narrow";
import { navigate, setParams, type Route } from "../../router";
import { useOlder, useRequest } from "../../request";
import { useTimeRange, resolveRange } from "../../timerange";
import type { Incident, IncidentPage } from "../../types";

const pageSize = 50;
const filters = ["open", "resolved", "all"] as const;
type Filter = (typeof filters)[number];
const filterLabels: Record<Filter, string> = { open: "Open incidents", resolved: "Resolved", all: "All" };

const seconds = (from: string, to?: string) => Math.max(0, ((to ? Date.parse(to) : Date.now()) - Date.parse(from)) / 1000);

function Severity({ incident }: { incident: Pick<Incident, "severity"> }) {
  return <StatusDot tone={severityTone[incident.severity]} mark="shape">{t(severityLabel[incident.severity])}</StatusDot>;
}

function Detail({ id }: { id: string }) {
  const loaded = useRequest<Incident>("./api/incidents/" + encodeURIComponent(id));
  const incident = loaded.data;
  if (loaded.error) return <LoadError error={loaded.error} retry={loaded.reload} lead={t("This incident is unavailable.")} />;
  if (!incident) return null;
  const rows: [ReactNode, ReactNode][] = [
    [t("Severity"), <Severity incident={incident} />],
    [t("State"), incident.status === "open" ? t("Ongoing") : t("Resolved")],
    [t("Affects"), incident.scope ? <a href={scopeHref(incident)}>{scopeName(incident.scope)}</a> : t("Whole manager")],
    [t("Opened"), date(incident.opened_at)],
    [t("Last occurred"), <Ago at={incident.last_seen_at} />],
    [t("Duration"), duration(seconds(incident.opened_at, incident.resolved_at))],
    [t("Occurrences"), incident.flapping ? t("{n}, flapping", { n: incident.occurrences }) : String(incident.occurrences)],
    [t("Acknowledged"), incident.acked_at ? t("By @{login}, {time}", { login: incident.acked_login ?? "?", time: date(incident.acked_at) }) : ackLabel(false)],
  ];
  if (incident.detail?.reason) rows.push([t("Reason"), serverText(incident.detail.reason)]);
  if (incident.detail?.job_id) rows.push([t("Job"), <a href={"#/jobs/" + incident.detail.job_id}>{"#" + incident.detail.job_id}</a>]);
  return (
    <section className="block" aria-labelledby="incident-title">
      <div className="block-head">
        <h2 id="incident-title">{incidentTitle(incident)}</h2>
        <Button variant="secondary" size="sm" onClick={() => navigate("#/incidents")}>{t("Close")}</Button>
      </div>
      <KeyValue rows={rows} />
      <p className="text-sm text-text-hint">{t("Acknowledging, notes and the related charts arrive with the full incidents screen.")}</p>
    </section>
  );
}

export default function Incidents({ route }: { route: Route }) {
  const filter = (filters as readonly string[]).includes(route.params.get("status") ?? "") ? route.params.get("status") as Filter : "open";
  const range = useTimeRange();
  // Whole minutes, so the list does not reload on every render.
  const { from, to } = useMemo(() => resolveRange(range, Math.floor(Date.now() / 60_000) * 60_000), [range]);
  const query = new URLSearchParams({ limit: String(pageSize), since: String(Math.floor(from / 1000)), until: String(Math.floor(to / 1000)) });
  if (filter !== "all") query.set("status", filter);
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
    { key: "state", header: t("State"), cell: (incident) => incident.status === "open" ? ackLabel(!!incident.acked_at) : t("Resolved") },
  ];
  return (
    <Page title={t("Incidents")} description={t("Problems Runquill detected, opened and resolved on their own. The list follows the time range.")}>
      {route.id && <Detail key={route.id} id={route.id} />}
      <div className="filter-bar">
        <Select size="sm" aria-label={t("Show")} value={filter} onValueChange={(value) => setParams({ status: value === "open" ? null : value })}
          options={filters.map((value) => ({ value, label: t(filterLabels[value]) }))} />
      </div>
      {first.error ? <LoadError error={first.error} retry={first.reload} lead={t("Incidents are unavailable.")} /> : (
        <DataTable
          aria-label={t("Incidents")}
          columns={phoneColumns(columns, { title: 0, severity: 110 }, narrow)}
          rows={rows}
          getRowId={(incident) => incident.id}
          density="compact"
          loading={first.loading && !first.data}
          empty={<EmptyState title={filter === "open" ? t("No open incidents") : t("No incidents in this time range.")} />}
        />
      )}
      {older.more && <Button variant="secondary" onClick={older.load} loading={older.loading}>{t("Load older incidents")}</Button>}
    </Page>
  );
}
