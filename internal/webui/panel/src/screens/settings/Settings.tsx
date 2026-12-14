// Settings (design §3.6, §4.7): the operational policy from GET/PUT /api/settings, applied without a restart. Admins
// only; the server registers the route only with panel operations, so a 404 shows as an error. Ported from v1
// settings.js. Unsaved changes: the SaveBar counts them, warns before the tab closes, and holds the router's leave guard,
// so leaving shakes the bar and offers "discard and leave" (no confirm dialog, a decided change from v1).
import {
  Accordion, Badge, Button, Checkbox, Field, Fieldset, FormSection, Input, SaveBar, Select, Skeleton, Textarea, useFormDirty,
} from "@yakihyuk0728/stratum-ui";
import { useEffect, useMemo, useRef, useState } from "react";
import { errorText, request, type ApiError } from "../../api";
import { useLatest } from "../../request";
import { useScreenCommands, type ScreenCommand } from "../../commands";
import { LoadError, Page } from "../../components";
import { AdminTabs } from "../admin/parts";
import { confirm } from "../../dialogs";
import { fill, t } from "../../i18n";
import { useLeaveGuard } from "../../router";
import { draftOf, listChanges, maxDockerStoreGB, maxDockerStores, maxKeepFailedMinutes, maxKeepFailedPerHost, maxPidsLimit, maxRunnerSizes, settingsBody, type Draft, type Pool, type Settings, type SizeRow, type WindowRow, type Worker } from "./draft";

let added = 0;
const newKey = () => "new" + ++added;
const blankPool = (): Pool => ({
  key: newKey(), name: "", cpus: "", memory: "", pids: "", warm: "", warmIdle: "", timezone: "", schedule: [], sizes: [], image: "", images: "", hosts: "",
  restrict: false, repositories: "", privileged: true, cache: false, runtime: "", keepFailed: "", keepFailedMax: "", egress: false, egressAllow: "", dockerStore: false, storeVolumes: "", storeMaxGB: "", original: {},
});

const focusLater = (selector: string) => requestAnimationFrame(() => document.querySelector<HTMLElement>(selector)?.focus());

export default function SettingsScreen() {
  const [settings, setSettings] = useState<Settings | null>(null);
  const [loadError, setLoadError] = useState<ApiError | null>(null);
  const [loading, setLoading] = useState(true);
  const fleet = useFormDirty({ slot_limit: "", poll_interval: "", runner_image: "" });
  const [saved, setSaved] = useState<Draft | null>(null);
  const [workers, setWorkers] = useState<Worker[]>([]);
  const [pools, setPools] = useState<Pool[]>([]);
  const [open, setOpen] = useState<string[]>([]);
  const [guard, setGuard] = useState(0);
  const leave = useRef<(() => void) | null>(null);
  const focusing = useRef(false);
  // A reload while a save runs could read the settings before the save lands and show them as saved; the latest
  // request wins, and Reload waits for the save.
  const start = useLatest();
  const [saving, setSaving] = useState(false);

  const count = saved ? fleet.count + listChanges(saved.workers, workers) + listChanges(saved.pools, pools) : 0;

  const populate = (next: Settings) => {
    const draft = draftOf(next);
    fleet.commit(draft.fleet);
    fleet.setValues(draft.fleet);
    setSaved(draft);
    setWorkers(draft.workers);
    setPools(draft.pools);
    setOpen(draft.pools.map((pool) => pool.key));
    setSettings(next);
  };

  const load = async () => {
    const latest = start();
    setLoading(true);
    setLoadError(null);
    try {
      const next = await request<Settings>("./api/settings");
      if (latest()) populate(next);
    } catch (error) {
      if (latest() && (error as ApiError).status !== 401) setLoadError(error as ApiError);
    } finally {
      if (latest()) setLoading(false);
    }
  };
  useEffect(() => void load(), []);

  const revert = () => {
    if (!saved) return [];
    setWorkers(saved.workers);
    setPools(saved.pools);
    setOpen(saved.pools.map((pool) => pool.key));
    return fleet.revert();
  };

  const reload = async (returnFocus?: HTMLElement | null) => {
    if (saving) return;
    if (count && !await confirm({ title: t("Discard your unsaved settings changes?"), confirmLabel: t("Discard changes"), danger: true, returnFocus })) return;
    await load();
  };

  const save = async () => {
    if (!saved) return;
    // A problem found here or by the server shows in the bar's error tone; the edits stay.
    const body = settingsBody({ revision: saved.revision, fleet: fleet.values, workers, pools });
    const latest = start();
    setSaving(true);
    try {
      const next = await request<Settings>("./api/settings", { method: "PUT", data: body, timeout: 10000 });
      if (latest()) {
        populate(next);
        setLoading(false);
      }
    } catch (error) {
      throw new Error(errorText(error));
    } finally {
      setSaving(false);
    }
  };

  useLeaveGuard(count > 0, (retry) => {
    leave.current = retry;
    setGuard((n) => n + 1);
  });

  const reloadButton = useRef<HTMLButtonElement>(null);
  const commands = useMemo<ScreenCommand[]>(() => [
    { id: "reload", label: "Reload saved settings", run: () => void reload(reloadButton.current) },
  ], [count, saving]);
  useScreenCommands(commands);

  const setWorker = (key: string, patch: Partial<Worker>) => setWorkers((list) => list.map((w) => (w.key === key ? { ...w, ...patch } : w)));
  const setPool = (key: string, patch: Partial<Pool>) => setPools((list) => list.map((p) => (p.key === key ? { ...p, ...patch } : p)));
  const setWindow = (pool: string, key: string, patch: Partial<WindowRow>) => setPools((list) => list.map((p) => (p.key !== pool ? p
    : { ...p, schedule: p.schedule.map((w) => (w.key === key ? { ...w, ...patch } : w)) })));
  // Focus moves to the next window, the previous one, or the add button, as for workers and pools.
  const removeWindow = (pool: Pool, entry: WindowRow) => {
    const i = pool.schedule.findIndex((w) => w.key === entry.key);
    const next = pool.schedule[i + 1] ?? pool.schedule[i - 1];
    setPool(pool.key, { schedule: pool.schedule.filter((w) => w.key !== entry.key) });
    focusLater(next ? `[data-entry="s-${next.key}"] input` : `#add-window-${pool.key}`);
  };

  const setSize = (pool: string, key: string, patch: Partial<SizeRow>) => setPools((list) => list.map((p) => (p.key !== pool ? p
    : { ...p, sizes: p.sizes.map((z) => (z.key === key ? { ...z, ...patch } : z)) })));
  const removeSize = (pool: Pool, entry: SizeRow) => {
    const i = pool.sizes.findIndex((z) => z.key === entry.key);
    const next = pool.sizes[i + 1] ?? pool.sizes[i - 1];
    setPool(pool.key, { sizes: pool.sizes.filter((z) => z.key !== entry.key) });
    focusLater(next ? `[data-entry="z-${next.key}"] input` : `#add-size-${pool.key}`);
  };

  // Removing asks first when the entry has a name, then moves focus to the next entry, the previous one, or the add button.
  const removeEntry = async <T extends { key: string }>(list: T[], entry: T, name: string, question: string, set: (next: T[]) => void,
    prefix: string, fallback: string) => {
    if (name && !await confirm({ title: t(question, { name }), confirmLabel: t("Remove"), danger: true, returnFocus: document.querySelector<HTMLElement>(fallback) })) return;
    const i = list.findIndex((e) => e.key === entry.key);
    const next = list[i + 1] ?? list[i - 1];
    set(list.filter((e) => e.key !== entry.key));
    focusLater(next ? `[data-entry="${prefix + next.key}"] input:not([readonly])` : fallback);
  };

  const images = (settings?.runner_images ?? []).map((entry) => entry.label).filter(Boolean);
  const docker = settings?.backend === "docker";

  return (
    <Page title={t("Settings")} description={t("Changes apply without restarting the manager.")} tabs={<AdminTabs current="admin/settings" />}
      actions={<Button ref={reloadButton} variant="secondary" disabled={saving} onClick={(event) => void reload(event.currentTarget)}>{t("Reload saved settings")}</Button>}>
      {loadError && (
        <LoadError error={loadError} retry={() => void load()} />
      )}
      {!settings && loading && <Skeleton />}
      {settings && saved && (
        <form className="settings-form" aria-label={t("Operational settings")} onSubmit={(event) => event.preventDefault()}
          onInvalidCapture={(event) => {
            // A closed pool cannot show or focus its invalid field: open it, then focus the first such field once it shows.
            const target = event.target as HTMLElement;
            const key = target.closest<HTMLElement>("[data-pool]")?.dataset.pool;
            if (!key || open.includes(key)) return;
            setOpen((keys) => (keys.includes(key) ? keys : [...keys, key]));
            if (focusing.current || target !== event.currentTarget.querySelector("input:invalid, textarea:invalid")) return;
            focusing.current = true;
            const focus = (tries: number) => requestAnimationFrame(() => {
              if (target.checkVisibility() || !tries) {
                focusing.current = false;
                target.focus();
              } else focus(tries - 1);
            });
            focus(30);
          }}>
          <FormSection title={t("Fleet")}>
            <Field label={t("Fleet slot limit")} required>
              <Input type="number" name="slot_limit" inputMode="numeric" min={1} required value={fleet.values.slot_limit}
                onChange={(event) => fleet.set("slot_limit", event.currentTarget.value)} />
            </Field>
            <Field label={t("GitHub polling interval")} required description={t(settings.webhook_enabled
              ? "GitHub webhooks are enabled. Set polling to 0 for webhook-only discovery."
              : "GitHub webhooks are disabled. Keep polling enabled to receive jobs.")}>
              <Input name="poll_interval" placeholder="30s" maxLength={32} required value={fleet.values.poll_interval}
                onChange={(event) => fleet.set("poll_interval", event.currentTarget.value)} />
            </Field>
            <Field label={t("Default runner image")} required>
              <Input name="runner_image" className="font-mono" maxLength={256} required spellCheck={false} value={fleet.values.runner_image}
                onChange={(event) => fleet.set("runner_image", event.currentTarget.value)} />
            </Field>
          </FormSection>

          {docker && (
            <FormSection title={t("Docker workers")} description={t("SSH workers use the manager's configured SSH credentials. Outbound agents use deployment credentials.")}>
              <ul className="entry-list">
                {workers.map((worker) => {
                  // Outbound agents enroll with deployment credentials, not from the panel.
                  const agent = worker.address.startsWith("agent://") && saved.workers.some((w) => w.key === worker.key);
                  const name = worker.address || t("New worker");
                  return (
                    <li key={worker.key} className="worker-row" data-entry={"w-" + worker.key}>
                      <Field label={t("Worker address")} className="filter-grow" description={agent ? t("Read-only: set in the deployment.") : undefined}>
                        <Input className="font-mono" placeholder="local or ssh://user@host" maxLength={260} required readOnly={agent}
                          spellCheck={false} value={worker.address} onChange={(event) => setWorker(worker.key, { address: event.currentTarget.value })} />
                      </Field>
                      <Field label={t("Worker slot limit")}>
                        <Input type="number" min={1} placeholder={t("Use fleet limit")} value={worker.limit}
                          onChange={(event) => setWorker(worker.key, { limit: event.currentTarget.value })} />
                      </Field>
                      {!agent && (
                        <Button type="button" variant="secondary" size="sm" aria-label={t("Remove worker {name}", { name })}
                          onClick={() => void removeEntry(workers, worker, worker.address.trim(),
                            "Remove the worker {name} from these settings? The change applies when you save.", setWorkers, "w-", "#add-worker")}>
                          {t("Remove")}
                        </Button>
                      )}
                    </li>
                  );
                })}
              </ul>
              <div>
                <Button id="add-worker" type="button" variant="secondary" size="sm" onClick={() => {
                  const worker = { key: newKey(), address: "", limit: "" };
                  setWorkers((list) => [...list, worker]);
                  focusLater(`[data-entry="w-${worker.key}"] input`);
                }}>{t("Add worker")}</Button>
              </div>
            </FormSection>
          )}

          {docker && (
            <FormSection title={t("Worker pools")} description={images.length
              ? t("Runner OS names jobs can select with os__NAME__: {names}", { names: images.join(", ") }) : undefined}>
              <Accordion multiple value={open} onValueChange={setOpen} className="pool-list">
                {pools.map((pool) => (
                  <Accordion.Item key={pool.key} value={pool.key} data-pool={pool.key} data-entry={"p-" + pool.key}>
                    <Accordion.Trigger level={3}>{pool.name || t("New pool")}</Accordion.Trigger>
                    <Accordion.Content>
                      <Fieldset legend={<span className="sr-only">{pool.name || t("New pool")}</span>} className="pool-grid">
                        <Field label={t("Pool name")} required>
                          <Input className="font-mono" pattern="[a-z0-9][a-z0-9\-]{0,31}" required spellCheck={false} value={pool.name}
                            onChange={(event) => setPool(pool.key, { name: event.currentTarget.value })} />
                        </Field>
                        <Field label={t("CPU limit")}>
                          <Input type="number" min={0.01} step="any" value={pool.cpus} onChange={(event) => setPool(pool.key, { cpus: event.currentTarget.value })} />
                        </Field>
                        <Field label={t("Memory limit (MiB)")}>
                          <Input type="number" min={6} value={pool.memory} onChange={(event) => setPool(pool.key, { memory: event.currentTarget.value })} />
                        </Field>
                        <Field label={t("Process limit per runner")} description={t("Empty or 0 uses 16384. -1 uses the container engine's default.")}>
                          <Input type="number" inputMode="numeric" min={-1} max={maxPidsLimit} step={1} placeholder="16384" value={pool.pids}
                            onChange={(event) => setPool(pool.key, { pids: event.currentTarget.value })} />
                        </Field>
                        {/* The server refuses warm runners with a build cache or on outbound workers; its message shows on save. */}
                        <Field label={t("Warm runners per host")}>
                          <Input type="number" min={0} step={1} placeholder="0" value={pool.warm} onChange={(event) => setPool(pool.key, { warm: event.currentTarget.value })} />
                        </Field>
                        <Field label={t("Replace idle warm runners after (minutes)")}>
                          <Input type="number" min={0} step={1} placeholder="30" value={pool.warmIdle}
                            onChange={(event) => setPool(pool.key, { warmIdle: event.currentTarget.value })} />
                        </Field>
                        <Fieldset className="span-all warm-schedule" legend={t("Warm schedule")} description={t(
                          "Keep another number of warm runners per host during weekly windows. Outside them the pool keeps its warm runners per host. Days take names such as mon-fri or sat,sun, and empty means every day. A window that ends before it starts runs into the next day, and one that ends when it starts lasts 24 hours. Windows may not overlap.")}>
                          <Field label={t("Time zone")} className="warm-zone" description={t("An IANA name such as Asia/Seoul. Empty uses UTC.")}>
                            <Input className="font-mono" maxLength={64} placeholder="UTC" spellCheck={false} autoComplete="off" value={pool.timezone}
                              onChange={(event) => setPool(pool.key, { timezone: event.currentTarget.value })} />
                          </Field>
                          {pool.schedule.length > 0 && (
                            <ul className="entry-list">
                              {pool.schedule.map((entry, i) => (
                                <li key={entry.key} className="worker-row window-row" data-entry={"s-" + entry.key}>
                                  <Field label={t("Days")}>
                                    <Input className="font-mono" maxLength={64} placeholder={t("Every day")} spellCheck={false} autoComplete="off"
                                      value={entry.days} onChange={(event) => setWindow(pool.key, entry.key, { days: event.currentTarget.value })} />
                                  </Field>
                                  <Field label={t("From")} required>
                                    <Input type="time" required value={entry.from}
                                      onChange={(event) => setWindow(pool.key, entry.key, { from: event.currentTarget.value })} />
                                  </Field>
                                  <Field label={t("To")} required>
                                    <Input type="time" required value={entry.to}
                                      onChange={(event) => setWindow(pool.key, entry.key, { to: event.currentTarget.value })} />
                                  </Field>
                                  <Field label={t("Warm runners")} required>
                                    <Input type="number" inputMode="numeric" min={0} max={100} step={1} required value={entry.warm}
                                      onChange={(event) => setWindow(pool.key, entry.key, { warm: event.currentTarget.value })} />
                                  </Field>
                                  <Button type="button" variant="secondary" size="sm"
                                    aria-label={t("Remove warm schedule window {n} of {name}", { n: i + 1, name: pool.name || t("New pool") })}
                                    onClick={() => removeWindow(pool, entry)}>{t("Remove")}</Button>
                                </li>
                              ))}
                            </ul>
                          )}
                          <div>
                            <Button id={"add-window-" + pool.key} type="button" variant="secondary" size="sm" onClick={() => {
                              const entry = { key: newKey(), days: "mon-fri", from: "09:00", to: "18:00", warm: "1" };
                              setPool(pool.key, { schedule: [...pool.schedule, entry] });
                              focusLater(`[data-entry="s-${entry.key}"] input`);
                            }}>{t("Add window")}</Button>
                          </div>
                        </Fieldset>
                        <Fieldset className="span-all runner-sizes" legend={t("Runner sizes")} description={t(
                          "Jobs in this pool can pick a size with size__NAME__ in their label, after any pool__ and os__ selectors. A size replaces the pool's CPU and memory limits, and an empty field keeps the pool's. Every runner takes one slot whatever its size, so keep the largest size within what each worker can hold.")}>
                          {pool.sizes.length > 0 && (
                            <ul className="entry-list">
                              {pool.sizes.map((entry, i) => (
                                <li key={entry.key} className="worker-row size-row" data-entry={"z-" + entry.key}>
                                  <Field label={t("Size name")} required>
                                    <Input className="font-mono" pattern="[a-z0-9][a-z0-9\-]{0,31}" required spellCheck={false} autoComplete="off" value={entry.name}
                                      onChange={(event) => setSize(pool.key, entry.key, { name: event.currentTarget.value })} />
                                  </Field>
                                  <Field label={t("CPU limit")}>
                                    <Input type="number" min={0.01} step="any" placeholder={pool.cpus || t("No limit")} value={entry.cpus}
                                      onChange={(event) => setSize(pool.key, entry.key, { cpus: event.currentTarget.value })} />
                                  </Field>
                                  <Field label={t("Memory limit (MiB)")}>
                                    <Input type="number" min={6} placeholder={pool.memory || t("No limit")} value={entry.memory}
                                      onChange={(event) => setSize(pool.key, entry.key, { memory: event.currentTarget.value })} />
                                  </Field>
                                  <Button type="button" variant="secondary" size="sm"
                                    aria-label={t("Remove runner size {n} of {name}", { n: entry.name.trim() || i + 1, name: pool.name || t("New pool") })}
                                    onClick={() => removeSize(pool, entry)}>{t("Remove")}</Button>
                                </li>
                              ))}
                            </ul>
                          )}
                          <div>
                            <Button id={"add-size-" + pool.key} type="button" variant="secondary" size="sm" disabled={pool.sizes.length >= maxRunnerSizes}
                              onClick={() => {
                                const entry = { key: newKey(), name: "", cpus: "", memory: "" };
                                setPool(pool.key, { sizes: [...pool.sizes, entry] });
                                focusLater(`[data-entry="z-${entry.key}"] input`);
                              }}>{t("Add size")}</Button>
                          </div>
                        </Fieldset>
                        <Field label={t("Pool runner image")} className="span-all">
                          <Input className="font-mono" maxLength={256} placeholder={t("Use default image")} spellCheck={false} value={pool.image}
                            onChange={(event) => setPool(pool.key, { image: event.currentTarget.value })} />
                        </Field>
                        <Field label={t("Allowed runner OS")} className="span-all"
                          description={t("Comma-separated runner image catalogue names, such as ubuntu22.04, debian12")}>
                          <Input className="font-mono" maxLength={2700} placeholder={t("Allow every runner OS")} spellCheck={false} value={pool.images}
                            onChange={(event) => setPool(pool.key, { images: event.currentTarget.value })} />
                        </Field>
                        <Field label={t("Worker addresses")} className="span-half">
                          <Textarea className="font-mono" minRows={2} maxRows={8} placeholder={t("One worker address per line")} spellCheck={false}
                            value={pool.hosts} onChange={(event) => setPool(pool.key, { hosts: event.currentTarget.value })} />
                        </Field>
                        <Field label={t("Allowed repositories")} className="span-half" disabled={!pool.restrict}>
                          <Textarea className="font-mono" minRows={2} maxRows={8} placeholder={t("One OWNER/REPO per line")} spellCheck={false}
                            value={pool.repositories} onChange={(event) => setPool(pool.key, { repositories: event.currentTarget.value })} />
                        </Field>
                        {/* The server checks that each local or SSH worker can run Sysbox; its message shows on save. */}
                        <Field className="span-all" label={<>{t("Container runtime")} <Badge tone="warning">{t("Experimental")}</Badge></>}
                          description={t("Sysbox runs Docker-in-Docker without privileged mode. Each local and SSH worker in the pool needs rootful Docker with Sysbox installed, and saving checks them. An outbound worker checks its own engine when it starts a runner.")}>
                          <Select fitContent value={pool.runtime} onValueChange={(runtime) => setPool(pool.key, { runtime })} options={[
                            { value: "", label: t("Engine default") },
                            { value: "sysbox-runc", label: "sysbox-runc", description: t("Sysbox, without privileged mode") },
                          ]} />
                        </Field>
                        {/* The server checks the host names; its message shows on save. */}
                        <Field className="span-all" disabled={!pool.egress}
                          label={<>{t("Egress allowlist")} <Badge tone="warning">{t("Experimental")}</Badge></>}
                          description={t("Runners on Docker workers reach only these hosts and the GitHub endpoints they need, through a proxy on each worker. Use host names such as registry.npmjs.org or wildcards such as *.docker.io for subdomains. Docker Hub needs *.docker.io, *.docker.com and the image storage host that the proxy log names as refused.")}>
                          <Textarea className="font-mono" minRows={2} maxRows={8} placeholder={t("One host per line")} spellCheck={false}
                            value={pool.egressAllow} onChange={(event) => setPool(pool.key, { egressAllow: event.currentTarget.value })} />
                        </Field>
                        <Field label={t("Docker stores per repository and host")} disabled={!pool.dockerStore}
                          description={t("Empty uses 2. A job that finds every store in use starts with an empty one.")}>
                          <Input type="number" inputMode="numeric" min={0} max={maxDockerStores} step={1} placeholder="2" value={pool.storeVolumes}
                            onChange={(event) => setPool(pool.key, { storeVolumes: event.currentTarget.value })} />
                        </Field>
                        <Field label={t("Docker store size limit (GB)")} disabled={!pool.dockerStore}
                          description={t("Empty uses 20. A runner empties a store whose images and build cache grow past it.")}>
                          <Input type="number" inputMode="numeric" min={0} max={maxDockerStoreGB} step={1} placeholder="20" value={pool.storeMaxGB}
                            onChange={(event) => setPool(pool.key, { storeMaxGB: event.currentTarget.value })} />
                        </Field>
                        <p className="span-all text-sm text-text-hint">
                          {t("Kept Docker images follow the shared cache's write rule: runs that may not write the cache start with an empty store. A pull request job can otherwise leave images that a later default-branch job uses.")}
                        </p>
                        <p className="span-all text-sm text-text-hint">
                          {t("Warm runners start before a job arrives, on local and SSH hosts only, and cannot be combined with a shared build cache or kept Docker images.")}
                        </p>
                        <Field label={t("Keep failed runners for (minutes)")} description={t("Private repositories only. Empty or 0 removes them at once.")}>
                          <Input type="number" inputMode="numeric" min={0} max={maxKeepFailedMinutes} step={1} placeholder="0" value={pool.keepFailed}
                            onChange={(event) => setPool(pool.key, { keepFailed: event.currentTarget.value })} />
                        </Field>
                        <Field label={t("Kept failed runners per host")} description={t("Empty or 0 uses 2. Kept runners hold no slot.")}>
                          <Input type="number" inputMode="numeric" min={0} max={maxKeepFailedPerHost} step={1} placeholder="2" value={pool.keepFailedMax}
                            onChange={(event) => setPool(pool.key, { keepFailedMax: event.currentTarget.value })} />
                        </Field>
                        <p className="span-all text-sm text-text-hint">
                          {t("A kept runner still holds the job's workspace and build output, including files written from secrets, until the time runs out or an admin removes it on the Runners screen.")}
                        </p>
                        <div className="span-all pool-foot">
                          <Checkbox label={t("Run Docker-in-Docker (privileged)")} checked={pool.privileged}
                            onCheckedChange={(privileged) => setPool(pool.key, { privileged })} />
                          <Checkbox label={t("Keep a shared build cache")} checked={pool.cache} onCheckedChange={(cache) => setPool(pool.key, { cache })} />
                          <Checkbox label={t("Keep Docker images between jobs")} checked={pool.dockerStore}
                            onCheckedChange={(dockerStore) => setPool(pool.key, { dockerStore })} />
                          <Checkbox label={t("Restrict repositories")} checked={pool.restrict} onCheckedChange={(restrict) => setPool(pool.key, { restrict })} />
                          <Checkbox label={t("Limit runner egress")} checked={pool.egress} onCheckedChange={(egress) => setPool(pool.key, { egress })} />
                          <Button type="button" variant="secondary" size="sm" onClick={() => void removeEntry(pools, pool, pool.name.trim(),
                            "Remove the pool {name} from these settings? The change applies when you save.", setPools, "p-", "#add-pool")}>
                            {t("Remove pool")}
                          </Button>
                        </div>
                      </Fieldset>
                    </Accordion.Content>
                  </Accordion.Item>
                ))}
              </Accordion>
              <div>
                <Button id="add-pool" type="button" variant="secondary" size="sm" onClick={() => {
                  const pool = blankPool();
                  setPools((list) => [...list, pool]);
                  setOpen((keys) => [...keys, pool.key]);
                  focusLater(`[data-entry="p-${pool.key}"] input`);
                }}>{t("Add pool")}</Button>
              </div>
            </FormSection>
          )}

          <SaveBar count={count} onSave={save} onRevert={revert} guard={guard}
            onDiscard={() => {
              revert();
              leave.current?.();
            }} />
        </form>
      )}
      <p className="text-sm text-text-hint">{fill("Queue backups are on the {link} screen.", { link: <a href="#/admin/backups">{t("Backups")}</a> })}</p>
    </Page>
  );
}
