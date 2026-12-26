import { useCallback, useEffect, useState } from "react";
import { Button } from "../arc/button/button";
import { Dialog, DialogClose, DialogContent } from "../arc/dialog/dialog";
import EmptyState from "../arc/empty-state/empty-state";
import { Failed, useSay } from "../agents/keys";
import { Whole } from "./Whole";
import { formatDateTime, useT } from "@/i18n";
import { loadKeys, orgKeys, revokeOrgKey, type OrgKey } from "@/lib/keys";
import { cn } from "@/lib/utils";

let shownOrg: OrgKey[] | undefined;
const columns = { gridTemplateColumns: "minmax(0,1fr) minmax(0,1.1fr) minmax(0,1.4fr) auto" };

// OrgKeys is for the administrators: whose keys agents work with here, and the way to take one back.
export default function OrgKeys() {
  const u = useT().keys;
  const [rows, setRows] = useState(shownOrg);
  const [failed, setFailed] = useState(false);
  const [revoking, setRevoking] = useState<OrgKey>();
  const load = useCallback(async () => {
    setFailed(false);
    try {
      setRows((shownOrg = await orgKeys()));
    } catch {
      setFailed(true);
    }
  }, []);
  useEffect(() => void load(), [load]);
  if (!rows) return <Whole failed={failed} onRetry={load} />;
  const state = (k: OrgKey) => <span className={cn("text-small", k.state === "ok" ? "text-muted-foreground" : "text-destructive")}>{u.state[k.state]}</span>;
  const agents = (k: OrgKey) => {
    const drafts = k.agents.filter((a) => !a.agent).length;
    return [...k.agents.flatMap((a) => (a.agent ? [a.agent] : [])), ...(drafts ? [u.drafts(drafts)] : [])].join(", ") || u.unused;
  };
  const revoke = (k: OrgKey) =>
    k.state !== "revoked" && (
      <Button size="sm" variant="ghost" onClick={() => setRevoking(k)}>
        {u.revoke}
      </Button>
    );
  return (
    <main className="flex-1 overflow-y-auto [scrollbar-gutter:stable]">
      <div className="mx-auto w-full max-w-5xl px-4 py-5 md:px-6 md:py-8">
        <h1 className="text-title font-semibold tracking-tight">{u.org}</h1>
        <p className="mt-1 max-w-3xl text-item text-muted-foreground">{u.orgIntro}</p>
        {rows.length === 0 ? (
          <div className="mt-5 rounded-xl border bg-card py-10 shadow-panel">
            <EmptyState title={u.orgEmpty} description={u.orgEmptyText} />
          </div>
        ) : (
          <ul className="mt-5 divide-y overflow-hidden rounded-xl border bg-card shadow-panel">
            {rows.map((k) => (
              <li key={k.id} className="gap-x-4 gap-y-1 px-4 py-3 text-ui max-md:space-y-1 md:grid md:min-h-[62px] md:items-center" style={columns}>
                <div className="min-w-0">
                  <p className="truncate text-item font-medium">{k.owner}</p>
                  {state(k)}
                </div>
                <div className="min-w-0">
                  <p className="truncate">{k.title}</p>
                  <p className="truncate text-small text-muted-foreground">{[k.acts_as, k.revoked_at ? u.revokedAt(formatDateTime(k.revoked_at)) : u.since(formatDateTime(k.set_at)), `№ ${k.id.slice(0, 8)}`].filter(Boolean).join(" · ")}</p>
                </div>
                <p className="min-w-0 text-muted-foreground [overflow-wrap:anywhere]">{agents(k)}</p>
                <div className="flex min-w-[92px] max-md:-ml-3 md:justify-end">{revoke(k)}</div>
              </li>
            ))}
          </ul>
        )}
      </div>
      <RevokeDialog k={revoking} agents={revoking ? agents(revoking) : ""} onClose={() => setRevoking(undefined)} onDone={() => (setRevoking(undefined), void load(), void loadKeys().catch(() => undefined))} />
    </main>
  );
}

function RevokeDialog({ k, agents, onClose, onDone }: { k?: OrgKey; agents: string; onClose: () => void; onDone: () => void }) {
  const t = useT();
  const u = t.keys;
  const say = useSay();
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string>();
  return (
    <Dialog open={!!k} onOpenChange={(o) => !o && (setError(undefined), onClose())}>
      <DialogContent title={k ? u.revokeTitle(k.owner, k.title) : ""} description={u.revokeText}>
        {k && (
          <div className="space-y-4">
            {k.agents.length > 0 && <p className="text-ui [overflow-wrap:anywhere]">{u.stops(agents)}</p>}
            <Failed text={error} />
            <div className="flex justify-end gap-2 pt-1">
              <DialogClose asChild>
                <Button type="button" variant="ghost">
                  {t.systems.cancel}
                </Button>
              </DialogClose>
              <Button
                variant="danger"
                disabled={busy}
                onClick={async () => {
                  setBusy(true);
                  setError(undefined);
                  try {
                    await revokeOrgKey(k.id);
                    onDone();
                  } catch (e) {
                    setError(say(e));
                  } finally {
                    setBusy(false);
                  }
                }}
              >
                {u.revoke}
              </Button>
            </div>
          </div>
        )}
      </DialogContent>
    </Dialog>
  );
}
