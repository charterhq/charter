import { useEffect, useState } from "react";
import { Badge } from "../arc/badge/badge";
import { Button } from "../arc/button/button";
import { Dialog, DialogContent } from "../arc/dialog/dialog";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { LoadFailed } from "./later";
import { useT } from "@/i18n";
import { ApiError, type AgentSettings, type SystemItem } from "@/lib/api";

// Who sees the agent in the chat of Charter besides its owner and the administrators (036). It is kept beside the
// owner, not in the package: a change makes no version and works at once. Opening shows first what people will be able
// to do through the agent; closing asks nothing.
export function Access({ settings, systems, reads, onRetry, own, platform, onSee }: {
  settings: AgentSettings;
  systems: SystemItem[];
  // the functions the agent reads with; absent – the core did not say, and nobody opens an agent without seeing it
  reads?: string[];
  onRetry?: () => void;
  // the reader owns the agent: an administrator is told of the owner instead
  own: boolean;
  platform: boolean;
  onSee: (to: "owner" | "org") => Promise<void>;
}) {
  const u = useT().settings.access;
  const [asking, setAsking] = useState(false);
  const [busy, setBusy] = useState(false);
  const [chosen, setChosen] = useState<"owner" | "org">(); // shown at once, until the settings are read again
  const [error, setError] = useState<string>();
  const a = settings.access;
  useEffect(() => setChosen(undefined), [settings]);
  if (!a?.sources.length) return null;
  const to = chosen ?? a.visible_to;
  const chat = settings.connections.some((c) => c.surface?.sources.some((s) => s.kind === "chat"));
  const set = async (next: "owner" | "org") => {
    setBusy(true);
    setError(undefined);
    try {
      await onSee(next);
      setChosen(next);
      setAsking(false);
    } catch (e) {
      setError(e instanceof ApiError ? e.message : String(e));
    }
    setBusy(false);
  };
  const lines = to === "owner" ? [own ? u.closed : u.closedOther, u.running] : [!a.live && u.notLive, u.open];
  const shared = a.visible_to === "installation";
  return (
    <section className="space-y-3">
      <div>
        <h3 className="text-body font-semibold">{u.title}</h3>
        <p className="mt-0.5 text-ui text-muted-foreground">{u.intro}</p>
      </div>
      <div className="space-y-3 rounded-xl border bg-card px-4 py-3 shadow-panel">
        {shared && !platform ? (
          <Badge size="sm" tone="neutral">
            {u.installation}
          </Badge>
        ) : (
          <SegmentedControl
            label={u.title}
            value={to}
            onValueChange={(v) => {
              if (busy || v === to || v === "installation") return;
              setError(undefined);
              if (v === "org" && !shared) setAsking(true);
              else void set(v as "owner" | "org");
            }}
            options={[{ value: "owner", label: own ? u.me : u.owner }, { value: "org", label: u.org }, ...(shared ? [{ value: "installation", label: u.installation }] : [])]}
          />
        )}
        <div className="min-h-[42px] space-y-0.5 text-ui text-muted-foreground">
          {lines.map((l) => l && <p key={l}>{l}</p>)}
          {a.sources.filter((s) => s.users.length + s.groups.length > 0).map((s) => (
            <p key={`${s.connection} ${s.source}`}>{u.named(a.sources.length > 1 ? `${s.connection}, ${s.source}` : "", [...s.users, ...s.groups.map(u.group)].join(", "))}</p>
          ))}
          {chat && <p>{u.chat}</p>}
        </div>
        {error && !asking && (
          <p role="alert" className="text-ui text-destructive">
            {error}
          </p>
        )}
      </div>
      <Dialog open={asking} onOpenChange={(o) => !o && !busy && setAsking(false)}>
        <DialogContent title={u.ask} description={u.askText}>
          <div className="space-y-4">
            {reads ? <Can settings={settings} systems={systems} reads={reads} /> : <LoadFailed onRetry={onRetry} />}
            {error && (
              <p role="alert" className="text-ui text-destructive">
                {error}
              </p>
            )}
            <div className="flex justify-end gap-2 pt-1">
              <Button variant="ghost" disabled={busy} onClick={() => setAsking(false)}>
                {u.cancel}
              </Button>
              <Button disabled={busy || !reads} onClick={() => void set("org")}>
                {u.confirm}
              </Button>
            </div>
          </div>
        </DialogContent>
      </Dialog>
    </section>
  );
}

// Can is what people get through the agent: what it reads and changes with the key of its owner, and its other actions.
function Can({ settings, systems, reads }: { settings: AgentSettings; systems: SystemItem[]; reads: string[] }) {
  const u = useT().settings.access;
  const used = systems.flatMap((s) => (s.unused ? [] : s.functions.filter((f) => f.state !== "forbidden").map((f) => ({ s, f }))));
  const names = new Set(systems.map((s) => s.name));
  const actions = new Map(settings.connections.flatMap((c) => c.surface?.actions ?? []).filter((x) => !names.has(x.function.split(".")[0])).map((x) => [x.function, x]));
  const groups = [
    { label: u.reads, rows: used.filter((x) => x.f.effect === "read").map((x) => ({ key: `${x.s.name}.${x.f.name}`, text: `${x.s.title}: ${x.f.title}`, how: "" })).concat([...new Set(reads)].filter((f) => !names.has(f.split(".")[0])).map((f) => ({ key: f, text: f, how: "" }))) },
    {
      label: u.changes,
      rows: [
        ...used.filter((x) => x.f.effect === "change").map((x) => ({ key: `${x.s.name}.${x.f.name}`, text: `${x.s.title}: ${x.f.title}`, how: x.f.mode === "auto" ? u.byItself : u.asksOwner })),
        ...[...actions.values()].map((x) => ({ key: x.function, text: x.function, how: !x.approval ? u.byItself : x.distinct_approver ? u.asksAnother : u.asks })),
      ],
    },
  ].filter((g) => g.rows.length);
  if (!groups.length) return <p className="text-ui text-muted-foreground">{u.nothing}</p>;
  return (
    <div className="max-h-[40dvh] space-y-3 overflow-y-auto rounded-lg border px-3 py-2.5 text-ui">
      {groups.map((g) => (
        <div key={g.label}>
          <p className="text-muted-foreground">{g.label}</p>
          <ul className="mt-1 space-y-1">
            {g.rows.map((r) => (
              <li key={r.key} className="[overflow-wrap:anywhere]">
                {r.text}
                {r.how && <span className={r.how === u.byItself ? "text-warning" : "text-muted-foreground"}> – {r.how}</span>}
              </li>
            ))}
          </ul>
        </div>
      ))}
    </div>
  );
}
