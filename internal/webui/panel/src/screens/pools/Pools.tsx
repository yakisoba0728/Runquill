// Worker pools (panel-v3.md §5.3): a card per pool with its capacity, idle warm runners against the target, the week of
// its warm schedule with the current moment (Stratum Gantt, warm.ts), the scheduler wait p95 over the global time range
// and the elastic limit decisions on its hosts. The elastic limits loop as a whole, once a hosts tab, is below the
// cards. Pools come from the hosts in the snapshot and the pools it lists as configured (fleet.pools).
import { Card, DataTable, EmptyState, Gantt, Sparkline, type GanttRange } from "@yakihyuk0728/stratum-ui";
import { useEffect, useMemo, useRef, useState } from "react";
import { Page, SeriesError } from "../../components";
import { useGanttDayLabels } from "../../components/gantt";
import { Meter } from "../../components/metrics";
import { poolName, pools, type PoolRow } from "../../fleet";
import { duration, number } from "../../format";
import { t } from "../../i18n";
import { useLive } from "../../live";
import type { Route } from "../../router";
import { useSeries, values, type SeriesData, type SeriesQuery } from "../../series";
import type { ElasticReport, Host, StatusPool } from "../../types";
import { decisionColumns, Elastic, useElastic } from "./Elastic";
import { instantToWall, wallWeek, warmItems } from "./warm";

const noHosts: Host[] = [];
const waitQueries: SeriesQuery[] = [{ series: "latency.scheduler_wait", scope: "pool:*", agg: "p95" }];
/** Decisions a pool card lists; the table below has all of them. */
const cardDecisions = 3;

const warmLabel = (warm: number) => t("{n} warm", { n: number(warm) });
const warmText = (warm: number) => (warm ? t("{n} warm runners per host", { n: number(warm) }) : t("No warm runners"));

/** Now on the zone's wall clock, given as if it were UTC, to the minute. */
function useWallNow(zone: string) {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const timer = setInterval(() => setNow(Date.now()), 60_000);
    return () => clearInterval(timer);
  }, []);
  return Math.floor(instantToWall(now, zone) / 60_000) * 60_000;
}

/**
 * The pool's week of windows on its own clock: the Gantt reads wall-clock times in warm_timezone as UTC (`utc`), so its
 * week, days and hours are the pool's whatever the browser's time zone, and a DST change moves no bar.
 */
function WarmSchedule({ pool }: { pool: StatusPool }) {
  const zone = pool.warm_timezone || "UTC";
  const now = useWallNow(zone);
  const [range, setRange] = useState<GanttRange>(() => wallWeek(now));
  const items = useMemo(() => warmItems(pool, { start: range.start.getTime(), end: range.end.getTime() }, warmLabel, warmText, "wall"), [pool, range]);
  const schedule = useRef<HTMLDivElement>(null);
  useGanttDayLabels(schedule);
  return (
    <div ref={schedule} className="pool-schedule">
      <Gantt rows={[{ key: pool.name, label: poolName(pool.name) }]} items={items} range={range} onRangeChange={setRange} laneHeight={28}
        utc now={now} weekStartsOn={0} rowHeader={t("Pool")} label={t("Warm schedule of {pool}", { pool: poolName(pool.name) })} />
      <p className="text-xs text-text-hint">{t("Days and windows in {zone}. Outside the windows, {n} warm runners per host.", { zone, n: number(pool.warm ?? 0) })}</p>
    </div>
  );
}

function PoolCard({ row, settings, wait, elastic, hosts }: {
  row: PoolRow; settings?: StatusPool; wait?: SeriesData; elastic?: ElasticReport; hosts: Set<string>;
}) {
  const used = row.occupied + row.reserved;
  const points = values(wait);
  const latest = [...points].reverse().find((value) => value !== null);
  const decisions = (elastic?.decisions ?? []).filter((decision) => hosts.has(decision.host)).slice(0, cardDecisions);
  const elasticOn = !!elastic && elastic.mode !== "off";
  return (
    <Card className="pool-card">
      <Card.Header>
        <Card.Title level={2}>{poolName(row.name)}</Card.Title>
        <Card.Description>{t("{ready} of {total} hosts ready", { ready: number(row.ready), total: number(row.hosts) })}</Card.Description>
      </Card.Header>
      <Card.Body className="pool-card-body">
        <dl className="pool-figures">
          <div>
            <dt>{t("Capacity")}</dt>
            <dd>{t("{used} of {limit} slots", { used: number(used), limit: number(row.limit) })}
              <Meter value={Math.min(row.limit, used)} max={row.limit} label={t("{host} capacity", { host: poolName(row.name) })} />
              <span className="block-sub">{t("{n} free", { n: number(row.free) })}</span></dd>
          </div>
          <div>
            <dt>{t("Warm runners")}</dt>
            <dd>{row.warmTarget || row.warmScheduled || row.warm
              ? <>{t("{n} idle", { n: number(row.warm) })}<span className="block-sub">
                {t(row.warmScheduled ? "{n} per host by schedule" : "{n} per host", { n: number(row.warmTarget) })}</span></>
              : <span className="text-text-hint">{t("Off")}</span>}</dd>
          </div>
          <div>
            <dt>{t("Scheduler wait p95")}</dt>
            <dd>{latest == null ? <span className="text-text-hint">{t("No data recorded for this range yet.")}</span> : duration(Math.round(latest))}
              {points.some((value) => value !== null) && (
                <Sparkline data={points} variant="area" height={28} unit="s" label={t("Scheduler wait p95 of {pool}", { pool: poolName(row.name) })} />
              )}</dd>
          </div>
        </dl>
        {settings?.warm_schedule?.length ? <WarmSchedule pool={settings} /> : (
          <p className="text-sm text-text-hint">{settings?.warm
            ? t("No warm schedule: {n} warm runners per host all week.", { n: number(settings.warm) })
            : t("No warm schedule.")}</p>
        )}
        {elasticOn && (
          <div>
            <h3 className="pool-subhead">{t("Recent elastic decisions")}</h3>
            {decisions.length ? (
              <DataTable className="rows-2" aria-label={t("Elastic decisions in {pool}", { pool: poolName(row.name) })} rows={decisions}
                getRowId={(d) => d.at + d.host + d.runner + d.resource} columns={decisionColumns(true)} />
            ) : <p className="text-sm text-text-hint">{t("No elastic decisions on this pool's hosts.")}</p>}
          </div>
        )}
      </Card.Body>
    </Card>
  );
}

export default function Pools(_: { route: Route }) {
  const fleet = useLive((s) => s.snapshot?.fleet);
  const hosts = fleet?.hosts ?? noHosts;
  const configured = fleet?.pools;
  const rows = useMemo(() => {
    const list = pools(hosts);
    const known = new Set(list.map((row) => row.name));
    // A configured pool without hosts still has a card, so its schedule shows.
    for (const pool of configured ?? []) {
      if (!known.has(pool.name)) list.push({ name: pool.name, hosts: 0, ready: 0, occupied: 0, reserved: 0, free: 0, limit: 0, warm: 0, warmTarget: 0, warmScheduled: false });
    }
    return list.sort((a, b) => a.name.localeCompare(b.name));
  }, [hosts, configured]);
  const settings = useMemo(() => new Map((configured ?? []).map((pool) => [pool.name, pool])), [configured]);
  const members = useMemo(() => {
    const map = new Map<string, Set<string>>();
    for (const host of hosts) {
      const name = host.pool || "default";
      map.set(name, (map.get(name) ?? new Set()).add(host.name));
    }
    return map;
  }, [hosts]);
  const series = useSeries(waitQueries);
  const waits = useMemo(() => new Map((series.get(waitQueries[0]) ?? []).map((data) => [data.scope.replace(/^pool:/, ""), data])), [series]);
  const elastic = useElastic();
  return (
    <Page title={t("Worker pools")} description={t("Host capacity before the fleet slot limit applies.")}>
      <SeriesError error={series.error} />
      {!fleet ? <EmptyState title={t("Loading…")} /> : rows.length ? (
        <ul className="pool-cards" aria-label={t("Worker pools")}>
          {rows.map((row) => (
            <li key={row.name}>
              <PoolCard row={row} settings={settings.get(row.name)} wait={waits.get(row.name)} elastic={elastic.data} hosts={members.get(row.name) ?? new Set()} />
            </li>
          ))}
        </ul>
      ) : <EmptyState title={t("No host observations yet.")} />}
      <Elastic report={elastic} />
    </Page>
  );
}
