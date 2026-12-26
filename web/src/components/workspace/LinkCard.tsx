import { useState } from "react";
import { ArrowRight, Check, FileText, FolderTree, KeyRound, Link2Off } from "lucide-react";
import { Button } from "../arc/button/button";
import { usePoll } from "../agents/poll";
import { LinkKeyDialog } from "../agents/LinkKey";
import { formatDateTime, useT } from "@/i18n";
import { mySystem } from "@/lib/api";

// LINK_TOOL is the call an agent reads the addresses of people by (028): the core answers with what became of each,
// never with the text, and the card stands for the call.
export const LINK_TOOL = "charter.read_link";

export type ReadItem = {
  url: string;
  state: string;
  reason?: string;
  title?: string;
  version?: string;
  read_at?: string;
  file?: string;
  hidden?: number;
  files?: number;
  incomplete?: boolean;
  system?: string;
  system_title?: string;
  // where the key that is asked for belongs
  address?: string;
};

// readIn are the addresses of a call that ended; nothing for one that runs or failed.
export function readIn(result: unknown): ReadItem[] | undefined {
  let r = result;
  if (typeof r === "string") {
    try {
      r = JSON.parse(r);
    } catch {
      return undefined;
    }
  }
  const items = (r as { items?: ReadItem[] } | undefined)?.items;
  return Array.isArray(items) && items.length > 0 && items.every((i) => i && typeof i.url === "string" && typeof i.state === "string") ? items : undefined;
}

// withoutRepeats leaves the last of the calls of one answer that asked for the same addresses: a model may ask again,
// and one card is enough.
export function withoutRepeats<P extends { type: string; tool?: string; error?: string; output?: unknown }>(parts: P[]): P[] {
  const urls = (p: P) => (p.type === "tool-call" && p.tool === LINK_TOOL && !p.error ? readIn(p.output)?.map((i) => i.url) : undefined);
  return parts.filter((p, n) => {
    const mine = urls(p);
    if (!mine) return true;
    const later = new Set(parts.slice(n + 1).flatMap((x) => urls(x) ?? []));
    return !mine.every((u) => later.has(u));
  });
}

const wantsKey = (i: ReadItem) => (i.state === "no_key" || i.state === "refused") && !!i.system;

// asksKey: the card asks the person for a key, so it stands under the words of the answer.
export const asksKey = (result: unknown) => !!readIn(result)?.some(wantsKey);

const isRead = (i: ReadItem) => i.state === "read" || i.state === "partial" || i.state === "list";
const isWeb = (url: string) => /^https?:\/\//i.test(url);
const short = (url: string) => {
  try {
    return decodeURI(url.replace(/^https?:\/\//i, ""));
  } catch {
    return url;
  }
};

// LinkCard says what of the addresses was read, whole or in part and in which version, and asks for the key of the
// person where a system wants one. onDone tells the agent that the key is there.
export function LinkCard({ items, fresh, onDone }: { items: ReadItem[]; fresh: boolean; onDone?: (title: string) => void }) {
  const u = useT().links;
  // a key is of one address of a system
  const wanted = [...new Map(items.filter(wantsKey).map((i) => [`${i.system} ${i.address ?? ""}`, i])).entries()];
  return (
    <section aria-label={u.card} className="my-3 overflow-hidden rounded-xl border bg-card shadow-panel">
      <ul className="divide-y">
        {items.map((i, n) => {
          const Icon = i.state === "list" ? FolderTree : isRead(i) ? FileText : wantsKey(i) ? KeyRound : Link2Off;
          return (
            <li key={`${i.url}:${n}`} className="flex items-start gap-3 px-4 py-3">
              <Icon size={16} className="mt-0.5 shrink-0 text-muted-foreground" aria-hidden />
              <div className="min-w-0 flex-1 text-ui">
                {isWeb(i.url) ? (
                  <a href={i.url} target="_blank" rel="noreferrer noopener" className="block truncate text-item font-medium hover:underline">
                    {i.title || short(i.url)}
                  </a>
                ) : (
                  <span className="block truncate text-item font-medium">{i.title || i.url}</span>
                )}
                <p className="mt-0.5 text-muted-foreground [overflow-wrap:anywhere]">
                  {isRead(i)
                    ? [i.system_title, i.version && u.version(i.version.length > 12 ? i.version.slice(0, 8) : i.version), i.files !== undefined && u.files(i.files), i.read_at && u.readAt(formatDateTime(i.read_at)), i.state === "partial" && u.partial, i.incomplete && u.incomplete]
                        .filter(Boolean)
                        .join(" · ")
                    : (u.state[i.state] ?? i.reason ?? i.state)}
                </p>
                {!isRead(i) && i.reason && i.state === "not_opened" && <p className="mt-0.5 text-muted-foreground [overflow-wrap:anywhere]">{i.reason}</p>}
                {!!i.hidden && <p className="mt-0.5 text-warning">{u.hidden(i.hidden)}</p>}
              </div>
            </li>
          );
        })}
      </ul>
      {wanted.map(([id, i]) => (
        <Reads key={id} item={i} fresh={fresh} onDone={onDone && (() => onDone(i.system_title || i.system!))} />
      ))}
    </section>
  );
}

// Reads is what reads the links of whoever looks at the card: each person has their own keys, the state is read from the
// core.
function Reads({ item, fresh, onDone }: { item: ReadItem; fresh: boolean; onDone?: () => void }) {
  const t = useT();
  const u = t.links;
  const name = item.system!;
  const { data, error, refresh } = usePoll(() => mySystem(name), [name], { interval: fresh ? 5000 : 30_000 });
  const [asked, setAsked] = useState(false);
  // a card of before names no address: the link itself starts with it
  const reads = data?.reads.find((r) => r.address === item.address) ?? data?.reads.find((r) => item.url.startsWith(r.address)) ?? data?.reads[0];
  if (!data || !reads)
    return (
      <p className="flex min-h-[62px] items-center border-t px-4 text-ui text-muted-foreground" aria-busy={!error}>
        {error ? u.failed : ""}
      </p>
    );
  const ok = reads.state === "ok";
  return (
    <footer className="flex min-h-[62px] flex-wrap items-center gap-x-3 gap-y-2 border-t bg-muted/30 px-4 py-2.5 text-ui">
      <span className="flex min-w-0 flex-1 basis-52 items-center gap-2 text-muted-foreground">
        {ok && data.stopped === undefined && <Check size={15} className="shrink-0 text-success" aria-hidden />}
        <span className="min-w-0 [overflow-wrap:anywhere]">{data.stopped !== undefined ? u.stopped(data.stopped) : ok ? u.readsWith(reads.key!.name) : u.needs[reads.state]}</span>
      </span>
      {data.stopped === undefined && !ok && (
        <Button size="sm" onClick={() => setAsked(true)}>
          <KeyRound size={14} /> {reads.state === "choose" ? u.chooseKey : t.systems.reconnect}
        </Button>
      )}
      {data.stopped === undefined && ok && fresh && onDone && (
        <Button size="sm" onClick={onDone}>
          {u.next} <ArrowRight size={14} />
        </Button>
      )}
      <LinkKeyDialog
        item={asked ? data : undefined}
        address={reads.address}
        onClose={() => setAsked(false)}
        onDone={() => {
          setAsked(false);
          refresh();
        }}
      />
    </footer>
  );
}
