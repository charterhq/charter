import { Moon, Search, Sun, TriangleAlert } from "lucide-react";
import { useLayoutEffect, useRef, useState, useSyncExternalStore } from "react";
import { Logo } from "./Logo";
import { UserMenu, type Prefs } from "./UserMenu";
import { DropdownMenu } from "./arc/dropdown-menu/dropdown-menu";
import { orgHref, useOrgs } from "@/lib/org";
import { useT, type Messages } from "@/i18n";
import { useOrganization } from "@/lib/entitlements";
import { cn } from "@/lib/utils";

const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

export type View = "builder" | "agents" | "integrations" | "journal" | "analytics" | "learn" | "settings" | "accounts";

const NAV: View[] = ["builder", "agents", "integrations", "journal", "analytics", "learn", "settings", "accounts"];
// what only the platform sees
const PLATFORM_VIEWS: View[] = ["accounts"];
const navLabel = (t: Messages, v: View) => t.nav[v];

// Below 70rem (1120px) the sections do not fit between the logo and the search and move into the avatar menu.
const narrowQuery = typeof window !== "undefined" ? window.matchMedia("(max-width: 1119px)") : null;
const useNarrow = () =>
  useSyncExternalStore(
    (f) => {
      narrowQuery?.addEventListener("change", f);
      return () => narrowQuery?.removeEventListener("change", f);
    },
    () => narrowQuery?.matches ?? false,
  );

export function TopBar(
  props: Prefs & {
    view: View;
    // Signed out, the header keeps only the logo and the theme switch.
    signedIn: boolean;
    onView: (v: View) => void;
    onPalette: () => void;
    // Settings the model driver needs, when the platform sees it is off.
    modelMissing?: string[];
    // Organizations are not kept apart by the database (GET /v1/status, tenancy).
    poolUnsafe?: boolean;
    // The accounts are for the platform team only.
    platform?: boolean;
    // A key of the person needs them: a dot stands at the integrations, and moves nothing.
    keysWait?: boolean;
  },
) {
  const t = useT();
  // Until the core says who signed in, no item is drawn: the journal would come in later and push
  // the items after it aside.
  const nav = props.platform === undefined ? [] : NAV.filter((v) => !PLATFORM_VIEWS.includes(v) || props.platform);
  const narrow = useNarrow();
  // One pill slides under the active item instead of each item lighting up on its own.
  const navEl = useRef<HTMLElement>(null);
  const [pill, setPill] = useState<{ x: number; w: number; animate: boolean } | null>(null);
  useLayoutEffect(() => {
    const el = navEl.current?.querySelector<HTMLElement>('[aria-current="page"]');
    if (!el) return;
    // The first placement and resizes jump; only a change of view slides.
    const place = (animate: boolean) => setPill({ x: el.offsetLeft, w: el.offsetWidth, animate });
    place(pill !== null);
    // The observer reports once on subscribe; skipping it keeps that slide alive.
    let subscribed = false;
    const ro = new ResizeObserver(() => (subscribed ? place(false) : (subscribed = true)));
    ro.observe(el);
    return () => ro.disconnect();
  }, [props.view, props.signedIn, props.platform, t]);

  return (
    <>
      <header className="flex items-center gap-2 border-b px-3 py-2.5 sm:gap-4 sm:px-5 sm:py-3">
        <Logo />
        {props.signedIn && <OrgSwitcher />}
        {/* On a narrow screen the header names the section; the sections are in the avatar menu. */}
        {props.signedIn && <span className="min-w-0 truncate text-body font-semibold min-[70rem]:hidden">{navLabel(t, props.view)}</span>}
        {props.signedIn && (
          <nav ref={navEl} className="relative hidden min-w-0 gap-0.5 min-[70rem]:ml-2 min-[70rem]:flex">
            {pill && (
              <span
                aria-hidden
                className={cn(
                  "absolute inset-y-0 left-0 rounded-md bg-surface shadow-[inset_0_0_0_1px_var(--border)]",
                  pill.animate && "transition-[transform,width] duration-300 ease-[cubic-bezier(0.3,0.7,0.2,1)]",
                )}
                style={{ transform: `translateX(${pill.x}px)`, width: pill.w }}
              />
            )}
            {nav.map((n) => (
              <button
                key={n}
                onClick={() => props.onView(n)}
                aria-current={props.view === n ? "page" : undefined}
                className={cn(
                  "relative shrink-0 whitespace-nowrap rounded-md px-2.5 py-1.5 text-item font-medium text-muted-foreground transition-colors duration-300 hover:text-foreground sm:px-3",
                  props.view === n && "text-foreground",
                )}
              >
                {navLabel(t, n)}
                {n === "integrations" && props.keysWait && <span role="img" aria-label={t.keys.attention} title={t.keys.attention} className="absolute right-0.5 top-1 size-1.5 rounded-full bg-destructive" />}
              </button>
            ))}
          </nav>
        )}
        {props.signedIn && (
          <button
            onClick={props.onPalette}
            className="ml-auto hidden shrink-0 items-center gap-2 rounded-md border px-3 py-1.5 text-ui text-faint hover:border-border-strong sm:flex sm:max-[70rem]:min-w-56 xl:min-w-56"
            aria-label={t.nav.search}
          >
            <Search size={14} aria-hidden className="min-[70rem]:max-xl:block hidden" />
            <span className="min-[70rem]:max-xl:hidden">{t.nav.search}</span>
            <kbd className="ml-auto rounded border border-border-strong px-1.5 font-mono text-small text-muted-foreground">
              {isMac ? "⌘K" : "Ctrl\u00a0K"}
            </kbd>
          </button>
        )}
        {props.signedIn ? (
          <div className="ml-auto sm:ml-0">
            <UserMenu
              {...props}
              extra={
                narrow
                  ? nav.map((n) => ({ key: `nav-${n}`, label: navLabel(t, n), hint: n === "integrations" && props.keysWait ? <span role="img" aria-label={t.keys.attention} className="block size-1.5 rounded-full bg-destructive" /> : undefined, checked: props.view === n, onSelect: () => props.onView(n) }))
                  : undefined
              }
            />
          </div>
        ) : (
          <span className="ml-auto" />
        )}
        <button
          onClick={() => props.onDark(!props.dark)}
          aria-label={t.nav.toggleTheme}
          className="shrink-0 rounded-md border p-1.5 text-muted-foreground hover:text-foreground"
        >
          {props.dark ? <Sun size={15} /> : <Moon size={15} />}
        </button>
      </header>
      {props.signedIn && <OrgBanner />}
      {props.signedIn && props.poolUnsafe && (
        <div role="status" className="flex items-start gap-2 border-b bg-warning/10 px-3 py-2 text-ui text-foreground sm:px-5">
          <TriangleAlert size={15} className="mt-0.5 shrink-0 text-warning" aria-hidden />
          <p className="min-w-0 [overflow-wrap:anywhere]">{t.nav.poolUnsafe}</p>
        </div>
      )}
      {props.signedIn && props.modelMissing && (
        <div role="status" className="flex items-start gap-2 border-b bg-warning/10 px-3 py-2 text-ui text-foreground sm:px-5">
          <TriangleAlert size={15} className="mt-0.5 shrink-0 text-warning" aria-hidden />
          <p className="min-w-0 [overflow-wrap:anywhere]">
            {t.nav.modelOff}{" "}
            {props.modelMissing.map((m, i) => (
              <span key={m}>
                {i > 0 && ", "}
                <code className="rounded bg-surface px-1 font-mono text-small">{m}</code>
              </span>
            ))}
          </p>
        </div>
      )}
    </>
  );
}

// OrgBanner says that the organization is read only or stopped, and why: nothing new starts, and the
// person should not wonder why.
function OrgBanner() {
  const t = useT();
  const org = useOrganization();
  if (!org || org.effective_state === "active") return null;
  const b = t.entitlements.orgBanner;
  return (
    <div role="status" className="flex items-start gap-2 border-b bg-warning/10 px-3 py-2 text-ui text-foreground sm:px-5">
      <TriangleAlert size={15} className="mt-0.5 shrink-0 text-warning" aria-hidden />
      <p className="min-w-0 [overflow-wrap:anywhere]">
        {b[org.effective_state]}
        {org.reason && <span className="text-muted-foreground"> {b.reason(org.reason)}</span>}
      </p>
    </div>
  );
}

// OrgSwitcher names the organization of the tab and leads to the others of the person (spec 022): an
// organization opens at its own address, so two tabs keep two organizations apart.
function OrgSwitcher() {
  const t = useT();
  const { orgs, current } = useOrgs();
  if (orgs.length < 2 || !current) return null;
  return (
    <div className="shrink-0">
      <DropdownMenu
        label={current.name}
        align="start"
        header={<span className="px-2 text-small text-faint">{t.orgs.switcher}</span>}
        items={orgs.map((o) => ({
          key: o.id,
          label: o.name,
          hint: o.role === "admin" ? t.orgs.members.roles.admin : undefined,
          checked: o.id === current.id,
          onSelect: () => {
            if (o.id !== current.id) location.assign(orgHref(o.slug));
          },
        }))}
      />
    </div>
  );
}
