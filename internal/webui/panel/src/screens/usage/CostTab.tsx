// The usage screen's cost tab (panel-v3.md §5.7): the rates in force, and this UTC day's and month's runner cost against
// the budgets the cost_budget alert watches, from GET /api/usage over the month so far (the sums the alert checks,
// alerts.go cost). Admins set rates and budgets in the cost rates dialog, also reachable from the usage tab.
import { Button, EmptyState, Skeleton } from "@yakihyuk0728/stratum-ui";
import { useState, type ReactNode } from "react";
import { KeyValue, LoadError, StatusBadge } from "../../components";
import { Meter } from "../../components/metrics";
import { poolName } from "../../fleet";
import { utcDay } from "../../format";
import { t } from "../../i18n";
import { useRequest } from "../../request";
import { can } from "../../session";
import type { UsageCost, UsageReport } from "../../types";
import { costText, money, rateText } from "./cost";
import { CostRates } from "./CostRates";

function Budget({ cost, partial, budget, currency, label }: { cost?: number; partial?: boolean; budget?: number; currency: string; label: string }) {
  const spent = costText(cost, partial, currency);
  if (budget === undefined) return <>{spent}<span className="block-sub">{t("No budget")}</span></>;
  const over = (cost ?? 0) > budget;
  return (
    <>
      {t("{cost} of {budget}", { cost: spent, budget: money(budget, currency) })}
      <Meter value={cost ?? 0} max={budget} label={label} valueText={t("{cost} of {budget}", { cost: spent, budget: money(budget, currency) })} />
      {over && <span className="block-sub"><StatusBadge status="FAILED" label={t("Over budget")} /></span>}
    </>
  );
}

function rateRows(rates: UsageCost): [ReactNode, ReactNode][] {
  const rows: [ReactNode, ReactNode][] = [
    [t("Currency"), <span className="font-mono">{rates.currency}</span>],
    [t("Runner cost per hour"), rateText(rates.runner_hour, rates.currency)],
    [t("GitHub-hosted price per minute"), rateText(rates.github_minute, rates.currency)],
  ];
  for (const [name, pool] of Object.entries(rates.pools ?? {}).sort(([a], [b]) => a.localeCompare(b))) {
    rows.push([t("Rates of {pool}", { pool: poolName(name) }), <>
      {t("{rate} per runner-hour", { rate: rateText(pool.runner_hour ?? rates.runner_hour, rates.currency) })}
      <span className="block-sub">{t("{rate} per GitHub-hosted minute", { rate: rateText(pool.github_minute ?? rates.github_minute, rates.currency) })}</span>
    </>]);
  }
  return rows;
}

export function CostTab() {
  const today = utcDay(0);
  const month = today.slice(0, 8) + "01";
  const loaded = useRequest<UsageReport>("./api/usage?" + new URLSearchParams({ from: month, to: today, group: "day" }));
  const data = loaded.data;
  const rates = data?.cost_rates;
  const admin = can("admin");
  const [editing, setEditing] = useState(false);
  const edit = admin && data && (
    <Button variant="secondary" size="sm" onClick={() => setEditing(true)}>{t(rates ? "Edit cost rates" : "Set cost rates")}</Button>
  );
  let body: ReactNode;
  if (loaded.error) body = <LoadError error={loaded.error} retry={loaded.reload} />;
  else if (!data) body = <Skeleton />;
  else if (!rates) {
    body = <EmptyState title={t("Costs are off.")} actions={edit}
      description={t("Set rates to see what runner time costs, compare it with GitHub-hosted runners and get an incident when a budget is passed.")} />;
  } else {
    const day = data.series.find((row) => row.key === today);
    body = (
      <>
        <section className="block-flat" aria-labelledby="cost-budgets">
          <div className="block-head">
            <h2 id="cost-budgets">{t("Budgets")}</h2>
            <span className="text-sm text-text-hint">{t("UTC day and month so far")}</span>
            {edit && <span className="block-action">{edit}</span>}
          </div>
          <KeyValue label={t("Budgets")} rows={[
            [t("Today"), <Budget cost={day?.cost} partial={day?.cost_partial} budget={rates.daily_budget} currency={rates.currency} label={t("Runner cost today against the daily budget")} />],
            [t("This month"), <Budget cost={data.totals.cost} partial={data.totals.cost_partial} budget={rates.monthly_budget} currency={rates.currency}
              label={t("Runner cost this month against the monthly budget")} />],
          ]} />
          <p className="summary-line">{t("Passing a budget opens a cost budget incident once per UTC day or month, sent to the notification channels.")}</p>
        </section>
        <section className="block-flat" aria-labelledby="cost-rates">
          <h2 id="cost-rates">{t("Cost rates")}</h2>
          <KeyValue label={t("Cost rates")} rows={rateRows(rates)} />
        </section>
      </>
    );
  }
  return (
    <>
      {body}
      {admin && <CostRates open={editing} onOpenChange={setEditing} rates={rates} onSaved={loaded.reload} />}
    </>
  );
}
