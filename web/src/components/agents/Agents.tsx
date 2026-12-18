import { useEffect } from "react";
import { AgentPage } from "./AgentPage";
import { AgentsView } from "./AgentsView";
import { usePoll } from "./poll";
import type { AgentRow } from "./types";
import { agents as listAgents } from "@/lib/api";
import { newAgent, useDraft } from "@/lib/store";
import { setParams, useSearch } from "@/lib/url";

// The section "Agents" on the API (spec 012): the box of agents and, with ?agent=<name>, the page of one.
// The box stays mounted under the page, so Back shows it as it was – the search and the filters too –
// and the last answer is kept in the module, so coming back to the section shows it at once while the
// core is asked again (UI rule: a screen appears whole).

let shown: AgentRow[] | undefined;

export default function Agents() {
  const d = useDraft();
  const open = useSearch().get("agent");
  const poll = usePoll(listAgents, []);
  const rows = poll.data?.agents ?? shown;
  useEffect(() => {
    if (poll.data) shown = poll.data.agents;
  }, [poll.data]);
  const agent = open ? rows?.find((a) => a.name === open) : undefined;
  // an agent that is not there (another's, gone after a transfer) leaves the page for the box
  useEffect(() => {
    if (open && poll.data && !agent) setParams({ agent: null });
  }, [open, poll.data, agent]);

  return (
    <>
      <div hidden={!!agent}>
        <AgentsView
          agents={rows}
          waits={[]}
          platform={!!d.platform}
          failed={!!poll.error && !rows}
          onRetry={poll.refresh}
          onOpen={(name) => setParams({ agent: name }, true)}
          onCreate={() => {
            setParams({ view: null, agent: null }, true);
            void newAgent();
          }}
        />
      </div>
      {agent && <AgentPage key={agent.name} agent={agent} platform={!!d.platform} onBack={() => setParams({ agent: null }, true)} />}
    </>
  );
}
