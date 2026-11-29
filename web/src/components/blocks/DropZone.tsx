import { Upload } from "lucide-react";
import { useRef, useState, type ReactNode } from "react";
import { cn } from "@/lib/utils";

// DropZone wraps an area that takes files dropped on it. It lights up only for files: dragged text or
// a link from another tab keeps the browser's own behaviour. A folder comes through onFolder.
export function DropZone({
  onFiles,
  onFolder,
  label,
  hint,
  disabled,
  className,
  children,
}: {
  onFiles: (files: File[]) => void;
  onFolder?: () => void;
  label: string;
  hint?: string;
  disabled?: boolean;
  className?: string;
  children: ReactNode;
}) {
  const [over, setOver] = useState(false);
  // dragenter and dragleave fire for every child crossed; a counter tells when the pointer really left
  const depth = useRef(0);
  const hasFiles = (e: React.DragEvent) => !disabled && Array.from(e.dataTransfer.types).includes("Files");

  return (
    <div
      className={cn("relative", className)}
      onDragEnter={(e) => {
        if (!hasFiles(e)) return;
        e.preventDefault();
        depth.current++;
        setOver(true);
      }}
      onDragOver={(e) => {
        if (!hasFiles(e)) return;
        e.preventDefault();
        e.dataTransfer.dropEffect = "copy";
      }}
      onDragLeave={(e) => {
        if (!hasFiles(e)) return;
        if (--depth.current <= 0) {
          depth.current = 0;
          setOver(false);
        }
      }}
      onDrop={(e) => {
        if (!hasFiles(e)) return;
        e.preventDefault();
        depth.current = 0;
        setOver(false);
        const items = Array.from(e.dataTransfer.items);
        // a folder is an entry with isDirectory; File objects cannot tell
        const folder = items.some((i) => i.kind === "file" && (i.webkitGetAsEntry?.()?.isDirectory ?? false));
        const files = Array.from(e.dataTransfer.files).filter((_, n) => !(items[n]?.webkitGetAsEntry?.()?.isDirectory ?? false));
        if (folder) onFolder?.();
        if (files.length) onFiles(files);
      }}
    >
      {children}
      <div
        aria-hidden={!over}
        className={cn(
          "pointer-events-none absolute inset-0 z-20 grid place-items-center rounded-[inherit] border-2 border-dashed border-border-strong bg-card/95 opacity-0 transition-opacity duration-150",
          over && "opacity-100",
        )}
      >
        <div
          className={cn(
            "flex flex-col items-center gap-2 text-center transition-transform duration-200 ease-[cubic-bezier(.16,1,.3,1)]",
            over ? "scale-100" : "scale-95",
          )}
        >
          <span className="grid size-11 place-items-center rounded-full border bg-surface text-foreground shadow-[var(--elevation-raised)]">
            <Upload size={18} aria-hidden />
          </span>
          <span className="text-[15px] font-medium text-foreground">{label}</span>
          {hint && <span className="text-[13px] text-muted-foreground">{hint}</span>}
        </div>
      </div>
    </div>
  );
}
