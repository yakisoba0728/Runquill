// Alerts (panel-v3.md §4, §5.6): four addresses, one screen with link tabs. #/alerts/channels and #/alerts/deliveries
// are for administrators (the API is), #/alerts/rules and #/alerts/silences can be read by everyone; each tab says
// what the signed-in role can do there. The nav opens channels, so other roles land on the rules instead. Not in the
// sample panel.
import { Tabs } from "@yakihyuk0728/stratum-ui";
import { useEffect } from "react";
import { Page } from "../../components";
import { t } from "../../i18n";
import { navigate, type Route } from "../../router";
import { can } from "../../session";
import Channels from "./Channels";
import Deliveries from "./Deliveries";
import Rules from "./Rules";
import Silences from "./Silences";

const tabs: { id: string; title: string; admin?: boolean }[] = [
  { id: "alerts/channels", title: "Channels", admin: true },
  { id: "alerts/rules", title: "Rules" },
  { id: "alerts/silences", title: "Silences" },
  { id: "alerts/deliveries", title: "Delivery log", admin: true },
];

export default function Alerts({ route }: { route: Route }) {
  const admin = can("admin");
  const shown = tabs.filter((tab) => admin || !tab.admin || tab.id === route.screen);
  useEffect(() => {
    if (!admin && route.screen === "alerts/channels") navigate("#/alerts/rules", { replace: true });
  }, [admin, route.screen]);
  return (
    <Page title={t("Alerts")} description={t("Where notifications go, when they are sent, and when they are held back.")}
      tabs={(
        <Tabs value={route.screen}>
          <Tabs.List links aria-label={t("Alert settings")}>
            {shown.map((tab) => <Tabs.Tab key={tab.id} value={tab.id} href={"#/" + tab.id}>{t(tab.title)}</Tabs.Tab>)}
          </Tabs.List>
        </Tabs>
      )}>
      {route.screen === "alerts/channels" && <Channels />}
      {route.screen === "alerts/rules" && <Rules route={route} />}
      {route.screen === "alerts/silences" && <Silences />}
      {route.screen === "alerts/deliveries" && <Deliveries route={route} />}
    </Page>
  );
}
