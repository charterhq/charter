import { CircleAlert, FileInput, ListChecks, Send, ShieldCheck, Sparkles, UserCheck, Zap, type LucideIcon } from "lucide-react";
import type { RailStep, ScenarioAccess, TopoScenario } from "./topo-data";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";

// The rails of one scenario (spec 012, FR-002а, FR-062а) as a short trail: a line per step the core runs,
// the model's step the one coloured place, tools as chips with what they may do, and where it ends if it
// fails. A block: data through props, no store – the builder and the diff of versions take it as is.

const ICON: Record<RailStep["step"], LucideIcon> = {
  preparing: FileInput,
  model: Sparkles,
  validating: ShieldCheck,
  checking: ListChecks,
  approving: UserCheck,
  executing: Zap,
  responding: Send,
};

export function NodeRail({ node, access, fallback, onAccess, onJournal }: { node: TopoScenario; access?: ScenarioAccess; fallback?: string; onAccess?: (fn: string) => void; onJournal?: () => void }) {
  const t = useT();
  const r = t.rail;
  return (
    <div>
      <div className="pr-8 text-body font-semibold">{node.label || node.name}</div>
      {node.description && <p className="mt-0.5 text-ui text-muted-foreground">{node.description}</p>}

      <ol className="relative mt-5 before:absolute before:top-3 before:bottom-3 before:left-[11px] before:w-px before:bg-border">
        {node.rail.map((s, i) => {
          const I = ICON[s.step];
          return (
            <li key={i} className="relative flex gap-3 pb-4 last:pb-0">
              <span
                className={cn(
                  "z-10 grid size-6 shrink-0 place-items-center rounded-full border bg-card",
                  s.by === "model" && "rail-model border-transparent",
                  s.by === "person" && "border-warning/50 text-warning",
                )}
              >
                <I size={12} className={cn(s.by === "core" && "text-muted-foreground", s.by === "model" && "text-[var(--rail-model)]")} />
              </span>
              <div className="min-w-0 flex-1 pt-0.5">
                <div className="flex items-baseline gap-2">
                  <span className="text-ui font-medium">{r.step[s.step]}</span>
                  {s.by !== "core" && <span className={cn("text-caption", s.by === "model" ? "text-[var(--rail-model)]" : "text-warning")}>{r.by[s.by]}</span>}
                </div>
                <Meta s={s} access={access} onAccess={onAccess} />
              </div>
            </li>
          );
        })}
      </ol>

      <div className="mt-4 flex gap-3 rounded-[10px] bg-muted/60 px-3 py-2.5 text-small">
        <CircleAlert size={14} className="mt-px shrink-0 text-faint" />
        <span className="text-muted-foreground">
          {r.failure}: {fallback ?? r.failureCore}
        </span>
      </div>

      {onJournal && (
        <button type="button" onClick={onJournal} className="mt-4 text-ui text-muted-foreground underline-offset-4 hover:text-foreground hover:underline">
          {r.journal}
        </button>
      )}
    </div>
  );
}

const names = (f: { name: string; title?: string }[]) => f.map((x) => x.title || x.name).join(", ");

function Meta({ s, access, onAccess }: { s: RailStep; access?: ScenarioAccess; onAccess?: (fn: string) => void }) {
  const t = useT();
  const r = t.rail;
  const line = (text: string) => <div className="truncate text-small text-faint">{text}</div>;
  switch (s.step) {
    case "preparing":
      return (
        <>
          {line(s.fields.length ? names(s.fields) : r.noFields)}
          {!!s.tools?.length && line(r.gathers(s.tools.map((x) => x.name).join(", ")))}
        </>
      );
    case "validating":
      return line([names(s.fields), s.outcomes?.map((o) => o.label).join(" / ")].filter(Boolean).join(" · "));
    case "checking":
      return line(r.checkingShort);
    case "approving":
      return line([s.approvers.join(", "), s.distinct_approver && r.distinct, s.timeout && r.timeout(s.timeout)].filter(Boolean).join(" · "));
    case "executing":
      return <div className="truncate font-mono text-small text-faint">{s.function}</div>;
    case "responding":
      return line(r.respondingShort);
    case "model":
      return (
        <>
          {line([s.class, s.autonomy === "act" ? r.acts : r.advises, s.max_steps && r.maxSteps(s.max_steps)].filter(Boolean).join(" · "))}
          {s.tools.length > 0 && (
            <div className="mt-1.5 flex flex-wrap gap-1">
              {s.tools.map((tool) => {
                const missing = access?.missing.some((m) => m.function === tool.name);
                const read = access?.read.includes(tool.name);
                const kind = tool.kind === "builtin" ? "builtin" : tool.kind === "pattern" ? "pattern" : missing ? "missing" : read ? "read" : "change";
                return (
                  <button
                    key={tool.name}
                    type="button"
                    disabled={kind !== "missing" || !onAccess}
                    onClick={() => onAccess?.(tool.name)}
                    title={r.tool[kind]}
                    className={cn(
                      "flex items-center gap-1 rounded-md border px-1.5 py-0.5 font-mono text-caption",
                      kind === "missing" ? "border-destructive/40 text-destructive hover:bg-destructive/10" : "cursor-default text-muted-foreground",
                    )}
                  >
                    <span className={cn("size-1.5 rounded-full", kind === "read" && "bg-success", kind === "change" && "bg-warning", kind === "missing" && "bg-destructive", (kind === "pattern" || kind === "builtin") && "bg-border")} />
                    {tool.name}
                  </button>
                );
              })}
            </div>
          )}
        </>
      );
  }
}
