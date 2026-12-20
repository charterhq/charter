import { useCallback, useEffect, useState } from "react";
import { Plus, UserMinus } from "lucide-react";
import { Badge } from "./arc/badge/badge";
import { Button } from "./arc/button/button";
import { Dialog, DialogContent } from "./arc/dialog/dialog";
import { DropdownMenu } from "./arc/dropdown-menu/dropdown-menu";
import { Input } from "./arc/input/input";
import { Select } from "./arc/select/select";
import { useToastStack } from "./arc/toast-stack/toast-stack";
import { Boat } from "./Mascot";
import { formatDateTime, useT } from "@/i18n";
import { ApiError } from "@/lib/api";
import { addMember, members as fetchMembers, removeMember, setRole, type Member, type Role } from "@/lib/orgs-api";

// shown is the last list the screen drew: a return to the tab draws it at once, then refreshes it.
let shown: Member[] | undefined;

const template = { gridTemplateColumns: "minmax(0,1.6fr) 10rem minmax(0,1fr) 2.5rem" };

// Members is the screen of the administrators of an organization (spec 022): who is in it and with what
// role; a person is added by the login and the subject at the provider, the last administrator stays.
export default function Members() {
  const t = useT();
  const m = t.orgs.members;
  const [rows, setRows] = useState(shown);
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);
  const { toast } = useToastStack();

  const load = useCallback(() => {
    setFailed(false);
    return fetchMembers()
      .then((r) => {
        shown = r;
        setRows(r);
      })
      .catch(() => setFailed(true));
  }, []);
  useEffect(() => void load(), [load]);

  const change = async (key: string, f: () => Promise<unknown>) => {
    setBusy(key);
    try {
      await f();
      await load();
    } catch (e) {
      toast({ type: "error", title: e instanceof ApiError && e.code === "last_admin" ? m.lastAdmin : m.saveFailed });
    } finally {
      setBusy(null);
    }
  };

  if (!rows && failed) {
    return (
      <main className="grid flex-1 place-items-center p-4 text-center">
        <div className="flex flex-col items-center gap-3 text-[15px] text-faint">
          {m.failed}
          <Button variant="secondary" size="sm" onClick={() => void load()}>
            {m.retry}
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
  const roles = [
    { value: "admin", label: m.roles.admin },
    { value: "member", label: m.roles.member },
  ];
  return (
    <main className="flex-1 overflow-y-auto [scrollbar-gutter:stable]">
      <div className="mx-auto w-full max-w-4xl px-4 py-5 md:px-6 md:py-8">
        <div className="flex flex-wrap items-start gap-3">
          <div className="min-w-0 flex-1">
            <h1 className="text-xl font-semibold tracking-tight">{m.title}</h1>
            <p className="mt-1 max-w-3xl text-[14px] text-muted-foreground">{m.hint}</p>
          </div>
          <Button size="sm" onClick={() => setAdding(true)}>
            <Plus size={16} />
            {m.add}
          </Button>
        </div>
        <div className="mt-5 overflow-hidden rounded-xl border bg-card shadow-panel">
          <div className="hidden gap-3 border-b px-4 py-2 text-[12px] text-faint md:grid" style={template}>
            <span>{m.person}</span>
            <span>{m.role}</span>
            <span>{m.joined}</span>
            <span />
          </div>
          <ul className="divide-y">
            {rows.map((r) => {
              const remove = (
                <Button
                  variant="ghost"
                  size="sm"
                  aria-label={m.remove(r.username)}
                  title={m.remove(r.username)}
                  disabled={busy === r.account}
                  onClick={() => void change(r.account, () => removeMember(r.account))}
                >
                  <UserMinus size={16} />
                </Button>
              );
              // the role in the row: a menu whose trigger names it, one height with the row
              const role = (
                <span>
                  <DropdownMenu
                    label={m.roles[r.role]}
                    align="start"
                    items={roles.map((o) => ({
                      key: o.value,
                      label: o.label,
                      checked: o.value === r.role,
                      disabled: busy === r.account,
                      onSelect: () => o.value !== r.role && void change(r.account, () => setRole(r.account, o.value as Role)),
                    }))}
                  />
                </span>
              );
              return (
                <li key={r.account}>
                  <div className="hidden min-h-12 items-center gap-3 px-4 py-2 text-[13px] md:grid" style={template}>
                    <Person r={r} />
                    {role}
                    <span className="tabular-nums text-muted-foreground">{formatDateTime(r.joined_at)}</span>
                    {remove}
                  </div>
                  <div className="flex items-center gap-2 px-4 py-3 md:hidden">
                    <Person r={r} />
                    <span className="ml-auto shrink-0">
                      <Badge size="sm" tone={r.role === "admin" ? "info" : undefined}>
                        {m.roles[r.role]}
                      </Badge>
                    </span>
                    {remove}
                  </div>
                </li>
              );
            })}
          </ul>
        </div>
      </div>
      <AddDialog
        open={adding}
        onClose={() => setAdding(false)}
        onAdd={(p, role) => {
          setAdding(false);
          void change("new", () => addMember(p, role));
        }}
      />
    </main>
  );
}

function Person({ r }: { r: Member }) {
  return (
    <span className="flex min-w-0 flex-col">
      <span className="truncate text-[14px] font-medium">{r.name || r.username}</span>
      {r.name && <span className="truncate font-mono text-[12px] text-faint">{r.username}</span>}
    </span>
  );
}

function AddDialog(props: { open: boolean; onClose: () => void; onAdd: (p: { username: string; subject: string }, role: Role) => void }) {
  const t = useT();
  const m = t.orgs.members;
  const [username, setUsername] = useState("");
  const [subject, setSubject] = useState("");
  const [role, setRoleOf] = useState<Role>("member");
  const valid = username.trim() !== "" && subject.trim() !== "";
  return (
    <Dialog
      open={props.open}
      onOpenChange={(v) => {
        if (v) return;
        setUsername("");
        setSubject("");
        setRoleOf("member");
        props.onClose();
      }}
    >
      <DialogContent title={m.addTitle} description={m.addHint} closeLabel={m.cancel}>
        <div className="flex flex-col gap-3">
          <Input label={m.username} value={username} onChange={(e) => setUsername(e.target.value)} autoComplete="off" />
          <Input label={m.subject} description={m.subjectHint} value={subject} onChange={(e) => setSubject(e.target.value)} autoComplete="off" />
          <Select
            label={m.role}
            value={role}
            onValueChange={(v) => setRoleOf(v as Role)}
            options={[
              { value: "member", label: m.roles.member },
              { value: "admin", label: m.roles.admin },
            ]}
          />
          <div className="flex items-center justify-end gap-2 border-t pt-3">
            <Button variant="ghost" size="sm" onClick={props.onClose}>
              {m.cancel}
            </Button>
            <Button size="sm" disabled={!valid} onClick={() => props.onAdd({ username: username.trim(), subject: subject.trim() }, role)}>
              {m.addConfirm}
            </Button>
          </div>
        </div>
      </DialogContent>
    </Dialog>
  );
}
