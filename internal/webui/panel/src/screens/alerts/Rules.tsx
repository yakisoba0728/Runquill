// Alert rules (panel-v3.md §5.6): the built-in rule of each incident kind (on or off, severity, thresholds, cooldown),
// the threshold rules on time series with a 7-day preview, and the weekly maintenance windows. Everyone reads them;
// administrators edit a draft of the whole document and save it at once. As on Settings, the SaveBar counts the
// changes, warns before the tab closes and holds the leave guard. A save that meets someone else's newer revision is
// refused (409); the screen then offers to reload. The monitoring explorer links here with ?series=&scope=&agg=&op=&
// threshold= to open a new rule with those values.
import {
  Badge, Button, Dialog, EmptyState, Field, Input, SaveBar, Select, Skeleton, Switch,
} from "@yakihyuk0728/stratum-ui";
import { lazy, Suspense, useEffect, useRef, useState } from "react";
import { errorText, request, type ApiError } from "../../api";
import { LoadError, Notice } from "../../components";
import { confirm } from "../../dialogs";
import { t } from "../../i18n";
import { severityLabel } from "../../incidents";
import { useLatest, useRequest } from "../../request";
import { setParams, useLeaveGuard, type Route } from "../../router";
import { can } from "../../session";
import {
  blankRule, countChanges, explorerParams, kindTitle, kindTitles, newKey, ops, ruleFromParams, rulesBody, rulesDraft, severities,
  thresholdLabels, thresholdNames, type AlertRules, type DefaultRow, type RuleRow, type RulesDraft, type WindowRow,
} from "./rules";

const RulePreview = lazy(() => import("./RulePreview"));

/** GET /api/metrics/catalog series (MetricCatalogSeries). */
interface CatalogSeries {
  name: string;
  unit: string;
  aggs: string[];
  /** The finest first. */
  resolutions: number[];
  scopes: string[];
}

const severityOptions = severities.map((value) => ({ value, label: t(severityLabel[value]) }));
const kindOptions = () => [{ value: "", label: t("Any kind") }, ...Object.keys(kindTitles).map((kind) => ({ value: kind, label: kindTitle(kind) }))];
const focusLater = (selector: string) => requestAnimationFrame(() => document.querySelector<HTMLElement>(selector)?.focus());

/** "queue.ready max > 5 for 15m, pool:gpu" */
export function conditionText(rule: Pick<RuleRow, "series" | "agg" | "op" | "threshold" | "for" | "scope">) {
  const text = `${rule.series} ${rule.agg} ${rule.op} ${rule.threshold}` + (rule.for && rule.for !== "0s" ? " " + t("for {time}", { time: rule.for }) : "");
  return rule.scope ? text + " · " + rule.scope : text;
}

function RuleDialog({ open, rule, catalog, onOpenChange, onApply }: {
  open: boolean; rule: RuleRow | null; catalog?: CatalogSeries[]; onOpenChange: (open: boolean) => void; onApply: (rule: RuleRow) => void;
}) {
  const [row, setRow] = useState<RuleRow>(() => rule ?? blankRule());
  const [error, setError] = useState("");
  useEffect(() => {
    if (!open || !rule) return;
    setRow(rule);
    setError("");
  }, [open, rule]);
  const set = (patch: Partial<RuleRow>) => setRow((current) => ({ ...current, ...patch }));
  const series = catalog?.find((entry) => entry.name === row.series);
  const scopes = [...new Set(["", ...(series?.scopes ?? []), row.scope])];
  const aggs = [...new Set([...(series?.aggs ?? []), ...(row.agg ? [row.agg] : [])])];

  const apply = () => {
    try {
      rulesBody({ revision: 0, defaults: [], rules: [], max_rules: 0, maintenance: [] }, { defaults: [], rules: [row], maintenance: [] });
    } catch (problem) {
      return setError((problem as Error).message);
    }
    onApply(row);
    onOpenChange(false);
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange} size="lg">
      <form onSubmit={(event) => {
        event.preventDefault();
        apply();
      }}>
        <Dialog.Body>
          <Dialog.Title>{rule?.id !== undefined ? t("Edit threshold rule") : t("New threshold rule")}</Dialog.Title>
          <Dialog.Description>{t("Opens an incident when the series meets the condition for the whole duration, and resolves it on the first point that does not. Changes apply when you save the rules.")}</Dialog.Description>
          <div className="form-grid">
            <Field label={t("Name")} required className="span-all" description={t("The incident's and the message's title.")}>
              <Input data-autofocus value={row.name} maxLength={100} required autoComplete="off" onChange={(event) => set({ name: event.currentTarget.value })} />
            </Field>
            <Field label={t("Series")} required>
              {catalog ? (
                <Select value={row.series} placeholder={t("Choose a series")} required
                  options={catalog.map((entry) => ({ value: entry.name, label: entry.name, description: entry.unit }))}
                  onValueChange={(name) => {
                    const next = catalog.find((entry) => entry.name === name);
                    set({ series: name, scope: next?.scopes.includes(row.scope) ? row.scope : "", agg: next?.aggs.includes(row.agg) ? row.agg : next?.aggs[0] ?? "" });
                  }} />
              ) : (
                <Input className="font-mono" value={row.series} required onChange={(event) => set({ series: event.currentTarget.value })} />
              )}
            </Field>
            <Field label={t("Series scope")}>
              <Select value={row.scope} onValueChange={(scope) => set({ scope })}
                options={scopes.map((scope) => ({ value: scope, label: scope || t("Whole fleet") }))} />
            </Field>
            <Field label={t("Aggregation")} required>
              {aggs.length ? (
                <Select value={row.agg} required onValueChange={(agg) => set({ agg })} options={aggs.map((agg) => ({ value: agg, label: agg }))} />
              ) : (
                <Input className="font-mono" value={row.agg} required onChange={(event) => set({ agg: event.currentTarget.value })} />
              )}
            </Field>
            <Field label={t("Condition")}>
              <Select value={row.op} onValueChange={(op) => set({ op: op as RuleRow["op"] })} options={ops.map((op) => ({ value: op, label: op }))} />
            </Field>
            <Field label={t("Threshold")} required description={series?.unit === "ratio" ? t("A share from 0 to 1.") : series?.unit ? t("In {unit}.", { unit: series.unit }) : undefined}>
              <Input type="number" step="any" value={row.threshold} required onChange={(event) => set({ threshold: event.currentTarget.value })} />
            </Field>
            <Field label={t("Lasting for")} description={t("Up to 24h; 0s opens on the first point.")}>
              <Input className="font-mono" value={row.for} placeholder="15m" spellCheck={false} onChange={(event) => set({ for: event.currentTarget.value })} />
            </Field>
            <Field label={t("Severity")}>
              <Select value={row.severity} options={severityOptions} onValueChange={(severity) => set({ severity: severity as RuleRow["severity"] })} />
            </Field>
            <Field label={t("Cooldown")} description={t("Empty follows RUNQUILL_NOTIFY_COOLDOWN.")}>
              <Input className="font-mono" value={row.cooldown} placeholder="30m" spellCheck={false} onChange={(event) => set({ cooldown: event.currentTarget.value })} />
            </Field>
            <div className="field-switch">
              <Switch label={t("Rule on")} checked={row.enabled} onCheckedChange={(enabled) => set({ enabled })} />
            </div>
          </div>
          {open && row.series && row.agg && (
            <Suspense fallback={<Skeleton variant="rect" className="rule-preview-skeleton" />}><RulePreview rule={row} finest={series?.resolutions[0]} /></Suspense>
          )}
          {error && <LoadError error={error} />}
        </Dialog.Body>
        <Dialog.Actions>
          <Button type="button" variant="secondary" onClick={() => onOpenChange(false)}>{t("Cancel")}</Button>
          <Button type="submit">{t("Keep rule")}</Button>
        </Dialog.Actions>
      </form>
    </Dialog>
  );
}

function DefaultRuleRow({ row, overridden, editable, onChange }: {
  row: DefaultRow; overridden: boolean; editable: boolean; onChange: (patch: Partial<DefaultRow>) => void;
}) {
  const title = kindTitle(row.kind);
  const disabled = !editable || row.reset;
  return (
    <li className="rule-row" data-kind={row.kind} role="group" aria-label={title}>
      <div className="rule-name">
        <strong>{title}</strong>
        <span className="block-sub font-mono">{row.kind}</span>
        {overridden && !row.reset && <Badge tone="accent">{t("Changed")}</Badge>}
        {row.reset && <span className="block-sub">{t("Uses the built-in rule after saving.")}</span>}
      </div>
      <Switch size="sm" label={t("Send alerts")} checked={row.enabled} disabled={disabled}
        onCheckedChange={(enabled) => onChange({ enabled })} />
      <Field label={t("Severity")}>
        <Select size="sm" value={row.severity} options={severityOptions} disabled={disabled}
          onValueChange={(severity) => onChange({ severity: severity as DefaultRow["severity"] })} />
      </Field>
      {(thresholdNames[row.kind] ?? []).map((name) => (
        <Field key={name} label={t(thresholdLabels[name])} className={name === "repositories" ? "filter-grow" : undefined}>
          <Input className="font-mono" value={row.thresholds[name] ?? ""} disabled={disabled} spellCheck={false}
            placeholder={name === "repositories" ? "owner/name, owner/other" : undefined}
            onChange={(event) => onChange({ thresholds: { ...row.thresholds, [name]: event.currentTarget.value } })} />
        </Field>
      ))}
      <Field label={t("Cooldown")}>
        <Input className="font-mono" value={row.cooldown} disabled={disabled} spellCheck={false} onChange={(event) => onChange({ cooldown: event.currentTarget.value })} />
      </Field>
      {editable && (overridden || row.reset) && (
        <Button type="button" size="sm" variant="secondary" onClick={() => onChange({ reset: !row.reset })}>
          {row.reset ? t("Keep changes") : t("Use built-in rule")}
        </Button>
      )}
    </li>
  );
}

function WindowEntry({ row, index, editable, onChange, onRemove }: {
  row: WindowRow; index: number; editable: boolean; onChange: (patch: Partial<WindowRow>) => void; onRemove: () => void;
}) {
  const input = (key: keyof WindowRow, label: string, extra: Record<string, unknown> = {}) => (
    <Field label={t(label)}>
      <Input className="font-mono" value={row[key]} disabled={!editable} spellCheck={false} autoComplete="off" {...extra}
        onChange={(event) => onChange({ [key]: event.currentTarget.value })} />
    </Field>
  );
  return (
    <li className="worker-row window-entry" data-entry={"m-" + row.key}>
      {input("name", "Name", { required: true, maxLength: 100 })}
      {input("days", "Days", { placeholder: t("Every day") })}
      {input("from", "From", { type: "time", required: true })}
      {input("to", "To", { type: "time", required: true })}
      {input("timezone", "Time zone", { placeholder: "UTC" })}
      <Field label={t("Kind")}>
        <Select value={row.kind} disabled={!editable} options={kindOptions()} onValueChange={(kind) => onChange({ kind })} />
      </Field>
      {input("host", "Host", { placeholder: t("Any") })}
      {input("pool", "Pool", { placeholder: t("Any") })}
      {input("repository", "Repository", { placeholder: t("Any") })}
      {editable && (
        <Button type="button" size="sm" variant="secondary" aria-label={t("Remove maintenance window {n}", { n: index + 1 })} onClick={onRemove}>{t("Remove")}</Button>
      )}
    </li>
  );
}

export default function Rules({ route }: { route: Route }) {
  const admin = can("admin");
  const [doc, setDoc] = useState<AlertRules | null>(null);
  const [saved, setSaved] = useState<RulesDraft | null>(null);
  const [draft, setDraft] = useState<RulesDraft | null>(null);
  const [loadError, setLoadError] = useState<ApiError | null>(null);
  const [conflict, setConflict] = useState(false);
  const [saving, setSaving] = useState(false);
  const [dialog, setDialog] = useState<{ open: boolean; rule: RuleRow | null }>({ open: false, rule: null });
  const [guard, setGuard] = useState(0);
  const leave = useRef<(() => void) | null>(null);
  const start = useLatest();
  const catalog = useRequest<{ series: CatalogSeries[] }>(admin ? "./api/metrics/catalog" : null);

  const populate = (next: AlertRules) => {
    const fresh = rulesDraft(next);
    setDoc(next);
    setSaved(fresh);
    setDraft(fresh);
    setConflict(false);
  };

  const load = async () => {
    const latest = start();
    setLoadError(null);
    try {
      const next = await request<AlertRules>("./api/alerts/rules");
      if (latest()) populate(next);
    } catch (error) {
      if (latest() && (error as ApiError).status !== 401) setLoadError(error as ApiError);
    }
  };
  useEffect(() => void load(), []);

  // The explorer's "create an alert rule from this": once the rules are read, open the new rule with its values.
  useEffect(() => {
    if (!doc || !admin) return;
    const preset = ruleFromParams(route.params);
    if (!preset) return;
    setParams(explorerParams);
    setDialog({ open: true, rule: { ...blankRule(), ...preset, name: preset.series + (preset.scope ? " · " + preset.scope : "") } });
  }, [doc]);

  const count = saved && draft ? countChanges(saved, draft) : 0;

  useLeaveGuard(count > 0, (retry) => {
    leave.current = retry;
    setGuard((n) => n + 1);
  });

  const revert = () => {
    if (saved) setDraft(saved);
    return [];
  };

  const save = async () => {
    if (!doc || !draft) return;
    const body = rulesBody(doc, draft); // a DraftError shows in the bar; the edits stay
    const latest = start();
    setSaving(true);
    try {
      const next = await request<AlertRules>("./api/alerts/rules", { method: "PUT", data: body, timeout: 10000 });
      if (latest()) populate(next);
    } catch (error) {
      if ((error as ApiError).status === 409) setConflict(true);
      throw new Error(errorText(error));
    } finally {
      setSaving(false);
    }
  };

  const reload = async (button: HTMLElement) => {
    if (saving) return;
    if (count && !await confirm({ title: t("Discard your unsaved alert rule changes?"), confirmLabel: t("Discard changes"), danger: true, returnFocus: button })) return;
    await load();
  };

  const update = (patch: (current: RulesDraft) => RulesDraft) => setDraft((current) => (current ? patch(current) : current));
  const setDefault = (kind: string, patch: Partial<DefaultRow>) =>
    update((current) => ({ ...current, defaults: current.defaults.map((row) => (row.kind === kind ? { ...row, ...patch } : row)) }));
  const setWindow = (key: string, patch: Partial<WindowRow>) =>
    update((current) => ({ ...current, maintenance: current.maintenance.map((row) => (row.key === key ? { ...row, ...patch } : row)) }));
  const removeWindow = (row: WindowRow) => {
    if (!draft) return;
    const i = draft.maintenance.findIndex((entry) => entry.key === row.key);
    const next = draft.maintenance[i + 1] ?? draft.maintenance[i - 1];
    update((current) => ({ ...current, maintenance: current.maintenance.filter((entry) => entry.key !== row.key) }));
    focusLater(next ? `[data-entry="m-${next.key}"] input` : "#add-window");
  };
  const applyRule = (rule: RuleRow) => update((current) => ({
    ...current,
    rules: current.rules.some((row) => row.key === rule.key) ? current.rules.map((row) => (row.key === rule.key ? rule : row)) : [...current.rules, rule],
  }));
  const removeRule = (rule: RuleRow) => update((current) => ({ ...current, rules: current.rules.filter((row) => row.key !== rule.key) }));

  if (loadError) return <LoadError error={loadError} retry={() => void load()} lead={t("Alert rules are unavailable.")} />;
  if (!doc || !draft || !saved) return <Skeleton variant="rect" className="screen-skeleton-table" />;

  return (
    <>
      {conflict && (
        <Notice tone="danger" role="alert" title={t("Someone saved the alert rules after you opened them.")}
          action={<Button size="sm" variant="secondary" onClick={(event) => void reload(event.currentTarget)}>{t("Reload the rules")}</Button>}>
          <p>{t("Reload to see their changes. Your unsaved changes here are lost.")}</p>
        </Notice>
      )}
      {!admin && <Notice tone="info"><p>{t("Only administrators can change alert rules.")}</p></Notice>}
      <form id="alert-rules" className="rules-form" aria-label={t("Alert rules")} onSubmit={(event) => event.preventDefault()}>
        <section className="block" aria-labelledby="builtin-title">
          <div className="block-head">
            <h2 id="builtin-title">{t("Built-in rules")}</h2>
            {admin && <Button type="button" size="sm" variant="secondary" disabled={saving} onClick={(event) => void reload(event.currentTarget)}>{t("Reload saved rules")}</Button>}
          </div>
          <p className="text-sm text-text-hint">{t("One per incident kind. Saved changes win over RUNQUILL_NOTIFY_COOLDOWN and RUNQUILL_NOTIFY_STALL_AFTER.")}</p>
          <ul className="entry-list rule-list">
            {draft.defaults.map((row) => (
              <DefaultRuleRow key={row.kind} row={row} editable={admin}
                overridden={!!doc.defaults.find((rule) => rule.kind === row.kind)?.override} onChange={(patch) => setDefault(row.kind, patch)} />
            ))}
          </ul>
        </section>

        <section className="block" aria-labelledby="threshold-title">
          <div className="block-head">
            <h2 id="threshold-title">{t("Threshold rules")}</h2>
            {admin && (
              <Button type="button" size="sm" disabled={draft.rules.length >= doc.max_rules} onClick={() => setDialog({ open: true, rule: blankRule() })}>
                {t("New rule")}
              </Button>
            )}
          </div>
          <p className="text-sm text-text-hint">{t("Rules on the recorded time series, up to {n}.", { n: doc.max_rules })}</p>
          {!draft.rules.length ? <EmptyState title={t("No threshold rules")} /> : (
            <ul className="entry-list">
              {draft.rules.map((rule) => (
                <li key={rule.key} className="user-rule" data-rule={rule.key}>
                  <div className="rule-name">
                    <strong>{rule.name}</strong>
                    <span className="block-sub font-mono">{conditionText(rule)}</span>
                  </div>
                  <Badge tone={rule.severity === "critical" ? "danger" : rule.severity === "warning" ? "warning" : "neutral"}>{t(severityLabel[rule.severity])}</Badge>
                  <span className="text-sm">{rule.enabled ? t("On") : t("Off")}</span>
                  {admin && (
                    <span className="user-rule-actions">
                      <Button type="button" size="sm" variant="secondary" aria-label={t("Edit {name}", { name: rule.name })}
                        onClick={() => setDialog({ open: true, rule })}>{t("Edit")}</Button>
                      <Button type="button" size="sm" variant="secondary" aria-label={t("Remove {name}", { name: rule.name })}
                        onClick={() => removeRule(rule)}>{t("Remove")}</Button>
                    </span>
                  )}
                </li>
              ))}
            </ul>
          )}
        </section>

        <section className="block" aria-labelledby="maintenance-title">
          <h2 id="maintenance-title">{t("Maintenance windows")}</h2>
          <p className="text-sm text-text-hint">{t("Weekly windows that hold back matching notifications. Incidents still open and close. Empty kind, host, pool and repository match everything; a window that ends before it starts ends the next day.")}</p>
          {draft.maintenance.length > 0 && (
            <ul className="entry-list">
              {draft.maintenance.map((row, i) => (
                <WindowEntry key={row.key} row={row} index={i} editable={admin} onChange={(patch) => setWindow(row.key, patch)} onRemove={() => removeWindow(row)} />
              ))}
            </ul>
          )}
          {!draft.maintenance.length && !admin && <p className="text-sm">{t("No maintenance windows.")}</p>}
          {admin && (
            <div>
              <Button id="add-window" type="button" size="sm" variant="secondary" disabled={draft.maintenance.length >= 32} onClick={() => {
                const row: WindowRow = { key: newKey("m"), name: "", days: "sat,sun", from: "02:00", to: "04:00", timezone: "", kind: "", host: "", pool: "", repository: "" };
                update((current) => ({ ...current, maintenance: [...current.maintenance, row] }));
                focusLater(`[data-entry="m-${row.key}"] input`);
              }}>{t("Add window")}</Button>
            </div>
          )}
        </section>

        {admin && (
          <SaveBar count={count} onSave={save} onRevert={revert} guard={guard}
            onDiscard={() => {
              revert();
              leave.current?.();
            }} />
        )}
      </form>
      {admin && (
        <RuleDialog open={dialog.open} rule={dialog.rule} catalog={catalog.data?.series}
          onOpenChange={(open) => !open && setDialog((current) => ({ ...current, open: false }))} onApply={applyRule} />
      )}
    </>
  );
}
