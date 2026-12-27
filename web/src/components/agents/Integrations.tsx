import { useState } from "react";
import { CircleAlert, CircleCheck, KeyRound, Plug } from "lucide-react";
import { Badge, type BadgeTone } from "../arc/badge/badge";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import { Input } from "../arc/input/input";
import { formatDateTime, useT } from "@/i18n";
import { ApiError, type AccessResult, type IntegrationItem, type IntegrationRight } from "@/lib/api";
import { cn } from "@/lib/utils";

// What the section does with the core: each returns when the core answered; a refusal comes back by its code.
export type IntegrationActions = {
  connect: (name: string, url: string, fields: Record<string, string>, digest: string) => Promise<AccessResult>;
  agree: (name: string, digest: string) => Promise<void>;
  disconnect: (name: string) => Promise<void>;
  recheck: (name: string) => Promise<AccessResult>;
};

const tone: Record<IntegrationItem["state"], BadgeTone> = {
  ok: "success",
  no_access: "neutral",
  needs_consent: "warning",
  refused: "danger",
  broken: "danger",
};

// Integrations are the systems the package of an agent reads with the access of its owner (019): what the
// agent may read, said from the operations, who sees it, and the way to connect, agree or disconnect. inside – a row
// of another list opened: its name, state and the way to connect stand there; main – its word is the main button.
export function Integrations({ items, actions, bare, main = true }: { items: IntegrationItem[]; actions?: IntegrationActions; bare?: boolean | "inside"; main?: boolean }) {
  const t = useT();
  const u = t.integrations;
  const [open, setOpen] = useState<IntegrationItem | null>(null);
  const [busy, setBusy] = useState<string>();
  const [note, setNote] = useState<Record<string, string>>({});
  if (!items.length) return null;
  const act = (name: string, f: () => Promise<unknown>) => async () => {
    setBusy(name);
    try {
      const r = await f();
      const check = (r as AccessResult | undefined)?.check;
      setNote((n) => ({ ...n, [name]: check ? (check.ok ? u.works : (u.reason[check.reason] ?? u.reason.connect)) : "" }));
    } catch (e) {
      setNote((n) => ({ ...n, [name]: e instanceof ApiError ? (u.error[e.code] ?? e.message) : String(e) }));
    } finally {
      setBusy(undefined);
    }
  };
  return (
    <section className="space-y-3">
      {!bare && (
        <div>
          <h3 className="text-body font-semibold">{u.title}</h3>
          <p className="mt-0.5 text-ui text-muted-foreground">{u.intro}</p>
        </div>
      )}
      <ul className={cn("divide-y overflow-hidden", !bare && "rounded-xl border bg-card shadow-panel")}>
        {items.map((it) => (
          <li key={it.name} className="space-y-2.5 px-4 py-3.5">
            {bare !== "inside" && <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
              <Plug size={16} className="shrink-0 text-muted-foreground" />
              <span className="text-item font-medium">{it.title}</span>
              {it.domain && <span className="text-ui text-muted-foreground">{it.domain}</span>}
              <Badge tone={tone[it.state]} size="sm" className="sm:ml-auto">
                {u.state[it.state]}
              </Badge>
            </div>}
            <Rights rights={it.rights} />
            <p className="text-small text-muted-foreground">
              {it.visible_to.length ? u.visibleTo(it.visible_to.join(", ")) : u.visibleNobody}
              {it.checked_at && it.state !== "no_access" && <span> · {u.checked(formatDateTime(it.checked_at))}</span>}
            </p>
            {it.canary && it.state !== "no_access" && <CanaryLine canary={it.canary} />}
            {(note[it.name] || (it.state === "refused" && it.check_reason)) && (
              <p className={cn("text-small", note[it.name] === u.works ? "text-success" : "text-destructive")}>
                {note[it.name] || u.reason[it.check_reason!] || u.reason.connect}
              </p>
            )}
            {actions && (
              <div className="flex flex-wrap gap-2 pt-0.5">
                {bare !== "inside" && it.state === "no_access" && (
                  <Button size="sm" onClick={() => setOpen(it)}>
                    <KeyRound size={14} /> {u.connect}
                  </Button>
                )}
                {it.state === "needs_consent" && (
                  <Button size="sm" variant={main ? "primary" : "secondary"} disabled={busy === it.name} onClick={act(it.name, () => actions.agree(it.name, it.ops_digest))}>
                    {u.agree}
                  </Button>
                )}
                {bare !== "inside" && it.state === "refused" && (
                  <Button size="sm" onClick={() => setOpen(it)}>
                    <KeyRound size={14} /> {u.reconnect}
                  </Button>
                )}
                {it.state !== "no_access" && (
                  <>
                    <Button size="sm" variant="secondary" disabled={busy === it.name} onClick={act(it.name, () => actions.recheck(it.name))}>
                      {u.recheck}
                    </Button>
                    <Button size="sm" variant="ghost" disabled={busy === it.name} onClick={act(it.name, () => actions.disconnect(it.name))}>
                      {u.disconnect}
                    </Button>
                  </>
                )}
              </div>
            )}
          </li>
        ))}
      </ul>
      {actions && <ConnectDialog item={open} onClose={() => setOpen(null)} connect={actions.connect} />}
    </section>
  );
}

// Rights are the lines of what the agent may read: the facts large, the words of the package small.
// exact: the request itself and nothing beside it.
export function Rights({ rights, exact }: { rights: IntegrationRight[]; exact?: boolean }) {
  const u = useT().integrations;
  return (
    <ul className="space-y-1">
      {rights.map((r) => (
        <li key={r.path + (r.change ?? "")} className={cn("text-ui", r.change === "removed" && "text-muted-foreground line-through")}>
          {r.change === "added" && <span className="mr-1.5 text-caption font-medium uppercase text-warning">{u.added}</span>}
          {r.change === "removed" && <span className="mr-1.5 text-caption font-medium uppercase no-underline">{u.removed}</span>}
          {u.rightRead}{" "}
          <code className="break-all font-mono text-small">
            {r.host ? r.host + r.path : <span className="font-sans italic">{u.hostUnknown + r.path}</span>}
          </code>{" "}
          {!exact && u.rightUnder}
          {r.label && <span className="ml-2 text-small text-muted-foreground">{r.label}</span>}
        </li>
      ))}
    </ul>
  );
}

// hostOf is the host of an address a person typed, or "" while it is not one.
function hostOf(raw: string): string {
  try {
    return new URL(raw.trim()).hostname.toLowerCase();
  } catch {
    return "";
  }
}

// ConnectDialog is the access form: the rights first, then where the key comes from, the address and the
// fields. The key goes to the core only; the answer says at once whether it works.
export function ConnectDialog({ item, onClose, connect }: { item: IntegrationItem | null; onClose: () => void; connect: IntegrationActions["connect"] }) {
  const t = useT();
  const u = t.integrations;
  const [url, setUrl] = useState("");
  const [values, setValues] = useState<Record<string, string>>({});
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  const host = hostOf(url);
  const mismatch = !!item?.host_domain && !!host && host !== item.host_domain && !host.endsWith("." + item.host_domain);
  const reset = () => {
    setUrl("");
    setValues({});
    setError(undefined);
    setBusy(false);
  };
  const submit = async () => {
    if (!item) return;
    setBusy(true);
    setError(undefined);
    try {
      const r = await connect(item.name, url.trim(), values, item.ops_digest);
      if (r.check.ok) {
        reset();
        onClose();
        return;
      }
      setError(u.reason[r.check.reason] ?? u.reason.connect);
    } catch (e) {
      setError(e instanceof ApiError ? (u.error[e.code] ?? e.message) : String(e));
    } finally {
      setBusy(false);
    }
  };
  const filled = !!host && (item?.fields ?? []).every((f) => (values[f.name] ?? "").trim() !== "");
  return (
    <Dialog
      open={!!item}
      onOpenChange={(o) => {
        if (!o) {
          reset();
          onClose();
        }
      }}
    >
      <DialogContent title={item ? u.dialogTitle(item.title) : ""} description={u.dialogText}>
        {item && (
          <div className="space-y-4">
            <div className="rounded-[10px] border bg-muted/40 px-3 py-2.5">
              <Rights rights={item.rights.map((r) => ({ ...r, host: host || r.host }))} />
            </div>
            {item.hint.trim() && (
              <div>
                <div className="text-ui font-medium">{u.howKey}</div>
                <p className="mt-1 whitespace-pre-line text-ui text-muted-foreground">{item.hint.trim()}</p>
              </div>
            )}
            <Input label={u.address} description={u.addressHint} value={url} onChange={(e) => setUrl(e.target.value)} placeholder="https://" autoComplete="off" />
            {host && (
              <div className={cn("flex items-start gap-2 text-ui", mismatch ? "text-warning" : "text-muted-foreground")}>
                {mismatch ? <CircleAlert size={15} className="mt-0.5 shrink-0" /> : <CircleCheck size={15} className="mt-0.5 shrink-0" />}
                <span>
                  <span className="font-semibold text-foreground">{u.domainIs(host)}</span>
                  {mismatch && item.host_domain && <span className="block">{u.domainMismatch(item.host_domain)}</span>}
                </span>
              </div>
            )}
            {item.fields.map((f) => (
              <Input
                key={f.name}
                label={f.label || u.field(f.name)}
                type={f.secret ? "password" : "text"}
                autoComplete="off"
                value={values[f.name] ?? ""}
                onChange={(e) => setValues((v) => ({ ...v, [f.name]: e.target.value }))}
              />
            ))}
            {error && <p className="text-ui text-destructive">{error}</p>}
            <div className="flex justify-end gap-2 pt-1">
              <DialogClose asChild>
                <Button variant="ghost">{u.cancel}</Button>
              </DialogClose>
              <Button disabled={!filled || busy} onClick={submit}>
                <KeyRound size={14} /> {u.save}
              </Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}

// CanaryLine says how the canaries of the published version went: passed, failing, or broken with what changed.
function CanaryLine({ canary }: { canary: NonNullable<IntegrationItem["canary"]> }) {
  const u = useT().integrations;
  if (canary.ok === null) return null;
  if (canary.ok) {
    return (
      <p className="flex items-center gap-1.5 text-small text-muted-foreground">
        <CircleCheck size={13} className="shrink-0 text-success" />
        {u.canaryPassed(canary.checked_at ? formatDateTime(canary.checked_at) : "")}
      </p>
    );
  }
  return (
    <div className={cn("space-y-1 text-small", canary.broken ? "text-destructive" : "text-warning")}>
      <p className="flex items-start gap-1.5">
        <CircleAlert size={13} className="mt-0.5 shrink-0" />
        <span>{canary.broken ? u.canaryBroken : u.canaryFailing(canary.fails)}</span>
      </p>
      {canary.problems.length > 0 && (
        <ul className="space-y-0.5 pl-5 text-muted-foreground">
          {canary.problems.slice(0, 5).map((p, i) => (
            <li key={i} className="break-words">
              <span className="font-mono">{p.canary}</span> · {u.problem[p.reason] ?? u.problem.other}
              {p.path && <span className="font-mono"> {p.path}</span>}
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}
