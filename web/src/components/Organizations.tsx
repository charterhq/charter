import { useCallback, useEffect, useState } from "react";
import { Plus } from "lucide-react";
import { Badge } from "./arc/badge/badge";
import { Button } from "./arc/button/button";
import { Dialog, DialogContent } from "./arc/dialog/dialog";
import { Input } from "./arc/input/input";
import { Select } from "./arc/select/select";
import { useToastStack } from "./arc/toast-stack/toast-stack";
import { Boat } from "./Mascot";
import { useT } from "@/i18n";
import { ApiError } from "@/lib/api";
import { createOrganization, organizations as fetchOrgs, setOrgState, type OrgRow, type OrgState } from "@/lib/orgs-api";

let shown: OrgRow[] | undefined;

const template = { gridTemplateColumns: "minmax(0,1.6fr) 8rem 5rem 5rem 6rem 8rem" };
const SLUG = /^[a-z0-9][a-z0-9-]{1,38}[a-z0-9]$/;

// Organizations is the screen of the operator of the installation (spec 022): every organization with
// its members, agents and runs of 30 days; a new one with its first administrator; its state.
export default function Organizations() {
  const t = useT();
  const o = t.orgs.list;
  const [rows, setRows] = useState(shown);
  const [failed, setFailed] = useState(false);
  const [creating, setCreating] = useState(false);
  const [stating, setStating] = useState<OrgRow | null>(null);
  const { toast } = useToastStack();

  const load = useCallback(() => {
    setFailed(false);
    return fetchOrgs()
      .then((r) => {
        shown = r;
        setRows(r);
      })
      .catch(() => setFailed(true));
  }, []);
  useEffect(() => void load(), [load]);

  const act = async (f: () => Promise<unknown>) => {
    try {
      await f();
      await load();
    } catch (e) {
      const code = e instanceof ApiError ? e.code : "";
      toast({ type: "error", title: code === "slug_taken" ? o.slugTaken : code === "not_pool_ready" ? o.notReady : o.saveFailed });
    }
  };

  if (!rows && failed) {
    return (
      <main className="grid flex-1 place-items-center p-4 text-center">
        <div className="flex flex-col items-center gap-3 text-[15px] text-faint">
          {o.failed}
          <Button variant="secondary" size="sm" onClick={() => void load()}>
            {o.retry}
          </Button>
        </div>
      </main>
    );
  }
  if (!rows) {
    return (
      <main className="grid flex-1 place-items-center p-4 text-[15px] text-faint">
        <Boat size={48} bob />
      </main>
    );
  }
  return (
    <main className="flex-1 overflow-y-auto [scrollbar-gutter:stable]">
      <div className="mx-auto w-full max-w-6xl px-4 py-5 md:px-6 md:py-8">
        <div className="flex flex-wrap items-start gap-3">
          <div className="min-w-0 flex-1">
            <h1 className="text-xl font-semibold tracking-tight">{o.title}</h1>
            <p className="mt-1 max-w-3xl text-[14px] text-muted-foreground">{o.hint}</p>
          </div>
          <Button size="sm" onClick={() => setCreating(true)}>
            <Plus size={16} />
            {o.create}
          </Button>
        </div>
        <div className="mt-5 overflow-hidden rounded-xl border bg-card shadow-panel">
          <div className="hidden gap-3 border-b px-4 py-2 text-[12px] text-faint md:grid" style={template}>
            <span>{o.name}</span>
            <span>{o.state}</span>
            <span className="text-right">{o.members}</span>
            <span className="text-right">{o.agents}</span>
            <span className="text-right">{o.runs}</span>
            <span />
          </div>
          <ul className="divide-y">
            {rows.map((r) => (
              <li key={r.id}>
                <div className="hidden min-h-12 items-center gap-3 px-4 py-2 text-[13px] md:grid" style={template}>
                  <Name r={r} />
                  <State r={r} />
                  <span className="text-right tabular-nums">{r.members}</span>
                  <span className="text-right tabular-nums">{r.agents}</span>
                  <span className="text-right tabular-nums">{r.runs_30d}</span>
                  <span className="text-right">
                    <Button variant="secondary" size="sm" onClick={() => setStating(r)}>
                      {o.changeState}
                    </Button>
                  </span>
                </div>
                <div className="px-4 py-3 md:hidden">
                  <div className="flex items-center gap-2">
                    <Name r={r} />
                    <span className="ml-auto shrink-0">
                      <State r={r} />
                    </span>
                  </div>
                  <div className="mt-2 flex items-center gap-3 text-[12px] text-faint">
                    <div className="flex min-w-0 flex-wrap gap-x-3 gap-y-1">
                      <span className="whitespace-nowrap tabular-nums">
                        {o.members}: {r.members}
                      </span>
                      <span className="whitespace-nowrap tabular-nums">
                        {o.agents}: {r.agents}
                      </span>
                      <span className="whitespace-nowrap tabular-nums">
                        {o.runs}: {r.runs_30d}
                      </span>
                    </div>
                    <Button className="ml-auto shrink-0" variant="secondary" size="sm" onClick={() => setStating(r)}>
                      {o.changeState}
                    </Button>
                  </div>
                </div>
              </li>
            ))}
          </ul>
        </div>
      </div>
      <CreateDialog
        open={creating}
        onClose={() => setCreating(false)}
        onCreate={(name, slug, username, subject) => {
          setCreating(false);
          void act(() => createOrganization(name, slug, { username, subject }));
        }}
      />
      <StateDialog
        org={stating}
        onClose={() => setStating(null)}
        onSave={(state, reason) => {
          const r = stating!;
          setStating(null);
          void act(() => setOrgState(r.id, state, reason));
        }}
      />
    </main>
  );
}

function Name({ r }: { r: OrgRow }) {
  return (
    <span className="flex min-w-0 flex-col">
      <span className="truncate text-[14px] font-medium">{r.name}</span>
      <span className="truncate font-mono text-[12px] text-faint">{r.slug}</span>
    </span>
  );
}

function State({ r }: { r: OrgRow }) {
  const t = useT();
  const tone = r.state === "active" ? "success" : r.state === "read_only" ? "warning" : "danger";
  return (
    <span>
      <Badge size="sm" tone={tone}>
        {t.orgs.states[r.state]}
      </Badge>
    </span>
  );
}

function CreateDialog(props: { open: boolean; onClose: () => void; onCreate: (name: string, slug: string, username: string, subject: string) => void }) {
  const t = useT();
  const o = t.orgs.list;
  const [name, setName] = useState("");
  const [slug, setSlug] = useState("");
  const [username, setUsername] = useState("");
  const [subject, setSubject] = useState("");
  const slugOK = SLUG.test(slug);
  const valid = name.trim() !== "" && slugOK && username.trim() !== "" && subject.trim() !== "";
  const reset = () => {
    setName("");
    setSlug("");
    setUsername("");
    setSubject("");
  };
  return (
    <Dialog
      open={props.open}
      onOpenChange={(v) => {
        if (v) return;
        reset();
        props.onClose();
      }}
    >
      <DialogContent title={o.createTitle} description={o.createHint} closeLabel={o.cancel}>
        <div className="flex flex-col gap-3">
          <Input label={o.name} value={name} onChange={(e) => setName(e.target.value)} autoComplete="off" />
          <Input
            label={o.slug}
            description={o.slugHint}
            error={slug !== "" && !slugOK ? o.slugBad : undefined}
            value={slug}
            onChange={(e) => setSlug(e.target.value.toLowerCase())}
            autoComplete="off"
          />
          <Input label={o.adminUsername} value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="off" />
          <Input label={o.adminSubject} description={t.orgs.members.subjectHint} value={subject} onChange={(e) => setSubject(e.target.value)} autoComplete="off" />
          <div className="flex items-center justify-end gap-2 border-t pt-3">
            <Button variant="ghost" size="sm" onClick={props.onClose}>
              {o.cancel}
            </Button>
            <Button size="sm" disabled={!valid} onClick={() => props.onCreate(name.trim(), slug, username.trim(), subject.trim())}>
              {o.createConfirm}
            </Button>
          </div>
        </div>
      </DialogContent>
    </Dialog>
  );
}

function StateDialog(props: { org: OrgRow | null; onClose: () => void; onSave: (state: OrgState, reason: string) => void }) {
  const t = useT();
  const o = t.orgs.list;
  const [state, setState] = useState<OrgState>("active");
  const [reason, setReason] = useState("");
  const [opened, setOpened] = useState<string | null>(null);
  const org = props.org;
  if (org && opened !== org.id) {
    setOpened(org.id);
    setState(org.state);
    setReason("");
  }
  if (!org && opened !== null) setOpened(null);
  const valid = state === "active" || reason.trim() !== "";
  return (
    <Dialog open={!!org} onOpenChange={(v) => !v && props.onClose()}>
      <DialogContent title={o.stateTitle(org?.name ?? "")} description={o.stateHint} closeLabel={o.cancel}>
        <div className="flex flex-col gap-3">
          <Select
            label={o.state}
            value={state}
            onValueChange={(v) => setState(v as OrgState)}
            options={(["active", "read_only", "stopped"] as const).map((s) => ({ value: s, label: t.orgs.states[s] }))}
          />
          <Input label={o.reason} value={reason} onChange={(e) => setReason(e.target.value)} autoComplete="off" />
          <div className="flex items-center justify-end gap-2 border-t pt-3">
            <Button variant="ghost" size="sm" onClick={props.onClose}>
              {o.cancel}
            </Button>
            <Button size="sm" disabled={!valid} onClick={() => props.onSave(state, reason.trim())}>
              {o.save}
            </Button>
          </div>
        </div>
      </DialogContent>
    </Dialog>
  );
}
