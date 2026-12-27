import { FileCode2, FileText, Link2, RotateCw, TextCursorInput, X, File as FileIcon } from "lucide-react";
import type { ReactNode } from "react";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";

// A file or a link attached to a message: in the prompt box while it uploads and in the thread after.
// An image shows itself, other files their type; the name keeps its extension when it is cut.
// Data and handlers come through props.

export type ChipKind = "image" | "text" | "pdf" | "file" | "link";

export type AttachmentChipProps = {
  kind: ChipKind;
  name: string;
  size?: number;
  // a picture of an image: a local object URL or the core's address
  preview?: string;
  // 0..1 while it uploads
  progress?: number;
  status?: "uploading" | "ready" | "error";
  error?: string;
  href?: string;
  onRemove?: () => void;
  onRetry?: () => void;
  onOpen?: () => void;
  // a pasted text goes back into the box
  onText?: () => void;
};

export function formatSize(n: number) {
  if (n < 1024) return `${n} B`;
  if (n < 1 << 20) return `${Math.round(n / 1024)} KB`;
  return `${(n / (1 << 20)).toFixed(n < 10 << 20 ? 1 : 0)} MB`;
}

const CODE = /\.(js|ts|tsx|jsx|go|py|rb|rs|java|kt|c|h|cpp|cs|sh|sql|ya?ml|json|toml|xml|html|css)$/i;

function TypeIcon({ kind, name }: { kind: ChipKind; name: string }) {
  if (kind === "link") return <Link2 size={16} aria-hidden />;
  if (kind === "pdf") return <span className="text-micro font-semibold tracking-wide">PDF</span>;
  if (CODE.test(name)) return <FileCode2 size={16} aria-hidden />;
  if (kind === "text") return <FileText size={16} aria-hidden />;
  return <FileIcon size={16} aria-hidden />;
}

// The name cut in the middle, so "report-for-march-final.pdf" stays recognisable.
function Name({ name }: { name: string }) {
  const dot = name.lastIndexOf(".");
  const ext = dot > 0 && name.length - dot <= 8 ? name.slice(dot) : "";
  const base = ext ? name.slice(0, -ext.length) : name;
  return (
    <span className="flex min-w-0 max-w-full text-ui font-medium text-foreground" title={name}>
      <span className="truncate">{base}</span>
      <span className="shrink-0">{ext}</span>
    </span>
  );
}

export function AttachmentChip(p: AttachmentChipProps) {
  const t = useT();
  const failed = p.status === "error";
  const uploading = p.status === "uploading";
  const sub = failed ? p.error : p.kind === "link" ? p.href : p.size !== undefined ? formatSize(p.size) : undefined;
  const body: ReactNode = (
    <>
      <span
        className={cn(
          "relative grid size-9 shrink-0 place-items-center overflow-hidden rounded-lg border bg-surface text-muted-foreground",
          failed && "border-destructive/40 text-destructive",
        )}
      >
        {p.preview ? (
          <img src={p.preview} alt="" className="size-full object-cover" draggable={false} />
        ) : (
          <TypeIcon kind={p.kind} name={p.name} />
        )}
        {uploading && <Progress share={p.progress} />}
      </span>
      <span className="flex min-w-0 flex-1 flex-col leading-tight">
        <Name name={p.name} />
        {sub && <span className={cn("max-w-full truncate text-small text-faint", failed && "text-destructive")}>{sub}</span>}
      </span>
    </>
  );
  const open = p.onOpen ?? undefined;
  return (
    <div
      className={cn(
        "group relative flex max-w-[15rem] min-w-0 items-center gap-2 rounded-xl border bg-card py-1.5 pr-2.5 pl-1.5 animate-[fade-in_.15s_ease-out]",
        failed && "border-destructive/40",
      )}
    >
      {p.href && !open ? (
        <a href={p.href} target="_blank" rel="noopener noreferrer" className="flex min-w-0 flex-1 items-center gap-2 rounded-lg outline-offset-2">
          {body}
        </a>
      ) : open ? (
        <button type="button" onClick={open} className="flex min-w-0 flex-1 items-center gap-2 rounded-lg text-left outline-offset-2">
          {body}
        </button>
      ) : (
        <span className="flex min-w-0 flex-1 items-center gap-2">{body}</span>
      )}
      {failed && p.onRetry && (
        <button type="button" onClick={p.onRetry} aria-label={t.attach.retry} title={t.attach.retry} className={chipButton}>
          <RotateCw size={13} aria-hidden />
        </button>
      )}
      {p.onText && (
        <button type="button" onClick={p.onText} aria-label={t.attach.asText} title={t.attach.asText} className={chipButton}>
          <TextCursorInput size={13} aria-hidden />
        </button>
      )}
      {p.onRemove && (
        <button
          type="button"
          onClick={p.onRemove}
          aria-label={t.attach.remove(p.name)}
          title={t.attach.removeHint}
          className="absolute -top-1.5 -right-1.5 grid size-5 place-items-center rounded-full border bg-popover text-muted-foreground shadow-floating hover:text-foreground focus-visible:opacity-100 sm:opacity-0 sm:group-hover:opacity-100 sm:group-focus-within:opacity-100"
        >
          <X size={11} aria-hidden />
        </button>
      )}
    </div>
  );
}

const chipButton = "grid size-6 shrink-0 place-items-center rounded-full text-muted-foreground hover:bg-surface hover:text-foreground";

// The share of an upload as a ring over the icon; without a share it turns.
function Progress({ share }: { share?: number }) {
  const r = 9;
  const c = 2 * Math.PI * r;
  const known = share !== undefined && share > 0;
  return (
    <span
      className="absolute inset-0 grid place-items-center bg-card/70"
      role="progressbar"
      aria-valuemin={0}
      aria-valuemax={100}
      aria-valuenow={known ? Math.round(share * 100) : undefined}
    >
      <svg viewBox="0 0 24 24" className={cn("size-6 -rotate-90", !known && "animate-spin [animation-duration:1.2s]")} aria-hidden>
        <circle cx="12" cy="12" r={r} fill="none" stroke="var(--border-strong)" strokeWidth="2" />
        <circle
          cx="12"
          cy="12"
          r={r}
          fill="none"
          stroke="var(--foreground)"
          strokeWidth="2"
          strokeLinecap="round"
          strokeDasharray={c}
          strokeDashoffset={known ? c * (1 - Math.min(1, share)) : c * 0.75}
          style={known ? { transition: "stroke-dashoffset .2s" } : undefined}
        />
      </svg>
    </span>
  );
}

// A picture attached to a sent message: larger than a chip, opens when pressed.
export function ImageTile({ src, name, onOpen }: { src: string; name: string; onOpen?: () => void }) {
  const t = useT();
  return (
    <button
      type="button"
      onClick={onOpen}
      aria-label={t.attach.openImage(name)}
      title={name}
      className="block h-40 w-fit min-w-24 max-w-[min(18rem,100%)] overflow-hidden rounded-xl border bg-surface outline-offset-2 animate-[fade-in_.2s_ease-out]"
    >
      <img src={src} alt={name} loading="lazy" className="block h-full w-auto max-w-full object-contain" draggable={false} />
    </button>
  );
}
