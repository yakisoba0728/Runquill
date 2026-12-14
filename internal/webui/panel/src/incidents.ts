// Incident helpers shared by the shell (bell, nav badge) and the screens (home band, incidents list): the severity's
// tone and words, the scope's name and the link to the incident.
import { serverText, t } from "./i18n";
import type { IncidentBrief, Severity } from "./types";

export const severityTone: Record<Severity, "danger" | "warning" | "info"> = { critical: "danger", warning: "warning", info: "info" };

/** English i18n keys. */
export const severityLabel: Record<Severity, string> = { critical: "Critical", warning: "Warning", info: "Info" };

const rank: Record<Severity, number> = { critical: 3, warning: 2, info: 1 };

/** Most severe first, then newest. */
export const byUrgency = <T extends { severity: Severity; opened_at: string }>(list: readonly T[]) =>
  [...list].sort((a, b) => rank[b.severity] - rank[a.severity] || b.opened_at.localeCompare(a.opened_at));

/** host:builder-1 → builder-1, repo:owner/name → owner/name; the whole manager has no scope. */
export const scopeName = (scope: string) => scope.replace(/^(host|repo|pool):/, "");

/** The incident's name in the panel language: its kind's title, and what it is about. */
export function incidentTitle(incident: Pick<IncidentBrief, "title" | "scope">) {
  const title = serverText(incident.title);
  return incident.scope ? title + " · " + scopeName(incident.scope) : title;
}

export const incidentHref = (id: number) => "#/incidents/" + id;

/** Where the incident's scope is shown: a host's page, else the incident. */
export function scopeHref(incident: Pick<IncidentBrief, "id" | "scope">) {
  if (incident.scope.startsWith("host:")) return "#/infra/hosts/" + encodeURIComponent(scopeName(incident.scope));
  return incidentHref(incident.id);
}

export const ackLabel = (acked: boolean) => t(acked ? "Acknowledged" : "Not acknowledged");
