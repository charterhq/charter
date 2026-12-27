import { Badge, type BadgeTone } from "../arc/badge/badge";
import { useT } from "@/i18n";
import type { Shown } from "./format";

const TONE: Record<Shown, BadgeTone> = {
  ok: "success",
  partial: "warning",
  failed: "danger",
  invalid: "warning",
  budget_exceeded: "warning",
  skipped: "neutral",
  suspended: "neutral",
  cancelled: "neutral",
  running: "info",
};

export function StatusBadge({ s }: { s: Shown }) {
  const t = useT();
  return (
    <Badge tone={TONE[s]} size="sm" dot>
      {t.journal.status[s]}
    </Badge>
  );
}
