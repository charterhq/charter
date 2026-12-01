import { Filter, ScrollText } from "lucide-react";
import { useCallback, useEffect, useRef, useState } from "react";
import { Button } from "../arc/button/button";
import { EmptyState } from "../arc/empty-state/empty-state";
import SegmentedControl from "../arc/segmented-control/segmented-control";
import { Skeleton } from "../arc/skeleton/skeleton";
import { useT } from "@/i18n";
import { ApiError } from "@/lib/api";
import { journalFacets, journalRuns, type Facets as FacetData, type JournalRun, type Period, type Query } from "@/lib/journal";
import { cn } from "@/lib/utils";
import { Facets, FacetsRail, picked } from "./Facets";
import { Feed } from "./Feed";
import { RunPanel } from "./RunPanel";

// The journal of runs for the platform team: the runs of a window with filters, and the run panel
// with its steps. The numbers and the histogram come with a later slice (spec 004).

const PAGE = 50;
const FACETS_KEY = "journal.facets";

function readCollapsed(): boolean {
  try {
    return localStorage.getItem(FACETS_KEY) === "collapsed";
  } catch {
    return false;
  }
}

export default function Journal() {
  const t = useT();
  const [query, setQuery] = useState<Query>({ period: "24h", keep: {}, drop: {} });
  const [runs, setRuns] = useState<JournalRun[]>();
  const [cursor, setCursor] = useState<string | null>(null);
  const [facets, setFacets] = useState<FacetData>();
  const [error, setError] = useState<string>();
  const [loadingMore, setLoadingMore] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [sel, setSel] = useState<string>();
  // a run opened from the neighbors of another may be outside the feed
  const [opened, setOpened] = useState<JournalRun>();
  const [collapsed, setCollapsed] = useState(readCollapsed);
  const [sheet, setSheet] = useState(false);
  const [now, setNow] = useState(() => Date.now());
  const asked = useRef(0);

  const fail = useCallback((e: unknown) => setError(e instanceof ApiError && e.code === "unavailable" ? t.journal.busy : t.journal.failed), [t]);

  // a new window or filter: the first page and the counts, an answer to an older query is dropped
  const load = useCallback(() => {
    const n = ++asked.current;
    setRefreshing(true);
    journalRuns(query, { limit: PAGE })
      .then((f) => {
        if (n !== asked.current) return;
        setRuns(f.runs);
        setCursor(f.next_cursor);
        setNow(Date.parse(f.as_of));
        setError(undefined);
      })
      .catch((e) => n === asked.current && fail(e))
      .finally(() => n === asked.current && setRefreshing(false));
    journalFacets(query)
      .then((f) => n === asked.current && setFacets(f))
      .catch(() => {});
  }, [query, fail]);
  useEffect(load, [load]);

  // the first row: runs newer than the top one join the feed
  const refresh = () => {
    const n = asked.current;
    setRefreshing(true);
    journalRuns(query, { limit: PAGE })
      .then((f) => {
        if (n !== asked.current) return;
        setRuns((old) => {
          const known = new Map(f.runs.map((r) => [r.id, r]));
          const rest = (old ?? []).filter((r) => !known.has(r.id)).map((r) => known.get(r.id) ?? r);
          return [...f.runs, ...rest];
        });
        setNow(Date.parse(f.as_of));
      })
      .catch(fail)
      .finally(() => setRefreshing(false));
    journalFacets(query).then((f) => n === asked.current && setFacets(f)).catch(() => {});
  };

  const more = useCallback(() => {
    if (!cursor || loadingMore) return;
    const n = asked.current;
    setLoadingMore(true);
    journalRuns(query, { limit: PAGE, cursor })
      .then((f) => {
        if (n !== asked.current) return;
        setRuns((old) => [...(old ?? []), ...f.runs.filter((r) => !old?.some((o) => o.id === r.id))]);
        setCursor(f.next_cursor);
      })
      .catch(fail)
      .finally(() => setLoadingMore(false));
  }, [cursor, loadingMore, query, fail]);

  const collapse = (c: boolean) => {
    setCollapsed(c);
    try {
      localStorage.setItem(FACETS_KEY, c ? "collapsed" : "open");
    } catch {
      // the choice holds for this visit
    }
  };

  const run = runs?.find((r) => r.id === sel) ?? (opened?.id === sel ? opened : undefined);
  const step = (d: -1 | 1) => {
    if (!runs) return;
    const i = runs.findIndex((r) => r.id === sel);
    if (i < 0 && !runs.length) return;
    setSel(runs[Math.min(runs.length - 1, Math.max(0, i + d))].id);
  };
  const count = picked(query);
  const periods: Period[] = ["1h", "24h", "7d", "30d", "90d"];

  return (
    <main className="flex min-h-0 flex-1 flex-col">
      <div className="flex flex-wrap items-center gap-2 border-b px-3 py-2.5 sm:px-4">
        <h1 className="mr-1 text-[15px] font-semibold">{t.journal.title}</h1>
        <span className="lg:hidden">
          <Button variant="secondary" size="sm" onClick={() => setSheet(true)}>
            <Filter size={14} /> {t.journal.filters.title}
            {count > 0 ? ` · ${count}` : ""}
          </Button>
        </span>
        <div className="ml-auto">
          <SegmentedControl
            label={t.journal.window}
            value={query.period}
            onValueChange={(v) => setQuery({ ...query, period: v as Period })}
            options={periods.map((p) => ({ value: p, label: t.journal.periods[p as keyof typeof t.journal.periods] }))}
          />
        </div>
      </div>
      <div
        className={cn(
          // on a desktop the three columns fill the window to one bottom line, each scrolls inside itself
          "grid min-h-0 flex-1 gap-3 p-3 sm:p-4 lg:grid-rows-[minmax(0,1fr)] lg:overflow-clip",
          collapsed
            ? run
              ? "lg:grid-cols-[40px_minmax(0,1fr)_minmax(0,560px)]"
              : "lg:grid-cols-[40px_minmax(0,1fr)]"
            : run
              ? "lg:grid-cols-[208px_minmax(0,1fr)_minmax(0,560px)]"
              : "lg:grid-cols-[208px_minmax(0,1fr)]",
        )}
      >
        {collapsed ? (
          <FacetsRail count={count} onOpen={() => collapse(false)} />
        ) : (
          <aside className="no-scrollbar relative hidden min-h-0 overflow-y-auto overscroll-contain rounded-xl border bg-card p-3 shadow-panel lg:block">
            <Facets data={facets} query={query} onQuery={setQuery} onCollapse={() => collapse(true)} />
          </aside>
        )}
        <section className="h-fit min-w-0 overflow-hidden rounded-xl border bg-card shadow-panel lg:flex lg:h-auto lg:min-h-0 lg:flex-col">
          {error ? (
            <div className="flex flex-col items-center gap-3 px-4 py-10 text-center text-[14px] text-muted-foreground">
              {error}
              <Button variant="secondary" size="sm" onClick={load}>
                {t.journal.retry}
              </Button>
            </div>
          ) : !runs ? (
            <div className="p-4">
              <Skeleton lines={8} label={t.journal.title} />
            </div>
          ) : runs.length === 0 ? (
            <EmptyState icon={<ScrollText />} title={t.journal.empty} description={count ? t.journal.emptyFiltered : t.journal.emptyHint} className="m-4" />
          ) : (
            <Feed
              runs={runs}
              selected={sel}
              onSelect={setSel}
              compact={!!run}
              more={!!cursor}
              loadingMore={loadingMore}
              onMore={more}
              refreshing={refreshing}
              onRefresh={refresh}
              now={now}
            />
          )}
        </section>
        {run && <RunPanel
            run={run}
            onClose={() => setSel(undefined)}
            onStep={step}
            onOpen={(r) => {
              setOpened(r);
              setSel(r.id);
            }}
          />}
      </div>
      {sheet && (
        <div className="fixed inset-0 z-30 overflow-y-auto bg-card p-4 lg:hidden">
          <Facets data={facets} query={query} onQuery={setQuery} onClose={() => setSheet(false)} />
        </div>
      )}
    </main>
  );
}
