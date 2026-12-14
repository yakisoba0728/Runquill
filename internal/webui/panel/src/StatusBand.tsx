// The status band (panel-v3.md §3): the fleet's health in one line under the top bar. GitHub, webhook and poll
// freshness, hosts online, the last backup and the alert channels, with the notifications that failed or were dropped. Only items with a problem take a colour, each with a
// shape and words as well, and each opens the screen that explains it. On a phone it folds to "All healthy" or
// "2 problems", with the items behind a button.
import { StatusDot } from "@yakihyuk0728/stratum-ui";
import { useId, useMemo, useState, type ReactNode } from "react";
import { relative, useNow } from "./format";
import { workerState } from "./fleet";
import { t } from "./i18n";
import { useLive } from "./live";
import { useRequest } from "./request";
import type { NotifyDeliveryPage, Snapshot } from "./types";

type Tone = "neutral" | "warning" | "danger";

export interface BandItem {
  key: string;
  tone: Tone;
  /** Already translated. */
  text: ReactNode;
  href?: string;
}

interface BackupStatus {
  scheduled: boolean;
  interval_seconds?: number;
  last?: { last_attempt?: string; last_success?: string; error?: string };
}

interface Channel {
  enabled: boolean;
  needs_secret: boolean;
}

const minutes = (at: string | undefined, now: number) => (at ? (now - Date.parse(at)) / 60_000 : Infinity);

/** A poll older than this is stale: the default interval is 30 seconds, and a stuck poller stops updating last_poll. */
export const stalePollMinutes = 5;

/** The snapshot's items: GitHub, freshness and hosts. */
export function fleetItems(snapshot: Snapshot | null, now: number): BandItem[] {
  if (!snapshot) return [];
  const items: BandItem[] = [];
  const connected = !!(snapshot.last_webhook || snapshot.last_poll);
  const github = "#/?section=github-connection";
  items.push(snapshot.poll_failed ? { key: "github", tone: "danger", text: t("GitHub poll failing"), href: github }
    : connected ? { key: "github", tone: "neutral", text: t("GitHub connected"), href: github }
      : { key: "github", tone: "warning", text: t("GitHub not verified"), href: github });
  const parts: string[] = [];
  if (snapshot.webhook) parts.push(snapshot.last_webhook ? t("Webhook {time}", { time: relative(snapshot.last_webhook, now) }) : t("No webhook yet"));
  if (snapshot.polling) parts.push(snapshot.last_poll ? t("Poll {time}", { time: relative(snapshot.last_poll, now) }) : t("No poll yet"));
  if (parts.length) {
    const stale = snapshot.polling && minutes(snapshot.last_poll, now) > stalePollMinutes;
    items.push({ key: "freshness", tone: stale ? "warning" : "neutral", text: parts.join(" · "), href: github });
  }
  const hosts = snapshot.fleet?.hosts ?? [];
  if (hosts.length) {
    const up = hosts.filter((host) => ["UP", "CORDONED"].includes(workerState(host))).length;
    items.push({ key: "hosts", tone: up < hosts.length ? "danger" : "neutral", text: t("Hosts {up}/{total} online", { up, total: hosts.length }), href: "#/infra/hosts" });
  }
  return items;
}

export function backupItem(status: BackupStatus | undefined, now: number): BandItem | null {
  if (!status) return null;
  const href = "#/admin/backups";
  if (!status.scheduled) return { key: "backup", tone: "neutral", text: t("Scheduled backups off"), href };
  const last = status.last ?? {};
  if (last.error && (!last.last_success || (last.last_attempt ?? "") > last.last_success)) {
    return { key: "backup", tone: "danger", text: t("Last backup failed"), href };
  }
  // The run is kept in memory: after a restart there is no run until the next scheduled one.
  if (!last.last_success) return { key: "backup", tone: "neutral", text: t("Scheduled backups on"), href };
  const late = minutes(last.last_success, now) > 2 * (status.interval_seconds ?? 86400) / 60;
  return { key: "backup", tone: late ? "warning" : "neutral", text: t("Backup {time}", { time: relative(last.last_success, now) }), href };
}

/** Deliveries that failed or were dropped within this many minutes count against the channels. */
export const failedWithinMinutes = 60;

/** The deliveries of a page that failed or were dropped in the last hour. */
export const recentFailures = (page: NotifyDeliveryPage | undefined, now: number) =>
  (page?.deliveries ?? []).filter((delivery) => ["failed", "dropped"].includes(delivery.status) && minutes(delivery.updated_at, now) <= failedWithinMinutes).length;

/** failed: deliveries that failed or were dropped lately (recentFailures); they open the delivery log when there is one. */
export function channelItem(channels: Channel[] | undefined, href?: string, failed = 0, log?: string): BandItem | null {
  if (!channels) return null;
  const enabled = channels.filter((channel) => channel.enabled);
  if (enabled.some((channel) => channel.needs_secret)) return { key: "alerts", tone: "danger", text: t("An alert channel needs its secret"), href };
  if (failed) return { key: "alerts", tone: "warning", text: failed === 1 ? t("1 alert not delivered in the last hour") : t("{n} alerts not delivered in the last hour", { n: failed }), href: log ?? href };
  if (!enabled.length) return { key: "alerts", tone: "neutral", text: t("No alert channels"), href };
  return { key: "alerts", tone: "neutral", text: t("Alert channels: {n}", { n: enabled.length }), href };
}

const word: Record<Tone, string> = { neutral: "Healthy", warning: "Warning", danger: "Problem" };

function Item({ item }: { item: BandItem }) {
  const mark = <StatusDot size="sm" tone={item.tone} mark={item.tone === "neutral" ? "dot" : "shape"} label={item.tone === "neutral" ? "" : t(word[item.tone])} />;
  const body = <>{mark}<span>{item.text}</span></>;
  return item.href ? <a className="band-item" data-tone={item.tone} href={item.href}>{body}</a> : <span className="band-item" data-tone={item.tone}>{body}</span>;
}

/** admin: the backup and channel items, which need administrator access (the sample panel shows them too). */
export function StatusBand({ admin, alertsHref }: { admin: boolean; alertsHref?: string }) {
  // The delivery log is the alerts area's tab: there when the channels tab is.
  const log = alertsHref ? "#/alerts/deliveries" : undefined;
  const snapshot = useLive((s) => s.snapshot);
  const now = useNow();
  // Read on load and every five minutes; they change rarely, and the band only needs the gist.
  const backups = useRequest<BackupStatus>(admin ? "./api/backups/status" : null, { poll: () => 300_000 });
  const channels = useRequest<Channel[]>(admin ? "./api/notify/channels" : null, { poll: () => 300_000 });
  const failures = useRequest<NotifyDeliveryPage>(admin ? "./api/notify/deliveries?status=failed,dropped&limit=50" : null, { poll: () => 300_000 });
  const items = useMemo(() => [
    ...fleetItems(snapshot, now),
    backupItem(backups.data, now),
    channelItem(channels.data, alertsHref, recentFailures(failures.data, now), log),
  ].filter((item): item is BandItem => !!item), [snapshot, now, backups.data, channels.data, failures.data, alertsHref, log]);
  const problems = items.filter((item) => item.tone !== "neutral").length;
  const [open, setOpen] = useState(false);
  const list = useId();
  if (!items.length) return null;
  return (
    <nav className="status-band" aria-label={t("Fleet health")} data-open={open || undefined}>
      <button type="button" className="band-summary" aria-expanded={open} aria-controls={list} onClick={() => setOpen(!open)}>
        <StatusDot size="sm" tone={problems ? (items.some((item) => item.tone === "danger") ? "danger" : "warning") : "success"} mark="shape" label="" />
        <span>{problems === 1 ? t("1 problem") : problems ? t("{n} problems", { n: problems }) : t("All healthy")}</span>
      </button>
      <ul id={list} className="band-items">
        {items.map((item) => <li key={item.key}><Item item={item} /></li>)}
      </ul>
    </nav>
  );
}
