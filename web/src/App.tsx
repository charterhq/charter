import { LazyMotion, MotionConfig } from "motion/react";
import { lazy, Suspense, useCallback, useEffect, useState } from "react";
import { Button } from "./components/arc/button/button";
import { Input } from "./components/arc/input/input";
import { ToastStack, ToastStackProvider, useToastStack } from "./components/arc/toast-stack/toast-stack";
import type { PaletteRow } from "./components/palette/Row";
import { TopBar, type View } from "./components/TopBar";
import { Boat } from "./components/Mascot";
import { Pending } from "./components/Pending";
import { Hello, greeted } from "./components/Hello";
import { Activity, BarChart3, BookOpen, Boxes, Bug, Gauge, GraduationCap, Info, Languages, LogOut, Moon, Plug, Plus, Settings, Sun, UserRound, Users, MessagesSquare, Wand2 } from "lucide-react";
import { LANGS, setLang, useLang, useT, type Lang } from "./i18n";
import { LINKS, openAbout, openLink } from "./lib/about";
import { openProfile } from "./lib/profile-dialog";
import { openDraft } from "./lib/nav";
import { NoOrganization } from "./components/NoOrganization";
import { ApiError, authConfig, login, logout, poolUnsafe, status, tokenLogin, type AuthConfig } from "./lib/api";
import { boot, draft, followAddress, newAgent, newAgentSaying, useDraft } from "./lib/store";
import { useAgentDialog } from "./lib/agent-dialog";
import { loadKeys, needsLook, useKeys } from "./lib/keys";
import { replaceParams, useSearch } from "./lib/url";

const VIEWS: View[] = ["builder", "agents", "integrations", "journal", "analytics", "learn", "settings", "accounts"];

// The chat with agents and the palette load after the first screen.
// The chat's code starts loading with the app, alongside the draft, so it is ready when the draft is.
// It is drawn without Suspense: React holds a revealed boundary back for 300 ms, a pause on every reload.
type ChatView = typeof import("./components/workspace/Workspace").default;
let Chat: ChatView | undefined;
const chatCode = import("./components/workspace/Workspace").then((m) => (Chat = m.default));
// The palette's code is asked as soon as the person is known, so the first ⌘K draws it at once (SC-002).
// Drawn without Suspense, as the chat: a lazy component suspends once even when its code is in.
type PaletteView = typeof import("./components/palette/Palette").default;
let Palette: PaletteView | undefined;
let paletteCode: Promise<unknown> | undefined;
const loadPalette = () => (paletteCode ??= import("./components/palette/Palette").then((m) => (Palette = m.default)));
// the dialogs of an agent asked from anywhere (the menu of a card, the palette), loaded when first asked
const AgentDialogHost = lazy(() => import("./components/agents/AgentDialogHost"));
// The journal's code loads in the background once the person is known to see it, and is drawn without
// Suspense for the same reason as the chat.
type JournalView = typeof import("./components/journal/Journal").default;
let Journal: JournalView | undefined;
let journalCode: Promise<unknown> | undefined;
type LearnView = typeof import("./components/learn/Learn").default;
let Learn: LearnView | undefined;
let learnCode: Promise<unknown> | undefined;
const loadLearn = () => (learnCode ??= import("./components/learn/Learn").then((m) => (Learn = m.default)));
const loadJournal = () => (journalCode ??= import("./components/journal/Journal").then((m) => (Journal = m.default)));
// The accounts are the platform's too, loaded the same way.
type AccountsView = typeof import("./components/Installation").default;
let Accounts: AccountsView | undefined;
let accountsCode: Promise<unknown> | undefined;
const loadAccounts = () => (accountsCode ??= import("./components/Installation").then((m) => (Accounts = m.default)));
// The entitlements of the organization, in the settings, are the platform's too.
type EntitlementsView = typeof import("./components/Settings").default;
let EntitlementsScreen: EntitlementsView | undefined;
let entitlementsCode: Promise<unknown> | undefined;
const loadEntitlementsScreen = () =>
  (entitlementsCode ??= import("./components/Settings").then((m) => (EntitlementsScreen = m.default)));
// The section "Agents" is every account's (its own agents), loaded the same way.
type AgentsView = typeof import("./components/agents/Agents").default;
let Agents: AgentsView | undefined;
let agentsCode: Promise<unknown> | undefined;
const loadAgents = () => (agentsCode ??= import("./components/agents/Agents").then((m) => (Agents = m.default)));

// The integrations are every account's too: its keys, and the mark of one that does not work.
type IntegrationsView = typeof import("./components/IntegrationsScreen").default;
let Integrations: IntegrationsView | undefined;
let integrationsCode: Promise<unknown> | undefined;
const loadIntegrations = () => (integrationsCode ??= import("./components/IntegrationsScreen").then((m) => (Integrations = m.default)));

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
    replaceParams((k) => k !== "draft" && k !== "thread" && k !== "kit", next, true);
  }, [view]);
  const [palette, setPalette] = useState(false);
  const [dark, setDark] = useState(readTheme);
  const [reduceMotion, setReduceMotion] = useState(readMotion);
  const d = useDraft();
  const agentDialog = useAgentDialog();

  // The greeting starts as soon as the core knows the person; "" once it has played.
  const [hello, setHello] = useState<string>();
  if (d.me && hello === undefined) setHello(greeted(d.me) ? "" : d.me);
  const helloDone = useCallback(() => setHello(""), []);

  useEffect(() => {
    void boot();
  }, []);
  // a draft named in the address later (a wait or an object opened from another section) opens
  const askedDraft = search.get("draft");
  const askedThread = search.get("thread");
  const askedTalk = view === "builder" ? search.get("agent") : null;
  useEffect(() => followAddress(askedDraft, askedThread, askedTalk), [askedDraft, askedThread, askedTalk]);
  // Coming to the chat for another draft (a wait or an object opened from Agents) is an entry into
  // the section: one loading screen until that draft is read, not the last draft for a moment.
  const [lastView, setLastView] = useState(view);
  const [arrived, setArrived] = useState(false);
  if (lastView !== view) {
    setLastView(view);
    setArrived(view === "builder");
  }
  const otherDraft = d.status === "ready" && (askedDraft ? askedDraft !== "new" && askedDraft !== d.id : !!askedThread && askedThread !== d.room);
  if (arrived && !otherDraft) setArrived(false);
  const waitDraft = view === "builder" && arrived && otherDraft;

  // The platform sees what the installation is missing (a strip under the bar); others get 403 and see
  // nothing. It is asked at the start, beside the person, and the first screen of every section
  // waits for it (1.5 s at most), so the strip comes with the screen instead of pushing it down later.
  const [modelMissing, setModelMissing] = useState<string[]>();
  const [unsafe, setUnsafe] = useState(false);
  const [modelKnown, setModelKnown] = useState(false);
  useEffect(() => {
    let live = true;
    const known = () => live && setModelKnown(true);
    status()
      .then((s) => {
        if (!live) return;
        setModelMissing(s.drivers.model.configured ? undefined : s.drivers.model.missing);
        setUnsafe(poolUnsafe(s.tenancy));
      })
      .catch(() => live && setModelMissing(undefined))
      .finally(known);
    const id = window.setTimeout(known, 1500);
    return () => {
      live = false;
      window.clearTimeout(id);
    };
  }, [d.me]);
  const waitModel = d.status !== "login" && !modelKnown;

  // The first screen waits for the draft and the messages of its open conversation, so the chat
  // appears whole instead of panel by panel. Later loads (another draft) draw as they come.
  const room = d.rooms.find((r) => r.id === d.room);
  const [settled, setSettled] = useState(false);
  const [, chatLoaded] = useState(!!Chat);
  useEffect(() => void chatCode.then(() => chatLoaded(true)), []);
  const [, journalLoaded] = useState(!!Journal);
  const [, learnLoaded] = useState(!!Learn);
  const [, accountsLoaded] = useState(!!Accounts);
  const [, entitlementsLoaded] = useState(!!EntitlementsScreen);
  const [, agentsLoaded] = useState(!!Agents);
  const [, integrationsLoaded] = useState(!!Integrations);
  const keys = useKeys();
  // the journal is every account's: the runs of its agents; the accounts are the platform's
  useEffect(() => {
    if (d.me) void loadJournal().then(() => journalLoaded(true));
    if (d.me) void loadLearn().then(() => learnLoaded(true));
    if (d.me) void loadAgents().then(() => agentsLoaded(true));
    if (d.me) void loadIntegrations().then(() => integrationsLoaded(true));
    // a session of a token has no keys
    if (d.me) void loadKeys().catch(() => undefined);
  }, [d.me]);
  useEffect(() => {
    if (d.platform) void loadAccounts().then(() => accountsLoaded(true));
  }, [d.platform]);
  useEffect(() => {
    if (d.admin) void loadEntitlementsScreen().then(() => entitlementsLoaded(true));
  }, [d.admin]);
  if (!settled && d.status !== "loading" && !waitModel && ((d.status !== "ready" && d.status !== "empty") || ((room?.loaded || !d.room) && Chat))) setSettled(true);
  // Messages that never come (an error is a notice) do not keep the person on the loading screen.
  useEffect(() => {
    if ((d.status !== "ready" && d.status !== "empty") || settled) return;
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
  const [, setPaletteIn] = useState(false);
  useEffect(() => {
    if (d.me) void loadPalette().then(() => setPaletteIn(true));
  }, [d.me]);
  useEffect(() => {
    if (d.status !== "ready" && d.status !== "empty") return;
    const onKey = (e: KeyboardEvent) => {
      // the key, not the letter: ⌘K works in any keyboard layout
      if (e.code !== "KeyK" || !(e.metaKey || e.ctrlKey)) return;
      // over another dialog (a reason to stop an agent, a confirmation) the palette does not open
      if (!palette && document.querySelector('[role="dialog"][data-state="open"]')) return;
      e.preventDefault();
      setPalette((o) => !o);
    };
    window.addEventListener("keydown", onKey);
    return () => window.removeEventListener("keydown", onKey);
  }, [d.status, palette]);

  const tile = (icon: React.ReactNode) => (
    <span className="grid size-5 shrink-0 place-items-center rounded-[5px] bg-card text-muted-foreground shadow-[0_0_0_0.5px_var(--border)] [&_svg]:size-3">{icon}</span>
  );
  const lang = useLang();
  const goTo = t.palette.groups.goTo;
  const cmd = t.palette.groups.commands;
  const commands: PaletteRow[] = [
    { id: "go:builder", group: goTo, title: t.palette.builder, subtitle: t.palette.builderHint, icon: tile(<MessagesSquare />), run: () => setView("builder") },
    { id: "go:agents", group: goTo, title: t.palette.agents, icon: tile(<Boxes />), run: () => setView("agents") },
    { id: "go:integrations", group: goTo, title: t.nav.integrations, keywords: ["key", "ключ", "token", "токен"], icon: tile(<Plug />), run: () => setView("integrations") },
    { id: "go:journal", group: goTo, title: t.palette.journal, icon: tile(<Activity />), run: () => setView("journal") },
    { id: "go:analytics", group: goTo, title: t.palette.analytics, icon: tile(<BarChart3 />), run: () => setView("analytics") },
    { id: "go:learn", group: goTo, title: t.palette.learn, icon: tile(<GraduationCap />), run: () => setView("learn") },
    { id: "go:settings", group: goTo, title: t.palette.settings, icon: tile(<Settings />), run: () => setView("settings") },
    ...(d.platform ? [{ id: "go:accounts", group: goTo, title: t.palette.accounts, icon: tile(<Users />), run: () => setView("accounts") }] : []),
    {
      id: "cmd:new",
      group: cmd,
      title: t.palette.newDraft,
      icon: tile(<Plus />),
      run: () => {
        setView("builder");
        newAgent();
      },
    },
    { id: "cmd:theme", group: cmd, title: dark ? t.palette.light : t.palette.dark, keywords: ["theme", "тема", "dark", "light", "темная", "светлая"], icon: tile(dark ? <Sun /> : <Moon />), stay: true, run: () => setDark(!dark) },
    ...(Object.keys(LANGS) as Lang[])
      .filter((l) => l !== lang)
      .map((l) => ({ id: `cmd:lang:${l}`, group: cmd, title: t.palette.language(LANGS[l].name), keywords: ["language", "язык", l], icon: tile(<Languages />), stay: true, run: () => setLang(l) })),
    {
      id: "cmd:motion",
      group: cmd,
      title: reduceMotion ? t.palette.motionOff : t.palette.motionOn,
      keywords: ["motion", "движение", "animation", "анимация"],
      icon: tile(<Gauge />),
      stay: true,
      run: () => setReduceMotion(!reduceMotion),
    },
    { id: "cmd:profile", group: cmd, title: t.palette.profile, keywords: ["profile", "профиль", "settings", "настройки"], icon: tile(<UserRound />), run: openProfile },
    { id: "help:docs", group: cmd, title: t.about.docs, keywords: ["docs", "help", "документация", "помощь", "справка"], icon: tile(<BookOpen />), searchOnly: true, run: () => openLink(LINKS.docs) },
    { id: "help:community", group: cmd, title: t.about.community, keywords: ["discord", "дискорд", "help", "помощь", "community"], icon: tile(<MessagesSquare />), searchOnly: true, run: () => openLink(LINKS.community) },
    { id: "help:issue", group: cmd, title: t.about.report, keywords: ["bug", "issue", "баг", "github", "help", "помощь"], icon: tile(<Bug />), searchOnly: true, run: () => openLink(LINKS.issues) },
    { id: "help:about", group: cmd, title: t.about.title, keywords: ["about", "version", "версия", "help", "помощь"], icon: tile(<Info />), searchOnly: true, run: openAbout },
    { id: "cmd:signout", group: cmd, title: t.palette.signOut, keywords: ["logout", "sign out", "выход", "выйти"], icon: tile(<LogOut />), run: () => void logout() },
    // the person's drafts, to open one (only on a search: the empty palette has the recent ones)
    ...d.drafts.map((o) => ({ id: `draft:${o.id}`, group: goTo, title: o.title || t.store.newAgent, subtitle: t.palette.draft, icon: tile(<Wand2 />), searchOnly: true, run: () => openDraft(o.id) })),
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
          poolUnsafe={d.status !== "login" && unsafe}
          platform={d.platform}
          keysWait={keys?.items.some(needsLook)}
        />
        {d.noOrg && d.status !== "login" ? (
          <NoOrganization />
        ) : view === "builder" && d.status !== "ready" && d.status !== "empty" ? (
          <Gate draft />
        ) : (view === "builder" && !settled) || waitDraft ? (
          <Loading draft />
        ) : view === "builder" ? (
          Chat ? <Chat /> : <Loading draft />
        ) : waitModel ? (
          <Loading />
        ) : d.status === "login" || (d.status === "error" && !d.me) ? (
          // the other sections need the person too: the login or a core that did not answer, as in the chat
          <Gate />
        ) : view === "agents" ? (
          Agents ? <Agents /> : <Loading />
        ) : view === "integrations" ? (
          Integrations ? <Integrations /> : <Loading />
        ) : view === "journal" ? (
          Journal ? <Journal /> : <Loading />
        ) : view === "learn" ? (
          Learn ? <Learn /> : <Loading />
        ) : view === "accounts" && d.platform ? (
          Accounts ? <Accounts /> : <Loading />
        ) : view === "settings" && d.admin ? (
          EntitlementsScreen ? <EntitlementsScreen /> : <Loading />
        ) : view !== "accounts" ? (
          <main className="grid flex-1 place-items-center p-4 text-center text-body text-faint">
            {t.placeholder[view]}
          </main>
        ) : null}
      </div>
      {(paletteUsed || palette) && Palette && <Palette
          open={palette}
          onOpenChange={setPalette}
          commands={commands}
          platform={!!d.platform}
          onDescribe={(text) => {
            setView("builder");
            void newAgentSaying(text);
          }}
        />}
      {agentDialog && (
        <Suspense>
          <AgentDialogHost />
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

// Loading is the place of a screen not ready yet; the chat says it loads the threads.
function Loading({ draft }: { draft?: boolean }) {
  const t = useT();
  return <Pending label={draft ? t.app.loadingDraft : t.app.loading} />;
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
        <h1 className="mt-3 text-heading font-semibold">{t.app.coreDown}</h1>
        <p className="mt-1 text-item text-faint [overflow-wrap:anywhere]">{d.error}</p>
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
        <h1 className="mt-3 text-heading font-semibold">{t.login.title}</h1>
        {cfg && !cfg.oidc && !cfg.token && <p className="mt-1 text-item text-faint">{t.login.off}</p>}
        {cfg?.missing && cfg.missing.length > 0 && (
          <p className="mt-2 text-item text-faint">
            {t.login.missing}{" "}
            {cfg.missing.map((m, i) => (
              <span key={m}>
                {i > 0 && ", "}
                <code className="rounded bg-surface px-1 font-mono text-ui text-foreground">{m}</code>
              </span>
            ))}
          </p>
        )}
        {error && <p className="mt-2 text-ui text-destructive">{error}</p>}
        {cfg?.oidc && (
          <>
            <p className="mt-1 text-item text-faint">{t.login.sso}</p>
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
