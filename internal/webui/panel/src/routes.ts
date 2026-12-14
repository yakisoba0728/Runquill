// The screen table (panel-v3.md §4): address, nav section, icon, minimum role, whether the sample panel shows it, whether
// it follows the global time range, and its lazy chunk. v2 screens not yet redesigned keep their component and run
// inside the v3 shell (§11).
import { lazy, type ComponentType } from "react";
import type { IconName } from "./icons";
import type { Route } from "./router";
import type { Role, User } from "./types";

export interface Screen {
  /** The address without "#/": "" is home, "infra/hosts" a screen in an area. */
  id: string;
  /** English i18n key: nav label, page title and document title. */
  title: string;
  /** The rail section; none for screens reached another way (API tokens in the user menu, the other alert tabs). */
  section?: "Operations" | "Observability" | "Administration";
  icon: IconName;
  role: Role;
  demo: boolean;
  /** Reads the global time range: the address carries ?range= (§3). */
  timed?: boolean;
  component: ComponentType<{ route: Route }>;
}

const Alerts = lazy(() => import("./screens/alerts/Alerts"));

export const screens: Screen[] = [
  { id: "", title: "Home", section: "Operations", icon: "home", role: "viewer", demo: true, timed: true, component: lazy(() => import("./screens/home/Home")) },
  { id: "jobs", title: "Jobs", section: "Operations", icon: "jobs", role: "viewer", demo: true, component: lazy(() => import("./screens/jobs/Jobs")) },
  { id: "infra/hosts", title: "Hosts", section: "Operations", icon: "hosts", role: "viewer", demo: true, timed: true, component: lazy(() => import("./screens/hosts/Hosts")) },
  { id: "infra/pools", title: "Worker pools", section: "Operations", icon: "pools", role: "viewer", demo: true, timed: true, component: lazy(() => import("./screens/pools/Pools")) },
  { id: "infra/runners", title: "Runners", section: "Operations", icon: "runners", role: "viewer", demo: true, component: lazy(() => import("./screens/runners/Runners")) },
  { id: "incidents", title: "Incidents", section: "Observability", icon: "incidents", role: "viewer", demo: true, timed: true, component: lazy(() => import("./screens/incidents/Incidents")) },
  { id: "monitor", title: "Monitoring", section: "Observability", icon: "monitor", role: "viewer", demo: true, timed: true, component: lazy(() => import("./screens/monitor/Monitor")) },
  { id: "alerts/channels", title: "Alerts", section: "Observability", icon: "alerts", role: "viewer", demo: false, component: Alerts },
  { id: "alerts/rules", title: "Alerts", icon: "alerts", role: "viewer", demo: false, component: Alerts },
  { id: "alerts/silences", title: "Alerts", icon: "alerts", role: "viewer", demo: false, component: Alerts },
  { id: "alerts/deliveries", title: "Alerts", icon: "alerts", role: "viewer", demo: false, component: Alerts },
  { id: "usage", title: "Usage", section: "Observability", icon: "usage", role: "viewer", demo: true, component: lazy(() => import("./screens/usage/Usage")) },
  { id: "admin/settings", title: "Settings", section: "Administration", icon: "settings", role: "admin", demo: false, component: lazy(() => import("./screens/settings/Settings")) },
  { id: "admin/team", title: "Team", section: "Administration", icon: "team", role: "admin", demo: false, component: lazy(() => import("./screens/team/Team")) },
  { id: "admin/audit", title: "Audit log", section: "Administration", icon: "audit", role: "admin", demo: false, component: lazy(() => import("./screens/audit/Audit")) },
  { id: "admin/backups", title: "Backups", section: "Administration", icon: "backups", role: "admin", demo: true, component: lazy(() => import("./screens/backups/Backups")) },
  { id: "admin/migrate", title: "Workflow migration", section: "Administration", icon: "migrate", role: "admin", demo: true, component: lazy(() => import("./screens/migrate/Migrate")) },
  // In the user menu, not the nav.
  { id: "tokens", title: "API tokens", icon: "user", role: "viewer", demo: false, component: lazy(() => import("./screens/tokens/Tokens")) },
];

const rank: Record<Role, number> = { viewer: 1, operator: 2, admin: 3 };

export const hasRole = (user: User | null, role: Role) => !!user && rank[user.role] >= rank[role];

export const visibleScreens = (user: User | null, demo: boolean) =>
  screens.filter((screen) => (demo ? screen.demo : hasRole(user, screen.role)));

/** The address of a screen. */
export const screenHref = (id: string) => "#/" + id;
