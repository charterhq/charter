import { BookOpen, Bug, Command, Info, LogOut, MessagesSquare, Settings } from "lucide-react";
import { lazy, Suspense, useEffect, useRef } from "react";
import { DropdownMenu, type DropdownItem } from "./arc/dropdown-menu/dropdown-menu";
import { useT } from "@/i18n";
import { closeAbout, LINKS, openAbout, openLink, useAboutOpen } from "@/lib/about";
import { logout } from "@/lib/api";
import { openSettings } from "@/lib/nav";
import { useUpdate, watchUpdate } from "@/lib/releases";
import { useDraft } from "@/lib/store";
import { cn } from "@/lib/utils";

const AboutDialog = lazy(() => import("./AboutDialog"));

// The signed-in person comes from GET /v1/me.
export function useUser() {
  const d = useDraft();
  return { login: d.me ?? "", name: d.meName ?? "", email: d.meEmail ?? "" };
}
const initials = (login: string) =>
  login
    .split(/[.\-_]/)
    .filter(Boolean)
    .slice(0, 2)
    .map((p) => p[0].toUpperCase())
    .join("");

export type Prefs = {
  dark: boolean;
  onDark: (dark: boolean) => void;
  reduceMotion: boolean;
  onReduceMotion: (on: boolean) => void;
};

const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/.test(navigator.platform);

// `extra` are items shown first, such as the sections of the header on a narrow screen.
export function UserMenu(props: Prefs & { onPalette: () => void; extra?: DropdownItem[] }) {
  const t = useT();
  const user = useUser();
  // The dialog mounts on first open and stays, so it can animate out; the palette opens it too.
  const about = useAboutOpen();
  const button = useRef<HTMLButtonElement>(null);
  const extra = props.extra ?? [];
  // only the platform may ask which releases are out; the answer goes with the session
  const { platform, status } = useDraft();
  const asks = !!platform && status !== "login";
  useEffect(() => (asks ? watchUpdate() : undefined), [asks]);
  const update = useUpdate();
  const newer = asks ? update?.releases[0]?.version : undefined;
  const urgent = update?.level === "security";
  const label = newer ? `${t.user.menu(user.login)}. ${urgent ? t.about.update.outSecurity(newer) : t.about.update.out(newer)}` : t.user.menu(user.login);

  const items: DropdownItem[] = [
    ...extra,
    {
      key: "settings",
      label: t.user.profileSettings,
      icon: <Settings size={15} />,
      separatorBefore: extra.length > 0,
      onSelect: () => openSettings("profile"),
    },
    {
      key: "commands",
      label: t.user.commands,
      icon: <Command size={15} />,
      hint: <kbd className="font-mono">{isMac ? "⌘K" : "Ctrl K"}</kbd>,
      onSelect: props.onPalette,
    },
    { key: "docs", label: t.about.docs, icon: <BookOpen size={15} />, separatorBefore: true, onSelect: () => openLink(LINKS.docs) },
    { key: "community", label: t.about.community, icon: <MessagesSquare size={15} />, hint: "Discord", onSelect: () => openLink(LINKS.community) },
    { key: "issue", label: t.about.report, icon: <Bug size={15} />, hint: "GitHub", onSelect: () => openLink(LINKS.issues) },
    { key: "about", label: t.about.title, icon: <Info size={15} />, hint: newer, onSelect: openAbout },
    { key: "logout", label: t.user.signOut, icon: <LogOut size={15} />, separatorBefore: true, onSelect: () => void logout() },
  ];

  return (
    <>
      <DropdownMenu
        label={t.user.menu(user.login)}
        width="18rem"
        items={items}
        header={
          <div className="flex items-center gap-3">
            <Avatar size="lg" />
            <div className="min-w-0">
              <div className="truncate text-item font-semibold">{user.name || user.login}</div>
              {user.name && <div className="truncate font-mono text-ui text-faint">{user.login}</div>}
              {user.email && <div className="truncate text-ui text-faint">{user.email}</div>}
            </div>
          </div>
        }
        trigger={
          <button ref={button} type="button" aria-label={label} title={newer && label} className="relative grid size-8 shrink-0 place-items-center rounded-full">
            <Avatar />
            {newer && <span aria-hidden className={cn("absolute right-0 top-0 size-2 rounded-full ring-2 ring-card", urgent ? "bg-destructive" : "bg-info")} />}
          </button>
        }
      />
      {about !== undefined && (
        <Suspense>
          <AboutDialog open={about} onClose={closeAbout} returnFocus={button} />
        </Suspense>
      )}
    </>
  );
}

export function Avatar({ size = "md" }: { size?: "md" | "lg" }) {
  const user = useUser();
  return (
    <span
      aria-hidden
      className={cn(
        "grid shrink-0 place-items-center rounded-full bg-primary font-semibold text-primary-foreground shadow-[0_0_0_2px_var(--card),0_0_0_3px_var(--border-strong)]",
        size === "md" ? "size-7 text-small" : "size-10 text-item",
      )}
    >
      {initials(user.login) || "?"}
    </span>
  );
}
