import { useEffect, useState } from "react";
import type { Live } from "./Crew";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { AgentPage } from "./AgentPage";
import { AgentsView } from "./AgentsView";
import { ACCESS_REVIEW, ACCOUNTS, CONNECTIONS_REVIEW, CONNECTIONS_TRIAGE, NODES_REVIEW, NODES_TRIAGE, OBJECTS_REVIEW, TOPO_REVIEW, TOPO_TRIAGE } from "./topo-data";
import type { DialogKind } from "./AgentParts";
import { Cube, CUBE_COLORS, type CubeState } from "./Cube";
import { MOCK_AGENTS, MOCK_WAITS } from "./mocks";
import { setLang, useLang } from "@/i18n";

// The mockup of the section "Agents" on made-up data (spec 012, before the core): opened with ?kit=agents
// in development and approved by screenshots. The bar on top switches the data and who looks.

type Data = "full" | "owner" | "nowaits" | "empty" | "failed" | "loading";
const CUBE_STATES: CubeState[] = ["idle", "working", "waiting", "broken", "done", "stopped", "unknown"];

export default function AgentsProto() {
  const q = new URLSearchParams(location.search);
  const [data, setData] = useState<Data>((q.get("data") as Data) || "full");
  const [dark, setDark] = useState(() => document.documentElement.classList.contains("dark"));
  const lang = useLang();
  // a made-up run that goes on, so the tree moves as it would on a live agent: each beat holds for its
  // own time, as real steps do, not to a metronome
  const [tick, setTick] = useState(0);
  const SCRIPT: (Live & { hold: number })[] = [
    { scenarios: { review: { doing: "Reading: Payment limits for new clients", step: 1, elapsed: 4, cost: 0.01 } }, hold: 1600 },
    { scenarios: { review: { doing: "Reading the standard", step: 2, elapsed: 12, cost: 0.02 } }, calling: { scenario: "review", system: "tracker" }, hold: 2400 },
    { scenarios: { review: { doing: "Looking up the linked tasks", step: 3, elapsed: 19, cost: 0.04, handoff: { to: "tracker", what: "search: payment limits" } } }, calling: { scenario: "review", system: "tracker" }, hold: 2200 },
    { scenarios: { review: { doing: "Comparing with the standard", step: 4, elapsed: 27, cost: 0.05 } }, hold: 1500 },
    { scenarios: { review: { doing: "Writing the gaps", step: 5, elapsed: 36, cost: 0.07 } }, hold: 3200 },
  ];
  const TRIAGE: (Live & { hold: number })[] = [
    { scenarios: { classify: { doing: "Ticket 4471: “Charged twice for March”", step: 1, elapsed: 3, cost: 0.004 } }, hold: 2000 },
    { scenarios: { classify: { doing: "Choosing the queue", step: 2, elapsed: 9, cost: 0.01, handoff: { to: "answer", what: "billing · double charge" } } }, hold: 2800 },
  ];
  const cubes = q.get("cubes") !== null;
  const [open, setOpen] = useState<string | null>(q.get("agent"));
  const openAgent = open ? MOCK_AGENTS.find((a) => a.name === open) : undefined;
  const script = open === "ticket-triage" ? TRIAGE : SCRIPT;
  const live = script[tick % script.length];
  useEffect(() => {
    const id = window.setTimeout(() => setTick((x) => x + 1), live.hold);
    return () => window.clearTimeout(id);
  }, [tick, live.hold]);
  const topo = open === "ticket-triage" ? [TOPO_TRIAGE, NODES_TRIAGE] as const : [TOPO_REVIEW, NODES_REVIEW] as const;

  const platform = data !== "owner";
  const agents =
    data === "loading" || data === "failed" ? undefined : data === "empty" ? [] : data === "owner" ? MOCK_AGENTS.filter((a) => a.owner.name === "alice") : MOCK_AGENTS;
  const waits = data === "full" ? MOCK_WAITS : data === "owner" ? MOCK_WAITS.filter((w) => w.as !== "platform") : [];

  return (
    <div className="flex min-h-dvh flex-col bg-background text-foreground">
      <div data-proto-bar className="flex flex-wrap items-center gap-2 border-b bg-muted/40 px-4 py-2 text-[12px]">
        <span className="font-medium text-muted-foreground">Mockup · Agents</span>
        <SegmentedControl
          label="Data"
          value={data}
          onValueChange={(d) => setData(d as Data)}
          options={(["full", "owner", "nowaits", "empty", "failed", "loading"] as Data[]).map((d) => ({ value: d, label: d }))}
        />
        <button
          type="button"
          className="rounded-md border bg-card px-2 py-1"
          onClick={() => {
            document.documentElement.classList.toggle("dark");
            setDark(!dark);
          }}
        >
          {dark ? "light" : "dark"}
        </button>
        <button type="button" className="rounded-md border bg-card px-2 py-1" onClick={() => setLang(lang === "en" ? "ru" : "en")}>
          {lang === "en" ? "ru" : "en"}
        </button>
      </div>
      {cubes ? (
        <div className="grid gap-6 p-8">
          {CUBE_STATES.map((s) => (
            <div key={s} className="flex items-end gap-6">
              <span className="w-20 text-[13px] text-muted-foreground">{s}</span>
              {[24, 32, 40, 64, 160].map((n) => (
                <Cube key={n} name="demo" color="graphite" state={s} size={n} />
              ))}
              {CUBE_COLORS.map((c) => (
                <Cube key={c} name={c} color={c} state={s} size={40} />
              ))}
            </div>
          ))}
        </div>
      ) : (
        openAgent ? (
          <AgentPage
            agent={openAgent}
            topo={{ ...topo[0], agent: openAgent.name }}
            nodes={topo[1]}
            access={open === "ticket-triage" ? [] : ACCESS_REVIEW}
            connections={open === "ticket-triage" ? CONNECTIONS_TRIAGE : CONNECTIONS_REVIEW}
            objects={open === "ticket-triage" ? [] : OBJECTS_REVIEW}
            accounts={ACCOUNTS}
            live={live}
            waits={MOCK_WAITS}
            platform={platform}
            onBack={() => setOpen(null)}
            initial={{ node: q.get("node") ?? undefined, tab: (q.get("tab") as "overview" | "objects" | "access") ?? undefined, dialog: (q.get("dialog") as DialogKind) ?? undefined }}
          />
        ) : (
          <AgentsView agents={agents} waits={waits} platform={platform} failed={data === "failed"} onOpen={setOpen} />
        )
      )}
    </div>
  );
}
