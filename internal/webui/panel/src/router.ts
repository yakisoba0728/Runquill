// Hash routing (panel-v3.md §4): #/screen/id/sub?query. The infrastructure, alerts and administration screens take two
// path segments (#/infra/hosts/NAME, #/admin/settings). v1 and v2 addresses are rewritten once with replaceState, so
// links in the docs, the CLI's output and old bookmarks keep working. A screen with unsaved changes can hold a leave
// guard: a move to another screen is undone and the screen is told.
import { useEffect, useRef, useSyncExternalStore } from "react";

export interface Route {
  /** The screen's id: "" for home, "jobs", or a two-segment id such as "infra/hosts". */
  screen: string;
  id?: string;
  sub?: string;
  params: URLSearchParams;
}

/** First path segments that name an area: the screen id is the area and the next segment ("infra/hosts"). */
export const areas = ["infra", "alerts", "admin"] as const;
const isArea = (segment: string) => (areas as readonly string[]).includes(segment);

/** null for a hash that is not a route (an in-page anchor); an empty hash is home. */
export function parse(hash: string): Route | null {
  if (hash === "" || hash === "#" || hash === "#/") return { screen: "", params: new URLSearchParams() };
  if (!hash.startsWith("#/")) return null;
  const at = hash.indexOf("?");
  const path = hash.slice(2, at < 0 ? undefined : at);
  let parts: string[];
  try {
    parts = path.split("/").map(decodeURIComponent);
  } catch {
    parts = [path.split("/")[0]];
  }
  const params = new URLSearchParams(at < 0 ? "" : hash.slice(at + 1));
  if (isArea(parts[0]) && parts[1]) {
    return { screen: parts[0] + "/" + parts[1], id: parts[2] || undefined, sub: parts[3] || undefined, params };
  }
  return { screen: parts[0], id: parts[1] || undefined, sub: parts[2] || undefined, params };
}

const enc = encodeURIComponent;

/** The address of a route: #/screen/id/sub?params, empty params left out. */
export function format(route: Route): string {
  const path = [...route.screen.split("/"), route.id, route.sub].filter((part) => part !== undefined && part !== "").map((part) => enc(part!));
  const params = new URLSearchParams([...route.params].filter(([, value]) => value !== ""));
  const query = params.toString();
  return "#/" + path.join("/") + (query ? "?" + query : "");
}

/** route with params changed: a null or "" value removes the param. */
export function withParams(route: Route, patch: Record<string, string | null | undefined>): Route {
  const params = new URLSearchParams(route.params);
  for (const [key, value] of Object.entries(patch)) {
    if (value == null || value === "") params.delete(key);
    else params.set(key, value);
  }
  return { ...route, params };
}

/**
 * v2 screens and where v3 shows them (panel-v3.md §4). The id, sub and query move with the screen. Also exported for
 * docs/panel.md's table and its test.
 */
export const moved: Record<string, string> = {
  overview: "",
  hosts: "infra/hosts",
  runners: "infra/runners",
  settings: "admin/settings",
  team: "admin/team",
  audit: "admin/audit",
  backups: "admin/backups",
  migrate: "admin/migrate",
};

/** An area's own address opens its first screen. */
const areaHome: Record<string, string> = { infra: "infra/hosts", alerts: "alerts/channels", admin: "admin/settings" };

/** The new address for a v1 or v2 address, or null when it is already a v3 address. */
export function legacy(route: Route, admin: boolean): string | null {
  const { screen, id, sub, params } = route;
  // v1: the item was in the query.
  if (!id) {
    const job = params.get("job");
    const runner = params.get("runner");
    const host = params.get("host");
    if (screen === "queue") return job ? "#/jobs/" + enc(job) : "#/jobs";
    if (screen === "jobs" && job) return "#/jobs/" + enc(job);
    if (screen === "runners" && runner) return "#/infra/runners/" + enc(runner);
    if (screen === "logs") return runner ? "#/infra/runners/" + enc(runner) + "/logs" : "#/infra/runners";
    if (screen === "hosts" && host) return "#/infra/hosts/" + enc(host);
    if (screen === "team" && !admin) return "#/tokens";
    if (areaHome[screen]) return format({ screen: areaHome[screen], params });
  }
  if (Object.hasOwn(moved, screen)) return format({ screen: moved[screen], id, sub, params });
  if (screen === "admin/team" && !admin) return "#/tokens";
  return null;
}

/** Where a hash lands: the route to show, and the address to replace it with when that differs. */
export function resolve(hash: string, visible: readonly string[], admin: boolean): { route: Route; redirect?: string } | null {
  const parsed = parse(hash);
  if (!parsed) return null;
  // An area's own address (#/admin) opens the first of its screens the user may open: the sample panel's administration
  // starts at backups. The rail's Administration entry links there too.
  const start = isArea(parsed.screen) && !parsed.id && visible.find((id) => id.startsWith(parsed.screen + "/"));
  if (start) {
    const target = format({ screen: start, params: parsed.params });
    return { route: parse(target)!, redirect: target };
  }
  const next = legacy(parsed, admin);
  const route = next !== null ? parse(next)! : parsed;
  if (visible.includes(route.screen)) return next !== null ? { route, redirect: next } : { route };
  const first = format({ screen: visible[0], params: new URLSearchParams() });
  return { route: parse(first)!, redirect: first };
}

// The store: hashchange, plus our own replaceState calls (which fire no event). The hash shown is the accepted one, not
// location.hash: setting location.hash changes it at once while hashchange (and the leave guard) comes a task later.
const listeners = new Set<() => void>();
const emit = () => listeners.forEach((fn) => fn());
let focusPending = false;
let visits = 0;
let accepted = location.hash;
let shown = parse(accepted)?.screen;
let guard: ((retry: () => void) => void) | null = null;
let bypass = false;

function subscribe(fn: () => void) {
  listeners.add(fn);
  if (listeners.size === 1) addEventListener("hashchange", onHashChange);
  return () => {
    listeners.delete(fn);
    if (!listeners.size) removeEventListener("hashchange", onHashChange);
  };
}

/** True when a move from one address to another changes the screen (opening a detail or a filter does not). */
export function changesScreen(from: string | undefined, to: string) {
  const next = parse(to)?.screen;
  return next !== undefined && next !== from;
}

// The page heading takes focus only when the screen changes, so opening or closing a SplitView detail keeps the
// focus the SplitView gives it.
function onHashChange() {
  const target = location.hash;
  if (guard && !bypass && changesScreen(shown, target)) {
    // Blocked (a link, the palette or Back): put the address back and let the screen offer a way on.
    history.replaceState(history.state, "", accepted || location.pathname + location.search);
    guard(() => {
      bypass = true;
      location.hash = target;
    });
    return;
  }
  bypass = false;
  if (changesScreen(shown, target)) focusPending = true;
  accepted = target;
  shown = parse(target)?.screen ?? shown;
  visits++;
  emit();
}

/**
 * While blocked, leaving for another screen is undone and onBlocked gets retry(), which leaves anyway (call it after
 * dropping the changes). The design's SaveBar guard (§3.6): no confirm dialog.
 */
export function useLeaveGuard(blocked: boolean, onBlocked: (retry: () => void) => void) {
  const latest = useRef(onBlocked);
  latest.current = onBlocked;
  useEffect(() => {
    if (!blocked) return;
    const entry = (retry: () => void) => latest.current(retry);
    guard = entry;
    return () => {
      if (guard === entry) guard = null;
    };
  }, [blocked]);
}

export const useHash = () => useSyncExternalStore(subscribe, () => accepted);
/** Moves on every navigation, also when the same address is opened again. */
export const useVisit = () => useSyncExternalStore(subscribe, () => visits);

/** Opens a route; the same address again re-focuses it. replace changes the address without a history entry. */
export function navigate(hash: string, { replace = false } = {}) {
  if (replace) {
    history.replaceState(history.state, "", hash);
    accepted = hash;
    shown = parse(hash)?.screen ?? shown;
    emit();
  } else if (accepted === hash) {
    focusPending = true;
    visits++;
    emit();
  } else {
    location.hash = hash;
  }
}

/** Changes the current address's params without a history entry (filters, tabs). */
export function setParams(patch: Record<string, string | null | undefined>) {
  const route = parse(accepted);
  if (route) navigate(format(withParams(route, patch)), { replace: true });
}

/** For the page heading: true once after a navigation, so the new screen takes focus (not on first load). */
export function takeFocus() {
  const pending = focusPending;
  focusPending = false;
  return pending;
}
