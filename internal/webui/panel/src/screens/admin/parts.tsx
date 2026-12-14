// The administration area (panel-v3.md §5.8): one rail entry, and under each screen's title a row of links to the
// area's screens the user may open (settings, team, audit log, backups, migration; the sample panel has the last two).
import { StatusDot, Tabs, type StatusTone } from "@yakihyuk0728/stratum-ui";
import type { ReactNode } from "react";
import { isSample } from "../../api";
import { t } from "../../i18n";
import { screenHref, visibleScreens } from "../../routes";
import { useUser } from "../../session";

/** For Page's tabs: link tabs (each screen keeps its own address), the current one marked. */
export function AdminTabs({ current }: { current: string }) {
  const user = useUser();
  const list = visibleScreens(user, isSample()).filter((screen) => screen.section === "Administration");
  return (
    <Tabs value={current}>
      <Tabs.List links aria-label={t("Administration")}>
        {list.map((screen) => <Tabs.Tab key={screen.id} value={screen.id} href={screenHref(screen.id)}>{t(screen.title)}</Tabs.Tab>)}
      </Tabs.List>
    </Tabs>
  );
}

/** A state in words beside a mark whose shape differs by tone, so it never rests on colour (§2). */
export function State({ tone = "neutral", children }: { tone?: StatusTone; children: ReactNode }) {
  return <StatusDot tone={tone} mark={tone === "neutral" ? "dot" : "shape"}>{children}</StatusDot>;
}
