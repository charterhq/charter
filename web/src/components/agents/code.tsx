import { File, FileBraces, FileCode, FileCog, FileImage, FileSpreadsheet, FileTerminal, FileText, Folder, FolderOpen, type LucideIcon } from "lucide-react";
import { memo, useEffect, useState } from "react";
import { fadeY } from "@/lib/scroll-fade";
import { cn } from "@/lib/utils";

// A file of a package as code, with line numbers, and the icons of files and folders by their kind. The
// highlighter is its own chunk: loadHighlight() starts it when an agent page opens; a file drawn before
// it lands has the same rows in one color.

type HL = typeof import("./highlight");
let hl: HL | undefined;
let hlCode: Promise<HL> | undefined;
export const loadHighlight = () => (hlCode ??= import("./highlight").then((m) => (hl = m)));

// Code is a file with line numbers; a long line wraps under its own number.
export const Code = memo(function Code({ path, text }: { path: string; text: string }) {
  const [mod, setMod] = useState(hl);
  useEffect(() => {
    if (!mod) void loadHighlight().then(setMod);
  }, [mod]);
  const body = text.replace(/\n$/, "");
  return (
    <div ref={fadeY} className="scroll-fade-y max-h-[70vh] min-h-0 overflow-auto overscroll-contain [scrollbar-gutter:stable] lg:max-h-none lg:flex-1">
      <table className="w-full border-collapse font-mono text-[12.5px] leading-[1.6]">
        {mod ? (
          <mod.Lines path={path} text={body} />
        ) : (
          <tbody>
            {body.split("\n").map((l, i) => (
              <tr key={i}>
                <td className="w-px select-none border-r px-3 text-right align-top text-faint tabular-nums">{i + 1}</td>
                <td className="px-4 align-top whitespace-pre-wrap break-words text-foreground">{l}</td>
              </tr>
            ))}
          </tbody>
        )}
      </table>
    </div>
  );
});

// ext is the last extension of a name, the one before ".tmpl" for a template
function ext(path: string): { ext: string; tmpl: boolean } {
  const parts = path.toLowerCase().split("/").pop()!.split(".");
  const tmpl = parts.at(-1) === "tmpl";
  if (tmpl) parts.pop();
  return { ext: parts.length > 1 ? parts.at(-1)! : "", tmpl };
}

// the icon and the color of a file by its kind
const KIND: { test: (e: string) => boolean; icon: LucideIcon; color: string }[] = [
  { test: (e) => e === "yml" || e === "yaml" || e === "toml", icon: FileCog, color: "text-destructive" },
  { test: (e) => e === "json" || e === "jsonl", icon: FileBraces, color: "text-tone-amber" },
  { test: (e) => e === "md" || e === "txt", icon: FileText, color: "text-info" },
  { test: (e) => e === "sh" || e === "bash", icon: FileTerminal, color: "text-success" },
  { test: (e) => ["py", "js", "mjs", "cjs", "ts", "tsx", "jsx", "go", "html", "xml"].includes(e), icon: FileCode, color: "text-tone-teal" },
  { test: (e) => e === "csv" || e === "tsv", icon: FileSpreadsheet, color: "text-success" },
  { test: (e) => ["png", "jpg", "jpeg", "gif", "svg", "webp"].includes(e), icon: FileImage, color: "text-tone-teal" },
];

export function FileIcon({ path, className }: { path: string; className?: string }) {
  const { ext: e, tmpl } = ext(path);
  const kind = tmpl ? { icon: FileCode, color: "text-tone-violet" } : KIND.find((k) => k.test(e));
  const Icon = kind?.icon ?? File;
  return <Icon size={14} className={cn("shrink-0", kind?.color ?? "text-faint", className)} />;
}

export function FolderIcon({ open, className }: { open: boolean; className?: string }) {
  const Icon = open ? FolderOpen : Folder;
  return <Icon size={14} className={cn("shrink-0", open ? "text-muted-foreground" : "text-faint", className)} />;
}
