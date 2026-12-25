import { useCallback, useEffect, useState } from "react";
import { Badge } from "./arc/badge/badge";
import { Button } from "./arc/button/button";
import { Boat } from "./Mascot";
import { formatDateTime, useT } from "@/i18n";
import { accounts as fetchAccounts, type AccountRow } from "@/lib/api";

// From how many days without a sign-in an account is marked.
const IDLE_MARK = 30;

// shown is the last list the screen drew: a return to the section draws it at once, then refreshes it.
let shown: AccountRow[] | undefined;

const template = { gridTemplateColumns: "minmax(0,1.4fr) minmax(0,1.4fr) 9.5rem 4.5rem minmax(0,1.2fr)" };

// Accounts is the list of accounts for the platform: who signed in, when, and who has the platform role.
export default function Accounts() {
  const t = useT();
  const [rows, setRows] = useState(shown);
  const [failed, setFailed] = useState(false);
  const load = useCallback(() => {
    setFailed(false);
    fetchAccounts()
      .then((r) => {
        shown = r;
        setRows(r);
      })
      .catch(() => setFailed(true));
  }, []);
  useEffect(load, [load]);

  if (!rows && failed) {
    return (
      <main className="grid flex-1 place-items-center p-4 text-center">
        <div className="flex flex-col items-center gap-3 text-body text-faint">
          {t.accounts.failed}
          <Button variant="secondary" size="sm" onClick={load}>
            {t.accounts.retry}
          </Button>
        </div>
      </main>
    );
  }
  if (!rows) {
    return (
      <main className="grid flex-1 place-items-center p-4 text-body text-faint">
        <Boat size={48} bob />
      </main>
    );
  }
  return (
    <main className="flex-1 overflow-y-auto [scrollbar-gutter:stable]">
      <div className="mx-auto w-full max-w-5xl px-4 py-5 md:px-6 md:py-8">
        <h1 className="text-title font-semibold tracking-tight">{t.accounts.title}</h1>
        <p className="mt-1 max-w-3xl text-item text-muted-foreground">{t.accounts.hint}</p>
        <div className="mt-5 overflow-hidden rounded-xl border bg-card shadow-panel">
          <div className="hidden gap-3 border-b px-4 py-2 text-small text-faint md:grid" style={template}>
            <span>{t.accounts.user}</span>
            <span>{t.accounts.email}</span>
            <span>{t.accounts.role}</span>
            <span className="text-right">{t.accounts.agents}</span>
            <span>{t.accounts.lastLogin}</span>
          </div>
          {rows.length === 0 && <div className="px-4 py-6 text-center text-item text-faint">{t.accounts.empty}</div>}
          <ul className="divide-y">
            {rows.map((a) => (
              <li key={a.id}>
                <div className="hidden min-h-12 items-center gap-3 px-4 py-2 text-ui md:grid" style={template}>
                  <Person a={a} />
                  <span className="truncate text-muted-foreground">{a.email || "–"}</span>
                  <Role a={a} />
                  <span className="text-right tabular-nums">{a.agents}</span>
                  <LastLogin a={a} />
                </div>
                <div className="px-4 py-3 md:hidden">
                  <div className="flex items-center gap-2">
                    <Person a={a} />
                    <span className="ml-auto shrink-0">
                      <Role a={a} />
                    </span>
                  </div>
                  {a.email && <div className="mt-1 truncate text-ui text-muted-foreground">{a.email}</div>}
                  <div className="mt-1 flex items-center gap-2 text-small text-faint">
                    <LastLogin a={a} />
                    <span className="ml-auto shrink-0 tabular-nums">
                      {t.accounts.agents}: {a.agents}
                    </span>
                  </div>
                </div>
              </li>
            ))}
          </ul>
        </div>
      </div>
    </main>
  );
}

function Person({ a }: { a: AccountRow }) {
  return (
    <span className="flex min-w-0 flex-col">
      <span className="truncate text-item font-medium">{a.name || a.username || "–"}</span>
      {a.name && a.username && <span className="truncate font-mono text-small text-faint">{a.username}</span>}
    </span>
  );
}

function Role({ a }: { a: AccountRow }) {
  const t = useT();
  if (a.service) {
    return (
      <span title={t.accounts.serviceHint}>
        <Badge size="sm">{t.accounts.service}</Badge>
      </span>
    );
  }
  if (!a.platform) return <span className="text-faint">–</span>;
  return (
    <span>
      <Badge size="sm" tone="info" outline={a.platform_source === "group"}>
        {a.platform_source === "group" ? t.accounts.platformGroup : t.accounts.platformCore}
      </Badge>
    </span>
  );
}

function LastLogin({ a }: { a: AccountRow }) {
  const t = useT();
  if (a.service) return <span className="text-faint">–</span>;
  if (!a.last_login_at) return <span className="text-faint">{t.accounts.never}</span>;
  return (
    <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-1">
      <span className="tabular-nums text-muted-foreground">{formatDateTime(a.last_login_at)}</span>
      {a.idle_days !== null && a.idle_days >= IDLE_MARK && (
        <Badge size="sm" tone="warning">
          {t.accounts.idle(a.idle_days)}
        </Badge>
      )}
    </span>
  );
}
