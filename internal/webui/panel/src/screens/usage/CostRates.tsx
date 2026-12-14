// "Cost rates" for admins: PUT /api/usage/cost with the currency, the default runner-hour and GitHub-hosted per-minute
// rates, per-pool overrides and the daily and monthly budgets the cost_budget alert watches. Runquill ships no prices;
// the description links GitHub's pricing page. Errors stay in the dialog, next to the form that caused them.
import { Button, Dialog, Field, Fieldset, Input } from "@yakihyuk0728/stratum-ui";
import { useEffect, useState } from "react";
import { errorText, request, type ApiError } from "../../api";
import { LoadError } from "../../components";
import { confirm } from "../../dialogs";
import { fill, t } from "../../i18n";
import type { UsageCost } from "../../types";
import { costBody, costDraft, maxBudget, maxPoolRates, type CostDraft, type PoolRateRow } from "./cost";

const pricingPage = "https://docs.github.com/en/billing/reference/actions-runner-pricing";

let added = 0;

export function CostRates({ open, onOpenChange, rates, onSaved }: {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  rates?: UsageCost;
  onSaved: () => void;
}) {
  const [draft, setDraft] = useState<CostDraft>(() => costDraft(rates));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  // Each opening starts from the rates the screen shows.
  useEffect(() => {
    if (!open) return;
    setDraft(costDraft(rates));
    setError("");
  }, [open]);

  const set = (patch: Partial<CostDraft>) => setDraft((current) => ({ ...current, ...patch }));
  const setPool = (key: string, patch: Partial<PoolRateRow>) =>
    setDraft((current) => ({ ...current, pools: current.pools.map((row) => (row.key === key ? { ...row, ...patch } : row)) }));

  const save = async (body: UsageCost | null) => {
    if (busy) return;
    setBusy(true);
    setError("");
    try {
      await request("./api/usage/cost", { method: "PUT", data: body, timeout: 10000 });
      onSaved();
      onOpenChange(false);
    } catch (failure) {
      // A 401 has already ended the session.
      if ((failure as ApiError).status !== 401) setError(errorText(failure));
    } finally {
      setBusy(false);
    }
  };

  const submit = () => {
    let body: UsageCost | null;
    try {
      body = costBody(draft);
    } catch (problem) {
      setError((problem as Error).message);
      return;
    }
    void save(body);
  };

  const turnOff = async (button: HTMLElement) => {
    if (await confirm({ title: t("Turn off usage costs?"), confirmLabel: t("Turn off costs"), danger: true, returnFocus: button })) void save(null);
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange} size="lg" dismissible={!busy}>
      <form className="cost-form" onSubmit={(event) => {
        event.preventDefault();
        submit();
      }}>
        <Dialog.Body>
          <Dialog.Title>{t("Cost rates")}</Dialog.Title>
          <Dialog.Description>
            {t("Usage multiplies runner time by these rates, for the whole range shown, including days before you set them. Leave a rate empty to leave it out.")}
          </Dialog.Description>
          <div className="cost-grid">
            <Field label={t("Currency")} description={t("A three-letter code, such as USD or KRW.")}>
              <Input data-autofocus className="font-mono cost-currency" value={draft.currency} maxLength={3} autoComplete="off" spellCheck={false}
                autoCapitalize="characters" placeholder="USD" onChange={(event) => set({ currency: event.currentTarget.value.toUpperCase() })} />
            </Field>
            <Field label={t("Runner cost per hour")} description={t("What one hour of runner time costs you, from provisioning to cleanup.")}>
              <Input type="number" inputMode="decimal" min={0} max={1000000} step="any" value={draft.runnerHour}
                onChange={(event) => set({ runnerHour: event.currentTarget.value })} />
            </Field>
            {/* One span, so the description wraps as a sentence rather than as the link's flex siblings. */}
            <Field label={t("GitHub-hosted price per minute")} description={<span>{fill("For comparison. Copy it from {link}; Runquill ships no prices.", {
              link: <a href={pricingPage} target="_blank" rel="noreferrer">{t("GitHub's runner pricing")}</a>,
            })}</span>}>
              <Input type="number" inputMode="decimal" min={0} max={1000000} step="any" value={draft.githubMinute}
                onChange={(event) => set({ githubMinute: event.currentTarget.value })} />
            </Field>
          </div>
          <Fieldset legend={t("Pool rates")} description={t("A pool rate replaces the rate above for that worker pool. The default pool is named default.")}>
            <ul className="entry-list">
              {draft.pools.map((row) => {
                const name = row.name.trim() || t("New pool");
                return (
                  <li key={row.key} className="cost-pool" data-entry={"c-" + row.key}>
                    <Field label={t("Pool name")}>
                      <Input className="font-mono" value={row.name} maxLength={32} pattern="[a-z0-9][a-z0-9\-]{0,31}" spellCheck={false} autoComplete="off"
                        onChange={(event) => setPool(row.key, { name: event.currentTarget.value })} />
                    </Field>
                    <Field label={t("Runner cost per hour")}>
                      <Input type="number" inputMode="decimal" min={0} max={1000000} step="any" value={row.runnerHour}
                        placeholder={draft.runnerHour} onChange={(event) => setPool(row.key, { runnerHour: event.currentTarget.value })} />
                    </Field>
                    <Field label={t("GitHub-hosted price per minute")}>
                      <Input type="number" inputMode="decimal" min={0} max={1000000} step="any" value={row.githubMinute}
                        placeholder={draft.githubMinute} onChange={(event) => setPool(row.key, { githubMinute: event.currentTarget.value })} />
                    </Field>
                    <Button type="button" variant="secondary" size="sm" aria-label={t("Remove the rates of {name}", { name })} onClick={() => {
                      const index = draft.pools.findIndex((entry) => entry.key === row.key);
                      const next = draft.pools[index + 1] ?? draft.pools[index - 1];
                      set({ pools: draft.pools.filter((entry) => entry.key !== row.key) });
                      requestAnimationFrame(() => document.querySelector<HTMLElement>(next ? `[data-entry="c-${next.key}"] input` : "#add-pool-rate")?.focus());
                    }}>{t("Remove")}</Button>
                  </li>
                );
              })}
            </ul>
            <div>
              <Button id="add-pool-rate" type="button" variant="secondary" size="sm" disabled={draft.pools.length >= maxPoolRates} onClick={() => {
                const row = { key: "n" + ++added, name: "", runnerHour: "", githubMinute: "" };
                set({ pools: [...draft.pools, row] });
                requestAnimationFrame(() => document.querySelector<HTMLElement>(`[data-entry="c-${row.key}"] input`)?.focus());
              }}>{t("Add pool rate")}</Button>
            </div>
          </Fieldset>
          <Fieldset legend={t("Budgets")} description={t("Runquill opens a cost budget incident once per UTC day or month whose runner cost passes its budget, in the currency above. Budgets need a runner cost per hour.")}>
            <div className="cost-grid">
              <Field label={t("Daily budget")}>
                <Input type="number" inputMode="decimal" min={0} max={maxBudget} step="any" value={draft.dailyBudget}
                  onChange={(event) => set({ dailyBudget: event.currentTarget.value })} />
              </Field>
              <Field label={t("Monthly budget")}>
                <Input type="number" inputMode="decimal" min={0} max={maxBudget} step="any" value={draft.monthlyBudget}
                  onChange={(event) => set({ monthlyBudget: event.currentTarget.value })} />
              </Field>
            </div>
          </Fieldset>
          {error && <LoadError error={error} />}
        </Dialog.Body>
        <Dialog.Actions>
          {rates && (
            <Button type="button" variant="secondary" disabled={busy} onClick={(event) => void turnOff(event.currentTarget)}>{t("Turn off costs")}</Button>
          )}
          <Button type="button" variant="secondary" disabled={busy} onClick={() => onOpenChange(false)}>{t("Cancel")}</Button>
          <Button type="submit" loading={busy}>{t("Save rates")}</Button>
        </Dialog.Actions>
      </form>
    </Dialog>
  );
}
