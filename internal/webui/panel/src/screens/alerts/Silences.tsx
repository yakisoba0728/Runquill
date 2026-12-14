// Silences (panel-v3.md §5.6): the silences in force and those that ended in the last week (GET /api/silences?ended=
// true), a dialog that adds one for an incident kind, host, pool or repository for a while, and ending one early.
// Everyone reads them; operators and administrators add and end them, from their session. The weekly maintenance
// windows are saved with the alert rules, so the rules tab edits them.
import { Button, DataTable, Dialog, EmptyState, Field, Input, Select, Textarea, toast, type Column } from "@yakihyuk0728/stratum-ui";
import { useEffect, useState } from "react";
import { errorText, request, type ApiError } from "../../api";
import { Ago, LoadError, Notice } from "../../components";
import { confirm } from "../../dialogs";
import { date } from "../../format";
import { t } from "../../i18n";
import { useRequest } from "../../request";
import { can } from "../../session";
import { kindTitle, kindTitles } from "./rules";

/** GET /api/silences rows (AlertSilence). */
export interface AlertSilence {
  id: number;
  kind: string;
  host: string;
  pool: string;
  repository: string;
  comment: string;
  ends_at: string;
  created_by: number;
  created_at: string;
}

const lengths = ["30m", "1h", "2h", "4h", "8h", "24h", "72h", "168h"];

/** What a silence holds back, such as Host offline · host w1, or everything. */
export function matchText(silence: Pick<AlertSilence, "kind" | "host" | "pool" | "repository">) {
  const parts = [
    silence.kind && kindTitle(silence.kind),
    silence.host && t("host {name}", { name: silence.host }),
    silence.pool && t("pool {name}", { name: silence.pool }),
    silence.repository && t("repository {name}", { name: silence.repository }),
  ].filter(Boolean);
  return parts.length ? parts.join(" · ") : t("Every notification");
}

function SilenceDialog({ open, onOpenChange, onSaved }: { open: boolean; onOpenChange: (open: boolean) => void; onSaved: () => void }) {
  const blank = { kind: "", host: "", pool: "", repository: "", length: "2h", custom: "", comment: "" };
  const [form, setForm] = useState(blank);
  const [error, setError] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (!open) return;
    setForm(blank);
    setError("");
  }, [open]);
  const set = (patch: Partial<typeof blank>) => setForm((current) => ({ ...current, ...patch }));

  const submit = async () => {
    const duration = form.length === "custom" ? form.custom.trim() : form.length;
    if (!/^(\d+(h|m))+$/.test(duration)) return setError(t("Write the length as a duration such as 90m or 2h."));
    setBusy(true);
    setError("");
    try {
      await request("./api/silences", {
        method: "POST", timeout: 10000,
        data: { kind: form.kind, host: form.host.trim(), pool: form.pool.trim(), repository: form.repository.trim(), comment: form.comment.trim(), duration },
      });
      toast(t("Silence added."), { tone: "success" });
      onSaved();
      onOpenChange(false);
    } catch (failure) {
      if ((failure as ApiError).status !== 401) setError(errorText(failure));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog open={open} onOpenChange={onOpenChange} dismissible={!busy}>
      <form onSubmit={(event) => {
        event.preventDefault();
        void submit();
      }}>
        <Dialog.Body>
          <Dialog.Title>{t("Add a silence")}</Dialog.Title>
          <Dialog.Description>{t("Holds back matching notifications until it ends. Incidents still open and resolve. Empty fields match everything.")}</Dialog.Description>
          <div className="form-grid">
            <Field label={t("Kind")}>
              <Select data-autofocus value={form.kind} onValueChange={(kind) => set({ kind })}
                options={[{ value: "", label: t("Any kind") }, ...Object.keys(kindTitles).map((kind) => ({ value: kind, label: kindTitle(kind) }))]} />
            </Field>
            <Field label={t("Host")}>
              <Input className="font-mono" value={form.host} maxLength={100} placeholder={t("Any")} spellCheck={false} autoComplete="off"
                onChange={(event) => set({ host: event.currentTarget.value })} />
            </Field>
            <Field label={t("Pool")}>
              <Input className="font-mono" value={form.pool} maxLength={100} placeholder={t("Any")} spellCheck={false} autoComplete="off"
                onChange={(event) => set({ pool: event.currentTarget.value })} />
            </Field>
            <Field label={t("Repository")}>
              <Input className="font-mono" value={form.repository} placeholder="owner/name" spellCheck={false} autoComplete="off"
                onChange={(event) => set({ repository: event.currentTarget.value })} />
            </Field>
            <Field label={t("For")}>
              <Select value={form.length} onValueChange={(length) => set({ length })}
                options={[...lengths.map((value) => ({ value, label: value })), { value: "custom", label: t("Other length") }]} />
            </Field>
            {form.length === "custom" && (
              <Field label={t("Length")} required description={t("Up to 720h (30 days).")}>
                <Input className="font-mono" value={form.custom} required placeholder="90m" spellCheck={false} onChange={(event) => set({ custom: event.currentTarget.value })} />
              </Field>
            )}
            <Field label={t("Comment")} className="span-all">
              <Textarea value={form.comment} maxLength={500} minRows={2} onChange={(event) => set({ comment: event.currentTarget.value })} />
            </Field>
          </div>
          {error && <LoadError error={error} />}
        </Dialog.Body>
        <Dialog.Actions>
          <Button type="button" variant="secondary" disabled={busy} onClick={() => onOpenChange(false)}>{t("Cancel")}</Button>
          <Button type="submit" loading={busy}>{t("Add silence")}</Button>
        </Dialog.Actions>
      </form>
    </Dialog>
  );
}

export default function Silences() {
  const operator = can("operator");
  const loaded = useRequest<AlertSilence[]>("./api/silences?ended=true", { poll: () => 60_000 });
  const [adding, setAdding] = useState(false);
  const [ending, setEnding] = useState(0);
  const now = Date.now();
  const all = loaded.data ?? [];
  const active = all.filter((silence) => Date.parse(silence.ends_at) > now);
  const ended = all.filter((silence) => Date.parse(silence.ends_at) <= now);

  const end = async (silence: AlertSilence, button: HTMLElement) => {
    if (!await confirm({ title: t("End this silence now?"), description: matchText(silence), confirmLabel: t("End silence"), returnFocus: button })) return;
    setEnding(silence.id);
    try {
      await request("./api/silences/" + silence.id, { method: "DELETE", timeout: 10000 });
      toast(t("Silence ended."), { tone: "success" });
      loaded.reload();
    } catch (error) {
      if ((error as ApiError).status !== 401) toast(errorText(error), { tone: "danger" });
    } finally {
      setEnding(0);
    }
  };

  const columns = (live: boolean): Column<AlertSilence>[] => [
    { key: "match", header: t("Holds back"), width: "minmax(200px, 2fr)", cell: (silence) => matchText(silence) },
    { key: "comment", header: t("Comment"), width: "minmax(160px, 2fr)", cell: (silence) => silence.comment || "—" },
    { key: "ends", header: live ? t("Ends") : t("Ended"), cell: (silence) => <span title={date(silence.ends_at)}>{date(silence.ends_at)}</span> },
    { key: "added", header: t("Added"), cell: (silence) => <Ago at={silence.created_at} /> },
    ...(live && operator ? [{ key: "end", header: <span className="sr-only">{t("Actions")}</span>, align: "end" as const, cell: (silence: AlertSilence) => (
      <Button size="sm" variant="secondary" loading={ending === silence.id} disabled={!!ending}
        onClick={(event) => void end(silence, event.currentTarget)}>{t("End")}</Button>
    ) }] : []),
  ];

  return (
    <>
      <section className="block" aria-labelledby="silences-title">
        <div className="block-head">
          <h2 id="silences-title">{t("Silences in force")}</h2>
          {operator && <Button size="sm" onClick={() => setAdding(true)}>{t("Add silence")}</Button>}
        </div>
        {!operator && <Notice tone="info"><p>{t("Operators and administrators can add and end silences.")}</p></Notice>}
        {loaded.error ? <LoadError error={loaded.error} retry={loaded.reload} lead={t("Silences are unavailable.")} /> : (
          <DataTable aria-label={t("Silences in force")} columns={columns(true)} rows={active} getRowId={(silence) => silence.id} density="compact"
            loading={loaded.loading && !loaded.data} empty={<EmptyState title={t("No silences in force")} />} />
        )}
        <p className="text-sm text-text-hint">{t("Weekly maintenance windows are saved with the alert rules.")} <a href="#/alerts/rules">{t("Open alert rules")}</a></p>
      </section>
      {!loaded.error && ended.length > 0 && (
        <section className="block" aria-labelledby="ended-title">
          <h2 id="ended-title">{t("Ended in the last week")}</h2>
          <DataTable aria-label={t("Ended in the last week")} columns={columns(false)} rows={ended} getRowId={(silence) => silence.id} density="compact" />
        </section>
      )}
      {operator && <SilenceDialog open={adding} onOpenChange={setAdding} onSaved={loaded.reload} />}
    </>
  );
}
