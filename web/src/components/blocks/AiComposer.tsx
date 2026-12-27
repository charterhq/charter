import { ArrowUp, Plus, Square } from "lucide-react";
import { useId, useLayoutEffect, useRef, type ReactNode } from "react";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";

// The prompt box of an agent chat: the text grows with what is typed, tools sit in the toolbar,
// and while a reply is under way the send button turns into a stop ringed by its progress.
// Data and handlers come through props, so any runtime can drive it.

export type Suggestion = { id: string; label: string; icon?: ReactNode };

export type AiComposerProps = {
  value: string;
  onChange: (value: string) => void;
  onSubmit: (value: string) => void;
  label: string;
  placeholder?: string;
  running?: boolean;
  // 0..1 when known; without it the ring turns.
  progress?: number;
  onStop?: () => void;
  onAttach?: () => void;
  // Files picked with "+" or pasted: with it "+" opens the file picker. accept narrows the picker.
  onFiles?: (files: File[]) => void;
  accept?: string;
  // A pasted text that is one http(s) address and nothing else; other text pastes as usual.
  onLink?: (url: string) => void;
  // A long pasted text; false leaves it to the box.
  onText?: (text: string) => boolean;
  textFrom?: number;
  // The chips of what is attached, drawn above the text.
  attachments?: ReactNode;
  // Something is attached and ready: the message may go without text.
  hasAttachments?: boolean;
  // Attachments still upload or failed: the message waits.
  blocked?: boolean;
  // A short note under the box: why a file was not taken.
  notice?: string;
  // Toggles and menus between attach and send: "Web search", a model picker, dictation.
  tools?: ReactNode;
  trailing?: ReactNode;
  // The shelf the box stands on: who answers, what it works with.
  footer?: ReactNode;
  // Starting points under the box; a pick fills the box.
  suggestions?: Suggestion[];
  disabled?: boolean;
};

export function AiComposer(p: AiComposerProps) {
  const t = useT();
  const area = useRef<HTMLTextAreaElement>(null);
  const picker = useRef<HTMLInputElement>(null);
  const hint = useId();
  const noticeId = useId();
  // The box grows with its text up to a limit, then scrolls. The new height is measured on auto, then
  // the box goes back to the old one for a frame so the CSS transition has somewhere to start from.
  useLayoutEffect(() => {
    const el = area.current;
    if (!el) return;
    const from = el.offsetHeight;
    el.style.height = "auto";
    const to = Math.min(el.scrollHeight, 192);
    if (from === to) return void (el.style.height = `${to}px`);
    el.style.height = `${from}px`;
    void el.offsetHeight;
    el.style.height = `${to}px`;
  }, [p.value]);
  const canSend = !p.disabled && !p.running && !p.blocked && (p.value.trim() !== "" || !!p.hasAttachments);
  const send = () => canSend && p.onSubmit(p.value.trim());
  const attach = p.onAttach ?? (p.onFiles ? () => picker.current?.click() : undefined);

  return (
    <div className="min-w-0">
      <div className={cn("rounded-2xl", p.footer && "border bg-surface shadow-[var(--elevation-raised)] dark:bg-background")}>
        <form
          onSubmit={(e) => {
            e.preventDefault();
            send();
          }}
          className={cn("rounded-2xl border bg-card transition-[border-color] focus-within:border-border-strong", p.footer ? "-m-px" : "shadow-[var(--elevation-raised)]")}
        >
          {p.attachments && <div className="flex flex-wrap gap-2 px-3 pt-3">{p.attachments}</div>}
          <textarea
            ref={area}
            rows={1}
            value={p.value}
            disabled={p.disabled}
            aria-label={p.label}
            aria-describedby={p.notice ? `${hint} ${noticeId}` : hint}
            placeholder={p.placeholder}
            aria-invalid={p.notice ? true : undefined}
            onChange={(e) => p.onChange(e.target.value)}
            onPaste={(e) => {
              const files = Array.from(e.clipboardData.files);
              if (files.length && p.onFiles) {
                e.preventDefault();
                p.onFiles(files);
                return;
              }
              const long = e.clipboardData.getData("text/plain");
            if (p.onText && p.textFrom && long.length >= p.textFrom && p.onText(long)) {
              e.preventDefault();
              return;
            }
            const text = long.trim();
              if (p.onLink && /^https?:\/\/\S+$/i.test(text)) {
                e.preventDefault();
                p.onLink(text);
              }
            }}
            onKeyDown={(e) => {
              if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
                e.preventDefault();
                send();
              }
            }}
            className="block max-h-48 min-h-11 w-full resize-none bg-transparent px-4 pt-3 pb-1 text-body outline-none transition-[height] duration-150 ease-[cubic-bezier(.16,1,.3,1)] placeholder:text-faint"
          />
          <p id={hint} className="sr-only">
            {t.blocks.composerHint}
          </p>
          <div className="flex items-center gap-1 p-2 pt-1">
            {attach && (
              <button type="button" onClick={attach} disabled={p.disabled} aria-label={t.blocks.attach} title={t.blocks.attachHint} className={tool}>
                <Plus size={16} aria-hidden />
              </button>
            )}
            {p.onFiles && (
              <input
                ref={picker}
                type="file"
                multiple
                hidden
                accept={p.accept}
                onChange={(e) => {
                  const files = Array.from(e.target.files ?? []);
                  e.target.value = ""; // the same file can be picked again
                  if (files.length) p.onFiles?.(files);
                  area.current?.focus();
                }}
              />
            )}
            <div className="flex min-w-0 flex-1 items-center gap-1 overflow-x-auto">{p.tools}</div>
            {p.trailing}
            {p.running && p.onStop ? (
              <button type="button" onClick={p.onStop} aria-label={t.blocks.stop} title={t.blocks.stop} className="relative grid size-8 shrink-0 place-items-center rounded-full bg-surface text-foreground">
                <StopRing progress={p.progress} />
                <Square size={10} className="fill-current" aria-hidden />
              </button>
            ) : (
              <button
                type="submit"
                disabled={!canSend}
                aria-label={t.blocks.send}
                title={t.blocks.send}
                className="grid size-8 shrink-0 place-items-center rounded-full bg-primary text-primary-foreground hover:bg-primary-hover disabled:bg-surface disabled:text-faint"
              >
                <ArrowUp size={16} aria-hidden />
              </button>
            )}
          </div>
        </form>
        {p.footer && <div className="flex h-10 min-w-0 items-center gap-2 px-3 text-ui text-muted-foreground">{p.footer}</div>}
      </div>
      {p.notice && (
        <p id={noticeId} role="alert" className="mt-1.5 px-2 text-ui text-destructive">
          {p.notice}
        </p>
      )}
      {p.suggestions && p.suggestions.length > 0 && (
        <ul className="mt-3 flex flex-wrap justify-center gap-2">
          {p.suggestions.map((s) => (
            <li key={s.id}>
              <button
                type="button"
                onClick={() => {
                  p.onChange(s.label);
                  area.current?.focus();
                }}
                className="flex items-center gap-2 rounded-full border bg-card px-3 py-1.5 text-ui text-muted-foreground hover:border-border-strong hover:text-foreground"
              >
                {s.icon && <span aria-hidden className="text-faint">{s.icon}</span>}
                {s.label}
              </button>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

const tool = "grid size-8 shrink-0 place-items-center rounded-full text-muted-foreground hover:bg-surface hover:text-foreground";

// ToolToggle is a pill in the toolbar that is on or off: "Web search", "Extended thinking".
export function ToolToggle({ on, onToggle, icon, children }: { on: boolean; onToggle: (on: boolean) => void; icon?: ReactNode; children: ReactNode }) {
  return (
    <button
      type="button"
      aria-pressed={on}
      onClick={() => onToggle(!on)}
      className={cn(
        "flex shrink-0 items-center gap-1.5 whitespace-nowrap rounded-full border px-2.5 py-1 text-ui text-muted-foreground hover:text-foreground",
        on && "border-border-strong bg-surface text-foreground",
      )}
    >
      {icon && <span aria-hidden>{icon}</span>}
      {children}
    </button>
  );
}

// The ring around the stop button: a known share of the reply, or a turning arc.
function StopRing({ progress }: { progress?: number }) {
  const r = 15;
  const c = 2 * Math.PI * r;
  const known = progress !== undefined;
  return (
    <svg viewBox="0 0 32 32" aria-hidden className={cn("absolute inset-0 -rotate-90", !known && "animate-spin [animation-duration:1.2s]")}>
      <circle cx="16" cy="16" r={r} fill="none" stroke="var(--border-strong)" strokeWidth="1.5" />
      <circle
        cx="16"
        cy="16"
        r={r}
        fill="none"
        stroke="var(--foreground)"
        strokeWidth="1.5"
        strokeLinecap="round"
        strokeDasharray={c}
        strokeDashoffset={known ? c * (1 - Math.max(0, Math.min(1, progress))) : c * 0.75}
        style={known ? { transition: "stroke-dashoffset .3s" } : undefined}
      />
    </svg>
  );
}
