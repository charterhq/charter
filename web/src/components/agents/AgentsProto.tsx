import { useEffect, useState } from "react";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { AgentPage } from "./AgentPage";
import { AgentsView } from "./AgentsView";
import { ACCOUNTS } from "./topo-data";
import { kitFor, type MockKit } from "./kits";
import type { DialogKind } from "./AgentParts";
import { Cube, CUBE_COLORS, type CubeState } from "./Cube";
import { MOCK_AGENTS, MOCK_WAITS } from "./mocks";
import { setLang, useLang } from "@/i18n";

// The mockup of the section "Agents" on made-up data (spec 012, before the core): opened with ?kit=agents
// in development and approved by screenshots. The bar on top switches the data and who looks.

type Data = "full" | "owner" | "nowaits" | "empty" | "failed" | "loading";

// Kits in ./local/ are read when they are there (a real agent of one's own, kept out of the repo), so the
// mockup can show a real package without the repo knowing it.
export type { MockKit };
const LOCAL: MockKit[] = Object.values(import.meta.glob<{ default?: MockKit }>("./local/*.ts", { eager: true }))
  .map((m) => m.default)
  .filter((k): k is MockKit => !!k?.agent);
const CUBE_STATES: CubeState[] = ["idle", "working", "waiting", "broken", "done", "stopped", "unknown"];

export default function AgentsProto() {
  const q = new URLSearchParams(location.search);
  const [data, setData] = useState<Data>((q.get("data") as Data) || "full");
  const [dark, setDark] = useState(() => document.documentElement.classList.contains("dark"));
  const lang = useLang();
  // a made-up run that goes on, so the tree moves as it would on a live agent: each beat holds for its
  // own time, as real steps do, not to a metronome
  const [tick, setTick] = useState(0);
  const cubes = q.get("cubes") !== null;
  const [open, setOpen] = useState<string | null>(q.get("agent"));
  const known = MOCK_AGENTS.find((a) => a.name === open);
  const kit = LOCAL.find((k) => k.agent.name === open) ?? (known ? kitFor(known) : undefined);
  const openAgent = kit?.agent;
  const script = kit?.script ?? [{ scenarios: {}, hold: 4000 }];
  const live = script[tick % script.length];
  useEffect(() => {
    const id = window.setTimeout(() => setTick((x) => x + 1), live.hold);
    return () => window.clearTimeout(id);
  }, [tick, live.hold]);

  const platform = data !== "owner";
  const agents =
    data === "loading" || data === "failed"
      ? undefined
      : data === "empty"
        ? []
        : data === "owner"
          ? MOCK_AGENTS.filter((a) => a.owner.name === "alice")
          : [...LOCAL.map((k) => k.agent), ...MOCK_AGENTS];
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
        openAgent && kit ? (
          <AgentPage
            agent={openAgent}
            topo={kit.topo}
            nodes={kit.nodes}
            access={kit.access}
            connections={kit.connections}
            objects={kit.objects}
            flow={kit.flow}
            accounts={ACCOUNTS}
            live={live}
            waits={kit.waits}
            files={kit.files}
            versions={kit.versions}
            platform={platform}
            onBack={() => setOpen(null)}
            initial={{ node: q.get("node") ?? undefined, tab: (q.get("tab") as "overview" | "objects" | "settings") ?? undefined, dialog: (q.get("dialog") as DialogKind) ?? undefined }}
          />
        ) : (
          <AgentsView agents={agents} waits={waits} platform={platform} failed={data === "failed"} onOpen={setOpen} />
        )
      )}
    </div>
  );
}
