import * as Dialog from "@radix-ui/react-dialog";
import { Command } from "cmdk";
import { ChevronLeft, CornerDownLeft, Search, Sparkles } from "lucide-react";
import { useEffect, useMemo, useRef, useState, type KeyboardEvent } from "react";
import { agentRows } from "./agents";
import { brokenRows, recentRows, waitRowsFor, waitingRows } from "./home";
import { hintRows, notFoundRow } from "./hints";
import { notBuilder, objectRows, runRows, useCoreSearch } from "./search";
import { Kbd, Row, type PaletteAction, type PaletteRow } from "./Row";
import { useT } from "@/i18n";
import { ensure, useAgents } from "@/lib/agents-store";
import { accounts as listAccounts, type AccountRow } from "@/lib/api";
import { openSettings } from "@/lib/nav";
import { match } from "@/lib/palette/match";
import { parse } from "@/lib/palette/parse";
import { readRecent, type Recent } from "@/lib/palette/recent";
import { useDraft } from "@/lib/store";

// The command palette (spec 018): one field that reaches what the interface and the core can do – an
// agent and the actions of its page, the sections, the commands. Its look is affectUI's command menu
// (.tmp/affectui/command-menu/NOTES.md); the keys are Raycast's: → or ⌘K on a line opens its actions,
// the field then filters them, ← or Esc goes back; Esc clears the field, then closes; Tab jumps between
// groups. The field stays where it is: the window grows and shrinks downward with what it shows.
//
// cmdk gives the list its keys and roles; its own filter is off (ranking is lib/palette/match) and its
// vim keys too (Ctrl K would move the selection). The selection is the id of a line, so a group that comes
// later does not move it.

export type PaletteProps = {
  open: boolean;
  onOpenChange: (open: boolean) => void;
  // the sections and the commands of the app, built where their state lives
  commands: PaletteRow[];
  platform: boolean;
  // "Describe an agent: <text>": a new draft of the builder with the text as its first message
  onDescribe: (text: string) => void;
};

// cmdk selects its first line by itself when nothing is selected; this value is no line
const NONE = "\u0000none";

// a page over the results: the actions of a line, or the runs of an object (by its key)
type Page = { kind: "results" } | { kind: "actions"; row: PaletteRow } | { kind: "runs"; row: PaletteRow; key: string };

export default function Palette({ open, onOpenChange, commands, platform, onDescribe }: PaletteProps) {
  const t = useT();
  const pt = t.palette;
  const { agents, waits } = useAgents();
  const me = useDraft().me;
  const [recent, setRecent] = useState<Recent[]>([]);
  // the empty palette waits for the waits up to 400 ms and is drawn whole; later ones come in below the
  // selection, which stays on its line (the selection is an id)
  const [late, setLate] = useState(false);
  // the accounts, for the platform: asked when the palette opens
  const [people, setPeople] = useState<AccountRow[]>([]);
  useEffect(() => {
    if (open && platform) void listAccounts().then(setPeople, () => setPeople([]));
  }, [open, platform]);
  const [query, setQuery] = useState("");
  const [filter, setFilter] = useState("");
  const [page, setPage] = useState<Page>({ kind: "results" });
  const [selected, setSelected] = useState("");
  const [back, setBack] = useState(""); // the line to select again when the actions close
  const input = useRef<HTMLInputElement>(null);
  // the person moved the selection (arrows, the pointer) since the query last changed
  const moved = useRef(false);
  const [blank, setBlank] = useState(0);

  // the agents are asked when the palette opens and nothing else asks for them
  useEffect(() => {
    if (open) {
      void ensure();
      setRecent(readRecent(me));
      setLate(false);
      const t = setTimeout(() => setLate(true), 400);
      return () => clearTimeout(t);
    } else {
      setPage({ kind: "results" });
      setQuery("");
      setFilter("");
    }
  }, [open, me]);

  const holding = open && !query.trim() && !waits && !late;
  const hints = useMemo(() => parse(query, agents ?? []), [query, agents]);
  const uuid = hints.find((h) => h.kind === "uuid")?.id;
  // the search of the core, each kind its own question; a pasted id is asked of both
  const objects = useCoreSearch("objects", query, open);
  const runs = useCoreSearch("runs", query, open);
  const q = query.trim();
  const uuidAnswered = !!uuid && objects?.q === q && runs?.q === q;
  const ofKey = page.kind === "runs" ? page.key : "";
  const ofObject = useCoreSearch("runs", ofKey, open && !!ofKey);
  const openRunsOf = (row: PaletteRow, key: string) => {
    setPage({ kind: "runs", row, key });
    setFilter("");
    setSelected("");
  };
  const rows = useMemo<PaletteRow[]>(() => {
    if (holding) return [];
    const typed = !!query.trim();
    // a pasted id is the one thing asked: its run or object, or "not found"
    if (uuid) {
      if (!uuidAnswered) return [];
      const lines = [...runRows(runs!.items, agents, t, ""), ...objectRows(objects!.items, agents, t, openRunsOf, "")];
      // nothing found: "not found", unless a search failed – then nothing is known, no line
      return lines.length || objects!.failed || runs!.failed ? lines : [notFoundRow(uuid, t)];
    }
    const state = hints.find((h) => h.kind === "state")?.state;
    const own = typed
      ? [
          ...hintRows(hints, agents, platform, t),
          // the agents found by name too, past those the state already shows ("work" is both)
          ...agentRows(agents, query, platform, t).filter((r) => !state || !r.id.startsWith("agent:") || agents?.find((a) => `agent:${a.name}` === r.id)?.state !== state),
          ...waitRowsFor(waits?.waits, query, t),
          ...objectRows(notBuilder(objects?.items ?? []), agents, t, openRunsOf),
          ...runRows(runs?.items ?? [], agents, t),
        ]
      : [...waitingRows(waits?.waits, t), ...brokenRows(agents, platform, t), ...recentRows(recent, agents, platform, t)];
    // the commands keep the order of their groups; within a group the best first
    const order = [...new Set(commands.map((c) => c.group))];
    const met = typed ? match(query, commands, (c) => [c.title, ...(c.keywords ?? [])]) : commands.filter((c) => !c.searchOnly);
    const rest = order.flatMap((g) => met.filter((c) => c.group === g));
    const accountRows: PaletteRow[] = typed
      ? match(query, people.filter((p) => !p.service), (p) => [p.name ?? "", p.username])
          .slice(0, 5)
          .map((p) => ({
            id: `account:${p.id}`,
            group: pt.groups.accounts,
            title: p.name || p.username,
            subtitle: p.name ? p.username : undefined,
            icon: <span className="grid size-5 shrink-0 place-items-center rounded-full bg-primary text-micro font-semibold text-primary-foreground">{(p.name || p.username).slice(0, 1).toUpperCase()}</span>,
            run: () => openSettings("accounts"),
          }))
      : [];
    // "Describe an agent" closes the list, from 2 letters: Enter never makes a draft by chance
    const describe: PaletteRow[] =
      query.trim().length >= 2
        ? [{ id: "cmd:describe", group: pt.groups.commands, title: pt.describe(query.trim()), icon: <span className="grid size-5 shrink-0 place-items-center rounded-[5px] bg-card text-muted-foreground shadow-[0_0_0_0.5px_var(--border)] [&_svg]:size-3"><Sparkles /></span>, run: () => onDescribe(query.trim()) }]
        : [];
    // the commands' group last, "Describe" at its end
    const head = rest.filter((r) => r.group !== pt.groups.commands);
    const tail = rest.filter((r) => r.group === pt.groups.commands);
    return [...own, ...accountRows, ...head, ...tail, ...describe];
  }, [holding, uuid, uuidAnswered, objects, runs, hints, agents, waits, recent, query, platform, t, commands, people, onDescribe, pt]);

  const actions = useMemo<PaletteAction[]>(
    () => (page.kind === "actions" ? match(filter, page.row.actions ?? [], (a) => [a.title, ...(a.keywords ?? [])]) : []),
    [page, filter],
  );
  // the runs of an object, filtered by the field
  const ofRows = useMemo<PaletteRow[]>(() => {
    if (page.kind !== "runs" || ofObject?.q !== page.key) return [];
    return match(filter, runRows(ofObject.items, agents, t), (r) => [r.title, r.subtitle ?? ""]);
  }, [page, ofObject, filter, agents, t]);

  // the lines on screen in their order, and their groups – for the selection and Tab
  const ids = (page.kind === "results" ? rows : page.kind === "runs" ? ofRows : actions).map((r) => r.id);
  // "Describe an agent" is never selected by itself: a draft is made only by going down to it
  const current = ids.includes(selected) ? selected : (ids.find((id) => id !== "cmd:describe") ?? "");
  // the selection is pinned to its line once drawn: a group that comes later does not move it
  useEffect(() => {
    if (current && current !== selected) setSelected(current);
  }, [current, selected]);
  const row = page.kind === "results" ? rows.find((r) => r.id === current) : page.kind === "runs" ? ofRows.find((r) => r.id === current) : undefined;

  const run = (f: () => void, stay?: boolean) => {
    if (!stay) onOpenChange(false);
    // a dialog opened by the line comes after the palette has let the focus go
    setTimeout(f, 0);
  };

  const openActions = (r: PaletteRow | undefined) => {
    if (!r?.actions?.length) return false;
    setBack(r.id);
    setPage({ kind: "actions", row: r });
    setFilter("");
    setSelected(r.actions[0].id);
    return true;
  };
  const closeActions = () => {
    setPage({ kind: "results" });
    setSelected(back);
  };

  const onKey = (e: KeyboardEvent<HTMLDivElement>) => {
    if (e.key === "ArrowDown" || e.key === "ArrowUp") moved.current = true;
    const field = input.current;
    const atEnd = !field || field.selectionStart === field.value.length;
    if ((e.metaKey || e.ctrlKey) && e.code === "KeyK") {
      e.preventDefault();
      e.stopPropagation();
      if (page.kind === "results") openActions(row);
      else closeActions();
      return;
    }
    // ⌘1…⌘5 answer the first waits of the empty palette
    if ((e.metaKey || e.ctrlKey) && /^Digit[1-5]$/.test(e.code) && page.kind === "results" && !query.trim()) {
      const w = rows.filter((r) => r.keys)[Number(e.code.slice(5)) - 1];
      e.preventDefault();
      if (w) run(w.run);
      return;
    }
    if (e.key === "ArrowRight" && page.kind === "results" && atEnd && openActions(row)) {
      e.preventDefault();
      return;
    }
    if (e.key === "ArrowLeft" && page.kind !== "results" && !filter) {
      e.preventDefault();
      closeActions();
      return;
    }
    if (e.key === "Tab" && page.kind === "results" && rows.length) {
      e.preventDefault();
      const groups = [...new Set(rows.map((r) => r.group))];
      const at = groups.indexOf(row?.group ?? groups[0]);
      const next = groups[(at + (e.shiftKey ? groups.length - 1 : 1)) % groups.length];
      setSelected(rows.find((r) => r.group === next)!.id);
    }
  };

  // Esc: back from the actions, then clear the field, then close
  const onEscape = (e: globalThis.KeyboardEvent) => {
    if (page.kind !== "results") {
      e.preventDefault();
      closeActions();
    } else if (query) {
      e.preventDefault();
      setQuery("");
    }
  };

  const grouped = useMemo(() => {
    const out: [string, PaletteRow[]][] = [];
    for (const r of rows) {
      const last = out[out.length - 1];
      if (last && last[0] === r.group) last[1].push(r);
      else out.push([r.group, [r]]);
    }
    return out;
  }, [rows]);

  const primary = page.kind === "actions" ? actions.find((a) => a.id === current)?.title : row && (row.primary ?? t.agentsView.open);
  const answered = page.kind === "runs" ? ofObject?.q === page.key : !holding && !(uuid && !uuidAnswered);

  return (
    <Dialog.Root open={open} onOpenChange={onOpenChange}>
      <Dialog.Portal>
        <Dialog.Overlay className="fixed inset-0 z-50 bg-black/40 backdrop-blur-[2px] data-[state=open]:animate-[fade-in_.12s_ease-out]" />
        <Dialog.Content
          aria-describedby={undefined}
          onEscapeKeyDown={onEscape}
          onOpenAutoFocus={(e) => {
            e.preventDefault();
            input.current?.focus();
          }}
          className="fixed left-1/2 top-[14%] z-50 w-[min(600px,calc(100vw-24px))] -translate-x-1/2 overflow-hidden rounded-xl border bg-popover text-popover-foreground shadow-floating outline-none data-[state=open]:animate-[fade-in_.12s_ease-out]"
        >
          <Dialog.Title className="sr-only">{pt.label}</Dialog.Title>
          <Command shouldFilter={false} vimBindings={false} loop
            value={current || NONE + blank}
            // cmdk picks a line by itself too; "Describe" is taken only when the person went to it – else a
            // new blank value puts cmdk back to no line
            onValueChange={(v) => {
              if (v !== "cmd:describe" || moved.current) setSelected(v);
              else setBlank((n) => n + 1);
            }}
            onPointerMove={() => (moved.current = true)} onKeyDown={onKey} label={pt.label}>
            <div className="flex h-12 items-center gap-3 border-b pl-3.5 pr-3">
              {page.kind !== "results" ? (
                <button type="button" aria-label={pt.footer.back} onClick={closeActions} className="-ml-1 grid size-6 place-items-center rounded-md text-faint hover:bg-accent hover:text-foreground">
                  <ChevronLeft size={16} />
                </button>
              ) : (
                <Search size={16} className="shrink-0 text-faint" aria-hidden />
              )}
              <Command.Input
                ref={input}
                value={page.kind === "results" ? query : filter}
                onValueChange={(v) => {
                  // typing starts the selection over from the first line
                  setSelected("");
                  moved.current = false;
                  (page.kind === "results" ? setQuery : setFilter)(v);
                }}
                placeholder={page.kind === "results" ? pt.placeholder : page.kind === "runs" ? pt.filterRuns : pt.filterActions}
                className="h-full min-w-0 flex-1 bg-transparent text-item outline-none placeholder:text-faint"
              />
              {page.kind !== "results" && (
                <span className="max-w-[40%] shrink-0 truncate text-small text-faint">{page.kind === "runs" ? `${pt.runsOf} · ${page.row.title}` : page.row.title}</span>
              )}
              <span aria-hidden className="hidden sm:inline-flex">
                <Kbd>
                  <CornerDownLeft size={11} />
                </Kbd>
              </span>
            </div>
            <Command.List label={pt.label} className="max-h-[360px] overflow-y-auto overscroll-contain px-1 pb-1 [scrollbar-width:thin]">
              {answered && <Command.Empty className="px-3 py-6 text-center text-ui text-faint">{pt.empty}</Command.Empty>}
              {page.kind === "results"
                ? grouped.map(([group, list]) => (
                    <Command.Group
                      key={group}
                      heading={group || undefined}
                      className="[&_[cmdk-group-heading]]:flex [&_[cmdk-group-heading]]:h-7 [&_[cmdk-group-heading]]:items-end [&_[cmdk-group-heading]]:px-2 [&_[cmdk-group-heading]]:pb-1 [&_[cmdk-group-heading]]:text-caption [&_[cmdk-group-heading]]:font-medium [&_[cmdk-group-heading]]:uppercase [&_[cmdk-group-heading]]:tracking-wide [&_[cmdk-group-heading]]:text-faint"
                    >
                      {list.map((r) => (
                        <Row key={r.id} row={{ ...r, run: () => run(r.run, r.stay) }} query={query} moreLabel={pt.more} onMore={() => openActions(r)} />
                      ))}
                    </Command.Group>
                  ))
                : page.kind === "runs" ? (
                    <Command.Group heading={pt.runsOf} className="[&_[cmdk-group-heading]]:sr-only pt-1">
                      {ofRows.map((r) => (
                        <Row key={r.id} row={{ ...r, run: () => run(r.run) }} query={filter} moreLabel={pt.more} />
                      ))}
                    </Command.Group>
                  ) : (
                    <Command.Group heading={pt.actionsOf(page.row.title)} className="[&_[cmdk-group-heading]]:sr-only pt-1">
                      {actions.map((a) => (
                        <Row
                          key={a.id}
                          row={{ id: a.id, group: "", title: a.title, icon: a.icon && <span className="grid size-5 shrink-0 place-items-center text-muted-foreground [&_svg]:size-3.5">{a.icon}</span>, run: () => run(a.run, a.stay) }}
                          query={filter}
                          moreLabel={pt.more}
                        />
                      ))}
                    </Command.Group>
                  )}
            </Command.List>
            <footer aria-hidden className="hidden h-10 items-center gap-3 border-t px-3 text-small text-faint sm:flex">
              {page.kind === "results" ? (
                <span className="flex items-center gap-1.5">
                  <Kbd>Tab</Kbd> {pt.footer.sections}
                </span>
              ) : (
                <span className="flex items-center gap-1.5">
                  <Kbd>Esc</Kbd> {pt.footer.back}
                </span>
              )}
              <span className="ml-auto flex items-center gap-1.5">
                {primary && (
                  <>
                    <span className="max-w-48 truncate text-muted-foreground">{primary}</span>
                    <Kbd>
                      <CornerDownLeft size={11} />
                    </Kbd>
                  </>
                )}
                {page.kind === "results" && row?.actions?.length ? (
                  <>
                    <span className="ml-2">{pt.footer.actions}</span>
                    <Kbd>⌘</Kbd>
                    <Kbd>K</Kbd>
                  </>
                ) : null}
              </span>
            </footer>
          </Command>
        </Dialog.Content>
      </Dialog.Portal>
    </Dialog.Root>
  );
}
