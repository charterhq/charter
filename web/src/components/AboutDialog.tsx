import { ArrowUpRight } from "lucide-react";
import { Dialog, DialogContent } from "./arc/dialog/dialog";
import { CopyButton } from "./blocks/CopyButton";
import { Boat } from "./Mascot";
import { UpdateInfo } from "./UpdateInfo";
import { useT } from "@/i18n";
import { LINKS, releaseNotes } from "@/lib/about";
import { useDraft } from "@/lib/store";

// What this installation runs and where Charter lives. It loads on first open.
export default function AboutDialog(props: { open: boolean; onClose: () => void; returnFocus: React.RefObject<HTMLButtonElement | null> }) {
  const t = useT();
  const { version = "", platform } = useDraft();
  const links = [
    { label: t.about.whatsNew, href: releaseNotes(version) },
    { label: t.about.source, href: LINKS.source },
    { label: t.about.site, href: LINKS.site },
    { label: t.about.license, href: LINKS.license },
  ];
  return (
    <Dialog open={props.open} onOpenChange={(open) => !open && props.onClose()}>
      <DialogContent
        title={t.about.title}
        closeLabel={t.user.close}
        // The dialog opens from a menu that is gone by then, so focus goes back to the avatar.
        onCloseAutoFocus={(e) => {
          e.preventDefault();
          props.returnFocus.current?.focus();
        }}
        className="w-[min(420px,calc(100vw-2rem))]"
      >
        <div className="flex items-center gap-4">
          <Boat size={44} />
          <div className="min-w-0">
            <p className="text-item text-muted-foreground">{t.about.lead}</p>
            {version && (
              <div className="mt-1 flex items-center gap-1 text-ui">
                <span className="text-faint">{t.about.version}</span>
                <span className="truncate font-mono">{version}</span>
                <CopyButton small text={version} label={t.about.copyVersion} />
              </div>
            )}
          </div>
        </div>
        {platform && <UpdateInfo />}
        <ul className="mt-5 divide-y border-t">
          {links.map((l) => (
            <li key={l.label}>
              <a
                href={l.href}
                target="_blank"
                rel="noopener noreferrer"
                className="flex items-center justify-between gap-3 py-2.5 text-item text-muted-foreground transition-colors hover:text-foreground"
              >
                {l.label}
                <ArrowUpRight size={15} className="shrink-0 text-faint" aria-hidden />
              </a>
            </li>
          ))}
        </ul>
      </DialogContent>
    </Dialog>
  );
}
