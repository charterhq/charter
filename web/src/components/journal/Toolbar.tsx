import { Columns3, Filter, Pause, Play } from "lucide-react";
import { Button } from "../arc/button/button";
import { DropdownMenu } from "../arc/dropdown-menu/dropdown-menu";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { useT } from "@/i18n";
import { useDraft } from "@/lib/store";
import type { Period } from "@/lib/journal";
import { cn } from "@/lib/utils";

// Columns of the feed a person may hide; the time and the outcome always show.
// owner is the platform's.
export const HIDEABLE = ["outcome", "category", "agent", "owner", "scenario", "trigger", "duration", "cost"] as const;
export type Column = (typeof HIDEABLE)[number];

const COLUMNS_KEY = "journal.columns";
export function readHidden(): Column[] {
  try {
    const v = JSON.parse(localStorage.getItem(COLUMNS_KEY) ?? "[]");
    return Array.isArray(v) ? v.filter((c): c is Column => HIDEABLE.includes(c)) : [];
  } catch {
    return [];
  }
}
export function saveHidden(c: Column[]) {
  try {
    localStorage.setItem(COLUMNS_KEY, JSON.stringify(c));
  } catch {
    // the choice holds for this visit
  }
}

// One height and one small radius for every control of the toolbar: Arc sizes its segmented control,
// its menu trigger and its buttons differently, and side by side they read as different shapes.
// The styles of Arc are outside the layers of Tailwind and win over its utilities: these are important.
const CONTROL_GROUP = "rounded-md! [&_button]:min-h-7! [&_button]:rounded-[7px]!";
const CONTROL_TRIGGER = "[&>button]:min-h-9! [&>button]:rounded-md!";

// Toolbar of the journal: live updates and their pause, the window, the columns of the feed.
export function Toolbar({
  period,
  absolute,
  onPeriod,
  live,
  canLive,
  onLive,
  paused,
  pending,
  onPause,
  hidden,
  onHidden,
  filters,
  onFilters,
}: {
  period: Period;
  absolute: boolean;
  onPeriod: (p: Period) => void;
  live: boolean;
  canLive: boolean;
  onLive: (on: boolean) => void;
  paused: boolean;
  pending: number;
  onPause: (p: boolean) => void;
  hidden: Column[];
  onHidden: (c: Column[]) => void;
  filters: number;
  onFilters: () => void;
}) {
  const t = useT();
  const platform = !!useDraft().platform;
  const b = t.journal.toolbar;
  const periods: Period[] = ["1h", "24h", "7d", "30d", "90d"];
  return (
    <div className="flex flex-wrap items-center gap-2 border-b px-3 py-2.5 sm:px-4">
      <h1 className="mr-1 text-[15px] font-semibold">{t.journal.title}</h1>
      <span className="lg:hidden">
        <Button variant="secondary" size="sm" onClick={onFilters}>
          <Filter size={14} /> {t.journal.filters.title}
          {filters > 0 ? ` · ${filters}` : ""}
        </Button>
      </span>
      <div className="ml-auto flex flex-wrap items-center gap-2">
        <button
          type="button"
          aria-pressed={live}
          disabled={!canLive}
          title={b.liveHint}
          onClick={() => onLive(!live)}
          className={cn(
            "flex h-9 items-center gap-1.5 rounded-md border px-3 text-[13px] font-medium text-muted-foreground hover:bg-surface hover:text-foreground disabled:opacity-40",
            live && "border-info/40 text-foreground",
          )}
        >
          <span className={cn("size-2 rounded-full", live && !paused ? "bg-info" : "bg-border-strong")} />
          <span className="max-sm:sr-only">{b.live}</span>
        </button>
        {live && (
          <button
            type="button"
            aria-pressed={paused}
            onClick={() => onPause(!paused)}
            className="flex h-9 items-center gap-1.5 rounded-md border px-3 text-[13px] font-medium text-muted-foreground tabular-nums hover:bg-surface hover:text-foreground"
          >
            {paused ? <Play size={13} /> : <Pause size={13} />}
            {paused ? b.paused(pending) : b.pause}
          </button>
        )}
        <SegmentedControl
          label={t.journal.window}
          value={absolute ? "" : period}
          onValueChange={(v) => onPeriod(v as Period)}
          options={periods.map((p) => ({ value: p, label: t.journal.periods[p as keyof typeof t.journal.periods] }))}
          className={CONTROL_GROUP}
        />
        {/* a narrow feed has one layout of its own: the columns are for a wide one */}
        <span className={cn("hidden md:block", CONTROL_TRIGGER)}>
          <DropdownMenu
            label={b.columns}
            icon={<Columns3 size={15} />}
            items={HIDEABLE.filter((c) => c !== "owner" || platform).map((c) => ({
              key: c,
              label: t.journal.cols[c],
              checked: !hidden.includes(c),
              onSelect: () => onHidden(hidden.includes(c) ? hidden.filter((x) => x !== c) : [...hidden, c]),
            }))}
          />
        </span>
      </div>
    </div>
  );
}
