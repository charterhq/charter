import { ChevronDown, PencilLine, Undo2 } from "lucide-react";
import { useEffect, useMemo, useState } from "react";
import { Button } from "../arc/button/button";
import { Collapse } from "../blocks/Collapse";
import { useT } from "@/i18n";
import { draftFile, type AgentDraft, type DraftChange, type DraftFile } from "@/lib/api";
import { diffLines } from "@/lib/diff";
import { forgetChanges, moveChanges, takeSide, type Draft } from "@/lib/store";
import { cn } from "@/lib/utils";
import { Trials, useTrials } from "./Trials";

// What the draft changes in the published agent, file by file: the lines of each, what to do when a newer
// version changed the same file, and the way back. The core says what differs, not the model.

export function Changes({ d, work, wide }: { d: Draft; work: AgentDraft; wide: boolean }) {
  const t = useT();
  const [open, setOpen] = useState<string | undefined>(work.conflicts[0] ?? work.files[0]?.path);
  // the first change of an empty draft opens as it comes
  const only = work.files.length === 1 ? work.files[0].path : undefined;
  useEffect(() => {
    if (only) setOpen(only);
  }, [only]);
  // a move to a newer version met a conflict: what is to be decided opens
  const conflict = work.conflicts[0];
  useEffect(() => {
    if (conflict) setOpen(conflict);
  }, [conflict]);
  const tries = work.files.length > 0 && !work.problems.length && !work.conflicts.length && !d.stage;
  const trials = useTrials(d.id, tries, String(d.rev));
  if (!work.files.length)
    return (
      <div className="flex flex-col items-center px-6 py-12 text-center">
        <span className="grid size-10 place-items-center rounded-xl border bg-surface text-muted-foreground">
          <PencilLine size={18} aria-hidden />
        </span>
        <p className="mt-3 text-ui font-medium">{t.ws.changes.none}</p>
        <p className="mt-1 text-small text-faint">{t.ws.changes.noneHint}</p>
      </div>
    );
  return (
    <>
      {work.problems.length > 0 && (
        <ul className="mb-3 space-y-1 rounded-xl border border-destructive/40 px-3.5 py-2.5 text-small text-destructive">
          {work.problems.map((p) => (
            <li key={p} className="[overflow-wrap:anywhere]">
              {p}
            </li>
          ))}
        </ul>
      )}
      <ul className={cn("space-y-2", wide && "mx-auto max-w-[880px]")}>
        {work.files.map((f) => (
          <FileChange
            key={f.path}
            object={d.id}
            rev={d.rev}
            base={work.base}
            f={f}
            conflict={work.conflicts.includes(f.path)}
            closed={d.stage > 0}
            open={open === f.path}
            onToggle={() => setOpen(open === f.path ? undefined : f.path)}
          />
        ))}
      </ul>
      {tries && trials.data?.can_try && (
        <Trials object={d.id} data={trials.data} load={() => void trials.load()} real className={cn("mt-3 overflow-hidden rounded-xl border pb-1.5", wide && "mx-auto max-w-[880px]")} />
      )}
    </>
  );
}

const name = (path: string) => path.slice(path.lastIndexOf("/") + 1);

function FileChange({ object, rev, base, f, conflict, closed, open, onToggle }: { object: string; rev: number; base: string; f: DraftChange; conflict: boolean; closed: boolean; open: boolean; onToggle: () => void }) {
  const t = useT();
  const c = t.ws.changes;
  // the text read last stays until the next one is here, so a change never blinks
  const [file, setFile] = useState<DraftFile | "failed">();
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    let live = true;
    draftFile(object, f.path).then(
      (x) => live && setFile(x),
      () => live && setFile((had) => had ?? "failed"),
    );
    return () => {
      live = false;
    };
  }, [object, f.path, f.status, rev, base]);
  const lines = useMemo(() => (file && file !== "failed" && !file.binary ? diffLines(file.base ?? "", file.draft ?? "") : undefined), [file]);
  const plus = lines?.filter((l) => l.k === "+").length ?? 0;
  const minus = lines?.filter((l) => l.k === "-").length ?? 0;
  const run = (p: Promise<void>) => {
    setBusy(true);
    void p.finally(() => setBusy(false));
  };
  return (
    <li className={cn("overflow-hidden rounded-xl border", conflict && "border-warning/60")}>
      <div className="flex items-center pr-1.5 transition-colors hover:bg-surface/60">
        <button type="button" aria-expanded={open} onClick={onToggle} className="flex min-w-0 flex-1 items-center gap-2.5 py-2.5 pl-3.5 text-left">
          <span className="min-w-0 flex-1">
            <span className="flex items-baseline gap-2">
              <span className="truncate text-ui font-medium">{name(f.path)}</span>
              {c.status[f.status] && <span className="shrink-0 text-caption text-faint">{c.status[f.status]}</span>}
            </span>
            {f.path.includes("/") && <span className="block truncate font-mono text-caption text-faint">{f.path}</span>}
          </span>
          {/* the place of the counts is kept while the file is read */}
          <span className="min-w-12 shrink-0 text-right font-mono text-small tabular-nums">
            {plus > 0 && <span className="text-success">+{plus}</span>} {minus > 0 && <span className="text-destructive">−{minus}</span>}
          </span>
          <ChevronDown size={15} aria-hidden className={cn("shrink-0 text-faint transition-transform duration-200 ease-[cubic-bezier(.22,1,.36,1)]", open && "rotate-180")} />
        </button>
        {!conflict && !closed && (
          <button type="button" disabled={busy} onClick={() => run(forgetChanges(f.path))} aria-label={c.forget(f.path)} title={c.forget(f.path)} className="grid size-7 shrink-0 place-items-center rounded-md text-faint hover:bg-accent hover:text-foreground disabled:opacity-40">
            <Undo2 size={14} aria-hidden />
          </button>
        )}
      </div>
      {conflict && (
        <div className="border-t bg-warning/10 px-3.5 py-2.5">
          <p className="text-small">{c.conflict}</p>
          {/* the place is kept while the file is read */}
          <p className="mt-0.5 min-h-[1lh] text-small text-muted-foreground">{c.loses(plus, minus)}</p>
          <div className="mt-2 flex justify-end gap-2">
          <Button size="sm" variant="secondary" disabled={busy} onClick={() => run(takeSide(f.path, "base"))}>
            {c.theirs}
          </Button>
          <Button size="sm" disabled={busy} onClick={() => run(takeSide(f.path, "draft"))}>
            {c.mine}
          </Button>
          </div>
        </div>
      )}
      <Collapse open={open}>
        <div className="border-t py-1.5 font-mono text-small leading-[1.6]">
          {file === "failed" && <p className="px-3.5 py-1 font-sans text-small text-destructive">{c.failed}</p>}
          {file && file !== "failed" && file.binary && <p className="px-3.5 py-1 font-sans text-small text-faint">{c.binary}</p>}
          {lines?.map((l, i) =>
            l.k === "…" ? (
              <p key={i} className="my-1 border-y border-dashed bg-surface/40 px-3.5 font-sans text-caption text-faint">
                {c.same(l.n)}
              </p>
            ) : (
              <div key={i} className={cn("flex gap-2 px-3.5", l.k === "+" && "bg-success/10", l.k === "-" && "bg-destructive/10")}>
                <span aria-hidden className={cn("w-2 shrink-0 select-none", l.k === "+" ? "text-success" : l.k === "-" ? "text-destructive" : "text-faint")}>
                  {l.k === "-" ? "−" : l.k}
                </span>
                <span className="min-w-0 whitespace-pre-wrap [overflow-wrap:anywhere]">{l.text}</span>
              </div>
            ),
          )}
        </div>
      </Collapse>
    </li>
  );
}

// MoveChanges carries the changes over to the version that came out meanwhile.
export function MoveChanges() {
  const t = useT();
  const [busy, setBusy] = useState(false);
  return (
    <Button
      size="sm"
      loading={busy}
      onClick={() => {
        setBusy(true);
        void moveChanges().finally(() => setBusy(false));
      }}
    >
      {t.ws.changes.move}
    </Button>
  );
}
