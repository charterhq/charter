import { LazyMotion, MotionConfig } from "motion/react";
import { lazy, Suspense, useCallback, useEffect, useState } from "react";
import { Button } from "./components/arc/button/button";
import { Input } from "./components/arc/input/input";
import { ToastStack, ToastStackProvider, useToastStack } from "./components/arc/toast-stack/toast-stack";
import type { Action } from "./components/CommandPalette";
import { TopBar, type View } from "./components/TopBar";
import { Boat } from "./components/Mascot";
import { Pending } from "./components/Pending";
import { Hello, greeted } from "./components/Hello";
import { Plus } from "lucide-react";
import { useT } from "./i18n";
import { ApiError, authConfig, login, status, tokenLogin, type AuthConfig } from "./lib/api";
import { boot, draft, followAddress, newAgent, useDraft } from "./lib/store";
import { replaceParams, useSearch } from "./lib/url";

const VIEWS: View[] = ["builder", "agents", "journal", "analytics", "settings", "accounts"];

// The builder (the chat runtime and the canvas) and the palette load after the first screen.
// The builder's code starts loading with the app, alongside the draft, so it is ready when the draft is.
// It is drawn without Suspense: React holds a revealed boundary back for 300 ms, a pause on every reload.
type BuilderView = typeof import("./components/Builder").default;
let Builder: BuilderView | undefined;
const builderCode = import("./components/Builder").then((m) => (Builder = m.default));
const CommandPalette = lazy(() => import("./components/CommandPalette"));
// The journal's code loads in the background once the person is known to see it, and is drawn without
// Suspense for the same reason as the builder.
type JournalView = typeof import("./components/journal/Journal").default;
let Journal: JournalView | undefined;
let journalCode: Promise<unknown> | undefined;
const loadJournal = () => (journalCode ??= import("./components/journal/Journal").then((m) => (Journal = m.default)));
// The accounts are the platform's too, loaded the same way.
type AccountsView = typeof import("./components/Accounts").default;
let Accounts: AccountsView | undefined;
let accountsCode: Promise<unknown> | undefined;
const loadAccounts = () => (accountsCode ??= import("./components/Accounts").then((m) => (Accounts = m.default)));
// The section "Agents" is every account's (its own agents), loaded the same way.
type AgentsView = typeof import("./components/agents/Agents").default;
let Agents: AgentsView | undefined;
let agentsCode: Promise<unknown> | undefined;
const loadAgents = () => (agentsCode ??= import("./components/agents/Agents").then((m) => (Agents = m.default)));

const loadMotion = () => import("./lib/motion-features").then((r) => r.default);

const THEME_KEY = "charter.theme";
const MOTION_KEY = "charter.reduce-motion";

function readMotion(): boolean {
  try {
    return localStorage.getItem(MOTION_KEY) === "1";
  } catch {
    return false;
  }
}

function readTheme(): boolean {
  try {
    return localStorage.getItem(THEME_KEY) !== "light";
  } catch {
    return true;
  }
}

export default function App() {
  const t = useT();
  // the section is in the address: a reload or a shared link opens the same one
  const search = useSearch();
  const asked = search.get("view") as View | null;
  const view: View = asked && VIEWS.includes(asked) ? asked : "builder";
  const setView = useCallback((v: View) => {
    if (v === view) return;
    // the state of the journal belongs to the journal: it goes with it
    const next = new URLSearchParams();
    if (v !== "builder") next.set("view", v);
    replaceParams((k) => k !== "draft" && k !== "kit", next, true);
  }, [view]);
  const [palette, setPalette] = useState(false);
  const [dark, setDark] = useState(readTheme);
  const [reduceMotion, setReduceMotion] = useState(readMotion);
  const d = useDraft();

  // The greeting starts as soon as the core knows the person; "" once it has played.
  const [hello, setHello] = useState<string>();
  if (d.me && hello === undefined) setHello(greeted(d.me) ? "" : d.me);
  const helloDone = useCallback(() => setHello(""), []);

  useEffect(() => {
    void boot();
  }, []);
  // a draft named in the address later (a wait or an object opened from another section) opens
  const askedDraft = search.get("draft");
  useEffect(() => followAddress(askedDraft), [askedDraft]);
  // Coming to the builder for another draft (a wait or an object opened from Agents) is an entry into
  // the section: one loading screen until that draft is read, not the last draft for a moment.
  const [lastView, setLastView] = useState(view);
  const [arrived, setArrived] = useState(false);
  if (lastView !== view) {
    setLastView(view);
    setArrived(view === "builder");
  }
  const otherDraft = !!askedDraft && askedDraft !== d.id && d.status === "ready";
  if (arrived && !otherDraft) setArrived(false);
  const waitDraft = view === "builder" && arrived && otherDraft;

  // The platform sees what the installation is missing (a strip under the bar); others get 403 and see
  // nothing. It is asked at the start, beside the person, and the first screen of every section
  // waits for it (1.5 s at most), so the strip comes with the screen instead of pushing it down later.
  const [modelMissing, setModelMissing] = useState<string[]>();
  const [modelKnown, setModelKnown] = useState(false);
  useEffect(() => {
    let live = true;
    const known = () => live && setModelKnown(true);
    status()
      .then((s) => live && setModelMissing(s.drivers.model.configured ? undefined : s.drivers.model.missing))
      .catch(() => live && setModelMissing(undefined))
      .finally(known);
    const id = window.setTimeout(known, 1500);
    return () => {
      live = false;
      window.clearTimeout(id);
    };
  }, [d.me]);
  const waitModel = d.status !== "login" && !modelKnown;

  // The first screen waits for the draft and the messages of its open conversation, so the builder
  // appears whole instead of panel by panel. Later loads (another draft) draw as they come.
  const room = d.rooms.find((r) => r.id === d.room);
  const [settled, setSettled] = useState(false);
  const [, builderLoaded] = useState(!!Builder);
  useEffect(() => void builderCode.then(() => builderLoaded(true)), []);
  const [, journalLoaded] = useState(!!Journal);
  const [, accountsLoaded] = useState(!!Accounts);
  const [, agentsLoaded] = useState(!!Agents);
  // the journal is every account's: the runs of its agents; the accounts are the platform's
  useEffect(() => {
    if (d.me) void loadJournal().then(() => journalLoaded(true));
    if (d.me) void loadAgents().then(() => agentsLoaded(true));
  }, [d.me]);
  useEffect(() => {
    if (d.platform) void loadAccounts().then(() => accountsLoaded(true));
  }, [d.platform]);
  if (!settled && d.status !== "loading" && !waitModel && (d.status !== "ready" || ((room?.loaded || !d.rooms.length) && Builder))) setSettled(true);
  // Messages that never come (an error is a notice) do not keep the person on the loading screen.
  useEffect(() => {
    if (d.status !== "ready" || settled) return;
    const id = window.setTimeout(() => setSettled(true), 4000);
    return () => window.clearTimeout(id);
  }, [d.status, settled]);
  // What is on the first screen does not fade in: entrance animations are for what arrives later.
  useEffect(() => {
    if (!settled) return;
    const id = window.setTimeout(() => document.documentElement.classList.remove("booting"), 1000);
    return () => window.clearTimeout(id);
  }, [settled]);

  useEffect(() => {
    const root = document.documentElement;
    root.classList.add("theme-switching");
    root.classList.toggle("dark", dark);
    // Transitions come back after the new colors are painted.
    const frame = requestAnimationFrame(() => requestAnimationFrame(() => root.classList.remove("theme-switching")));
    try {
      localStorage.setItem(THEME_KEY, dark ? "dark" : "light");
    } catch {
      // the theme still works for this visit
    }
    return () => cancelAnimationFrame(frame);
  }, [dark]);

  // "Reduce motion" in the profile settings: the same rules as prefers-reduced-motion.
  useEffect(() => {
    document.documentElement.classList.toggle("reduce-motion", reduceMotion);
    try {
      localStorage.setItem(MOTION_KEY, reduceMotion ? "1" : "0");
    } catch {
      // the setting still works for this visit
    }
  }, [reduceMotion]);

  // The platform sees what the installation is missing; others get 403 and see nothing.

  // ⌘K opens the palette from anywhere, before its code is loaded too.
  const [paletteUsed, setPaletteUsed] = useState(false);
  useEffect(() => {
    if (palette) setPaletteUsed(true);
  }, [palette]);
  useEffect(() => {
    if (d.status !== "ready" && d.status !== "empty") return;
    const onKey = (e: KeyboardEvent) => {
      if (e.key.toLowerCase() === "k" && (e.metaKey || e.ctrlKey)) {
        e.preventDefault();
        setPalette((o) => !o);
      }
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [d.status]);

  const actions: Action[] = [
    { id: "builder", label: t.palette.builder, hint: t.palette.builderHint, run: () => setView("builder") },
    {
      id: "new",
      label: t.palette.newDraft,
      run: () => {
        setView("builder");
        void newAgent();
      },
    },
    { id: "agents", label: t.palette.agents, run: () => setView("agents") },
    { id: "journal", label: t.palette.journal, run: () => setView("journal") },
    { id: "analytics", label: t.palette.analytics, run: () => setView("analytics") },
    { id: "settings", label: t.palette.settings, run: () => setView("settings") },
    ...(d.platform ? [{ id: "accounts", label: t.palette.accounts, run: () => setView("accounts") }] : []),
    { id: "theme", label: dark ? t.palette.light : t.palette.dark, run: () => setDark(!dark) },
  ];

  return (
    // "Reduce motion" in the profile settings reaches the Arc components through MotionConfig.
    <MotionConfig reducedMotion={reduceMotion ? "always" : "user"}>
      <LazyMotion features={loadMotion}>
      <ToastStackProvider>
      <div className="flex h-full flex-col">
        <TopBar
          view={view}
          onView={setView}
          signedIn={d.status !== "login"}
          onPalette={() => setPalette(true)}
          dark={dark}
          onDark={setDark}
          reduceMotion={reduceMotion}
          onReduceMotion={setReduceMotion}
          modelMissing={d.status !== "login" ? modelMissing : undefined}
          platform={d.platform}
        />
        {view === "builder" && d.status === "empty" ? (
          <FirstAgent />
        ) : view === "builder" && d.status !== "ready" ? (
          <Gate draft />
        ) : (view === "builder" && !settled) || waitDraft ? (
          <Loading draft />
        ) : view === "builder" ? (
          Builder ? <Builder /> : <Loading draft />
        ) : waitModel ? (
          <Loading />
        ) : d.status === "login" || (d.status === "error" && !d.me) ? (
          // the other sections need the person too: the login or a core that did not answer, as in the builder
          <Gate />
        ) : view === "agents" ? (
          Agents ? <Agents /> : <Loading />
        ) : view === "journal" ? (
          Journal ? <Journal /> : <Loading />
        ) : view === "accounts" && d.platform ? (
          Accounts ? <Accounts /> : <Loading />
        ) : view !== "accounts" ? (
          <main className="grid flex-1 place-items-center p-4 text-center text-[15px] text-faint">
            {t.placeholder[view]}
          </main>
        ) : null}
      </div>
      {paletteUsed && (
        <Suspense>
          <CommandPalette open={palette} onOpenChange={setPalette} actions={actions} />
        </Suspense>
      )}
      <Notices />
      {hello && <Hello person={hello} onDone={helloDone} />}
      </ToastStackProvider>
      </LazyMotion>
    </MotionConfig>
  );
}

// A notice of the store (a conflict, a failed answer) becomes a toast and leaves the store at once.
function Notices() {
  const t = useT();
  const notice = useDraft().notice;
  const { toast } = useToastStack();
  useEffect(() => {
    if (!notice) return;
    toast({ type: "warning", title: notice });
    draft.set({ notice: undefined });
  }, [notice, toast]);
  return <ToastStack position="bottom-center" label={t.app.notices} strings={{ dismiss: t.app.dismiss, types: t.app.toastTypes }} />;
}

// Loading is the place of a screen not ready yet; the builder says it loads the draft.
function Loading({ draft }: { draft?: boolean }) {
  const t = useT();
  return <Pending label={draft ? t.app.loadingDraft : t.app.loading} />;
}

// FirstAgent is the builder of a person without drafts: no chat and no canvas yet, one way forward.
function FirstAgent() {
  const t = useT();
  const [busy, setBusy] = useState(false);
  return (
    <main className="grid flex-1 place-items-center p-4">
      <div className="flex max-w-md flex-col items-center text-center">
        <Boat size={64} bob />
        <h1 className="mt-6 text-2xl font-semibold tracking-tight">{t.first.title}</h1>
        <p className="mt-2 text-[15px] text-muted-foreground">{t.first.text}</p>
        <Button
          size="lg"
          className="mt-6"
          disabled={busy}
          onClick={() => {
            setBusy(true);
            void newAgent().finally(() => setBusy(false));
          }}
        >
          <Plus size={18} />
          {t.first.create}
        </Button>
      </div>
    </main>
  );
}

// Gate is the screen before the draft: loading, the login, or a core that did not answer.
function Gate({ draft }: { draft?: boolean }) {
  const t = useT();
  const d = useDraft();
  if (d.status === "loading") return <Loading draft={draft} />;
  if (d.status === "login") return <Login error={d.error} />;
  return (
    <main className="grid flex-1 place-items-center p-4">
      <form
        className="w-full max-w-sm rounded-xl border bg-card p-5 shadow-panel"
        onSubmit={(e) => {
          e.preventDefault();
          void boot();
        }}
      >
        <Boat size={36} />
        <h1 className="mt-3 text-lg font-semibold">{t.app.coreDown}</h1>
        <p className="mt-1 text-[14px] text-faint [overflow-wrap:anywhere]">{d.error}</p>
        <Button type="submit" className="mt-4 w-full">
          {t.app.retry}
        </Button>
      </form>
    </main>
  );
}

// Login offers the provider when the core has one, and the platform's token while it has none (or as
// a way in for the platform when the provider is down). The token goes to the core once and is not kept.
function Login({ error }: { error?: string }) {
  const t = useT();
  const [cfg, setCfg] = useState<AuthConfig>();
  const [token, setToken] = useState("");
  const [tokenOpen, setTokenOpen] = useState(false);
  const [failed, setFailed] = useState<string>();
  useEffect(() => {
    authConfig()
      .then(setCfg)
      .catch(() => setCfg({ oidc: false, token: false }));
  }, []);
  const showToken = cfg && cfg.token && (!cfg.oidc || tokenOpen);
  return (
    <main className="grid flex-1 place-items-center p-4">
      <div className="w-full max-w-sm rounded-xl border bg-card p-5 shadow-panel">
        <Boat size={36} />
        <h1 className="mt-3 text-lg font-semibold">{t.login.title}</h1>
        {cfg && !cfg.oidc && !cfg.token && <p className="mt-1 text-[14px] text-faint">{t.login.off}</p>}
        {cfg?.missing && cfg.missing.length > 0 && (
          <p className="mt-2 text-[14px] text-faint">
            {t.login.missing}{" "}
            {cfg.missing.map((m, i) => (
              <span key={m}>
                {i > 0 && ", "}
                <code className="rounded bg-surface px-1 font-mono text-[13px] text-foreground">{m}</code>
              </span>
            ))}
          </p>
        )}
        {error && <p className="mt-2 text-[13px] text-destructive">{error}</p>}
        {cfg?.oidc && (
          <>
            <p className="mt-1 text-[14px] text-faint">{t.login.sso}</p>
            <Button autoFocus onClick={login} className="mt-4 w-full">
              {t.login.signIn}
            </Button>
          </>
        )}
        {cfg?.oidc && cfg.token && !tokenOpen && (
          <Button variant="ghost" size="sm" onClick={() => setTokenOpen(true)} className="mt-2 w-full">
            {t.login.withToken}
          </Button>
        )}
        {showToken && (
          <form
            className="mt-4"
            onSubmit={(e) => {
              e.preventDefault();
              setFailed(undefined);
              tokenLogin(token.trim())
                .then(() => {
                  setToken("");
                  return boot();
                })
                .catch((err) => setFailed(err instanceof ApiError && err.status === 403 ? t.login.notPlatform : t.login.badToken));
            }}
          >
            <Input
              autoFocus
              type="password"
              value={token}
              onChange={(e) => {
                setToken(e.target.value);
                setFailed(undefined);
              }}
              label={t.login.tokenLabel}
              description={t.login.tokenHint}
              error={failed}
              placeholder={t.login.tokenPlaceholder}
              autoComplete="off"
            />
            <Button type="submit" variant="secondary" disabled={!token.trim()} className="mt-3 w-full">
              {t.login.tokenSubmit}
            </Button>
          </form>
        )}
      </div>
    </main>
  );
}
