// One incident (panel-v3.md §5.5), where notification links land: what it is and how long it lasted, the actions an
// operator takes from a phone (acknowledge, silence for a while, go to the jobs to retry) at the top, then the related
// series around the time it opened with its threshold, the jobs and hosts it touches, the notifications sent for it
// (administrators: the delivery log), and its history with the notes.
import {
  Badge, Button, DataTable, Dialog, EmptyState, Field, Input, Menu, Select, StatusDot, Textarea, Timeline, TimeSeriesChart, toast,
  type ChartThreshold, type Column,
} from "@yakihyuk0728/stratum-ui";
import { useMemo, useState, type ReactNode } from "react";
import { post, useBusy } from "../../actions";
import { isSample } from "../../api";
import { Ago, KeyValue, LoadError, SeriesError } from "../../components";
import { date, duration, number } from "../../format";
import { serverText, t } from "../../i18n";
import { ackLabel, incidentTitle, scopeHref, scopeName, severityLabel, severityTone } from "../../incidents";
import { useLive } from "../../live";
import { customDuration, incidentQuery, incidentTarget, incidentWindow, silenceBody, silenceMatches, silencePresets } from "../../monitor";
import { phoneColumns, useNarrow } from "../../narrow";
import { useRequest } from "../../request";
import { hasRole } from "../../routes";
import { seriesStore, useSeries } from "../../series";
import { can, useUser } from "../../session";
import { absoluteRange } from "../../timerange";
import type { AlertSilence, Incident, IncidentDetail as Detail, MetricCatalog, MetricCatalogSeries, NotifyChannelBrief, NotifyDelivery, NotifyDeliveryPage } from "../../types";
import { chartUnit, join, scopeLabel, seriesName, type Column as SeriesColumn } from "../monitor/panels";

export const seconds = (from: string, to?: string) => Math.max(0, ((to ? Date.parse(to) : Date.now()) - Date.parse(from)) / 1000);

export function Severity({ incident }: { incident: Pick<Incident, "severity"> }) {
  return <StatusDot tone={severityTone[incident.severity]} mark="shape">{t(severityLabel[incident.severity])}</StatusDot>;
}
/** GET /api/alerts/rules rules (AlertUserRule), the fields the chart reads. */
interface AlertRule { id: number; series: string; scope: string; agg: string; op: string; threshold: number }

const annotationTone = { critical: "danger", warning: "warning", info: "accent" } as const;

/** Where the jobs to retry are: the incident's job, else its repository's failed jobs. */
function retryHref(incident: Detail) {
  if (incident.detail.job_id) return "#/jobs/" + incident.detail.job_id;
  const repository = incidentTarget(incident).repository;
  return repository ? "#/jobs?tab=history&outcome=failed&repo=" + encodeURIComponent(repository) : null;
}

/** The last moment a silence in force holds this incident back: the server's mark, or a silence that matches it. */
function silencedUntil(incident: Detail, silences: AlertSilence[] | undefined) {
  const ends = [incident.silenced_until, ...(silences ?? []).filter((silence) => silenceMatches(silence, incident)).map((silence) => silence.ends_at)]
    .filter((end): end is string => !!end && Date.parse(end) > Date.now());
  return ends.sort().at(-1);
}

function CustomSilence({ open, onOpenChange, busy, submit }: {
  open: boolean; onOpenChange: (open: boolean) => void; busy: boolean; submit: (duration: string, comment: string) => Promise<boolean>;
}) {
  const [amount, setAmount] = useState("2");
  const [unit, setUnit] = useState<"m" | "h" | "d">("h");
  const [comment, setComment] = useState("");
  const [error, setError] = useState("");
  return (
    <Dialog open={open} onOpenChange={onOpenChange} dismissible={!busy}>
      <form onSubmit={async (event) => {
        event.preventDefault();
        const duration = customDuration(Number(amount), unit);
        if (!duration) return setError(t("Choose 1 minute to 30 days."));
        setError("");
        if (await submit(duration, comment)) onOpenChange(false);
      }}>
        <Dialog.Body>
          <Dialog.Title>{t("Silence notifications")}</Dialog.Title>
          <Dialog.Description>{t("Notifications for incidents like this one wait until the silence ends. The incident still opens, updates and resolves.")}</Dialog.Description>
          <div className="silence-length">
            <Field label={t("For")} error={error || undefined}>
              <Input data-autofocus type="number" inputMode="numeric" min={1} step={1} value={amount} onChange={(event) => setAmount(event.currentTarget.value)} required />
            </Field>
            <Field label={t("Unit")}>
              <Select value={unit} onValueChange={(value) => setUnit(value as "m" | "h" | "d")}
                options={[{ value: "m", label: t("minutes") }, { value: "h", label: t("hours") }, { value: "d", label: t("days") }]} />
            </Field>
          </div>
          <Field label={t("Comment")} description={t("Optional. Shown with the silence.")}>
            <Input value={comment} maxLength={500} onChange={(event) => setComment(event.currentTarget.value)} />
          </Field>
        </Dialog.Body>
        <Dialog.Actions>
          <Dialog.Close><Button type="button" variant="secondary" disabled={busy}>{t("Cancel")}</Button></Dialog.Close>
          <Button type="submit" loading={busy}>{t("Silence")}</Button>
        </Dialog.Actions>
      </form>
    </Dialog>
  );
}

function Actions({ incident, changed }: { incident: Detail; changed: () => void }) {
  const [busy, run] = useBusy<"ack" | "silence">();
  const [custom, setCustom] = useState(false);
  const open = incident.status === "open";
  const retry = retryHref(incident);
  const ack = () => run("ack", async () => {
    if ((await post("./api/incidents/" + incident.id + "/ack")) === undefined) return;
    toast(t("Incident acknowledged. Its repeats stop; the recovery is still sent."), { tone: "success" });
    changed();
  });
  const silence = async (length: string, comment = "") => {
    let done = false;
    await run("silence", async () => {
      const created = await post<AlertSilence>("./api/silences", silenceBody(incident, length, comment));
      if (!created) return;
      done = true;
      toast(t("Notifications silenced until {time}.", { time: date(created.ends_at) }), { tone: "success" });
      changed();
    });
    return done;
  };
  if (!open && !retry) return null;
  return (
    <div className="incident-actions" role="group" aria-label={t("Incident actions")}>
      {open && !incident.acked_at && <Button size="sm" onClick={() => void ack()} loading={busy === "ack"}>{t("Acknowledge")}</Button>}
      {open && (
        <Menu trigger={<Button size="sm" variant="secondary" loading={busy === "silence"}>{t("Silence")}</Button>}>
          {silencePresets.map((preset) => <Menu.Item key={preset.duration} onSelect={() => void silence(preset.duration)}>{t(preset.label)}</Menu.Item>)}
          <Menu.Item onSelect={() => setCustom(true)}>{t("Custom…")}</Menu.Item>
        </Menu>
      )}
      {retry && <a className="text-sm" href={retry}>{t("Go to the jobs to retry")}</a>}
      <CustomSilence open={custom} onOpenChange={setCustom} busy={busy === "silence"} submit={silence} />
    </div>
  );
}

function RelatedCharts({ incident, catalog }: { incident: Detail; catalog: MetricCatalogSeries[] }) {
  const range = useMemo(() => {
    const span = incidentWindow(incident, Date.now());
    return absoluteRange(span.from, span.to);
  }, [incident.id, incident.opened_at, incident.resolved_at]);
  // A threshold rule's incident names its rule: chart the rule's own series, scope and aggregation, with its threshold.
  const rules = useRequest<{ rules: AlertRule[] }>(incident.kind === "rule" && incident.detail.rule ? "./api/alerts/rules" : null).data;
  const rule = rules?.rules.find((each) => each.id === incident.detail.rule);
  const queries = useMemo(() => [
    ...(rule && catalog.some((each) => each.name === rule.series) ? [{ series: rule.series, agg: rule.agg, ...(rule.scope ? { scope: rule.scope } : {}) }] : []),
    ...incident.series.flatMap((name) => incidentQuery(name, incident, catalog) ?? []),
  ], [incident.id, incident.series.join(), catalog, rule?.series, rule?.scope, rule?.agg]);
  const series = useSeries(queries, seriesStore, range);
  const user = useUser();
  const channels = useRequest<NotifyChannelBrief[]>(queries.some((query) => query.scope === "channel:*") && (isSample() || hasRole(user, "admin")) ? "./api/notify/channels" : null).data;
  if (!queries.length) return null;
  const opened = Date.parse(incident.opened_at);
  const ended = incident.resolved_at ? Date.parse(incident.resolved_at) : Math.min(series.to, Date.now());
  return (
    <section className="block" aria-labelledby="related-title">
      <h2 id="related-title">{t("Related series")}</h2>
      <SeriesError error={series.error} />
      <div className="incident-charts">
        {queries.map((query) => {
          const def = catalog.find((each) => each.name === query.series);
          const list = series.get(query) ?? [];
          const columns: SeriesColumn[] = list.map((data, i) => ({ key: "c" + i, label: scopeLabel(data.scope, channels), points: data.points }));
          const thresholds: ChartThreshold[] = [];
          if (def?.unit === "seconds" && incident.detail.threshold_seconds) thresholds.push({ value: incident.detail.threshold_seconds, label: t("Threshold"), tone: "warning", fill: "above" });
          if (rule && query.series === rule.series && query.agg === rule.agg) {
            thresholds.push({ value: rule.threshold, label: rule.op + " " + rule.threshold, tone: "warning", fill: rule.op.startsWith(">") ? "above" : "below" });
          } else if (incident.detail.limit !== undefined && def?.unit === "ratio") thresholds.push({ value: incident.detail.limit, label: t("Threshold"), tone: "warning" });
          const title = seriesName(query.series) + (query.scope && !query.scope.endsWith("*") ? " · " + scopeLabel(query.scope) : "");
          return (
            <div key={query.series + (query.scope ?? "")} className="chart-frame">
              <h3 className="text-sm">{title}</h3>
              <TimeSeriesChart data={join(columns)} height={170} x={{ key: "time", domain: [series.from, series.to] }} syncId={"incident-" + incident.id}
                unit={chartUnit(def?.unit)} thresholds={thresholds} loading={series.loading && !columns.length} label={title}
                emptyLabel={series.loading ? undefined : t("No data recorded for this range yet.")}
                series={columns.map((column) => ({ key: column.key, label: column.label }))} legend={columns.length > 1}
                annotations={[{ start: opened, end: Math.max(opened + 60_000, ended), label: t("Incident"), tone: annotationTone[incident.severity] }]}
                description={t("{series} from before the incident opened to after it ended.", { series: title })} />
            </div>
          );
        })}
      </div>
    </section>
  );
}

function Affected({ incident }: { incident: Detail }) {
  const fleet = useLive((s) => s.snapshot?.fleet);
  const target = incidentTarget(incident);
  const hosts = target.host ? [target.host] : target.pool ? (fleet?.hosts ?? []).filter((host) => (host.pool || "default") === target.pool).map((host) => host.name) : [];
  const jobs = (fleet?.jobs ?? []).filter((job) => (target.host && job.runner_host === target.host)
    || (target.repository && job.repository.toLowerCase() === target.repository.toLowerCase())
    || (!target.host && target.pool && (job.pool || "default") === target.pool)).slice(0, 10);
  const job = incident.detail.job_id;
  const items: ReactNode[] = [
    ...(job && !jobs.some((each) => each.id === job) ? [<a href={"#/jobs/" + job}>{t("Job #{id}", { id: job })}{incident.detail.job ? " · " + incident.detail.job : ""}</a>] : []),
    ...jobs.map((each) => <a href={"#/jobs/" + each.id}>{t("Job #{id}", { id: each.id })} · {each.repository}</a>),
  ];
  return (
    <section className="block" aria-labelledby="affected-title">
      <h2 id="affected-title">{t("Affected jobs and hosts")}</h2>
      {!hosts.length && !items.length && !target.repository ? <p className="text-sm text-text-hint">{t("This incident names no job or host.")}</p> : (
        <ul className="affected-list">
          {hosts.map((host) => <li key={"h" + host}><span className="text-text-hint">{t("Host")}</span> <a href={"#/infra/hosts/" + encodeURIComponent(host)}>{host}</a></li>)}
          {target.repository && (
            <li><span className="text-text-hint">{t("Repository")}</span> <a href={"#/jobs?tab=history&repo=" + encodeURIComponent(target.repository)}>{target.repository}</a></li>
          )}
          {items.map((item, i) => <li key={"j" + i}><span className="text-text-hint">{t("Job")}</span> {item}</li>)}
        </ul>
      )}
      {(target.host || target.pool) && fleet && <p className="text-xs text-text-hint">{t("Jobs listed are the ones running or waiting there now.")}</p>}
    </section>
  );
}

interface ChannelResult {
  channel: number;
  sent: number;
  failed: number;
  waiting: number;
  last: NotifyDelivery;
  error?: string;
}

/** The deliveries of one incident (GET /api/notify/deliveries?incident=ID) by channel, newest first as the API lists them. */
export function byChannel(deliveries: NotifyDelivery[], incident: number): ChannelResult[] {
  const out = new Map<number, ChannelResult>();
  for (const delivery of deliveries) {
    if (delivery.incident !== incident) continue;
    const row = out.get(delivery.channel) ?? { channel: delivery.channel, sent: 0, failed: 0, waiting: 0, last: delivery };
    if (delivery.status === "sent") row.sent++;
    else if (delivery.status === "failed" || delivery.status === "dropped") {
      row.failed++;
      row.error ??= delivery.error;
    } else row.waiting++;
    out.set(delivery.channel, row);
  }
  return [...out.values()];
}

function Deliveries({ incident }: { incident: Detail }) {
  const page = useRequest<NotifyDeliveryPage>("./api/notify/deliveries?" + new URLSearchParams({ incident: String(incident.id), limit: "200" }));
  const channels = useRequest<NotifyChannelBrief[]>("./api/notify/channels").data;
  const rows = useMemo(() => byChannel(page.data?.deliveries ?? [], incident.id), [page.data, incident.id]);
  const narrow = useNarrow();
  const columns: Column<ChannelResult>[] = [
    { key: "channel", header: t("Channel"), width: "minmax(160px, 2fr)", cell: (row) => scopeLabel(row.channel ? "channel:" + row.channel : "channel:env", channels) },
    { key: "sent", header: t("Delivered"), align: "end", width: 100, cell: (row) => number(row.sent) },
    { key: "failed", header: t("Failed"), align: "end", width: 90, cell: (row) => row.failed ? <Badge tone="danger" dot>{number(row.failed)}</Badge> : "0" },
    { key: "last", header: t("Last"), cell: (row) => <Ago at={row.last.updated_at} /> },
    { key: "error", header: t("Error"), width: "minmax(160px, 2fr)", cell: (row) => row.error ? serverText(row.error) : row.waiting ? t("{n} waiting", { n: row.waiting }) : "—" },
  ];
  return (
    <section className="block" aria-labelledby="sent-title">
      <h2 id="sent-title">{t("Notifications sent")}</h2>
      {page.error ? <LoadError error={page.error} retry={page.reload} /> : (
        <DataTable aria-labelledby="sent-title" columns={phoneColumns(columns, { channel: 0, failed: 80 }, narrow)} rows={rows} getRowId={(row) => row.channel}
          density="compact" loading={page.loading && !page.data} empty={<EmptyState title={t("No notification was sent for this incident in the last 30 days.")} />} />
      )}
    </section>
  );
}

function History({ incident, operator, changed }: { incident: Detail; operator: boolean; changed: () => void }) {
  const [note, setNote] = useState("");
  const [busy, run] = useBusy<"note">();
  const events: { key: string; at: string; title: string; tone?: "success" | "warning" | "danger" | "neutral"; body?: string }[] = [
    { key: "opened", at: incident.opened_at, title: t("Opened"), tone: incident.severity === "critical" ? "danger" as const : "warning" as const },
    ...(incident.acked_at ? [{ key: "acked", at: incident.acked_at, title: t("Acknowledged by @{login}", { login: incident.acked_login ?? "?" }), tone: "neutral" as const }] : []),
    ...incident.notes.map((each) => ({ key: "n" + each.id, at: each.at, title: t("Note by @{login}", { login: each.author_login ?? String(each.author) }), body: each.body })),
    ...(incident.resolved_at ? [{ key: "resolved", at: incident.resolved_at, title: t("Resolved"), tone: "success" as const }] : []),
  ].sort((a, b) => a.at.localeCompare(b.at));
  const add = () => run("note", async () => {
    const saved = await post("./api/incidents/" + incident.id + "/notes", { body: note.trim() });
    if (saved === undefined) return;
    setNote("");
    changed();
  });
  return (
    <section className="block" aria-labelledby="history-title">
      <h2 id="history-title">{t("History and notes")}</h2>
      <Timeline size="sm">
        {events.map((event) => (
          <Timeline.Item key={event.key} title={event.title} time={<Ago at={event.at} />} tone={event.tone}>
            {event.body && <p className="incident-note">{event.body}</p>}
          </Timeline.Item>
        ))}
      </Timeline>
      {operator && (
        <form className="note-form" onSubmit={(event) => {
          event.preventDefault();
          if (note.trim()) void add();
        }}>
          <Field label={t("Add a note")}>
            <Textarea value={note} limit={2000} minRows={2} maxRows={8} onChange={(event) => setNote(event.currentTarget.value)} />
          </Field>
          <Button type="submit" size="sm" variant="secondary" loading={busy === "note"} disabled={!note.trim()}>{t("Add note")}</Button>
        </form>
      )}
    </section>
  );
}

export default function IncidentDetail({ id }: { id: string }) {
  const loaded = useRequest<Detail>("./api/incidents/" + encodeURIComponent(id), { poll: () => 30_000 });
  const silences = useRequest<AlertSilence[]>("./api/silences");
  const catalog = useRequest<MetricCatalog>("./api/metrics/catalog").data?.series;
  const user = useUser();
  const operator = can("operator");
  const admin = isSample() || hasRole(user, "admin");
  const incident = loaded.data;
  if (loaded.error) return <LoadError error={loaded.error} retry={loaded.reload} lead={t("This incident is unavailable.")} />;
  if (!incident) return null;
  const changed = () => {
    loaded.reload();
    silences.reload();
  };
  const silenced = silencedUntil(incident, silences.data);
  const open = incident.status === "open";
  // Severity and state are the badges above.
  const rows: [ReactNode, ReactNode][] = [
    [t("Affects"), incident.scope ? <a href={scopeHref(incident)}>{scopeName(incident.scope)}</a> : t("Whole manager")],
    [t("Opened"), date(incident.opened_at)],
    [t("Last occurred"), <Ago at={incident.last_seen_at} />],
    [t("Duration"), duration(seconds(incident.opened_at, incident.resolved_at))],
    [t("Occurrences"), incident.flapping ? t("{n}, flapping", { n: incident.occurrences }) : String(incident.occurrences)],
    [t("Acknowledged"), incident.acked_at ? t("By @{login}, {time}", { login: incident.acked_login ?? "?", time: date(incident.acked_at) }) : ackLabel(false)],
  ];
  if (silenced && open) rows.push([t("Silenced until"), date(silenced)]);
  if (incident.detail.reason) rows.push([t("Reason"), serverText(incident.detail.reason)]);
  if (incident.detail.job_id) rows.push([t("Job"), <a href={"#/jobs/" + incident.detail.job_id}>{"#" + incident.detail.job_id}</a>]);
  return (
    <>
      <section className="block" aria-labelledby="incident-title">
        <h2 id="incident-title">{incidentTitle(incident)}</h2>
        <p className="incident-badges">
          <Severity incident={incident} />
          <Badge tone={open ? "warning" : "success"} dot>{open ? t("Ongoing") : t("Resolved")}</Badge>
          {open && <Badge tone={incident.acked_at ? "neutral" : "warning"}>{ackLabel(!!incident.acked_at)}</Badge>}
          {open && silenced && <Badge tone="neutral">{t("Silenced until {time}", { time: date(silenced) })}</Badge>}
        </p>
        {operator && <Actions incident={incident} changed={changed} />}
        <KeyValue rows={rows} />
      </section>
      {catalog && <RelatedCharts incident={incident} catalog={catalog} />}
      <Affected incident={incident} />
      {admin && <Deliveries incident={incident} />}
      <History incident={incident} operator={operator} changed={changed} />
    </>
  );
}
