import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { useToastStack } from "../arc/toast-stack/toast-stack";
import { AgentScreen, prefetchAgent } from "./AgentScreen";
import { AgentDialogs, type AgentActions, type DialogKind } from "./AgentParts";
import { AgentsView } from "./AgentsView";
import { usePoll } from "./poll";
import type { Connection } from "./topo-data";
import type { AgentRow, WaitRow } from "./types";
import { formatTime, useT } from "@/i18n";
import {
  accounts as listAccounts,
  agents as listAgents,
  grantLive,
  patchAgent,
  pauseAgent,
  resumeAgent,
  revokeLive,
  stopAgent,
  transferAgent,
  waitPages,
  type AccountRow,
} from "@/lib/api";
import { newAgent, useDraft } from "@/lib/store";
import { replaceParams, setParams, useSearch } from "@/lib/url";

// The section "Agents" on the API (spec 012): the box of agents and, with ?agent=<name>, the page of one.
// The box stays mounted under the page, so Back shows it as it was – the search and the filters too –
// and the last answer is kept in the module, so coming back to the section shows it at once while the
// core is asked again (UI rule: a screen appears whole).

let shown: AgentRow[] | undefined;
let shownWaits: { waits: WaitRow[]; total: number; next?: string; pages: number } | undefined;
let shownAt: string | undefined;

// The last box is kept in the tab (sessionStorage) for its person too: a reload draws it at once while the
// core is asked again, as a return to the section does. Another person's box is never drawn.
const KEPT = "charter.agents.kept";
type Kept = { me: string; at: string; agents: AgentRow[]; waits?: typeof shownWaits };
function restore(me: string | undefined) {
  if (shown || !me) return;
  try {
    const k = JSON.parse(sessionStorage.getItem(KEPT) ?? "null") as Kept | null;
    if (k?.me !== me) return;
    [shown, shownAt, shownWaits] = [k.agents, k.at, k.waits];
  } catch {
    sessionStorage.removeItem(KEPT);
  }
}
function keep(me: string | undefined) {
  if (!me || !shown || !shownAt) return;
  try {
    sessionStorage.setItem(KEPT, JSON.stringify({ me, at: shownAt, agents: shown, waits: shownWaits } satisfies Kept));
  } catch {
    // a full storage keeps nothing: the next reload waits for the core
  }
}

// openWait leads to where a wait is answered, as now: its object (a draft of the builder's view), or the
// run in the journal when it has no object.
function openWait(w: WaitRow) {
  const next = new URLSearchParams();
  if (w.object) next.set("draft", w.object.id);
  else if (w.run_id) {
    next.set("view", "journal");
    next.set("run", w.run_id);
  } else return;
  replaceParams((k) => k !== "kit", next, true);
}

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
  const t = useT();
  const u = t.agentUi;
  const d = useDraft();
  const platform = !!d.platform;
  const { toast } = useToastStack();
  const open = useSearch().get("agent");
  restore(d.me);
  const poll = usePoll(listAgents, []);
  // the waits beside the agents, asked as often: one answered by someone else is gone within a beat
  // only while the box is seen: the page of an agent asks for its own waits
  // "show more" asks one page more: the poll asks all the pages shown, the last ones stay on screen meanwhile
  const pages = useRef(shownWaits?.pages ?? 1);
  const waitPoll = usePoll(() => waitPages(pages.current), [], { enabled: !open });
  const waitsNow = waitPoll.data ?? shownWaits;
  const moreWaits =
    waitsNow?.next && waitsNow.pages === pages.current
      ? () => {
          pages.current += 1;
          waitPoll.refresh();
        }
      : undefined;
  useEffect(() => {
    if (waitPoll.data) shownWaits = waitPoll.data;
    keep(d.me);
  }, [waitPoll.data, d.me]);
  // the box and the waits over it come in one frame: on the first entry the agents wait for the waits
  // (or their error, or 1.2 s), so the plaque of waits never drops in over a drawn box
  const [late, setLate] = useState(false);
  useEffect(() => {
    const t = setTimeout(() => setLate(true), 1200);
    return () => clearTimeout(t);
  }, []);
  const waitsIn = !!waitsNow || !!waitPoll.error || late;
  const rows = poll.data?.agents && waitsIn ? poll.data.agents : shown;
  useEffect(() => {
    if (poll.data) {
      shown = poll.data.agents;
      shownAt = new Date().toISOString();
      keep(d.me);
    }
  }, [poll.data, d.me]);
  // the page of one agent does not wait for the waits of the box
  const agent = open ? (poll.data?.agents ?? shown)?.find((a) => a.name === open) : undefined;
  // an agent that is not there (another's, gone after a transfer) leaves the page for the box
  useEffect(() => {
    if (open && poll.data && !poll.data.agents.some((a) => a.name === open)) setParams({ agent: null });
  }, [open, poll.data]);
  // a dialog asked from the menu of a card in the box: kind null while it closes, so it fades out whole
  const [menu, setMenu] = useState<{ name: string; kind: DialogKind | null }>();
  const menuAgent = menu && rows?.find((a) => a.name === menu.name);
  // the accounts to transfer to: the platform's only, asked when a page or a transfer from the menu opens
  const [people, setPeople] = useState<AccountRow[]>([]);
  const wantPeople = platform && (!!open || menu?.kind === "transfer");
  useEffect(() => {
    if (wantPeople) void listAccounts().then(setPeople, () => setPeople([]));
  }, [wantPeople]);
  const accountList = people.filter((p) => !p.service).map((p) => ({ id: p.id, username: p.username, name: p.name || p.username }));

  const { refresh } = poll;
  // actionsFor are what the dialogs of one agent do, the same from its page and from the menu of its card
  const actionsFor = useCallback(
    (name: string): AgentActions => {
      const done = (title: string) => {
        toast({ type: "success", title });
        refresh();
      };
      return {
        pause: async (reason) => {
          await pauseAgent(name, reason);
          done(u.done.paused);
        },
        stop: async (reason) => {
          const r = await stopAgent(name, reason);
          done(u.done.stopped(r.cancelled_waits ?? 0, r.cancelled_runs ?? 0));
        },
        start: async (reason) => {
          await resumeAgent(name, reason);
          done(u.done.started);
        },
        transfer: async (account) => {
          await transferAgent(name, account);
          done(u.done.transferred(people.find((p) => p.id === account)?.username ?? account));
        },
        grant: async (c) => {
          await grantLive(name, c.name, c.pending?.version ?? c.version, c.reply_redirect ?? true);
          done(u.done.granted(c.name));
        },
        revoke: async (c) => done(u.done.revoked(c.name, (await revokeLive(name, c.name)).cancelled_waits ?? 0)),
        settings: async (alias, color) => {
          await patchAgent(name, { alias, color });
          done(u.done.saved);
        },
      };
    },
    [people, refresh, toast, u],
  );
  const name = agent?.name;
  const actions = useMemo(() => (name ? actionsFor(name) : undefined), [name, actionsFor]);
  const menuActions = useMemo(() => (menu ? actionsFor(menu.name) : undefined), [menu?.name, actionsFor]);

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
          failed={!!poll.error && !rows}
          // the core stopped answering after the box was drawn: the cubes stay, said as of when
          stale={poll.error && rows && shownAt ? formatTime(shownAt) : undefined}
          onRetry={refresh}
          onOpen={(n) => setParams({ agent: n }, true)}
          onPoint={(a) => prefetchAgent(a.name, a.digest ?? "")}
          onMenu={(a, kind) => setMenu({ name: a.name, kind })}
          onCreate={() => {
            setParams({ view: null, agent: null }, true);
            void newAgent();
          }}
        />
        {menuAgent && (
          <AgentDialogs
            key={menuAgent.name}
            kind={menu.kind}
            agent={menuAgent}
            accounts={accountList}
            actions={menuActions}
            onClose={() => setMenu({ ...menu, kind: null })}
          />
        )}
      </div>
      {agent && (
        <AgentScreen
          key={agent.name}
          row={agent}
          platform={platform}
          connections={connectionsOf(agent)}
          accounts={accountList}
          actions={actions}
          onDecide={openWait}
          onBack={() => setParams({ agent: null }, true)}
        />
      )}
    </>
  );
}
