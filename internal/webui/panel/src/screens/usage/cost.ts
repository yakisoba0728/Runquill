// Usage cost (usage_cost.go): money in the rates' currency, and the rates form's model, apart from the screen so the
// rules are tested. The server checks the same rules and answers with the same sentences.
import { language, t } from "../../i18n";
import type { UsageCost } from "../../types";

const formats = new Map<string, Intl.NumberFormat>();

/** Intl options for an amount in currency: its own minor unit (2 for USD, 0 for KRW). */
export const moneyFormat = (currency: string): Intl.NumberFormatOptions => ({ style: "currency", currency });

/** An amount in the page language, such as $12.30 or ₩1,235; "—" when unknown. */
export function money(value: number | undefined, currency: string) {
  if (typeof value !== "number" || !Number.isFinite(value)) return "—";
  const key = language + " " + currency;
  let format = formats.get(key);
  if (!format) {
    try {
      format = new Intl.NumberFormat(language, moneyFormat(currency));
    } catch {
      // A code this browser cannot format still reads as a number and the code.
      return value.toLocaleString(language, { maximumFractionDigits: 2 }) + " " + currency;
    }
    formats.set(key, format);
  }
  // -0 would read "-$0.00".
  return format.format(value === 0 ? 0 : value);
}

/** A rate, which can be smaller than the currency's minor unit ($0.008 a minute): up to four decimals. */
export function rateText(value: number | undefined, currency: string) {
  if (typeof value !== "number" || !Number.isFinite(value)) return "—";
  try {
    return new Intl.NumberFormat(language, { ...moneyFormat(currency), maximumFractionDigits: 4 }).format(value);
  } catch {
    return money(value, currency);
  }
}

/** A cost cell, read as at least the amount when part of the runner time had no rate (it is left out of the amount). */
export function costText(value: number | undefined, partial: boolean | undefined, currency: string) {
  if (typeof value !== "number") return "—";
  return partial ? t("At least {amount}", { amount: money(value, currency) }) : money(value, currency);
}

/** Which kinds of rate are set, so the screen shows only the columns it can fill (usage_cost.go prices). */
export function priced(rates: UsageCost | undefined) {
  const pools = Object.values(rates?.pools ?? {});
  return {
    own: rates?.runner_hour !== undefined || pools.some((pool) => pool.runner_hour !== undefined),
    github: rates?.github_minute !== undefined || pools.some((pool) => pool.github_minute !== undefined),
  };
}

export interface PoolRateRow {
  key: string;
  name: string;
  runnerHour: string;
  githubMinute: string;
}

/** The form's text fields; an empty rate or budget is unset. */
export interface CostDraft {
  currency: string;
  runnerHour: string;
  githubMinute: string;
  pools: PoolRateRow[];
  /** Runner cost per UTC day and month that opens a cost_budget incident once passed. */
  dailyBudget: string;
  monthlyBudget: string;
}

const text = (value: number | undefined) => (value === undefined ? "" : String(value));

export function costDraft(rates: UsageCost | undefined): CostDraft {
  return {
    currency: rates?.currency ?? "",
    runnerHour: text(rates?.runner_hour),
    githubMinute: text(rates?.github_minute),
    pools: Object.entries(rates?.pools ?? {}).sort(([a], [b]) => a.localeCompare(b)).map(([name, pool], i) => ({
      key: "r" + i, name, runnerHour: text(pool.runner_hour), githubMinute: text(pool.github_minute),
    })),
    dailyBudget: text(rates?.daily_budget),
    monthlyBudget: text(rates?.monthly_budget),
  };
}

export const maxRate = 1000000;
export const maxBudget = 1e12;
const budgetProblem = "Enter budgets above 0, with a runner-hour rate to price runner time against them.";
export const maxPoolRates = 64;
const poolName = /^[a-z0-9][a-z0-9-]{0,31}$/;

function rate(value: string) {
  const trimmed = value.trim();
  if (!trimmed) return undefined;
  const number = Number(trimmed);
  if (!Number.isFinite(number) || number < 0 || number > maxRate) throw new Error(t("Enter cost rates from 0 to 1000000."));
  return number;
}

function budget(value: string) {
  const trimmed = value.trim();
  if (!trimmed) return undefined;
  const number = Number(trimmed);
  if (!Number.isFinite(number) || number <= 0 || number > maxBudget) throw new Error(t(budgetProblem));
  return number;
}

/**
 * The PUT /api/usage/cost body; null when no rate is set, which turns costs off. Throws an Error with a translated
 * message for a problem it can see.
 */
export function costBody(draft: CostDraft): UsageCost | null {
  const body: UsageCost = { currency: draft.currency.trim().toUpperCase() };
  const runnerHour = rate(draft.runnerHour);
  const githubMinute = rate(draft.githubMinute);
  if (runnerHour !== undefined) body.runner_hour = runnerHour;
  if (githubMinute !== undefined) body.github_minute = githubMinute;
  const names = new Set<string>();
  for (const row of draft.pools) {
    const name = row.name.trim();
    const pool = { runner_hour: rate(row.runnerHour), github_minute: rate(row.githubMinute) };
    if (!name && pool.runner_hour === undefined && pool.github_minute === undefined) continue;
    if (!poolName.test(name)) throw new Error(t("Enter cost rates for at most 64 worker pools, named with lowercase letters, digits and hyphens."));
    if (names.has(name)) throw new Error(t("Use a different name for each worker pool."));
    names.add(name);
    if (pool.runner_hour === undefined && pool.github_minute === undefined) continue;
    body.pools = { ...body.pools, [name]: JSON.parse(JSON.stringify(pool)) };
  }
  if (names.size > maxPoolRates) throw new Error(t("Enter cost rates for at most 64 worker pools, named with lowercase letters, digits and hyphens."));
  const dailyBudget = budget(draft.dailyBudget);
  const monthlyBudget = budget(draft.monthlyBudget);
  if (dailyBudget !== undefined) body.daily_budget = dailyBudget;
  if (monthlyBudget !== undefined) body.monthly_budget = monthlyBudget;
  const { own, github } = priced(body);
  // Budgets price runner time, so they need a runner-hour rate (usage_cost.go normalize).
  if (!own && (dailyBudget !== undefined || monthlyBudget !== undefined)) throw new Error(t(budgetProblem));
  if (!own && !github) return null;
  if (!/^[A-Z]{3}$/.test(body.currency)) throw new Error(t("Enter a three-letter currency code, such as USD or KRW."));
  return body;
}
