import { ChevronRight, FileText, Folder, GitCommitHorizontal } from "lucide-react";
import { useEffect, useLayoutEffect, useMemo, useRef, useState, type ReactNode } from "react";
import { CopyButton } from "../blocks/CopyButton";
import type { PackageFile, VersionRow } from "./topo-data";
import { locale, useT } from "@/i18n";
import { cn } from "@/lib/utils";

// What is inside an agent, read only (spec 012, story 8): the files of the current version as the owner
// wrote them, and the versions published so far with what each one changed. Branches, a diff by lines,
// drafts and a rollback are spec 010; this is the floor it builds on.

type Node = { name: string; path: string; dir: boolean; children: Node[] };

function tree(files: PackageFile[]): Node[] {
  const root: Node = { name: "", path: "", dir: true, children: [] };
  for (const f of files) {
    let at = root;
    const parts = f.path.split("/");
    parts.forEach((part, i) => {
      const path = parts.slice(0, i + 1).join("/");
      let next = at.children.find((c) => c.name === part);
      if (!next) {
        next = { name: part, path, dir: i < parts.length - 1, children: [] };
        at.children.push(next);
      }
      at = next;
    });
  }
  const sort = (n: Node) => {
    n.children.sort((a, b) => (a.dir === b.dir ? a.name.localeCompare(b.name) : a.dir ? 1 : -1));
    n.children.forEach(sort);
  };
  sort(root);
  return root.children;
}

export function PackageTab({ files, version, start, onRead }: { files: PackageFile[]; version: string; start?: string; onRead?: (path: string) => void }) {
  const t = useT();
  const p = t.agentPage.pkg;
  const nodes = useMemo(() => tree(files), [files]);
  const [open, setOpen] = useState(() => start ?? files.find((f) => f.path === "agent.yml")?.path ?? files[0]?.path);
  const [shut, setShut] = useState<Set<string>>(() => new Set(files.filter((f) => f.path.includes("/eval/")).map((f) => f.path.slice(0, f.path.indexOf("/eval/") + 5))));
  const file = files.find((f) => f.path === open);
  // a file is read when it is opened (the list comes without content); until it is read the last file
  // read stays on screen, its name and text together, and the new one replaces it in one frame
  useEffect(() => {
    if (file && file.content === undefined) onRead?.(file.path);
  }, [file, onRead]);
  const [last, setLast] = useState(open);
  if (file && file.content !== undefined && last !== file.path) setLast(file.path);
  const prev = files.find((f) => f.path === last);
  const view = file?.content !== undefined ? file : prev?.content !== undefined ? prev : file;
  const fit = useFit(files.length > 0);
  if (!files.length) return <p className="text-[13px] text-muted-foreground">{p.empty}</p>;

  const row = (n: Node, depth: number) => (
    <li key={n.path}>
      <button
        type="button"
        onClick={() =>
          n.dir
            ? setShut((s) => {
                const x = new Set(s);
                if (x.has(n.path)) x.delete(n.path);
                else x.add(n.path);
                return x;
              })
            : setOpen(n.path)
        }
        onPointerEnter={n.dir ? undefined : () => onRead?.(n.path)}
        onFocus={n.dir ? undefined : () => onRead?.(n.path)}
        className={cn(
          "flex w-full items-center gap-1.5 rounded-md py-1 pr-2 text-left text-[13px] hover:bg-accent",
          !n.dir && open === n.path ? "bg-accent text-foreground" : "text-muted-foreground",
        )}
        style={{ paddingLeft: `${0.5 + depth * 0.9}rem` }}
      >
        {n.dir ? (
          <>
            <ChevronRight size={13} className={cn("shrink-0 transition-transform", !shut.has(n.path) && "rotate-90")} />
            <Folder size={14} className="shrink-0 text-faint" />
          </>
        ) : (
          <FileText size={14} className="ml-[19px] shrink-0 text-faint" />
        )}
        <span className="truncate font-mono text-[12.5px]">{n.name}</span>
      </button>
      {n.dir && !shut.has(n.path) && <ul>{n.children.map((c) => row(c, depth + 1))}</ul>}
    </li>
  );

  return (
    <div ref={fit} className="grid gap-4 lg:h-[var(--fit)] lg:grid-cols-[16rem_minmax(0,1fr)] lg:grid-rows-[minmax(0,1fr)]">
      <nav aria-label={p.files} className="flex min-h-0 min-w-0 flex-col rounded-xl border bg-card p-2 shadow-panel">
        <div className="flex shrink-0 items-center justify-between px-2 pt-1 pb-2 text-[12px] text-faint">
          <span>{p.files}</span>
          <span className="font-mono">{version}</span>
        </div>
        <ul className="max-h-64 min-h-0 overflow-y-auto overscroll-contain [scrollbar-gutter:stable] lg:max-h-none lg:flex-1">{nodes.map((n) => row(n, 0))}</ul>
      </nav>
      {view && (
        <section className="flex min-h-0 min-w-0 flex-col overflow-hidden rounded-xl border bg-card shadow-panel">
          <header className="flex shrink-0 items-center gap-3 border-b px-4 py-2.5">
            <span className="min-w-0 flex-1 truncate font-mono text-[13px]">{view.path}</span>
            {typeof view.content === "string" && (
              <>
                <span className="shrink-0 text-[12px] text-faint tabular-nums">{p.lines(view.content.split("\n").length)}</span>
                <CopyButton text={view.content} small />
              </>
            )}
          </header>
          {view.content === undefined ? (
            <Later>
              <p className="px-4 py-3 text-[13px] text-faint">{p.loading}</p>
            </Later>
          ) : view.content === null ? (
            <p className="px-4 py-3 text-[13px] text-muted-foreground">{p.binary(bytes(view.size ?? 0))}</p>
          ) : (
            <>
              {view.truncated && <p className="shrink-0 border-b px-4 py-2 text-[12px] text-warning">{p.truncated(bytes(view.size ?? 0))}</p>}
              <Code key={view.path} path={view.path} text={view.content} />
            </>
          )}
        </section>
      )}
    </div>
  );
}

// Later shows what it holds only when a wait has lasted: a file read in a blink never flashes "Loading".
function Later({ children }: { children: ReactNode }) {
  const [on, setOn] = useState(false);
  useEffect(() => {
    const t = setTimeout(() => setOn(true), 400);
    return () => clearTimeout(t);
  }, []);
  return on ? children : null;
}

// useFit holds the tree and the file at one height on a wide screen: from where they stand on the page to
// the bottom of the window, so the page does not scroll and only the lists inside do; the height is the
// same whatever file is open.
function useFit(on: boolean) {
  const ref = useRef<HTMLDivElement>(null);
  useLayoutEffect(() => {
    const el = ref.current;
    const box = el?.closest("main");
    if (!el || !box) return;
    const set = () => {
      const top = el.getBoundingClientRect().top - box.getBoundingClientRect().top + box.scrollTop;
      const pad = parseFloat(getComputedStyle(el.closest("main > div") ?? box).paddingBottom) || 0;
      el.style.setProperty("--fit", `${Math.max(360, box.clientHeight - top - pad)}px`);
    };
    set();
    const ro = new ResizeObserver(set);
    ro.observe(box);
    return () => ro.disconnect();
  }, [on]);
  return ref;
}

// a file with line numbers and a light tint: comments faint, keys and headings in the ink color
function Code({ path, text }: { path: string; text: string }) {
  const kind = path.endsWith(".md") ? "md" : /\.(ya?ml)$/.test(path) ? "yaml" : path.endsWith(".json") ? "json" : "text";
  const lines = text.replace(/\n$/, "").split("\n");
  return (
    <div className="max-h-[70vh] min-h-0 overflow-auto overscroll-contain [scrollbar-gutter:stable] lg:max-h-none lg:flex-1">
      <table className="w-full border-collapse font-mono text-[12.5px] leading-[1.6]">
        <tbody>
          {lines.map((l, i) => (
            <tr key={i}>
              <td className="w-px select-none border-r px-3 text-right align-top text-faint tabular-nums">{i + 1}</td>
              <td className="px-4 align-top whitespace-pre-wrap break-words">{tint(kind, l)}</td>
            </tr>
          ))}
        </tbody>
      </table>
    </div>
  );
}

function tint(kind: string, l: string) {
  if (kind === "yaml") {
    if (/^\s*#/.test(l)) return <span className="text-faint">{l}</span>;
    const m = /^(\s*-?\s*)([\w.@/-]+)(:)(.*)$/.exec(l);
    if (m)
      return (
        <>
          {m[1]}
          <span className="text-info">{m[2]}</span>
          {m[3]}
          <span className="text-muted-foreground">{m[4]}</span>
        </>
      );
    return <span className="text-muted-foreground">{l}</span>;
  }
  if (kind === "md") {
    if (/^#{1,6}\s/.test(l)) return <span className="font-semibold text-foreground">{l}</span>;
    return <span className="text-muted-foreground">{l}</span>;
  }
  if (kind === "json") {
    const m = /^(\s*)("[^"]+")(\s*:)(.*)$/.exec(l);
    if (m)
      return (
        <>
          {m[1]}
          <span className="text-info">{m[2]}</span>
          {m[3]}
          <span className="text-muted-foreground">{m[4]}</span>
        </>
      );
  }
  return <span className="text-muted-foreground">{l}</span>;
}

const MARK: Record<VersionRow["changed"][number]["status"], string> = { A: "text-success", M: "text-info", D: "text-destructive" };

export function VersionsTab({ versions, onFile }: { versions: VersionRow[]; onFile?: (path: string) => void }) {
  const t = useT();
  const p = t.agentPage.pkg;
  const [openAt, setOpenAt] = useState<string | undefined>(versions.find((v) => v.current)?.version);
  const when = (iso: string) => new Date(iso).toLocaleString(locale(), { day: "numeric", month: "short", hour: "2-digit", minute: "2-digit" });
  if (!versions.length) return <p className="text-[13px] text-muted-foreground">{p.noVersions}</p>;
  return (
    <ol className="relative grid gap-3 before:absolute before:top-3 before:bottom-3 before:left-[11px] before:w-px before:bg-border">
      {versions.map((v) => {
        const expanded = openAt === v.version;
        return (
          <li key={v.version} className="relative pl-9">
            <span className={cn("absolute top-3.5 left-0 grid size-[23px] place-items-center rounded-full border bg-card", v.current && "border-info text-info")}>
              <GitCommitHorizontal size={13} />
            </span>
            <div className={cn("rounded-xl border bg-card shadow-panel", v.current && "border-info/40")}>
              <button type="button" onClick={() => setOpenAt(expanded ? undefined : v.version)} className="flex w-full flex-wrap items-baseline gap-x-3 gap-y-1 px-4 py-3 text-left">
                <span className="font-mono text-[14px] font-medium">{v.version}</span>
                {v.current && <span className="rounded-md bg-info/10 px-1.5 py-0.5 text-[12px] text-info">{p.current}</span>}
                {v.from_draft && <span className="rounded-md bg-muted px-1.5 py-0.5 text-[12px] text-muted-foreground">{p.fromDraft}</span>}
                <span className="text-[12px] text-faint">{p.published(when(v.created_at), v.published_by)}</span>
                <span className="ml-auto font-mono text-[12px] text-faint">{p.sha[v.git_sha] ?? (v.git_sha.startsWith("object:") ? "" : v.git_sha.slice(0, 7))}</span>
              </button>
              {expanded && v.changed.length > 0 && (
                <ul className="grid gap-0.5 border-t px-4 py-2.5">
                  <li className="pb-1 text-[12px] text-faint">{p.changed(v.changed.length)}</li>
                  {v.changed.map((c) => (
                    <li key={c.path} className="flex items-center gap-2 font-mono text-[12.5px]">
                      <span className={cn("w-3 shrink-0 text-center font-semibold", MARK[c.status])}>{c.status}</span>
                      {v.current && c.status !== "D" && onFile ? (
                        <button type="button" onClick={() => onFile(c.path)} className="truncate text-left text-muted-foreground underline-offset-2 hover:text-foreground hover:underline">
                          {c.path}
                        </button>
                      ) : (
                        <span className="truncate text-muted-foreground">{c.path}</span>
                      )}
                    </li>
                  ))}
                </ul>
              )}
            </div>
          </li>
        );
      })}
    </ol>
  );
}

// bytes says a size for people
function bytes(n: number) {
  if (n < 1024) return `${n} B`;
  if (n < 1 << 20) return `${(n / 1024).toFixed(n < 10 << 10 ? 1 : 0)} KiB`;
  return `${(n / (1 << 20)).toFixed(1)} MiB`;
}
