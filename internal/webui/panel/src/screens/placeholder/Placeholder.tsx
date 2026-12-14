// The v3 screens that later stages build (panel-v3.md §4, console.md §4.1): monitoring (P4) and alerts (P4). Their
// addresses already work, so links in notifications and docs land somewhere that says what is coming.
import { EmptyState } from "@yakihyuk0728/stratum-ui";
import { Page } from "../../components";
import { t } from "../../i18n";
import type { Route } from "../../router";

const screens: Record<string, { title: string; body: string; links: [string, string][] }> = {
  monitor: {
    title: "Monitoring",
    body: "Dashboards and a series explorer for the built-in time series are on their way. Until then, the home screen charts the queue, waits, hosts and throughput for the selected time range.",
    links: [["#/", "Open home"], ["#/incidents", "Open incidents"]],
  },
  alerts: {
    title: "Alerts",
    body: "Alert channels, rules, silences and the delivery log will be managed here. Until then, administrators manage channels through the panel API described in the notifications guide.",
    links: [["https://github.com/yakisoba0728/Runquill/blob/main/docs/notifications.md", "Notifications guide"], ["#/incidents", "Open incidents"]],
  },
};

export default function Placeholder({ route }: { route: Route }) {
  const screen = screens[route.screen.split("/")[0]] ?? screens.monitor;
  return (
    <Page title={t(screen.title)}>
      <section className="block">
        <EmptyState
          title={t("Coming soon")}
          description={t(screen.body)}
          level={2}
          actions={(
            <p className="links text-sm">
              {screen.links.map(([href, label]) => (
                <a key={href} href={href} {...(href.startsWith("https:") ? { target: "_blank", rel: "noopener noreferrer" } : {})}>{t(label)}</a>
              ))}
            </p>
          )}
        />
      </section>
    </Page>
  );
}
