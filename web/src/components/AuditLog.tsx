import { useCallback, useEffect, useRef, useState } from "react";
import { Download } from "lucide-react";
import { Badge } from "./arc/badge/badge";
import { Button } from "./arc/button/button";
import { DropdownMenu } from "./arc/dropdown-menu/dropdown-menu";
import SegmentedControl from "./arc/segmented-control/segmented-control";
import { Boat } from "./Mascot";
import { formatDateTime, useT } from "@/i18n";
import { auditExport, auditLog, type AuditFilter, type AuditRow } from "@/lib/orgs-api";

type Period = "day" | "week" | "month" | "all";
type Group = "all" | "members" | "agents" | "accesses" | "secrets" | "tokens" | "objects" | "runs";
type Outcome = "all" | "ok" | "denied";

// the actions of a group: a prefix the core filters by ("organization."), or one action
const groupAction: Record<Group, string> = {
  all: "",
  members: "organization.",
  agents: "agent.",
  accesses: "access.",
  secrets: "secret.",
  tokens: "token.",
  objects: "object.",
  runs: "run.",
};
const periodHours: Record<Period, number> = { day: 24, week: 24 * 7, month: 24 * 30, all: 0 };

type View = { key: string; items: AuditRow[]; next: string | null };
// shown is the last view the screen drew and kept its filter: a return to the tab draws it at once,
// then refreshes it.
let shown: View | undefined;
let kept: { period: Period; group: Group; outcome: Outcome } = { period: "week", group: "all", outcome: "all" };

const template = { gridTemplateColumns: "8.5rem minmax(0,1.2fr) minmax(0,1.3fr) minmax(0,1fr) 6.5rem" };

// AuditLog is the audit log of the organization for its administrators (spec 022): who changed what,
// newest first, by period, group of actions and outcome; the export takes the same filter as NDJSON.
export default function AuditLog() {
  const t = useT();
  const a = t.orgs.audit;
  const [period, setPeriod] = useState<Period>(kept.period);
  const [group, setGroup] = useState<Group>(kept.group);
  const [outcome, setOutcome] = useState<Outcome>(kept.outcome);
  const [view, setView] = useState(shown);
  const [failed, setFailed] = useState(false);
  const [more, setMore] = useState(false);
  const asked = useRef("");

  const filter = useCallback((): AuditFilter => {
    const h = periodHours[period];
    return {
      from: h ? new Date(Date.now() - h * 3600_000).toISOString().replace(/\.\d+Z$/, "Z") : undefined,
      action: groupAction[group] || undefined,
      outcome: outcome === "all" ? undefined : outcome,
    };
  }, [period, group, outcome]);
  const key = `${period}|${group}|${outcome}`;

  const load = useCallback(() => {
    setFailed(false);
    asked.current = key;
    kept = { period, group, outcome };
    // the last view stays until the next one comes, and is changed for it whole
    return auditLog(filter())
      .then((r) => {
        if (asked.current !== key) return;
        shown = { key, items: r.items, next: r.next };
        setView(shown);
      })
      .catch(() => asked.current === key && setFailed(true));
  }, [filter, key, period, group, outcome]);
  useEffect(() => void load(), [load]);

  const loadMore = async () => {
    if (!view?.next) return;
    setMore(true);
    try {
      const r = await auditLog(filter(), view.next);
      if (asked.current !== view.key) return;
      shown = { key: view.key, items: [...view.items, ...r.items], next: r.next };
      setView(shown);
    } catch {
      setFailed(true);
    } finally {
      setMore(false);
    }
  };

  if (!view && failed) {
    return (
      <main className="grid flex-1 place-items-center p-4 text-center">
        <div className="flex flex-col items-center gap-3 text-[15px] text-faint">
          {a.failed}
          <Button variant="secondary" size="sm" onClick={() => void load()}>
            {a.retry}
          </Button>
        </div>
      </main>
    );
  }
  if (!view) {
    return (
      <main className="grid flex-1 place-items-center p-4 text-[15px] text-faint">
        <Boat size={48} bob />
      </main>
    );
  }

  const who = (r: AuditRow) => {
    switch (r.actor_kind) {
      case "operator":
        return a.operator;
      case "agent":
        return a.onBehalf(r.agent, r.on_behalf_name);
      case "system":
        return r.actor_token || a.system;
      case "token":
        return r.actor_token;
      default:
        return r.actor_name || r.actor_account?.slice(0, 8) || "";
    }
  };
  const what = (r: AuditRow) => a.actions[r.action] ?? r.action;
  const outcomeBadge = (r: AuditRow) =>
    r.outcome === "denied" ? (
      <Badge size="sm" tone="danger">
        {a.denied}
      </Badge>
    ) : (
      <span className="text-[12px] text-faint">{a.sources[r.source]}</span>
    );

  return (
    <main className="flex-1 overflow-y-auto [scrollbar-gutter:stable]">
      <div className="mx-auto w-full max-w-4xl px-4 py-5 md:px-6 md:py-8">
        <div className="flex flex-wrap items-start gap-3">
          <div className="min-w-0 flex-1">
            <h1 className="text-xl font-semibold tracking-tight">{a.title}</h1>
            <p className="mt-1 max-w-3xl text-[14px] text-muted-foreground">{a.hint}</p>
          </div>
          <Button size="sm" variant="secondary" onClick={() => window.location.assign(auditExport(filter()))}>
            <Download size={16} />
            {a.export}
          </Button>
        </div>
        <div className="mt-5 flex flex-wrap items-center gap-2">
          <SegmentedControl
            label={a.period}
            value={period}
            onValueChange={(v) => setPeriod(v as Period)}
            options={(["day", "week", "month", "all"] as const).map((p) => ({ value: p, label: a.periods[p] }))}
          />
          <DropdownMenu
            label={a.groups[group]}
            align="start"
            items={(Object.keys(groupAction) as Group[]).map((g) => ({ key: g, label: a.groups[g], checked: g === group, onSelect: () => setGroup(g) }))}
          />
          <DropdownMenu
            label={a.outcomes[outcome]}
            align="start"
            items={(["all", "ok", "denied"] as const).map((o) => ({ key: o, label: a.outcomes[o], checked: o === outcome, onSelect: () => setOutcome(o) }))}
          />
        </div>
        <div className="mt-4 overflow-hidden rounded-xl border bg-card shadow-panel">
          <div className="hidden gap-3 border-b px-4 py-2 text-[12px] text-faint md:grid" style={template}>
            <span>{a.when}</span>
            <span>{a.who}</span>
            <span>{a.action}</span>
            <span>{a.target}</span>
            <span />
          </div>
          {view.items.length === 0 ? (
            <div className="px-4 py-10 text-center text-[14px] text-faint">{a.empty}</div>
          ) : (
            <ul className="divide-y">
              {view.items.map((r) => (
                <li key={r.id}>
                  <div className="hidden min-h-11 items-center gap-3 px-4 py-2 text-[13px] md:grid" style={template}>
                    <span className="tabular-nums text-muted-foreground">{formatDateTime(r.at)}</span>
                    <span className="truncate font-medium">{who(r)}</span>
                    <span className="truncate">{what(r)}</span>
                    <span className="truncate font-mono text-[12px] text-faint" title={r.target}>
                      {r.target}
                    </span>
                    <span className="justify-self-end">{outcomeBadge(r)}</span>
                  </div>
                  <div className="flex flex-col gap-1 px-4 py-3 md:hidden">
                    <div className="flex items-center gap-2">
                      <span className="min-w-0 flex-1 truncate text-[14px] font-medium">{what(r)}</span>
                      <span className="shrink-0">{outcomeBadge(r)}</span>
                    </div>
                    <div className="flex items-center gap-2 text-[12px] text-faint">
                      <span className="min-w-0 truncate">{who(r)}</span>
                      <span className="ml-auto shrink-0 whitespace-nowrap tabular-nums">{formatDateTime(r.at)}</span>
                    </div>
                    {r.target && <span className="truncate font-mono text-[12px] text-faint">{r.target}</span>}
                  </div>
                </li>
              ))}
            </ul>
          )}
        </div>
        {view.next && (
          <div className="mt-4 flex justify-center">
            <Button variant="secondary" size="sm" disabled={more} onClick={() => void loadMore()}>
              {a.more}
            </Button>
          </div>
        )}
      </div>
    </main>
  );
}
