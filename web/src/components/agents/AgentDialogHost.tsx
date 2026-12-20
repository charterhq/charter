import { useEffect, useState } from "react";
import { AgentDialogs } from "./AgentParts";
import { accountsToTransfer, useAgentActions } from "./useAgentActions";
import { useAgents } from "@/lib/agents-store";
import { closeAgentDialog, useAgentDialog } from "@/lib/agent-dialog";
import { transferTargets, type TransferTarget } from "@/lib/orgs-api";

// AgentDialogHost draws the dialog of an agent asked from the menu of a card or from the palette, over
// whatever screen is open. The agent comes from the agents the app keeps; the accounts to transfer to are
// asked when a transfer opens (the administrators of the organization only reach it).
export default function AgentDialogHost() {
  const asked = useAgentDialog();
  const { agents } = useAgents();
  const agent = asked && agents?.find((a) => a.name === asked.name);
  const [people, setPeople] = useState<TransferTarget[]>([]);
  const transfer = asked?.kind === "transfer";
  useEffect(() => {
    if (transfer) void transferTargets().then(setPeople, () => setPeople([]));
  }, [transfer]);
  const actions = useAgentActions(agent?.name, people);
  if (!asked || !agent) return null;
  return <AgentDialogs key={agent.name} kind={asked.kind} agent={agent} accounts={accountsToTransfer(people)} actions={actions} onClose={closeAgentDialog} />;
}
