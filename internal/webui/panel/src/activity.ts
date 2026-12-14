// The home activity feed (panel-v3.md §5.1): events made from the changes between snapshots and from the incident
// summary, newest first, the last 50. The first snapshot seeds it with what it already tells: open incidents, running
// jobs and jobs cleaned up recently, at the times they happened. It listens from the first time home loads, so moving
// to another screen and back keeps what it saw.
import { useSyncExternalStore } from "react";
import { live } from "./live";
import type { Job, Snapshot } from "./types";

export interface Activity {
  id: string;
  /** ms since epoch. */
  at: number;
  tone: "neutral" | "accent" | "success" | "warning" | "danger";
  /** English i18n key and its values. */
  text: string;
  values: Record<string, string | number>;
  href?: string;
}

export const limit = 50;
const enc = encodeURIComponent;
const time = (value: string | null | undefined, fallback: number) => (value ? Date.parse(value) || fallback : fallback);

const jobKey = (job: Job) => String(job.id);

/** The events between two snapshots (prev null: the seed). at is the moment the change was seen. */
export function diff(prev: Snapshot | null, next: Snapshot, at: number): Activity[] {
  const out: Activity[] = [];
  const add = (activity: Omit<Activity, "at"> & { at?: number }) => out.push({ at, ...activity });
  const job = (j: Job) => ({ id: j.id, repo: j.repository });
  const href = (j: Job) => "#/jobs/" + j.id;
  const nextJobs = new Map((next.fleet?.jobs ?? []).map((j) => [jobKey(j), j]));
  const nextIncidents = next.incidents?.recent ?? [];
  if (!prev) {
    for (const incident of nextIncidents) {
      add({ id: "incident-open:" + incident.id, at: time(incident.opened_at, at), tone: incident.severity === "critical" ? "danger" : "warning",
        text: "Incident opened: {title}", values: { title: incident.title, scope: incident.scope }, href: "#/incidents/" + incident.id });
    }
    for (const j of nextJobs.values()) {
      if (j.status === "RUNNING" && j.timing?.github_started_at) {
        add({ id: "job-start:" + j.id, at: time(j.timing.github_started_at, at), tone: "accent", text: "Job #{id} started in {repo}", values: job(j), href: href(j) });
      }
    }
    for (const j of next.recent ?? []) {
      add({ id: "job-clean:" + j.id, at: time(j.cleaned_at ?? j.finished_at, at), tone: "success", text: "Job #{id} finished and its runner was removed", values: job(j), href: href(j) });
    }
    return out;
  }
  const prevJobs = new Map((prev.fleet?.jobs ?? []).map((j) => [jobKey(j), j]));
  for (const [key, j] of nextJobs) {
    const before = prevJobs.get(key);
    if (!before && (j.status === "WAITING" || j.status === "RETRY")) {
      add({ id: "job-queue:" + j.id + ":" + at, tone: "neutral", text: "Job #{id} queued in {repo}", values: job(j), href: href(j) });
    } else if (j.status === "RUNNING" && before?.status !== "RUNNING") {
      add({ id: "job-start:" + j.id + ":" + at, tone: "accent", text: "Job #{id} started in {repo}", values: job(j), href: href(j) });
    } else if (j.status === "RETRY" && before && before.status !== "RETRY") {
      add({ id: "job-retry:" + j.id + ":" + at, tone: "warning", text: "Job #{id} is waiting to retry", values: job(j), href: href(j) });
    } else if (j.status === "OFFLINE" && before?.status !== "OFFLINE") {
      add({ id: "job-offline:" + j.id + ":" + at, tone: "danger", text: "Job #{id} is assigned to a disconnected host", values: job(j), href: href(j) });
    }
  }
  for (const [key, j] of prevJobs) {
    if (!nextJobs.has(key)) add({ id: "job-gone:" + j.id + ":" + at, tone: "success", text: "Job #{id} left the queue", values: job(j), href: href(j) });
  }
  const prevHosts = new Map((prev.fleet?.hosts ?? []).map((h) => [h.name, h]));
  for (const host of next.fleet?.hosts ?? []) {
    const before = prevHosts.get(host.name);
    if (!before || before.status === host.status) continue;
    const values = { host: host.name };
    const hostHref = "#/infra/hosts/" + enc(host.name);
    if (host.status === "UP") add({ id: "host-up:" + host.name + ":" + at, tone: "success", text: "{host} is back online", values, href: hostHref });
    else if (host.status === "OFFLINE") add({ id: "host-off:" + host.name + ":" + at, tone: "danger", text: "{host} is offline", values, href: hostHref });
    else if (host.status === "UNAVAILABLE") add({ id: "host-na:" + host.name + ":" + at, tone: "danger", text: "{host} is unavailable", values, href: hostHref });
  }
  const prevIncidents = new Map((prev.incidents?.recent ?? []).map((i) => [i.id, i]));
  for (const incident of nextIncidents) {
    if (!prevIncidents.has(incident.id)) {
      add({ id: "incident-open:" + incident.id, at: time(incident.opened_at, at), tone: incident.severity === "critical" ? "danger" : "warning",
        text: "Incident opened: {title}", values: { title: incident.title, scope: incident.scope }, href: "#/incidents/" + incident.id });
    } else if (incident.acked && !prevIncidents.get(incident.id)!.acked) {
      add({ id: "incident-ack:" + incident.id, tone: "neutral", text: "Incident acknowledged: {title}", values: { title: incident.title, scope: incident.scope }, href: "#/incidents/" + incident.id });
    }
  }
  const nextIds = new Set(nextIncidents.map((i) => i.id));
  // The summary lists the five newest open incidents: one that left it while fewer than five are open was resolved.
  if ((next.incidents?.open ?? 0) < 5) {
    for (const [id, incident] of prevIncidents) {
      if (!nextIds.has(id)) add({ id: "incident-resolved:" + id, tone: "success", text: "Incident resolved: {title}", values: { title: incident.title, scope: incident.scope }, href: "#/incidents/" + id });
    }
  }
  return out;
}

/** Newest first, one entry per id, at most `limit`. */
export function merge(list: Activity[], added: Activity[]): Activity[] {
  const seen = new Set<string>();
  return [...added, ...list].filter((item) => !seen.has(item.id) && seen.add(item.id)).sort((a, b) => b.at - a.at).slice(0, limit);
}

let items: Activity[] = [];
let last: Snapshot | null = null;
const listeners = new Set<() => void>();

function receive() {
  const snapshot = live.get().snapshot;
  if (!snapshot || snapshot === last) return;
  const added = diff(last, snapshot, Date.now());
  last = snapshot;
  if (!added.length) return;
  items = merge(items, added);
  listeners.forEach((listener) => listener());
}

let started = false;
function start() {
  if (started) return;
  started = true;
  receive();
  live.subscribe(receive);
}

export function useActivity() {
  start();
  return useSyncExternalStore((listener) => {
    listeners.add(listener);
    return () => void listeners.delete(listener);
  }, () => items);
}

/** For tests: forget what was seen. */
export function resetActivity() {
  items = [];
  last = null;
}
