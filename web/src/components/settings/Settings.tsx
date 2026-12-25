import { useState, useSyncExternalStore, type ReactNode } from "react";
import { Building2, ChevronLeft, ChevronRight, Gauge, KeyRound, Plug, ScrollText, UserRound, UserRoundCog, Users, type LucideIcon } from "lucide-react";
import Accounts from "../Accounts";
import AuditLog from "../AuditLog";
import Entitlements from "../Entitlements";
import Members from "../Members";
import Organizations from "../Organizations";
import type { Prefs } from "../UserMenu";
import Integrations from "./Integrations";
import OrgKeys from "./OrgKeys";
import Profile from "./Profile";
import { SearchField } from "./SearchField";
import { useT } from "@/i18n";
import { needsLook, useKeys } from "@/lib/keys";
import { openSettings } from "@/lib/nav";
import { matches, partsOf, type Part, type PartGroup } from "@/lib/settings";
import { useDraft } from "@/lib/store";
import { setParams, useSearch } from "@/lib/url";
import { cn } from "@/lib/utils";

const icons: Record<Part, LucideIcon> = { profile: UserRound, integrations: Plug, members: Users, keys: KeyRound, limits: Gauge, audit: ScrollText, accounts: UserRoundCog, organizations: Building2 };
const GROUPS: PartGroup[] = ["own", "org", "platform"];

const wideQuery = window.matchMedia("(min-width: 1024px)");
const useWide = () =>
  useSyncExternalStore(
    (f) => {
      wideQuery.addEventListener("change", f);
      return () => wideQuery.removeEventListener("change", f);
    },
    () => wideQuery.matches,
  );

// Settings have one menu for everything (037): the parts of the person, of the organization and of the installation,
// found by a word. The part is in the address (?part=), so a reload and a link come back to it. On a phone the menu is
// a page of its own.
export default function Settings(prefs: Prefs) {
  const d = useDraft();
  const wide = useWide();
  const t = useT();
  const parts = partsOf(d);
  const asked = useSearch().get("part");
  // a part of somebody with other rights opens what this person has
  const part = parts.find((p) => p.key === asked)?.key ?? (wide || asked ? "integrations" : undefined);
  if (!wide && !part)
    return (
      <main className="flex-1 overflow-y-auto p-4">
        <h1 className="mb-3 text-title font-semibold tracking-tight">{t.settingsPages.title}</h1>
        <div className="rounded-xl border bg-card p-3 shadow-panel">
          <Menu />
        </div>
      </main>
    );
  const screens: Record<Part, () => ReactNode> = {
    profile: () => <Profile {...prefs} />,
    integrations: () => <Integrations />,
    members: () => <Members />,
    keys: () => <OrgKeys />,
    limits: () => <Entitlements />,
    audit: () => <AuditLog />,
    accounts: () => <Accounts />,
    organizations: () => <Organizations />,
  };
  return (
    <div className="flex min-h-0 flex-1 flex-col lg:flex-row">
      {wide ? (
        <aside className="flex w-[244px] shrink-0 flex-col p-4 pr-0">
          <div className="no-scrollbar min-h-0 flex-1 overflow-y-auto rounded-xl border bg-card p-3 shadow-panel">
            <Menu part={part} />
          </div>
        </aside>
      ) : (
        <button type="button" onClick={() => setParams({ part: null, system: null }, true)} className="flex shrink-0 items-center gap-1 border-b px-3 py-2.5 text-left text-ui text-muted-foreground">
          <ChevronLeft size={15} aria-hidden /> {t.settingsPages.menu}
        </button>
      )}
      <div className="flex min-h-0 min-w-0 flex-1 flex-col">{part && screens[part]()}</div>
    </div>
  );
}

function Menu({ part }: { part?: Part }) {
  const t = useT();
  const u = t.settingsPages;
  const d = useDraft();
  const wait = useKeys()?.items.some(needsLook);
  const [word, setWord] = useState("");
  const found = partsOf(d).filter((p) => matches(t, p, word.trim()));
  return (
    <nav aria-label={u.title}>
      <form
        role="search"
        onSubmit={(e) => {
          e.preventDefault();
          if (word.trim() && found.length) openSettings(found[0].key);
        }}
      >
        <SearchField label={u.find} value={word} onValue={setWord} />
      </form>
      {GROUPS.map((g) => {
        const own = found.filter((p) => p.group === g);
        return (
          own.length > 0 && (
            <section key={g} className="mt-4">
              <h2 className="px-2.5 pb-1 text-caption text-faint">{u.groups[g]}</h2>
              <ul className="space-y-0.5">
                {own.map(({ key }) => {
                  const Icon = icons[key];
                  return (
                    <li key={key}>
                      <button
                        type="button"
                        aria-current={part === key ? "page" : undefined}
                        onClick={() => openSettings(key)}
                        className={cn("flex min-h-9 w-full items-center gap-2.5 rounded-md px-2.5 py-1.5 text-left text-ui text-muted-foreground transition-colors hover:bg-surface hover:text-foreground", part === key && "bg-surface font-medium text-foreground")}
                      >
                        <Icon size={15} className="shrink-0" aria-hidden />
                        <span className="min-w-0 flex-1">{u.parts[key]}</span>
                        {key === "integrations" && wait && <span role="img" aria-label={t.keys.attention} className="size-1.5 rounded-full bg-destructive" />}
                        {!part && <ChevronRight size={15} className="text-faint" aria-hidden />}
                      </button>
                    </li>
                  );
                })}
              </ul>
            </section>
          )
        );
      })}
      {!found.length && <p className="px-2.5 pt-4 text-ui text-muted-foreground">{u.nothing}</p>}
    </nav>
  );
}
