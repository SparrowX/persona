// Settings › Agents › Agent preferences › "Default Agent view" (#40706, lib/agent-default-view.ts): whether an Agent's
// page opens in Chat (the default) or Terminal when the address has no `?view=` and no explicit per-Agent switch was
// saved. Kept by this browser; a change made in another tab or via device preferences updates here too.
import { t } from "../../i18n";
import { useAgentDefaultView, type AgentDefaultView } from "../../lib/agent-default-view";
import { setAgentDefaultView } from "../../lib/agent-default-view-write";
import { Segmented } from "../assistant/parts";
import { Row } from "./SettingsParts";

export function AgentDefaultViewRow() {
  const view = useAgentDefaultView();
  const options: { v: AgentDefaultView; label: string }[] = [
    { v: "chat", label: t("settings-agentview.chat") },
    { v: "term", label: t("settings-agentview.term") },
  ];
  return (
    <Row label={t("settings-agentview.label")} hint={t("settings-agentview.hint")} wrapHint anchor="agent-default-view">
      <Segmented<AgentDefaultView>
        label={t("settings-agentview.label")}
        value={view}
        options={options}
        onChange={setAgentDefaultView}
      />
    </Row>
  );
}
