// Elastic limits (design §4.6, panel-v3.md §5.3), moved from the hosts screen to the worker pools screen: the mode, the
// surplus each host can lend and the loop's recent decisions. The pool cards show the decisions on their own hosts.
import { Badge, DataTable, EmptyState, Skeleton, type Column } from "@yakihyuk0728/stratum-ui";
import { KeyValue, LoadError, StatusBadge } from "../../components";
import { cpus, duration, mib, number, timeOfDay } from "../../format";
import { fill, serverText, t } from "../../i18n";
import { useRequest } from "../../request";
import type { ElasticReport } from "../../types";

const round2 = (n: number) => Math.round(n * 100) / 100;

const modes: Record<string, string> = { off: "Off", observe: "Observe only", apply: "Apply" };

/** GET /api/elastic at the report's own interval, at least 5s; 15s without one (off); a minute after an error. */
export const useElastic = () => useRequest<ElasticReport>("./api/elastic", {
  poll: (data, error) => (error ? 60000 : data?.interval_seconds ? Math.max(5000, data.interval_seconds * 1000) : 15000),
});

type Decision = NonNullable<ElasticReport["decisions"]>[number];
const amount = (resource: string, value: number) => (resource === "memory" ? mib(value) : cpus(value));

/** The decision table's columns; the pool cards leave out the reason. */
export const decisionColumns = (brief = false): Column<Decision>[] => [
  { key: "at", header: t("Time"), align: "end", width: 130, cell: (d) => timeOfDay(d.at) },
  { key: "runner", header: t("Runner"), width: "minmax(180px, 1.5fr)", cell: (d) => <><span className="font-mono">{d.runner}</span><span className="block-sub">{d.host}</span></> },
  { key: "resource", header: t("Resource"), width: 100, cell: (d) => t(d.resource === "memory" ? "Memory" : "CPU") },
  { key: "change", header: t("Change"), align: "end", width: "minmax(170px, 1fr)", cell: (d) => t("{from} → {to}", { from: amount(d.resource, d.from), to: amount(d.resource, d.to) }) },
  ...(brief ? [] : [{ key: "reason", header: t("Reason"), width: "minmax(240px, 3fr)", cell: (d: Decision) => (
    <>{d.reason ? serverText(d.reason) : "—"}{d.forced && <span className="block-sub">{t("Reclaimed at once to keep host guarantees.")}</span>}</>
  ) }]),
  { key: "applied", header: t("Applied"), cell: (d) => d.error
    ? <><StatusBadge status="FAILED" /><span className="block-sub">{serverText(d.error)}</span></>
    : d.applied ? <StatusBadge status="DONE" label={t("Applied")} /> : <Badge>{t("Observed only")}</Badge> },
];

/** The elastic limits loop (elastic-limits.md): its mode, the surplus per host and every recent decision. */
export function Elastic({ report }: { report: ReturnType<typeof useElastic> }) {
  const data = report.data;
  const mode = data && modes[data.mode] ? data.mode : "off";
  return (
    <section className="block-flat" aria-labelledby="elastic-title">
      <h2 id="elastic-title">{t("Elastic limits")}</h2>
      <p className="summary-line">{t("Runners may borrow CPU and memory that no other runner was promised.")}</p>
      {report.error && <LoadError error={report.error} retry={report.reload} />}
      {!data ? !report.error && <Skeleton /> : mode === "off" ? (
        <EmptyState title={t("Off")} description={fill("Elastic limits are off. Set {variable} on the manager to see what Runquill would lend, then {apply} to change runner limits.",
          { variable: <code>RUNQUILL_ELASTIC=observe</code>, apply: <code>apply</code> })} />
      ) : (
        <>
          <KeyValue label={t("Elastic limits")} rows={[
            [t("Mode"), <>{<Badge tone={mode === "apply" ? "success" : "neutral"} dot>{t(modes[mode])}</Badge>}
              {mode === "observe" && <span className="block-sub">{t("Decisions are recorded but runner limits are not changed.")}</span>}</>],
            [t("Check interval"), duration(data.interval_seconds)],
          ]} />
          <h3>{t("Surplus per host")}</h3>
          <DataTable className="rows-2" aria-label={t("Elastic surplus per host")} rows={data.hosts ?? []} getRowId={(host) => host.host}
            empty={<EmptyState title={t("No hosts sampled yet.")} />} columns={[
              { key: "host", header: t("Host"), sticky: true, width: 160, cell: (host) => (
                <>{host.host}{host.memory_overcommitted && <span className="block-sub"><StatusBadge status="FAILED" label={t("Memory overcommitted")} /></span>}</>
              ) },
              { key: "cpus", header: t("Host CPUs"), align: "end", cell: (host) => number(host.cpus) },
              { key: "surplus", header: t("Surplus CPUs"), align: "end", cell: (host) => number(round2(host.surplus_cpus)) },
              { key: "lent", header: t("Lent CPUs"), align: "end", cell: (host) => number(round2(host.lent_cpus)) },
              { key: "memory", header: t("Host memory"), align: "end", cell: (host) => mib(host.memory_mib) },
              { key: "surplusMemory", header: t("Surplus memory"), align: "end", cell: (host) => mib(host.surplus_memory_mib) },
              { key: "extra", header: t("Extra memory"), align: "end", cell: (host) => mib(host.extra_memory_mib) },
              { key: "held", header: t("Held slots"), align: "end", cell: (host) => number(host.held_slots) },
            ]} />
          <h3>{t("Recent decisions")}</h3>
          <DataTable className="rows-2" aria-label={t("Recent elastic decisions")} rows={data.decisions ?? []} getRowId={(d) => d.at + d.host + d.runner + d.resource}
            empty={<EmptyState title={t("No decisions yet.")} />} columns={decisionColumns()} />
        </>
      )}
    </section>
  );
}
