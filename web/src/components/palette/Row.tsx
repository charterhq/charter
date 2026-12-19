import { Command } from "cmdk";
import { MoreHorizontal } from "lucide-react";
import type { ReactNode } from "react";
import { variants, words } from "@/lib/palette/match";
import { cn } from "@/lib/utils";

// One line of the palette (spec 018, contracts/ui.md) as affectUI's command menu draws it: a tile with an
// icon or a cube, the title, a quieter subtitle, and on the right what the line says about itself (a state,
// a time) or its keys. The letters the query met are marked.

// stay: the action keeps the palette open (it opens another page of it)
export type PaletteAction = { id: string; title: string; icon?: ReactNode; keywords?: string[]; stay?: boolean; run: () => void };

export type PaletteRow = {
  id: string;
  group: string;
  title: string;
  subtitle?: string;
  icon?: ReactNode;
  meta?: ReactNode;
  keys?: string[];
  keywords?: string[];
  // the main action (Enter) and the ones behind → / ⌘K
  run: () => void;
  primary?: string;
  actions?: PaletteAction[];
  // the line keeps the palette open after it runs (a theme, a language)
  stay?: boolean;
  // the line shows only on a search, not in the empty palette
  searchOnly?: boolean;
};

export function Kbd({ children }: { children: ReactNode }) {
  return (
    <kbd className="inline-grid h-5 min-w-5 place-items-center rounded-[5px] px-1.5 font-sans text-[11px] font-medium text-faint shadow-[inset_0_0_0_0.5px_var(--border)]">
      {children}
    </kbd>
  );
}

export function Tile({ children }: { children: ReactNode }) {
  return <span className="grid size-5 shrink-0 place-items-center rounded-[5px] bg-card text-muted-foreground shadow-[0_0_0_0.5px_var(--border)] [&_svg]:size-3">{children}</span>;
}

// Marked puts the letters the query met in the title on a light tint; the other layout counts too.
function Marked({ text, query }: { text: string; query: string }) {
  const lower = text.toLowerCase();
  const spans: [number, number][] = [];
  for (const w of words(query))
    for (const v of variants(w)) {
      const at = lower.indexOf(v);
      if (at >= 0) {
        spans.push([at, at + v.length]);
        break;
      }
    }
  if (!spans.length) return <>{text}</>;
  spans.sort((a, b) => a[0] - b[0]);
  const out: ReactNode[] = [];
  let i = 0;
  for (const [a, b] of spans) {
    if (a < i) continue;
    if (a > i) out.push(text.slice(i, a));
    out.push(
      <mark key={a} className="rounded-[2px] bg-info/15 text-inherit">
        {text.slice(a, b)}
      </mark>,
    );
    i = b;
  }
  out.push(text.slice(i));
  return <>{out}</>;
}

export function Row({ row, query, onMore, moreLabel }: { row: PaletteRow; query: string; onMore?: () => void; moreLabel: string }) {
  return (
    <Command.Item
      value={row.id}
      onSelect={row.run}
      className="group/row flex h-9 cursor-pointer select-none items-center gap-2.5 rounded-[6px] px-2 text-[13px] text-foreground/90 outline-none data-[selected=true]:bg-surface"
    >
      {row.icon}
      <span className="min-w-0 flex-1 truncate">
        <Marked text={row.title} query={query} />
        {row.subtitle && <span className="ml-2 text-faint">{row.subtitle}</span>}
      </span>
      {row.meta && <span className="shrink-0 text-[12px] text-faint">{row.meta}</span>}
      {row.keys && (
        <span aria-hidden className="hidden shrink-0 items-center gap-1 sm:flex">
          {row.keys.map((k) => (
            <Kbd key={k}>{k}</Kbd>
          ))}
        </span>
      )}
      {row.actions?.length && onMore ? (
        // on a phone there is no → nor ⌘K: the actions are behind this button
        <button
          type="button"
          aria-label={moreLabel}
          onPointerDown={(e) => e.preventDefault()}
          onClick={(e) => {
            e.stopPropagation();
            onMore();
          }}
          className={cn("-mr-1 grid size-7 shrink-0 place-items-center rounded-md text-faint hover:bg-accent hover:text-foreground sm:hidden")}
        >
          <MoreHorizontal size={15} />
        </button>
      ) : null}
    </Command.Item>
  );
}
