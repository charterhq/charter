import { ChevronDown, Minus, PanelLeftClose, PanelLeftOpen, X } from "lucide-react";
import { useState } from "react";
import { useT } from "@/i18n";
import { useDraft } from "@/lib/store";
import { FIELDS, type Facets as FacetData, type Field, type Query } from "@/lib/journal";
import { cn } from "@/lib/utils";

// Filters of the journal: the values of each field with their counts over the window and the other
// filters. A click keeps a value, the minus excludes it; error has one value, true.

export function picked(q: Query): number {
  return FIELDS.reduce((n, f) => n + (q.keep[f]?.length ?? 0) + (q.drop[f]?.length ?? 0), 0);
}

export function Facets({
  data,
  query,
  onQuery,
  onCollapse,
  onClose,
}: {
  data?: FacetData;
  query: Query;
  onQuery: (q: Query) => void;
  onCollapse?: () => void;
  onClose?: () => void;
}) {
  const t = useT();
  // the owner of the agent is the platform's filter
  const platform = !!useDraft().platform;
  const [shut, setShut] = useState<Partial<Record<Field, boolean>>>({});
  const [search, setSearch] = useState<Partial<Record<Field, string>>>({});
  const toggle = (f: Field, v: string, drop: boolean) => {
    const keep = { ...query.keep }, out = { ...query.drop };
    const inKeep = keep[f]?.includes(v), inDrop = out[f]?.includes(v);
    keep[f] = (keep[f] ?? []).filter((x) => x !== v);
    out[f] = (out[f] ?? []).filter((x) => x !== v);
    if (drop && !inDrop) out[f] = [...out[f]!, v];
    if (!drop && !inKeep) keep[f] = f === "error" ? [v] : [...keep[f]!, v];
    onQuery({ ...query, keep, drop: out });
  };
  // the words of a value: the core's for its own words, the agent's for a result, the value itself else
  const label = (f: Field, v: string, own?: string | null) =>
    f === "status" ? (v === "" ? t.journal.status.running : (t.journal.status[v as keyof typeof t.journal.status] ?? v))
    : f === "category" ? (t.journal.category[v as keyof typeof t.journal.category] ?? v)
    : f === "polarity" ? (t.journal.polarity[v] ?? v)
    : f === "outcome_source" ? (t.journal.source[v] ?? v)
    : f === "trigger" ? (t.journal.trigger[v] ?? v)
    : f === "outcome" || f === "owner" ? (own ?? v)
    : f === "error" ? (v === "true" ? t.journal.filters.withErrors : t.journal.filters.withoutErrors)
    : v;
  return (
    <div className="space-y-4">
      <div className="flex items-center justify-between">
        <span className="text-ui font-semibold">{t.journal.filters.title}</span>
        <span className="flex items-center gap-1">
          {picked(query) > 0 && (
            <button onClick={() => onQuery({ ...query, keep: {}, drop: {} })} className="rounded-md px-1.5 py-0.5 text-small text-muted-foreground hover:bg-surface hover:text-foreground">
              {t.journal.filters.reset}
            </button>
          )}
          {onCollapse && (
            <button aria-label={t.journal.filters.collapse} onClick={onCollapse} className="rounded-md p-1 text-muted-foreground hover:bg-surface hover:text-foreground">
              <PanelLeftClose size={15} />
            </button>
          )}
          {onClose && (
            <button aria-label={t.journal.panel.close} onClick={onClose} className="rounded-md p-1 text-muted-foreground hover:bg-surface hover:text-foreground">
              <X size={16} />
            </button>
          )}
        </span>
      </div>
      {FIELDS.filter((f) => f !== "owner" || platform).map((f) => {
        const facet = data?.fields[f];
        const q = (search[f] ?? "").toLowerCase();
        const values = (facet?.values ?? []).filter((v) => !q || label(f, v.value, v.label).toLowerCase().includes(q));
        return (
          <div key={f}>
            <button
              onClick={() => setShut({ ...shut, [f]: !shut[f] })}
              aria-expanded={!shut[f]}
              className="mb-1 flex w-full items-center justify-between text-small font-medium text-muted-foreground"
            >
              {t.journal.filters.field[f]}
              <ChevronDown size={13} className={cn("transition-transform", shut[f] && "-rotate-90")} />
            </button>
            {!shut[f] && (
              <>
                {(facet?.values.length ?? 0) > 8 && (
                  <input
                    value={search[f] ?? ""}
                    onChange={(e) => setSearch({ ...search, [f]: e.target.value })}
                    placeholder={t.journal.filters.search}
                    aria-label={t.journal.filters.search}
                    className="mb-1 h-7 w-full rounded-md border bg-transparent px-2 text-small outline-none placeholder:text-faint focus:border-border-strong"
                  />
                )}
                {!facet && <div className="px-1.5 py-1 text-small text-faint">…</div>}
                {values.map((v) => {
                  const on = query.keep[f]?.includes(v.value);
                  const off = query.drop[f]?.includes(v.value);
                  return (
                    // the count stands at the edge; the minus to exclude takes its place when the row has been
                    // pointed at for a moment, so passing over the list moves nothing
                    <div key={v.value} className="group relative flex items-center rounded-md hover:bg-surface">
                      <button
                        role="checkbox"
                        aria-checked={!!on}
                        onClick={() => toggle(f, v.value, false)}
                        className="flex min-w-0 flex-1 items-center gap-2 py-1 pr-2 pl-1.5 text-left text-ui"
                      >
                        <span className={cn("grid size-3.5 shrink-0 place-items-center rounded border", on ? "border-primary bg-primary" : off ? "border-destructive" : "border-border-strong")}>
                          {on && <span className="size-1.5 rounded-sm bg-primary-foreground" />}
                          {off && <Minus size={10} className="text-destructive" />}
                        </span>
                        <span className={cn("min-w-0 flex-1 truncate", off && "text-faint line-through")} title={f === "outcome" ? v.value : undefined}>
                          {label(f, v.value, v.label) || "–"}
                        </span>
                        <span
                          className={cn(
                            "text-small tabular-nums text-faint transition-[margin] duration-150",
                            f !== "error" && "group-focus-within:mr-6 group-hover:mr-6 group-hover:delay-150",
                          )}
                        >
                          {v.count}
                        </span>
                      </button>
                      {f !== "error" && (
                        <button
                          aria-label={t.journal.filters.exclude(label(f, v.value, v.label))}
                          onClick={() => toggle(f, v.value, true)}
                          className="absolute right-0.5 rounded p-1 text-faint opacity-0 transition-opacity duration-150 hover:text-destructive focus:opacity-100 group-hover:opacity-100 group-hover:delay-150"
                        >
                          <Minus size={12} />
                        </button>
                      )}
                    </div>
                  );
                })}
                {(facet?.other ?? 0) > 0 && <div className="px-1.5 py-0.5 text-small text-faint">{t.journal.filters.other(facet!.other)}</div>}
              </>
            )}
          </div>
        );
      })}
    </div>
  );
}

// The collapsed filters: a narrow strip with the name written along it.
export function FacetsRail({ count, onOpen }: { count: number; onOpen: () => void }) {
  const t = useT();
  return (
    <button
      onClick={onOpen}
      aria-label={t.journal.filters.expand}
      className="hidden min-h-0 flex-col items-center gap-3 rounded-md border bg-card px-2 py-3 text-muted-foreground shadow-panel hover:text-foreground lg:flex"
    >
      <PanelLeftOpen size={15} />
      <span className="rotate-180 text-ui font-medium [writing-mode:vertical-rl]">
        {t.journal.filters.title}
        {count > 0 ? ` · ${count}` : ""}
      </span>
    </button>
  );
}
