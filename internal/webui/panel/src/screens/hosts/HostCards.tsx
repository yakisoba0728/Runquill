// The hosts tab's cards (panel-v3.md §5.3): each host's state and slot meter, reserved CPU and memory, running runners,
// slot use over the last 24 hours, the runner image state and whether assignments are paused. A card's name opens the
// host's detail; operators get the same actions menu as the table rows.
import { Badge, Card, Skeleton, Sparkline } from "@yakihyuk0728/stratum-ui";
import { useMemo, type ReactNode } from "react";
import { Ago, SeriesError, StatusBadge } from "../../components";
import { Meter } from "../../components/metrics";
import { availableSlots, poolName, runnerRows, workerState } from "../../fleet";
import { bytes, cpus, number } from "../../format";
import { serverText, t } from "../../i18n";
import { useLive } from "../../live";
import { useRequest } from "../../request";
import { useSeries, values, type SeriesQuery } from "../../series";
import type { Host, ResourceReport } from "../../types";
import type { ResourceEntry } from "./Hosts";

// Slot use per host over a fixed day, whatever the global range: each card's host, 20 hosts a request.
const lastDay = { from: "now-24h", to: "now" };

const imageTones: Record<string, { label: string; tone: "success" | "accent" | "danger" }> = {
  ready: { label: "Image ready", tone: "success" }, pulling: { label: "Pulling image", tone: "accent" },
  missing: { label: "Image missing", tone: "danger" }, failed: { label: "Image pull failed", tone: "danger" },
};

/** Reserved CPU or memory over the host's capacity, or why it is not known. */
function Reservation({ entry, kind, host }: { entry?: ResourceEntry; kind: "cpu" | "memory"; host: string }) {
  const total = kind === "cpu" ? entry?.cpus : entry?.memory_bytes;
  const used = kind === "cpu" ? entry?.reserved?.cpus : entry?.reserved?.memory_bytes;
  if (!entry || entry.unavailable || !total || used === undefined) return <span className="text-text-hint">{t("Not available")}</span>;
  const text = kind === "cpu" ? (n: number) => cpus(Math.round(n * 100) / 100) : bytes;
  const label = t(kind === "cpu" ? "Reserved CPU on {host}" : "Reserved memory on {host}", { host });
  const value = t("{used} / {total}", { used: text(used), total: text(total) });
  return <><Meter value={Math.min(total, used)} max={total} label={label} valueText={value} /><span className="meter-text">{value}</span></>;
}

function HostCard({ host, entry, running, trend, href, menu, current }: {
  host: Host; entry?: ResourceEntry; running: number; trend?: (number | null)[]; href: string; menu?: ReactNode; current: boolean;
}) {
  const state = workerState(host);
  const used = host.occupied_slots + host.reserved_slots;
  const image = imageTones[host.image_status ?? ""];
  return (
    <Card interactive className="host-card" data-state={state} aria-current={current || undefined}>
      <Card.Header>
        <Card.Title level={3}><a className="card-link font-mono" href={href}>{host.name}</a></Card.Title>
        <Card.Description>{poolName(host.pool)}</Card.Description>
        <StatusBadge status={state} />
        {menu}
      </Card.Header>
      <Card.Body className="host-card-body">
        {host.error && <p className="host-card-error text-sm" title={serverText(host.error)}>{serverText(host.error)}</p>}
        {state === "OFFLINE" && host.last_seen && !host.error && <p className="text-sm text-text-hint">{t("Last seen")} <Ago at={host.last_seen} /></p>}
        <dl className="host-card-meters">
          <div>
            <dt>{t("Slots")}</dt>
            <dd><Meter value={Math.min(host.slot_limit, used)} max={host.slot_limit} label={t("{host} capacity", { host: host.name })}
              valueText={t("{used} of {limit}", { used: number(used), limit: number(host.slot_limit) })} />
            <span className="meter-text">{t("{used} / {total}", { used: number(used), total: number(host.slot_limit) })}</span></dd>
          </div>
          <div><dt>{t("Reserved CPU")}</dt><dd><Reservation entry={entry} kind="cpu" host={host.name} /></dd></div>
          <div><dt>{t("Reserved memory")}</dt><dd><Reservation entry={entry} kind="memory" host={host.name} /></dd></div>
        </dl>
        <div className="host-card-trend">
          <span className="text-xs text-text-hint">{t("Slots used, last 24 hours")}</span>
          {trend?.some((value) => value !== null)
            ? <Sparkline data={trend} variant="area" height={28} domain={[0, Math.max(1, host.slot_limit)]} zero
              label={t("Slots used on {host} over the last 24 hours", { host: host.name })} formatValue={(value) => number(Math.round(value * 10) / 10)} />
            : <span className="host-card-trend-empty text-xs text-text-hint">{t("No data recorded yet.")}</span>}
        </div>
      </Card.Body>
      <Card.Footer className="host-card-footer">
        <span>{t("{n} running", { n: number(running) })}</span>
        <span>{t("{n} free", { n: number(availableSlots(host)) })}</span>
        {image && <Badge tone={image.tone}>{t(image.label)}</Badge>}
        {host.cordoned && <Badge tone="warning" dot>{t("Assignments paused")}</Badge>}
        {(host.warm_target || host.warm) ? <span>{t("{n} of {target} warm runners idle", { n: host.warm ?? 0, target: host.warm_target ?? 0 })}</span> : null}
      </Card.Footer>
    </Card>
  );
}

export function HostCards({ hosts, loading, empty, href, menu, current }: {
  hosts: Host[]; loading: boolean; empty: ReactNode; href: (host: string) => string; menu?: (host: Host) => ReactNode; current: string | null;
}) {
  const snapshot = useLive((s) => s.snapshot);
  const running = useMemo(() => {
    const counts = new Map<string, number>();
    for (const runner of runnerRows(snapshot)) {
      if (runner.host && runner.runtime_state === "running") counts.set(runner.host, (counts.get(runner.host) ?? 0) + 1);
    }
    return counts;
  }, [snapshot]);
  const resources = useRequest<ResourceReport>("./api/hosts/resources", { poll: (_, error) => (error ? 60000 : 30000), keep: true });
  const entries = useMemo(() => new Map((resources.data?.hosts ?? []).map((entry) => [entry.host, entry])), [resources.data]);
  const names = hosts.map((host) => host.name).join("\n");
  const sparkQueries = useMemo(() => (names ? names.split("\n") : []).map((name): SeriesQuery => ({ series: "slots.used", scope: "host:" + name, agg: "max", share: true })), [names]);
  const series = useSeries(sparkQueries, undefined, lastDay);
  const trends = useMemo(() => new Map(sparkQueries.map((query) => [query.scope!.slice("host:".length), values(series.get(query)?.[0])])), [series, sparkQueries]);
  if (loading) return <Skeleton variant="rect" className="host-cards-skeleton" />;
  if (!hosts.length) return <>{empty}</>;
  return (
    <>
      <SeriesError error={series.error} />
      <ul className="host-cards" aria-label={t("Hosts")}>
        {hosts.map((host) => (
          <li key={host.name}>
            <HostCard host={host} entry={entries.get(host.name)} running={running.get(host.name) ?? 0} trend={trends.get(host.name)}
              href={href(host.name)} menu={menu?.(host)} current={current === host.name} />
          </li>
        ))}
      </ul>
    </>
  );
}
