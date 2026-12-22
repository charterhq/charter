import { useState } from "react";
import { Button } from "../arc/button/button";
import { formatDateTime, useT } from "@/i18n";
import type { Wait } from "@/lib/api";
import { cn } from "@/lib/utils";

// An action of an agent that waits for a person: exactly what goes out, and the answer. why – why this
// person does not answer it.
export function Approval({ wait, why, onAnswer, className }: { wait: Wait; why?: string; onAnswer: (approve: boolean) => Promise<void>; className?: string }) {
  const t = useT();
  const [busy, setBusy] = useState<"yes" | "no">();
  const title = t.blocks.approve(wait.tool ?? "");
  const answer = (yes: boolean) => {
    setBusy(yes ? "yes" : "no");
    void onAnswer(yes).finally(() => setBusy(undefined));
  };
  return (
    <div role="region" aria-label={title} className={cn("overflow-hidden rounded-xl border bg-card shadow-[var(--elevation-raised)]", className)}>
      <div className="px-4 pt-3.5">
        <h3 className="text-[14px] font-semibold [overflow-wrap:anywhere]">{title}</h3>
        <p className="mt-0.5 text-[12.5px] text-faint">
          {t.blocks.approveHint} · {t.canvas.confirmUntil(formatDateTime(wait.deadline))}
        </p>
      </div>
      <dl className="mx-4 mt-3 max-h-[34vh] space-y-1.5 overflow-y-auto rounded-lg border bg-surface/60 px-3.5 py-3 text-[13px]">
        {Object.entries(wait.action ?? {}).map(([k, v]) => (
          // a phone has no room for two columns: the name goes above its value
          <div key={k} className="grid grid-cols-1 gap-0.5 sm:grid-cols-[minmax(0,7rem)_minmax(0,1fr)] sm:gap-3">
            <dt className="truncate text-muted-foreground">{k}</dt>
            <dd className="whitespace-pre-wrap [overflow-wrap:anywhere]">{typeof v === "string" ? v : JSON.stringify(v, null, 2)}</dd>
          </div>
        ))}
      </dl>
      <div className="flex min-h-[52px] flex-wrap items-center justify-end gap-2 px-4 py-2.5">
        {why ? (
          <span className="text-[13px] text-faint">{why}</span>
        ) : (
          <>
            <Button size="sm" variant="secondary" disabled={!!busy} loading={busy === "no"} onClick={() => answer(false)}>
              {t.blocks.deny}
            </Button>
            <Button size="sm" disabled={!!busy} loading={busy === "yes"} onClick={() => answer(true)}>
              {t.blocks.allow}
            </Button>
          </>
        )}
      </div>
    </div>
  );
}
