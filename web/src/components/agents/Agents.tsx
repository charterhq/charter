import { useEffect, useRef, useState } from "react";
import { AgentScreen, prefetchAgent } from "./AgentScreen";
import { AgentsView } from "./AgentsView";
import { usePoll } from "./poll";
import type { Connection } from "./topo-data";
import type { AgentRow, AgentState } from "./types";
import { accountsToTransfer, useAgentActions } from "./useAgentActions";
import { formatTime } from "@/i18n";
import { openAgentDialog } from "@/lib/agent-dialog";
import { agentsState, restore, setAgents, setPolling, setWaits, useAgents } from "@/lib/agents-store";
import { agents as listAgents, waitPages } from "@/lib/api";
import { transferTargets, type TransferTarget } from "@/lib/orgs-api";
import { openWait } from "@/lib/nav";
import { newAgent, useDraft } from "@/lib/store";
import { setParams, useSearch } from "@/lib/url";

// The section "Agents" on the API (spec 012): the box of agents and, with ?agent=<name>, the page of one.
// The box stays mounted under the page, so Back shows it as it was – the search and the state filter are
// in the address (?q=, ?state=), so the palette leads to a filtered box too. The agents and the waits are
// kept in agents-store: coming back to the section shows them at once while the core is asked again
// (UI rule: a screen appears whole), and the palette and the dialogs of an agent read the same.

// connectionsOf are the connections of an agent as the page draws them: what waits for a grant is the
// latest version (the one the agent shows) with the fields past the surface.
function connectionsOf(a: AgentRow): Connection[] {
  return (a.connections ?? []).map((c) => ({
    name: c.name,
    effective: c.effective as Connection["effective"],
    version: c.version ?? a.version,
    pending: c.pending.length ? { version: a.version, fields: c.pending } : undefined,
    reply_redirect: c.reply_redirect,
    off: a.switches.filter((s) => s.connection === c.name && s.state !== "on").map((s) => ({ state: s.state, reason: s.reason }))[0],
  }));
}

export default function Agents() {
  const d = useDraft();
  const platform = !!d.platform;
  // an agent is handed to another member by the administrators of its organization
  const admin = !!d.admin;
  const search = useSearch();
  const open = search.get("agent");
  restore(d.me);
  const kept = useAgents();
  const poll = usePoll(listAgents, []);
  // the waits beside the agents, asked as often: one answered by someone else is gone within a beat
  // only while the box is seen: the page of an agent asks for its own waits
  // "show more" asks one page more: the poll asks all the pages shown, the last ones stay on screen meanwhile
  const pages = useRef(agentsState().waits?.pages ?? 1);
  const waitPoll = usePoll(() => waitPages(pages.current), [], { enabled: !open });
  const waitsNow = waitPoll.data ?? kept.waits;
  const moreWaits =
    waitsNow?.next && waitsNow.pages === pages.current
      ? () => {
          pages.current += 1;
          waitPoll.refresh();
        }
      : undefined;
  useEffect(() => {
    if (waitPoll.data) setWaits(waitPoll.data);
  }, [waitPoll.data]);
  // while the section is open its poll asks for everyone: the palette and the dialogs refresh through it
  const { refresh } = poll;
  useEffect(() => {
    setPolling(refresh);
    return () => setPolling(undefined);
  }, [refresh]);
  // the box and the waits over it come in one frame: on the first entry the agents wait for the waits
  // (or their error, or 1.2 s), so the plaque of waits never drops in over a drawn box
  const [late, setLate] = useState(false);
  useEffect(() => {
    const t = setTimeout(() => setLate(true), 1200);
    return () => clearTimeout(t);
  }, []);
  const waitsIn = !!waitsNow || !!waitPoll.error || late;
  const rows = poll.data?.agents && waitsIn ? poll.data.agents : kept.agents;
  useEffect(() => {
    if (poll.data) setAgents(poll.data.agents);
  }, [poll.data]);
  // the page of one agent does not wait for the waits of the box
  const agent = open ? (poll.data?.agents ?? kept.agents)?.find((a) => a.name === open) : undefined;
  // an agent that is not there (another's, gone after a transfer) leaves the page for the box
  useEffect(() => {
    if (open && poll.data && !poll.data.agents.some((a) => a.name === open)) setParams({ agent: null, tab: null });
  }, [open, poll.data]);
  // the members to transfer to: the administrators' only, asked when a page opens
  const [people, setPeople] = useState<TransferTarget[]>([]);
  useEffect(() => {
    if (admin && open) void transferTargets().then(setPeople, () => setPeople([]));
  }, [admin, open]);
  const actions = useAgentActions(agent?.name, people);

  return (
    <>
      <div hidden={!!agent}>
        <AgentsView
          agents={rows}
          waits={waitsNow?.waits ?? []}
          waitsTotal={waitsNow?.total}
          onMoreWaits={moreWaits}
          onOpenWait={openWait}
          platform={platform}
          transfer={admin}
          failed={!!poll.error && !rows}
          // the core stopped answering after the box was drawn: the cubes stay, said as of when
          stale={poll.error && rows && kept.at ? formatTime(kept.at) : undefined}
          onRetry={refresh}
          query={search.get("q") ?? ""}
          onQuery={(q) => setParams({ q: q || null })}
          stateFilter={(search.get("state") ?? "") as AgentState | ""}
          onStateFilter={(st) => setParams({ state: st || null })}
          onOpen={(n) => setParams({ agent: n }, true)}
          onPoint={(a) => prefetchAgent(a.name, a.digest ?? "")}
          onMenu={(a, kind) => openAgentDialog(a.name, kind)}
          onCreate={() => {
            setParams({ view: null, agent: null, q: null, state: null }, true);
            void newAgent();
          }}
        />
      </div>
      {agent && (
        <AgentScreen
          key={agent.name}
          row={agent}
          platform={platform}
          transfer={admin}
          connections={connectionsOf(agent)}
          accounts={accountsToTransfer(people)}
          actions={actions}
          onDecide={openWait}
          onBack={() => setParams({ agent: null, tab: null }, true)}
        />
      )}
    </>
  );
}
