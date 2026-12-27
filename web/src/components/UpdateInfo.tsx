import { useEffect, useState } from "react";
import { Badge } from "./arc/badge/badge";
import { Button } from "./arc/button/button";
import { CopyButton } from "./blocks/CopyButton";
import { formatDateTime, formatDay, useT } from "@/i18n";
import { ALL_RELEASES, LINKS } from "@/lib/about";
import { installCommand } from "@/lib/install-command";
import { checkUpdate, loadUpdate, useUpdate, type Update } from "@/lib/releases";

const SHOWN = 5;

// UpdateInfo is the part of "About Charter" for the platform: is there a newer release, how much it matters and how
// to install it. Until the core has answered there is nothing to say.
export function UpdateInfo() {
  const t = useT().about.update;
  const u = useUpdate();
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  useEffect(() => void loadUpdate(), []);
  if (!u || u.check === "dev") return null;

  const check = () => {
    setBusy(true);
    checkUpdate()
      .then(
        () => setFailed(false),
        () => setFailed(true),
      )
      .finally(() => setBusy(false));
  };
  const newest = u.releases[0];
  return (
    <section className="mt-5 border-t pt-4" aria-label={t.title}>
      <div className="flex min-h-8 items-center justify-between gap-3">
        <div className="min-w-0" role="status">
          <p className="text-item font-medium">{says(u, t)}</p>
          {u.check === "on" && (failed || u.check_failed || u.checked_at) && (
            <p className="text-small text-faint">{failed ? t.coreSilent : u.check_failed ? t.silent : t.checked(formatDateTime(u.checked_at!))}</p>
          )}
        </div>
        {u.check === "on" && (
          <Button size="sm" variant="secondary" loading={busy} onClick={check} className="shrink-0">
            {t.check}
          </Button>
        )}
      </div>
      {newest && (
        <>
          <ul className="mt-3 space-y-1">
            {u.releases.slice(0, SHOWN).map((r) => (
              <li key={r.version}>
                <a
                  href={r.url}
                  target="_blank"
                  rel="noopener noreferrer"
                  className="flex min-h-7 flex-wrap items-center gap-x-2 text-ui text-muted-foreground transition-colors hover:text-foreground"
                >
                  <span className="font-mono">{r.version}</span>
                  {r.security && <Badge tone="danger" size="sm">{t.security}</Badge>}
                  {r.breaking && <Badge tone="warning" size="sm">{t.breaking}</Badge>}
                  <span className="ml-auto shrink-0 text-small text-faint">{formatDay(r.published_at)}</span>
                </a>
              </li>
            ))}
          </ul>
          {(u.more || u.releases.length > SHOWN) && (
            <a href={ALL_RELEASES} target="_blank" rel="noopener noreferrer" className="mt-1 inline-block text-small text-muted-foreground underline hover:text-foreground">
              {t.all}
            </a>
          )}
          <How update={u} />
        </>
      )}
    </section>
  );
}

function says(u: Update, t: ReturnType<typeof useT>["about"]["update"]): string {
  if (u.check === "off") return t.off;
  const newest = u.releases[0]?.version;
  if (!newest) return u.checked_at ? t.latest : t.unknown;
  if (u.more) return t.many;
  const out = u.releases.some((r) => r.security) ? t.outSecurity(newest) : t.out(newest);
  return u.releases.some((r) => r.breaking) ? `${out}. ${t.read}` : out;
}

function How({ update }: { update: Update }) {
  const t = useT().about.update;
  if (update.how !== "installer" || !update.folder)
    return (
      <a href={LINKS.updates} target="_blank" rel="noopener noreferrer" className="mt-3 inline-flex items-center gap-1 text-ui underline">
        {t.how}
      </a>
    );
  const command = installCommand(update.folder);
  return (
    <div className="mt-3">
      <div className="text-small text-muted-foreground">{command.shell === "sh" ? t.run : t.runWindows}</div>
      <div className="mt-1 flex h-9 items-center gap-1 rounded-md border bg-card pl-3 pr-1">
        <code className="min-w-0 flex-1 truncate font-mono text-small" title={command.text}>
          {command.text}
        </code>
        <CopyButton text={command.text} label={t.copy} small />
      </div>
      <p className="mt-2 text-small text-muted-foreground">{t.stops}</p>
    </div>
  );
}
