import { useCallback, useEffect, useState } from "react";
import { Plus, X } from "lucide-react";
import { Badge } from "./arc/badge/badge";
import { Button } from "./arc/button/button";
import { Checkbox } from "./arc/checkbox/checkbox";
import { Dialog, DialogContent } from "./arc/dialog/dialog";
import { Input } from "./arc/input/input";
import { Select } from "./arc/select/select";
import { Switch } from "./arc/switch/switch";
import { useToastStack } from "./arc/toast-stack/toast-stack";
import { Boat } from "./Mascot";
import { useT, type Messages } from "@/i18n";
import {
  deleteOverride,
  entitlementsNow,
  loadEntitlements,
  overrides as fetchOverrides,
  putOverride,
  type Entitlement,
  type Limit,
  type Override,
} from "@/lib/entitlements";

type Data = { list: Entitlement[]; overrides: Map<string, Override> };

// shown is what the screen drew last: a return to the section draws it at once, then refreshes it.
let shown: Data | undefined;

type Edit = Pick<Override, "enabled" | "admin_only" | "limits">;
const DEFAULTS: Edit = { enabled: true, admin_only: false, limits: [] };

// Entitlements is the screen of the platform where the admin of the organization restricts what the
// installation allows: a name off, kept for the platform team, or limited (spec 021, story 5).
export default function Entitlements() {
  const t = useT();
  const [data, setData] = useState(shown);
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState<string | null>(null);
  const [editing, setEditing] = useState<Entitlement | null>(null);
  const { toast } = useToastStack();

  const load = useCallback(() => {
    setFailed(false);
    // both answers land in one frame
    return Promise.all([entitlementsNow(), fetchOverrides()])
      .then(([list, ovs]) => {
        shown = { list, overrides: new Map(ovs.map((o) => [o.name, o])) };
        setData(shown);
      })
      .catch(() => setFailed(true));
  }, []);
  useEffect(() => void load(), [load]);

  const change = async (name: string, f: () => Promise<unknown>) => {
    setBusy(name);
    try {
      await f();
      await load();
      // what the rest of the UI knows of entitlements is stale now
      void loadEntitlements();
    } catch {
      toast({ type: "error", title: t.entitlements.screen.saveFailed });
    } finally {
      setBusy(null);
    }
  };
  const put = (e: Entitlement, patch: Partial<Edit>) => {
    const cur = data?.overrides.get(e.name) ?? DEFAULTS;
    return change(e.name, () => putOverride(e.name, { enabled: cur.enabled, admin_only: cur.admin_only, limits: cur.limits, ...patch }));
  };

  if (!data && failed) {
    return (
      <main className="grid flex-1 place-items-center p-4 text-center">
        <div className="flex flex-col items-center gap-3 text-[15px] text-faint">
          {t.entitlements.screen.failed}
          <Button variant="secondary" size="sm" onClick={() => void load()}>
            {t.entitlements.screen.retry}
          </Button>
        </div>
      </main>
    );
  }
  if (!data) {
    return (
      <main className="grid flex-1 place-items-center p-4 text-[15px] text-faint">
        <Boat size={48} bob />
      </main>
    );
  }
  const s = t.entitlements.screen;
  return (
    <main className="flex-1 overflow-y-auto [scrollbar-gutter:stable]">
      <div className="mx-auto w-full max-w-4xl px-4 py-5 md:px-6 md:py-8">
        <h1 className="text-xl font-semibold tracking-tight">{s.title}</h1>
        <p className="mt-1 max-w-3xl text-[14px] text-muted-foreground">{s.hint}</p>
        <ul className="mt-5 divide-y overflow-hidden rounded-xl border bg-card shadow-panel">
          {data.list.map((e) => (
            <Row
              key={e.name}
              e={e}
              o={data.overrides.get(e.name)}
              busy={busy === e.name}
              onEnabled={(v) => void put(e, { enabled: v })}
              onAdminOnly={(v) => void put(e, { admin_only: v })}
              onLimits={() => setEditing(e)}
              onReset={() => void change(e.name, () => deleteOverride(e.name))}
            />
          ))}
        </ul>
      </div>
      <LimitsDialog
        e={editing}
        limits={(editing && data.overrides.get(editing.name)?.limits) || []}
        onClose={() => setEditing(null)}
        onSave={(limits) => {
          const e = editing!;
          setEditing(null);
          void put(e, { limits });
        }}
      />
    </main>
  );
}

const nameOf = (t: Messages, e: Entitlement) => t.entitlements.names[e.name] ?? { title: e.title, hint: "" };

function describe(t: Messages, l: Limit) {
  const s = t.entitlements.screen;
  return s.limit(l.limit, l.period ? (s.periods[l.period] ?? l.period) : null, s.pers[l.per] ?? l.per);
}

function Row(props: {
  e: Entitlement;
  o: Override | undefined;
  busy: boolean;
  onEnabled: (v: boolean) => void;
  onAdminOnly: (v: boolean) => void;
  onLimits: () => void;
  onReset: () => void;
}) {
  const t = useT();
  const s = t.entitlements.screen;
  const { e, o } = props;
  const name = nameOf(t, e);
  // the installation turned it off: the admin has nothing to restrict
  const offByInstallation = !e.allowed && e.source === "resolver" && e.reason === "disabled";
  const installed = e.limits.filter((l) => l.source === "resolver");
  return (
    <li className="px-4 py-4">
      <div className="min-w-0">
        <div className="flex flex-wrap items-center gap-2">
          <span className="text-[14px] font-medium">{name.title}</span>
          <span className="font-mono text-[12px] text-faint">{e.name}</span>
          {offByInstallation && (
            <Badge size="sm" tone="warning">
              {s.offByInstallation}
            </Badge>
          )}
          {o && (
            <Badge size="sm" tone="info" outline>
              {s.changed}
            </Badge>
          )}
        </div>
        {name.hint && <p className="mt-1 text-[13px] text-muted-foreground">{name.hint}</p>}
        {e.kind !== "switch" && (
          <ul className="mt-2 flex flex-col gap-1 text-[13px]">
            {installed.map((l, i) => (
              <li key={"r" + i} className="text-muted-foreground">
                {describe(t, l)} <span className="text-faint">· {s.byInstallation}</span>
                {l.used !== null && <span className="ml-2 tabular-nums text-faint">{t.entitlements.used(l.used, l.limit)}</span>}
              </li>
            ))}
            {(o?.limits ?? []).map((l, i) => {
              const used = e.limits.find((x) => x.source === "admin" && x.per === l.per && x.period === l.period && x.limit === l.limit)?.used;
              return (
                <li key={"a" + i}>
                  {describe(t, l)}
                  {used != null && <span className="ml-2 tabular-nums text-faint">{t.entitlements.used(used, l.limit)}</span>}
                </li>
              );
            })}
            {!installed.length && !o?.limits.length && <li className="text-faint">{s.noLimits}</li>}
          </ul>
        )}
      </div>
      <div className="mt-3 flex flex-wrap items-center gap-x-6 gap-y-3">
        <Switch label={s.on} checked={o?.enabled ?? true} disabled={props.busy || offByInstallation} onCheckedChange={props.onEnabled} />
        <Checkbox
          label={s.adminOnly}
          checked={o?.admin_only ?? false}
          disabled={props.busy || offByInstallation}
          onCheckedChange={(v) => props.onAdminOnly(v === true)}
        />
        <div className="flex items-center gap-2">
          {e.kind !== "switch" && (
            <Button variant="secondary" size="sm" disabled={props.busy || offByInstallation} onClick={props.onLimits}>
              {s.editLimits}
            </Button>
          )}
          {o && (
            <Button variant="ghost" size="sm" disabled={props.busy} title={s.resetHint} onClick={props.onReset}>
              {s.reset}
            </Button>
          )}
        </div>
      </div>
    </li>
  );
}

function LimitsDialog(props: { e: Entitlement | null; limits: Limit[]; onClose: () => void; onSave: (l: Limit[]) => void }) {
  const t = useT();
  const s = t.entitlements.screen;
  const [rows, setRows] = useState<{ limit: string; period: string; per: string }[]>([]);
  const [opened, setOpened] = useState<string | null>(null);
  const e = props.e;
  // the rows start from what is set each time the dialog opens
  if (e && opened !== e.name) {
    setOpened(e.name);
    setRows(props.limits.map((l) => ({ limit: String(l.limit), period: l.period ?? "", per: l.per })));
  }
  if (!e && opened !== null) setOpened(null);
  const fresh = () => ({ limit: "", period: e?.periods[0] ?? "", per: e?.pers[0] ?? "org" });
  const valid = rows.every((r) => /^\d+$/.test(r.limit));
  const title = e ? nameOf(t, e).title : "";
  return (
    <Dialog open={!!e} onOpenChange={(v) => !v && props.onClose()}>
      <DialogContent title={s.dialogTitle(title)} description={s.dialogHint} closeLabel={s.cancel}>
        <div className="flex flex-col gap-3">
          {rows.map((r, i) => (
            <div
              key={i}
              className={
                e && e.periods.length > 0
                  ? "grid grid-cols-[6rem_minmax(0,1fr)_auto] items-end gap-2"
                  : "grid grid-cols-[6rem_minmax(0,1fr)_auto] items-end gap-2"
              }
            >
              <div>
                <Input
                  label={s.value}
                  inputMode="numeric"
                  value={r.limit}
                  onChange={(ev) => setRows(rows.map((x, j) => (j === i ? { ...x, limit: ev.target.value.trim() } : x)))}
                />
              </div>
              {e && e.periods.length > 0 && (
                <div className="min-w-0">
                  <Select
                    label={s.period}
                    value={r.period}
                    onValueChange={(v) => setRows(rows.map((x, j) => (j === i ? { ...x, period: v } : x)))}
                    options={e.periods.map((p) => ({ value: p, label: s.periods[p] ?? p }))}
                  />
                </div>
              )}
              <div className={e && e.periods.length > 0 ? "order-4 col-span-3 min-w-0" : "min-w-0"}>
                <Select
                  label={s.per}
                  value={r.per}
                  onValueChange={(v) => setRows(rows.map((x, j) => (j === i ? { ...x, per: v } : x)))}
                  options={(e?.pers ?? []).map((p) => ({ value: p, label: s.pers[p] ?? p }))}
                />
              </div>
              <Button className="order-3" variant="ghost" size="sm" aria-label={s.remove} title={s.remove} onClick={() => setRows(rows.filter((_, j) => j !== i))}>
                <X size={16} />
              </Button>
            </div>
          ))}
          <div>
            <Button variant="secondary" size="sm" onClick={() => setRows([...rows, fresh()])}>
              <Plus size={16} />
              {s.add}
            </Button>
          </div>
          <div className="flex items-center justify-end gap-2 border-t pt-3">
            <Button variant="ghost" size="sm" onClick={props.onClose}>
              {s.cancel}
            </Button>
            <Button
              size="sm"
              disabled={!valid}
              onClick={() => props.onSave(rows.map((r) => ({ limit: Number(r.limit), period: (r.period || null) as Limit["period"], per: r.per })))}
            >
              {s.save}
            </Button>
          </div>
        </div>
      </DialogContent>
    </Dialog>
  );
}
