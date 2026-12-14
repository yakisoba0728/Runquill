// The delivery log (panel-v3.md §5.6), administrators only: GET /api/notify/deliveries, newest first, 50 a page, by
// channel and result (?channel=&status= in the address). Each row: when, channel, event, result, attempts, the
// receiver's answer, error and time taken. Kept 30 days by the manager.
import { Badge, Button, DataTable, EmptyState, Select, type Column } from "@yakihyuk0728/stratum-ui";
import { useEffect, useMemo, useState } from "react";
import { errorText, request, type ApiError } from "../../api";
import { Ago, Clip, LoadError, Notice } from "../../components";
import { millis } from "../../format";
import { serverText, t } from "../../i18n";
import { phoneColumns, useNarrow } from "../../narrow";
import { useRequest } from "../../request";
import { setParams, type Route } from "../../router";
import { can } from "../../session";
import { kindLabel, type NotifyChannel } from "./channels";

/** GET /api/notify/deliveries rows (NotifyDelivery). */
export interface NotifyDelivery {
  id: number;
  delivery: string;
  channel: number;
  event: string;
  kind: string;
  severity: string;
  incident?: number;
  status: "pending" | "sending" | "sent" | "failed" | "dropped";
  attempts: number;
  response_code?: number;
  duration_ms?: number;
  error?: string;
  created_at: string;
  updated_at: string;
  next_attempt_at?: string;
}

interface Page { deliveries: NotifyDelivery[]; next?: number }

const pageSize = 50;
const statuses = ["sent", "failed", "pending", "sending", "dropped"] as const;
/** English i18n keys. */
const statusLabels: Record<NotifyDelivery["status"], string> = { sent: "Sent", failed: "Failed", pending: "Waiting", sending: "Sending", dropped: "Dropped" };
const statusTone: Record<NotifyDelivery["status"], "success" | "danger" | "neutral" | "warning"> = {
  sent: "success", failed: "danger", pending: "neutral", sending: "neutral", dropped: "warning",
};

export default function Deliveries({ route }: { route: Route }) {
  const admin = can("admin");
  const channel = route.params.get("channel") ?? "";
  const status = (statuses as readonly string[]).includes(route.params.get("status") ?? "") ? route.params.get("status")! : "";
  const query = new URLSearchParams({ limit: String(pageSize) });
  if (/^\d+$/.test(channel)) query.set("channel", channel);
  if (status) query.set("status", status);
  const first = useRequest<Page>(admin ? "./api/notify/deliveries?" + query : null, { poll: () => 30_000 });
  const channels = useRequest<NotifyChannel[]>(admin ? "./api/notify/channels" : null);
  const [older, setOlder] = useState<{ rows: NotifyDelivery[]; next?: number; loading: boolean; error: string }>({ rows: [], loading: false, error: "" });
  useEffect(() => setOlder({ rows: [], next: first.data?.next, loading: false, error: "" }), [first.data]);
  const narrow = useNarrow();

  const loadOlder = async () => {
    if (!older.next || older.loading) return;
    const next = new URLSearchParams(query);
    next.set("before", String(older.next));
    setOlder((current) => ({ ...current, loading: true, error: "" }));
    try {
      const page = await request<Page>("./api/notify/deliveries?" + next);
      setOlder((current) => ({ rows: [...current.rows, ...page.deliveries], next: page.next, loading: false, error: "" }));
    } catch (error) {
      if ((error as ApiError).status !== 401) setOlder((current) => ({ ...current, loading: false, error: errorText(error) }));
    }
  };

  const names = useMemo(() => new Map((channels.data ?? []).map((entry) => [entry.id, entry.name])), [channels.data]);
  const rows = useMemo(() => [...(first.data?.deliveries ?? []), ...older.rows], [first.data, older.rows]);

  if (!admin) return <Notice tone="info"><p>{t("Only administrators can see the delivery log.")}</p></Notice>;

  const columns: Column<NotifyDelivery>[] = [
    { key: "time", header: t("Time"), cell: (row) => <Ago at={row.created_at} /> },
    { key: "channel", header: t("Channel"), width: "minmax(120px, 1fr)", cell: (row) => names.get(row.channel) ?? "#" + row.channel },
    { key: "event", header: t("Event"), width: "minmax(140px, 1fr)", cell: (row) => <span className="font-mono">{row.event}</span> },
    { key: "status", header: t("Result"), width: 110, cell: (row) => <Badge tone={statusTone[row.status]} dot>{t(statusLabels[row.status] ?? row.status)}</Badge> },
    { key: "attempts", header: t("Attempts"), align: "end", cell: (row) => String(row.attempts) },
    { key: "code", header: t("Response"), align: "end", cell: (row) => (row.response_code ? String(row.response_code) : "—") },
    { key: "duration", header: t("Took"), align: "end", cell: (row) => millis(row.duration_ms) },
    { key: "error", header: t("Error"), width: "minmax(160px, 2fr)", cell: (row) => (row.error ? <Clip text={serverText(row.error)} /> : "—") },
  ];

  return (
    <section className="block" aria-labelledby="deliveries-title">
      <h2 id="deliveries-title">{t("Delivery log")}</h2>
      <div className="filter-bar">
        <Select size="sm" aria-label={t("Channel")} value={channel} onValueChange={(value) => setParams({ channel: value || null })}
          options={[{ value: "", label: t("All channels") }, ...(channels.data ?? []).map((entry) => ({
            value: String(entry.id), label: entry.name, description: t(kindLabel[entry.kind]),
          }))]} />
        <Select size="sm" aria-label={t("Result")} value={status} onValueChange={(value) => setParams({ status: value || null })}
          options={[{ value: "", label: t("All results") }, ...statuses.map((value) => ({ value, label: t(statusLabels[value]) }))]} />
      </div>
      {first.error ? <LoadError error={first.error} retry={first.reload} lead={t("The delivery log is unavailable.")} /> : (
        <DataTable
          aria-label={t("Delivery log")}
          columns={phoneColumns(columns, { channel: 0, status: 100 }, narrow)}
          rows={rows}
          getRowId={(row) => row.id}
          density="compact"
          loading={first.loading && !first.data}
          empty={<EmptyState title={t("No deliveries")} description={t("Messages sent to channels in the last 30 days show here.")} />}
        />
      )}
      {older.error && <LoadError error={older.error} />}
      {older.next && <Button variant="secondary" onClick={() => void loadOlder()} loading={older.loading}>{t("Load older deliveries")}</Button>}
    </section>
  );
}
