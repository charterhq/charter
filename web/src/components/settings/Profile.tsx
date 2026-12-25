import SegmentedControl from "../arc/segmented-control/segmented-control";
import { Switch } from "../arc/switch/switch";
import { Avatar, useUser, type Prefs } from "../UserMenu";
import { LANGS, setLang, useLang, useT, type Lang } from "@/i18n";

// Who is signed in and how the interface looks to them.
export default function Profile(props: Prefs) {
  const t = useT();
  const lang = useLang();
  const user = useUser();
  return (
    <main className="flex-1 overflow-y-auto [scrollbar-gutter:stable]">
      <div className="mx-auto w-full max-w-5xl px-4 py-5 md:px-6 md:py-8">
        <h1 className="text-title font-semibold tracking-tight">{t.settingsPages.parts.profile}</h1>
        <p className="mt-1 max-w-3xl text-item text-muted-foreground">{t.user.profileHint}</p>
        <div className="mt-5 flex items-center gap-4 rounded-xl border bg-card px-4 py-4 shadow-panel">
          <Avatar size="lg" />
          <div className="min-w-0">
            <p className="truncate text-item font-medium">{user.name || user.login}</p>
            <p className="truncate text-small text-muted-foreground">{[user.name && user.login, user.email].filter(Boolean).join(" · ")}</p>
          </div>
        </div>
        <h2 className="mt-8 text-body font-semibold">{t.user.appearance}</h2>
        <div className="mt-3 divide-y rounded-xl border bg-card shadow-panel">
          <Row label={t.user.language}>
            <SegmentedControl label={t.user.language} value={lang} onValueChange={(l) => setLang(l as Lang)} options={Object.entries(LANGS).map(([id, l]) => ({ value: id, label: l.name }))} />
          </Row>
          <Row label={t.user.theme}>
            <SegmentedControl
              label={t.user.theme}
              value={props.dark ? "dark" : "light"}
              onValueChange={(v) => props.onDark(v === "dark")}
              options={[
                { value: "light", label: t.user.light },
                { value: "dark", label: t.user.dark },
              ]}
            />
          </Row>
          <Row label={t.user.reduceMotion} hint={t.user.reduceMotionHint}>
            <Switch aria-label={t.user.reduceMotion} checked={props.reduceMotion} onCheckedChange={props.onReduceMotion} />
          </Row>
        </div>
      </div>
    </main>
  );
}

function Row({ label, hint, children }: { label: string; hint?: string; children: React.ReactNode }) {
  return (
    <div className="flex min-h-[62px] flex-wrap items-center gap-x-4 gap-y-2 px-4 py-2.5">
      <div className="min-w-0 flex-1 basis-40">
        <div className="text-item">{label}</div>
        {hint && <div className="text-small text-muted-foreground">{hint}</div>}
      </div>
      <div className="shrink-0">{children}</div>
    </div>
  );
}
