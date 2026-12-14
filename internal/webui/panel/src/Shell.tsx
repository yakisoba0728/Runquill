// The v3 shell (panel-v3.md §3): the rail nav with counts, the top bar (screen title, global time range, live status,
// incident bell, command palette, user menu), the status band, the phone tab bar, notices, the sample-panel band and the
// current screen. v2 screens run inside it unchanged (§11).
import {
  AppShell, Badge, BottomNav, CommandPalette, IconButton, Kbd, Menu, Nav, Popover, Select, StatusDot, TimeRangePicker, Toaster, toast,
  Tooltip, type CommandItem,
} from "@yakihyuk0728/stratum-ui";
import { Suspense, useEffect, useLayoutEffect, useMemo, useRef, useState, useSyncExternalStore, type ReactNode } from "react";
import { request, type ApiError } from "./api";
import { attention } from "./attention";
import { useCurrentCommands } from "./commands";
import { Ago, Notice, ScreenBoundary, ScreenSkeleton, UpdatedAgo } from "./components";
import type { Sample, Scenario } from "./demo";
import { ConfirmHost } from "./dialogs";
import { pendingJob, summary } from "./fleet";
import { useNow } from "./format";
import { fill, language, serverText, t } from "./i18n";
import { icons } from "./icons";
import { byUrgency, incidentHref, incidentTitle, severityLabel, severityTone } from "./incidents";
import { live, useLive, type Connection } from "./live";
import { navigate, parse, resolve, setParams, useHash, type Route } from "./router";
import { hasRole, screenHref, visibleScreens, type Screen } from "./routes";
import { StatusBand } from "./StatusBand";
import { languageURL, setTheme, useTheme, type Theme } from "./theme";
import { oldest, quickRanges, rangeParams, syncRange, timeRange, useTimeRange, type TimeRange } from "./timerange";
import type { Snapshot, User } from "./types";

// Polling is the fallback when the event stream cannot stay open: updates still arrive, every few seconds, so it is not
// a warning, but it is not the green of a live stream either.
const status: Record<Connection, [string, "neutral" | "accent" | "success" | "warning" | "danger"]> = {
  connecting: ["Connecting", "neutral"],
  live: ["Live", "success"],
  polling: ["Polling", "accent"],
  reconnecting: ["Reconnecting", "warning"],
  lost: ["Connection lost", "danger"],
  hidden: ["Paused while hidden", "neutral"],
  sample: ["Sample data", "neutral"],
};

const mac = /mac|iphone|ipad/i.test(navigator.platform || navigator.userAgent);

function Updated() {
  const at = useLive((s) => s.snapshot?.sampled_at);
  return at ? <span className="live-age"><UpdatedAgo at={at} /></span> : null;
}

/** G4: connection state (announced only when it changes) and the snapshot's age (not announced). */
function LiveStatus() {
  const [label, tone] = status[useLive((s) => s.connection)];
  return (
    <div className="live-status">
      <Badge tone={tone} dot><span role="status">{t(label)}</span></Badge>
      <Updated />
    </div>
  );
}

function Countdown({ at }: { at: number }) {
  const now = useNow();
  return <span className="tabular-nums">{Math.max(0, Math.ceil((at - now) / 1000))}</span>;
}

/** Above the page: lost connection (not a live region: its countdown would be read every second), server problems. */
function Notices() {
  const connection = useLive((s) => s.connection);
  const retryAt = useLive((s) => s.retryAt);
  const hasSnapshot = useLive((s) => !!s.snapshot);
  const dockerError = useLive((s) => s.snapshot?.fleet?.docker_error);
  const pollFailed = useLive((s) => !!s.snapshot?.poll_failed);
  if (connection !== "lost" && !dockerError && !pollFailed) return null;
  return (
    <div className="notices">
      {connection === "lost" && (
        <Notice tone="danger">{fill(hasSnapshot ? "Connection lost. Retrying in {n}s. Showing the last available snapshot."
          : "Connection lost. Retrying in {n}s.", { n: <Countdown at={retryAt} /> })}</Notice>
      )}
      {dockerError && <Notice role="status">{serverText(dockerError)}</Notice>}
      {pollFailed && <Notice role="status">{t("The latest GitHub poll failed. Check the manager logs.")}</Notice>}
    </div>
  );
}

function DemoBand({ sample }: { sample: Sample }) {
  // main.tsx puts the first scenario's snapshot in before the first render.
  const [scenario, setScenario] = useState<Scenario>("first");
  const note = useMemo(() => sample(scenario).note, [sample, scenario]);
  return (
    <div className="demo-band">
      <Select
        size="sm"
        aria-label={t("Scenario")}
        value={scenario}
        onValueChange={(value) => {
          const next = sample(value as Scenario);
          setScenario(value as Scenario);
          live.sample(next.snapshot);
          navigate(next.focus);
        }}
        options={[{ value: "first", label: t("First job") }, { value: "missed", label: t("Webhook missed") }, { value: "offline", label: t("Worker offline") }]}
      />
      <span className="text-sm text-text-hint">{t(note)}</span>
      <a className="text-sm" href="https://github.com/yakisoba0728/Runquill#install-a-public-release" target="_blank" rel="noopener noreferrer">{t("Install Runquill")}</a>
    </div>
  );
}

async function signOut() {
  try {
    await request("./api/logout", { method: "POST" });
    location.assign("./");
  } catch (error) {
    if ((error as ApiError).status !== 401) toast((error as ApiError).message, { tone: "danger" });
  }
}

async function signOutOthers() {
  try {
    await request("./api/logout/others", { method: "POST" });
    toast(t("Other sessions signed out."), { tone: "success" });
  } catch (error) {
    toast((error as ApiError).message, { tone: "danger" });
  }
}

const roleNames = { viewer: "Viewer", operator: "Operator", admin: "Admin" } as const;

/** A job number typed into the palette: "4821" or "#4821". */
export const typedJob = (search: string) => /^#?(\d{1,15})$/.exec(search.trim())?.[1];

/**
 * The palette's jumps to runners, waiting jobs and hosts, and to any job by number: listed only once something is typed
 * (an empty palette would list hundreds), at most 50, after the commands that match.
 */
export function jumps(snapshot: Snapshot | null, search: string): CommandItem[] {
  const query = search.trim().toLowerCase();
  if (!query) return [];
  const job = typedJob(query);
  const list: CommandItem[] = job ? [{
    id: "job-number:" + job, group: t("Job"), label: t("Open job #{id}", { id: job }), onSelect: () => navigate("#/jobs/" + job),
  }] : [];
  const matches = (...texts: string[]) => texts.some((text) => text.toLowerCase().includes(query.replace(/^#/, "")));
  for (const r of snapshot?.runner_inventory ?? []) {
    if (r.runtime_state === "running" && matches(r.name)) {
      list.push({ id: "runner:" + r.name, group: t("Runner"), label: r.name, onSelect: () => navigate("#/infra/runners/" + encodeURIComponent(r.name)) });
    }
  }
  for (const j of (snapshot?.fleet?.jobs ?? []).filter(pendingJob)) {
    if (String(j.id) !== job && matches(j.repository + " #" + j.id)) {
      list.push({ id: "job:" + j.id, group: t("Waiting job"), label: j.repository + " #" + j.id, onSelect: () => navigate("#/jobs/" + j.id) });
    }
  }
  for (const h of snapshot?.fleet?.hosts ?? []) {
    if (matches(h.name)) list.push({ id: "host:" + h.name, group: t("Host"), label: h.name, onSelect: () => navigate("#/infra/hosts/" + encodeURIComponent(h.name)) });
  }
  return list.slice(0, 50);
}

/** The top bar's range: the quick ranges of §3 and the picker's own fields; a change also goes into the address. */
function RangePicker({ timed }: { timed: boolean }) {
  const range = useTimeRange();
  const change = (next: TimeRange) => {
    timeRange.set(next);
    if (timed) setParams(rangeParams(next));
  };
  return (
    <TimeRangePicker className="topbar-range" size="sm" value={range} onValueChange={change} min={oldest} max="now"
      presets={quickRanges.map((short) => ({ from: "now-" + short, to: "now" }))} aria-label={t("Time range")} />
  );
}

/** The bell: how many incidents are open, and the five most recent in a popover. */
function IncidentBell() {
  const summary = useLive((s) => s.snapshot?.incidents);
  const open = summary?.open ?? 0;
  const recent = useMemo(() => byUrgency(summary?.recent ?? []), [summary]);
  const tone = summary?.severity ? severityTone[summary.severity] : "neutral";
  const label = open ? t("Incidents: {n} open", { n: open }) : t("Incidents: none open");
  return (
    <Popover
      align="end"
      aria-label={t("Recent incidents")}
      trigger={(
        <button type="button" className="topbar-button bell" aria-label={label} data-tone={open ? tone : undefined}>
          {icons.bell}
          {open > 0 && <span className="bell-count tabular-nums" aria-hidden>{open > 99 ? "99+" : open}</span>}
        </button>
      )}
      content={(
        <div className="bell-panel">
          <p className="bell-head">{open ? t("{n} open incidents", { n: open }) : t("No open incidents")}</p>
          {recent.length > 0 && (
            <ul className="bell-list">
              {recent.map((incident) => (
                <li key={incident.id}>
                  <Popover.Close>
                    <a href={incidentHref(incident.id)}>
                      <StatusDot tone={severityTone[incident.severity]} mark="shape" label={t(severityLabel[incident.severity])} />
                      <span className="bell-title">{incidentTitle(incident)}</span>
                      <span className="bell-meta"><Ago at={incident.opened_at} />{!incident.acked && <> · {t("Not acknowledged")}</>}</span>
                    </a>
                  </Popover.Close>
                </li>
              ))}
            </ul>
          )}
          <Popover.Close><a className="text-sm" href="#/incidents">{t("All incidents")}</a></Popover.Close>
        </div>
      )}
    />
  );
}

function UserMenu({ user }: { user: User | null }) {
  const theme = useTheme();
  const other = language === "ko" ? "en" : "ko";
  return (
    <Menu
      align="end"
      trigger={(
        <button type="button" className="topbar-button user-button" aria-label={user ? t("Account: @{login}, {role}", { login: user.login, role: t(roleNames[user.role]) }) : t("Preferences")}>
          {icons.user}
          <span className="user-name">{user ? "@" + user.login : t("Preferences")}</span>
        </button>
      )}
    >
      {user && <Menu.Label>{"@" + user.login + " · " + t(roleNames[user.role])}</Menu.Label>}
      {user && <Menu.Item onSelect={() => navigate("#/tokens")}>{t("API tokens")}</Menu.Item>}
      {user && <Menu.Separator />}
      <Menu.Item lang={other} onSelect={() => location.assign(languageURL(other))}>{other === "en" ? "English" : "한국어"}</Menu.Item>
      <Menu.Separator />
      <Menu.Label>{t("Appearance")}</Menu.Label>
      <Menu.RadioGroup value={theme} onValueChange={(value) => setTheme(value as Theme)}>
        <Menu.RadioItem value="system">{t("System")}</Menu.RadioItem>
        <Menu.RadioItem value="light">{t("Light")}</Menu.RadioItem>
        <Menu.RadioItem value="dark">{t("Dark")}</Menu.RadioItem>
      </Menu.RadioGroup>
      <Menu.Separator />
      <Menu.Item onSelect={() => window.open("https://github.com/yakisoba0728/Runquill", "_blank", "noopener,noreferrer")}>{t("Source on GitHub")}</Menu.Item>
      {user && <Menu.Separator />}
      {user && <Menu.Item onSelect={() => void signOutOthers()}>{t("Sign out other sessions")}</Menu.Item>}
      {user && <Menu.Item onSelect={() => void signOut()}>{t("Sign out")}</Menu.Item>}
    </Menu>
  );
}

// The rail's labelled sections; the administration screens follow under a hairline as one entry (§3, §5.8).
const sections = ["Operations", "Observability"] as const;

/** The rail's remembered width (a per-browser convenience). */
const railKey = "runquill-rail";
const savedRail = () => {
  try {
    return localStorage.getItem(railKey) === "1";
  } catch {
    return false;
  }
};

/** The screen a nav entry marks as current: the alert tabs share one entry, and so do the administration screens. */
const navId = (screen: Screen) => (screen.id.startsWith("alerts/") ? "alerts/channels" : screen.section === "Administration" ? "admin" : screen.id);

const phoneQuery = "(max-width: 900px)";
function subscribePhone(listener: () => void) {
  const list = matchMedia(phoneQuery);
  list.addEventListener("change", listener);
  return () => list.removeEventListener("change", listener);
}
/** Stratum's drawer layout (AppShell's PHONE). */
const usePhone = () => useSyncExternalStore(subscribePhone, () => matchMedia(phoneQuery).matches);

export function Shell({ user, sample }: { user: User | null; sample?: Sample }) {
  const phone = usePhone();
  const demo = !!sample;
  const visible = useMemo(() => visibleScreens(user, demo), [user, demo]);
  const ids = useMemo(() => visible.map((screen) => screen.id), [visible]);
  const hash = useHash();
  const resolved = useMemo(() => resolve(hash, ids, hasRole(user, "admin")), [hash, ids, user]);
  // An in-page anchor (resolved null) keeps the screen that was showing.
  const last = useRef<Route>(parse(screenHref(ids[0]))!);
  if (resolved) last.current = resolved.route;
  const route = last.current;
  const screen = visible.find((candidate) => candidate.id === route.screen) ?? visible[0];
  useLayoutEffect(() => {
    if (resolved?.redirect) return navigate(resolved.redirect, { replace: true });
    // A timed screen's address names the global range: a shared link sets it, otherwise the address takes it (§3).
    if (resolved && screen.timed) {
      const patch = syncRange(resolved.route.params);
      if (patch) setParams(patch);
    }
  }, [resolved, screen]);
  // A role read again from /api/me (session.ts): say so; the screen remounts below, so its controls follow the role.
  const role = user?.role;
  const shownRole = useRef(role);
  useEffect(() => {
    if (role && shownRole.current && role !== shownRole.current) toast(t("Your role changed to {role}.", { role: t(roleNames[role]) }), { tone: "info" });
    shownRole.current = role;
  }, [role]);

  const snapshot = useLive((s) => s.snapshot);
  const counts = useMemo(() => summary(snapshot), [snapshot]);
  const alerts = useMemo(() => attention(snapshot).length, [snapshot]);
  const incidents = snapshot?.incidents;
  const down = counts ? counts.hostsOffline + counts.hostsUnavailable : 0;
  const count = (n: number | undefined, label: string, tone?: "warning" | "danger" | "info") => n ? (
    <><Badge tone={tone === "info" ? "accent" : tone} count>{n}</Badge><span className="sr-only"> {t(label)}</span></>
  ) : null;
  const badges: Record<string, ReactNode> = {
    "": count(alerts, "need attention", "warning"),
    jobs: count(counts?.queued, "queued"),
    "infra/runners": count(counts?.running, "running"),
    "infra/hosts": count(down, "offline", "danger"),
    incidents: count(incidents?.open, "open", incidents?.severity ? severityTone[incidents.severity] : undefined),
  };

  const other = language === "ko" ? "en" : "ko";
  const [palette, setPalette] = useState(false);
  const [drawer, setDrawer] = useState(false);
  const [rail, setRail] = useState(savedRail);
  const changeRail = (next: boolean) => {
    setRail(next);
    try {
      localStorage.setItem(railKey, next ? "1" : "0");
    } catch {}
  };
  useEffect(() => {
    // "/" outside text fields opens the palette too (⌘K / Ctrl+K is the palette's own).
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "/" || event.defaultPrevented || event.isComposing || event.metaKey || event.ctrlKey || event.altKey) return;
      const target = event.target;
      if (target instanceof Element && target.closest("input, textarea, select, [contenteditable], dialog, [role=listbox], [role=menu]")) return;
      event.preventDefault();
      setPalette(true);
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, []);

  const screenCommands = useCurrentCommands();
  const items = useMemo(() => {
    // Each entry also matches its English wording, so "hosts" finds 호스트 in the Korean panel.
    const english = (text: string, values: Record<string, string> = {}) => text.replace(/\{([a-z]+)\}/g, (token, key) => values[key] ?? token);
    // The screen's own commands first, under its name.
    const list: CommandItem[] = screenCommands.map((c) => ({
      id: "screen-command:" + c.id, group: t(screen.title), label: t(c.label, c.values), keywords: [english(c.label, c.values)], onSelect: c.run,
    }));
    list.push(...visible.filter((s) => s.section || s.id === "tokens").map((s) => ({
      id: "screen:" + s.id, group: t("Screen"), label: t("Go to {screen}", { screen: t(s.title) }),
      keywords: [english("Go to {screen}", { screen: s.title })], onSelect: () => navigate(screenHref(s.id)),
    })));
    const command = (id: string, group: string, label: string, onSelect: () => void) =>
      list.push({ id, group: t(group), label: t(label), keywords: [label], onSelect });
    command("language", "Language", other === "en" ? "Switch to English" : "Switch to Korean", () => location.assign(languageURL(other)));
    command("theme:system", "Appearance", "Use the system theme", () => setTheme("system"));
    command("theme:light", "Appearance", "Use the light theme", () => setTheme("light"));
    command("theme:dark", "Appearance", "Use the dark theme", () => setTheme("dark"));
    if (!demo) {
      command("refresh", "Panel", "Refresh now", () => void live.refresh());
      command("signout", "Panel", "Sign out", () => void signOut());
    }
    return list;
  }, [visible, demo, other, screenCommands, screen]);
  // Jumps come from onSearch, which Stratum calls only with the search text: read the snapshot it should search here.
  const latest = useRef(snapshot);
  latest.current = snapshot;

  const current = navId(screen);
  const groups = sections.map((section) => [section, visible.filter((s) => s.section === section)] as const).filter(([, list]) => list.length);
  // Administration opens the first of its screens the user may open; the screens link to each other (§5.8).
  const admin = visible.find((s) => s.section === "Administration");
  const sidebar = (
    <Nav>
      <Nav.Brand href="#/" mark={<span className="brand-mark" aria-hidden>R</span>}>runquill</Nav.Brand>
      <Nav.List>
        {groups.map(([section, list]) => (
          <Nav.Section key={section} label={t(section)} defaultOpen>
            {list.map((s) => (
              <Nav.Item key={s.id} label={t(s.title)} icon={icons[s.icon]} href={screenHref(s.id)} current={s.id === current} badge={badges[s.id]} />
            ))}
          </Nav.Section>
        ))}
        {admin && (
          <div className="nav-area">
            <Nav.Item label={t("Administration")} icon={icons.settings} href="#/admin" current={current === "admin"} />
          </div>
        )}
      </Nav.List>
      <Nav.Footer>
        <Nav.RailToggle collapseLabel={t("Collapse navigation")} expandLabel={t("Expand navigation")} />
      </Nav.Footer>
    </Nav>
  );

  // The phone tab bar (≤520px, §3): home, jobs, incidents, infrastructure, and more (the drawer).
  const tab = (id: string) => visible.find((s) => s.id === id);
  const tabs = [tab(""), tab("jobs"), tab("incidents"), tab("infra/hosts")].filter((s): s is Screen => !!s);

  const Content = screen.component;
  // The bell, commands and account menu: in the top bar, or in Stratum's phone bar beside the menu button at ≤900px.
  const actions = (
    <>
      <IncidentBell />
      <Tooltip content={<>{t("Commands")} <Kbd keys="Mod+K" /></>}>
        <IconButton className="topbar-button" label={t("Commands")} icon={icons.search} onClick={() => setPalette(true)}
          aria-keyshortcuts={mac ? "Meta+K /" : "Control+K /"} />
      </Tooltip>
      <UserMenu user={user} />
    </>
  );

  return (
    <>
      <a className="skip-link" href="#main" onClick={(event) => {
        event.preventDefault();
        const heading = document.querySelector<HTMLElement>(".shell-main .page-title");
        if (heading) {
          heading.tabIndex = -1;
          heading.focus();
        }
      }}>{t("Skip to content")}</a>
      <AppShell
        sidebar={sidebar}
        rail={rail}
        onRailChange={changeRail}
        drawerOpen={drawer}
        onDrawerOpenChange={setDrawer}
        menuLabel={t("Open navigation")}
        drawerLabel={t("Navigation")}
        barActions={phone ? actions : undefined}
      >
        <header className="topbar">
          <span className="topbar-title">{t(screen.title)}</span>
          {screen.timed && <RangePicker timed />}
          <div className="topbar-end">
            <LiveStatus />
            {!phone && actions}
          </div>
        </header>
        <StatusBand admin={demo || hasRole(user, "admin")} alertsHref={ids.includes("alerts/channels") ? "#/alerts/channels" : undefined} />
        {sample && <DemoBand sample={sample} />}
        <Notices />
        <ScreenBoundary key={screen.id + ":" + (role ?? "")}>
          <Suspense fallback={<ScreenSkeleton />}><Content route={route} /></Suspense>
        </ScreenBoundary>
      </AppShell>
      <BottomNav className="phone-tabs" hideAbove={520} aria-label={t("Main screens")}>
        {tabs.map((s) => (
          <BottomNav.Item key={s.id} label={t(s.title)} icon={icons[s.icon]} href={screenHref(s.id)} current={s.id === current}
            badge={s.id === "incidents" ? incidents?.open : s.id === "jobs" ? counts?.queued : undefined} />
        ))}
        <BottomNav.Item label={t("More")} icon={icons.more} onSelect={() => setDrawer(true)} />
      </BottomNav>
      <CommandPalette items={items} open={palette} onOpenChange={setPalette} onSearch={(search) => jumps(latest.current, search)} searchDelay={0} />
      <Toaster />
      <ConfirmHost />
    </>
  );
}
