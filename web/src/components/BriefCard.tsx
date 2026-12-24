import { MessageSquare, Pencil } from "lucide-react";
import { useEffect, useRef, useState } from "react";
import { Button } from "./arc/button/button";
import { Textarea } from "./arc/textarea/textarea";
import { formatTime, useT } from "@/i18n";
import type { Field } from "@/lib/api";
import { draft, editField, label, partTitles, question, showRoom, type Draft } from "@/lib/store";
import { cn } from "@/lib/utils";
import { clearedBy } from "./workspace/next";

const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

export const isEmpty = (v: unknown): boolean =>
  v == null ||
  (typeof v === "string" && !v.trim()) ||
  (Array.isArray(v) && v.length === 0) ||
  (typeof v === "object" && !Array.isArray(v) && Object.values(v as object).every(isEmpty));

// A value of an object field or a collection, with the titles of its parts from the schema.
export function Value({ d, field, value }: { d: Draft; field: Field; value: unknown }) {
  const titles = partTitles(d, field.name);
  const parts = (o: Record<string, unknown>) =>
    Object.entries(o)
      .filter(([k, v]) => k !== "id" && !isEmpty(v))
      .map(([k, v]) => (
        <div key={k}>
          <span className="text-muted-foreground">{titles[k] ?? k}:</span> {typeof v === "string" ? v : JSON.stringify(v)}
        </div>
      ));
  if (typeof value === "string") return <p className="whitespace-pre-wrap text-body text-foreground [overflow-wrap:anywhere]">{value}</p>;
  if (Array.isArray(value))
    return (
      <ol className="list-decimal space-y-1.5 pl-5 text-body [overflow-wrap:anywhere]">
        {value.map((it, i) => (
          <li key={(it as { id?: string })?.id ?? i}>{it && typeof it === "object" ? parts(it as Record<string, unknown>) : String(it)}</li>
        ))}
      </ol>
    );
  if (value && typeof value === "object") return <div className="space-y-0.5 text-body [overflow-wrap:anywhere]">{parts(value as Record<string, unknown>)}</div>;
  return <p className="text-body">{String(value)}</p>;
}

export function BriefCard({ field: f, d, bare }: { field: Field; d: Draft; bare?: boolean }) {
  const t = useT();
  const value = d.brief[f.name];
  const filled = !isEmpty(value);
  // A collection or a field with parts has a source per item; the card shows the latest.
  const source = Object.entries(d.sources)
    .filter(([p]) => p === f.name || p.startsWith(f.name + "/"))
    .map(([, s]) => s)
    .sort((a, b) => b.rev - a.rev)[0];
  const room = source?.conversation_id ? d.rooms.find((r) => r.id === source.conversation_id) : undefined;
  // After the request the brief lives in its MR: the canvas shows it, edits go there.
  const editable = f.type === "string" && !f.collection && d.stage === 0;
  const ref = useRef<HTMLElement>(null);
  const [editing, setEditing] = useState(false);
  const [text, setText] = useState("");
  // A flash marks a field the builder just filled or the chat pointed at; `pulse` restarts it.
  const [pulse, setPulse] = useState(0);

  const focused = d.focus?.field === f.name ? d.focus.n : 0;
  useEffect(() => {
    if (!focused || bare) return;
    ref.current?.scrollIntoView({ behavior: "smooth", block: "center" });
    setPulse((n) => n + 1);
  }, [focused]);
  const filledNow = d.lastFilled === f.name;
  useEffect(() => {
    if (filledNow) setPulse((n) => n + 1);
  }, [filledNow, value]);

  const start = () => {
    setText(typeof value === "string" ? value : "");
    setEditing(true);
  };
  const save = () => {
    const v = text.trim();
    if (v !== (value ?? "")) void editField(f.name, v || null);
    setEditing(false);
  };
  const name = label(d, f.name);
  const cleared = clearedBy(d, f.name);
  const ask = question(d, f.name);

  return (
    <section
      ref={ref}
      key={pulse}
      onAnimationEnd={() => filledNow && draft.set({ lastFilled: undefined })}
      className={cn(
        "group",
        !bare && "rounded-xl border px-4 py-3",
        !bare && (filled || editing ? "bg-card" : "border-dashed bg-transparent"),
        !bare && pulse > 0 && "animate-[flash_1.6s_ease-out]",
      )}
    >
      <div className="mb-1 flex items-center gap-2 text-ui font-semibold text-muted-foreground">
        <span className={cn("size-1.5 rounded-full", filled ? "bg-success" : "bg-border-strong")} />
        {name}
        {!editing && editable && (
          <button
            type="button"
            onClick={start}
            aria-label={filled ? t.canvas.edit(name) : t.canvas.fillIn(name)}
            className={cn("ml-auto grid size-7 place-items-center rounded-md text-faint hover:bg-surface hover:text-foreground focus-visible:opacity-100", !bare && "sm:opacity-0 sm:group-hover:opacity-100")}
          >
            <Pencil size={13} />
          </button>
        )}
      </div>
      {editing ? (
        <div>
          <Textarea
            autoFocus
            hideLabel
            label={name}
            value={text}
            onChange={(e) => setText(e.target.value)}
            onKeyDown={(e) => {
              if (e.key === "Escape") setEditing(false);
              if (e.key === "Enter" && (e.metaKey || e.ctrlKey)) save();
            }}
            placeholder={ask}
            rows={3}
          />
          <div className="mt-2 flex items-center gap-2">
            <Button size="sm" onClick={save}>
              {t.canvas.save}
            </Button>
            <Button size="sm" variant="ghost" onClick={() => setEditing(false)}>
              {t.canvas.cancel}
            </Button>
            <span className="ml-auto hidden text-small text-faint sm:inline">{isMac ? "⌘" : "Ctrl"}+Enter · Esc</span>
          </div>
        </div>
      ) : filled ? (
        <>
          <Value d={d} field={f} value={value} />
          {cleared.map((q) => (
            <p key={q.id} title={q.text} className="mt-1.5 border-l-2 border-border-strong pl-2.5 text-body [overflow-wrap:anywhere]">
              <span className="text-muted-foreground">{t.canvas.cleared}</span> {q.answer}
            </p>
          ))}
        </>
      ) : (
        <p className="text-item italic text-faint">
          {ask || t.canvas.empty}
          {!editable && <span className="not-italic">{t.canvas.fromChat}</span>}
        </p>
      )}
      {source && !editing && (
        <div className="mt-2 flex items-center gap-1.5 text-small text-faint">
          {source.source === "conversation" ? (
            <button
              type="button"
              onClick={() => room && showRoom(room.id)}
              disabled={!room}
              className="flex min-w-0 items-center gap-1 rounded hover:text-foreground disabled:hover:text-faint"
              title={t.canvas.openRoom}
            >
              <MessageSquare size={12} aria-hidden className="shrink-0" />
              <span className="truncate">{room ? t.canvas.fromRoom(room.title || t.canvas.untitled) : t.canvas.fromSomeRoom}</span>
            </button>
          ) : (
            <span>{t.canvas.editedBy(source.by)}</span>
          )}
          <span aria-hidden className="shrink-0">·</span>
          <time className="shrink-0 whitespace-nowrap tabular-nums" dateTime={source.at}>
            {formatTime(source.at)}
          </time>
        </div>
      )}
    </section>
  );
}

