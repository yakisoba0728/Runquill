// Stratum's built-in wording and Intl formatting follow the page language through its LocaleProvider (main.tsx wraps
// every render in it). Only what the panel words differently from Stratum's own English and Korean tables is set here:
// the navigation's name, the palette's name and placeholder, the tables' empty line, the settings SaveBar and the home's
// incident band, whose status words are Runquill's acknowledgement instead of a status page's stages. Made once
// per page load: the language never changes without a reload.
import type { PartialMessages } from "@yakihyuk0728/stratum-ui";
import type { ReactNode } from "react";
import { fill, language, t } from ".";

/** The BCP 47 tag for Stratum: Korean or English tables, dates and numbers. */
export const stratumLocale = () => (language === "ko" ? "ko-KR" : "en-US");

export const stratumMessages = (): PartialMessages => ({
  nav: { label: t("Panel") },
  commandPalette: { label: t("Commands"), placeholder: t("Type a screen, command, runner, job or host") },
  dataTable: { empty: t("No entries.") },
  incidentBanner: {
    label: t("Open incidents"),
    status: { investigating: t("Not acknowledged"), identified: t("Acknowledged"), monitoring: t("Acknowledged"), resolved: t("Resolved") },
    affected: (services: string) => t("Scope: {scope}", { scope: services }),
    announce: (title: string, status: string) => t("New incident: {title}, {status}", { title, status }),
  },
  saveBar: {
    dirty: (n: ReactNode) => fill("Unsaved changes: {n}", { n }),
    guard: (n: ReactNode) => fill("Unsaved changes ({n}) kept you here. Save them, or discard them and leave.", { n }),
    saving: t("Saving…"),
    saved: t("Settings saved."),
    error: (n: ReactNode, error: unknown) => fill("Not saved: {error} Unsaved changes ({n}) are kept.", {
      n, error: error instanceof Error && error.message ? error.message : t("Request failed."),
    }),
    retry: t("Try again"),
    discard: t("Discard and leave"),
    region: t("Unsaved changes"),
  },
});
