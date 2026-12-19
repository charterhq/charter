import type { CSSProperties } from "react";
import { ScrollText } from "lucide-react";
import { useCallback, useEffect, useMemo, useRef, useState } from "react";
import { Button } from "../arc/button/button";
import { EmptyState } from "../arc/empty-state/empty-state";
import { Pending } from "../Pending";
import { Skeleton } from "../arc/skeleton/skeleton";
import { useT } from "@/i18n";
import { ApiError } from "@/lib/api";
import {
  journalFacets,
  journalHistogram,
  journalRun,
  journalRuns,
  journalStats,
  journalParam,
  queryString,
  readQuery,
  rememberPeriod,
  windowMs,
  writeQuery,
  type Facets as FacetData,
  type Histogram as HistogramData,
  type JournalRun,
  type Period,
  type Query,
  type Stats,
} from "@/lib/journal";
import { replaceParams, setParams, useSearch } from "@/lib/url";
import { forget, remember } from "@/lib/palette/recent";
import { useDraft } from "@/lib/store";
import { fadeY } from "@/lib/scroll-fade";
import { cn } from "@/lib/utils";
import { Facets, FacetsRail, picked } from "./Facets";
import { Feed } from "./Feed";
import { Histogram } from "./Histogram";
import { RunPanel } from "./RunPanel";
import { StatStrip } from "./StatStrip";
import { readHidden, saveHidden, Toolbar, type Column } from "./Toolbar";

// The journal of runs – every run for the platform, the runs of their own agents for an owner: the
// numbers and the histogram of a window, the runs with filters, and the run panel with its steps. The window, the filters, the open run and step are in the
// address: a link opens the same view.

const PAGE = 50;
// filters under which the cost of the benefit would divide part of an agent's money (FR-032)
const BENEFIT_BLOCKERS = ["polarity", "outcome", "outcome_source", "category", "status", "error", "trigger", "scenario", "model"] as const;
const FACETS_KEY = "journal.facets";
const LIVE_MS = 10_000;
const LIVE_MAX = 24 * 3600_000; // live updates watch windows up to 24 hours

// FIRST_MS is how long the answers of a new window wait for each other before the screen shows what came.
const FIRST_MS = 1200;

// shown is the last journal the screen drew: a return to the tab draws it at once, then refreshes it.
// PANEL_MS is how long the panel of a run takes to open or close with its column.
const PANEL_MS = 260;

let shown: { qs: string; runs: JournalRun[]; cursor: string | null; facets?: FacetData; stats?: Stats; hist?: HistogramData; asOf?: string } | undefined;

function readCollapsed(): boolean {
  try {
    return localStorage.getItem(FACETS_KEY) === "collapsed";
  } catch {
    return false;
  }
}

export default function Journal() {
  const t = useT();
  const me = useDraft().me;
  const sp = useSearch();
  const key = sp.toString();
  // eslint-disable-next-line react-hooks/exhaustive-deps
  const query = useMemo(() => readQuery(sp), [key]);
  const explicit = sp.has("period");
  const sel = sp.get("run") ?? undefined;
  const stepSeq = sp.get("step") ? Number(sp.get("step")) : undefined;
  const stepsView = sp.get("steps") === "waterfall" ? "waterfall" : "tree";
  const absolute = !!(query.from && query.to);
  const qs = queryString(query);

  const last = shown?.qs === qs ? shown : undefined;
  const [runs, setRuns] = useState<JournalRun[] | undefined>(last?.runs);
  const [cursor, setCursor] = useState<string | null>(last?.cursor ?? null);
  const [facets, setFacets] = useState<FacetData | undefined>(last?.facets);
  const [stats, setStats] = useState<Stats | undefined>(last?.stats);
  const [hist, setHist] = useState<HistogramData | undefined>(last?.hist);
  const [error, setError] = useState<string>();
  const [loadingMore, setLoadingMore] = useState(false);
  const [refreshing, setRefreshing] = useState(false);
  const [opened, setOpened] = useState<JournalRun>();
  const [collapsed, setCollapsed] = useState(readCollapsed);
  const [sheet, setSheet] = useState(false);
  const [now, setNow] = useState(() => (last?.asOf ? Date.parse(last.asOf) : Date.now()));
  const [hidden, setHidden] = useState<Column[]>(readHidden);
  const [live, setLive] = useState(false);
  const [paused, setPaused] = useState(false);
  const [pending, setPending] = useState<JournalRun[]>([]);
  const atTop = useRef(true);
  const runsRef = useRef(runs);
  runsRef.current = runs;
  const asOf = useRef<string | undefined>(last?.asOf);
  const asked = useRef(0);

  const fail = useCallback((e: unknown) => setError(e instanceof ApiError && e.code === "unavailable" ? t.journal.busy : t.journal.failed), [t]);

  const setQuery = useCallback(
    (q: Query, explicitPeriod = explicit) => {
      const next = writeQuery(q, explicitPeriod);
      for (const k of ["run", "step", "steps"]) {
        const v = new URLSearchParams(location.search).get(k);
        if (v) next.set(k, v);
      }
      replaceParams(journalParam, next);
    },
    [explicit],
  );

  // the numbers and the histogram of the window
  const loadNumbers = useCallback(
    (n: number) => {
      journalStats(query)
        .then((s) => n === asked.current && setStats(s))
        .catch(() => {});
      journalHistogram(query)
        .then((h) => n === asked.current && setHist(h))
        .catch(() => {});
    },
    [query],
  );

  // a new window or filter: the first page, the counts and the numbers; an answer to an older query is
  // dropped. The four answers land in one frame, so the screen does not build itself piece by piece; one
  // that is late past FIRST_MS lands on its own when it comes.
  const load = useCallback(() => {
    const n = ++asked.current;
    setRefreshing(true);
    setPending([]);
    const landed: (() => void)[] = [];
    let together = true;
    const land = (f: () => void) => {
      if (n !== asked.current) return;
      if (together) landed.push(f);
      else f();
    };
    const flush = () => {
      if (!together || n !== asked.current) return;
      together = false;
      for (const f of landed) f();
    };
    const timer = setTimeout(flush, FIRST_MS);
    const all = [
      journalRuns(query, { limit: PAGE })
        .then((f) =>
          land(() => {
            setRuns(f.runs);
            setCursor(f.next_cursor);
            setNow(Date.parse(f.as_of));
            asOf.current = f.as_of;
            setError(undefined);
            setRefreshing(false);
          }),
        )
        .catch((e) =>
          land(() => {
            fail(e);
            setRefreshing(false);
          }),
        ),
      journalFacets(query)
        .then((f) => land(() => setFacets(f)))
        .catch(() => {}),
      journalStats(query)
        .then((s) => land(() => setStats(s)))
        .catch(() => {}),
      journalHistogram(query)
        .then((h) => land(() => setHist(h)))
        .catch(() => {}),
    ];
    void Promise.all(all).then(() => {
      clearTimeout(timer);
      flush();
    });
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [qs, fail]);
  useEffect(load, [load]);

  // join runs at the top of the feed, newer than what it shows
  const join = useCallback((fresh: JournalRun[]) => {
    setRuns((old) => {
      const known = new Map(fresh.map((r) => [r.id, r]));
      const rest = (old ?? []).filter((r) => !known.has(r.id));
      return [...fresh, ...rest].sort((a, b) => Date.parse(b.received_at) - Date.parse(a.received_at));
    });
  }, []);

  // the first row: the runs that waited, or the runs newer than the top one
  const refresh = () => {
    if (pending.length) {
      join(pending);
      setPending([]);
      return;
    }
    const n = asked.current;
    setRefreshing(true);
    journalRuns(query, { limit: PAGE })
      .then((f) => {
        if (n !== asked.current) return;
        join(f.runs);
        setNow(Date.parse(f.as_of));
        asOf.current = f.as_of;
      })
      .catch(fail)
      .finally(() => setRefreshing(false));
    journalFacets(query).then((f) => n === asked.current && setFacets(f)).catch(() => {});
    loadNumbers(n);
  };

  // live updates: every 10 s while the tab is shown, only what changed since the last answer. New runs
  // join the top when the feed is at its top and no run is open; else they wait in "N new".
  const canLive = windowMs({ ...query, from: undefined, to: undefined }) <= LIVE_MAX;
  const liveOn = live && canLive && !absolute;
  useEffect(() => {
    if (!liveOn) return;
    let timer = 0;
    let stopped = false;
    const tick = () => {
      if (stopped || document.visibilityState !== "visible" || !asOf.current) return;
      const n = asked.current;
      journalRuns(query, { limit: 200, since: asOf.current })
        .then((f) => {
          if (stopped || n !== asked.current) return;
          asOf.current = f.as_of;
          setNow(Date.parse(f.as_of));
          const old = runsRef.current ?? [];
          const have = new Set(old.map((r) => r.id));
          const changed = new Map(f.runs.filter((r) => have.has(r.id)).map((r) => [r.id, r]));
          const fresh = f.runs.filter((r) => !have.has(r.id));
          const updated = old.map((r) => changed.get(r.id) ?? r);
          // the feed moves only when the person is at its top with no run open; else the runs wait
          if (fresh.length && !paused && atTop.current && !new URLSearchParams(location.search).get("run")) setRuns([...fresh, ...updated]);
          else {
            if (changed.size) setRuns(updated);
            if (fresh.length) setPending((p) => [...fresh, ...p.filter((x) => !fresh.some((r) => r.id === x.id))]);
          }
          if (!paused) loadNumbers(n);
        })
        .catch(() => {})
        .finally(() => {
          if (!stopped) timer = window.setTimeout(tick, LIVE_MS);
        });
    };
    // a hidden tab asks nothing; shown again, it asks at once
    const shown = () => {
      if (document.visibilityState !== "visible") return;
      window.clearTimeout(timer);
      tick();
    };
    timer = window.setTimeout(tick, LIVE_MS);
    document.addEventListener("visibilitychange", shown);
    return () => {
      stopped = true;
      window.clearTimeout(timer);
      document.removeEventListener("visibilitychange", shown);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [liveOn, qs, paused, loadNumbers]);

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

  // a run opened by a link or from the neighbors may be outside the feed: its row comes with its detail
  const inFeed = runs?.find((r) => r.id === sel);
  // the last row the panel showed: a new period or filter without the open run keeps the panel on it
  // instead of closing the column and opening it again with a skeleton
  const [lastRow, setLastRow] = useState<JournalRun>();
  if (inFeed && lastRow !== inFeed) setLastRow(inFeed);
  const lastOpen = lastRow?.id === sel ? lastRow : undefined;
  useEffect(() => {
    if (!sel || inFeed || lastOpen || opened?.id === sel || !runs) return;
    let live = true;
    journalRun(sel)
      .then((d) => live && setOpened(d.run))
      .catch(() => {
        if (!live) return;
        forget(me, "run", sel);
        setParams({ run: null, step: null });
      });
    return () => {
      live = false;
    };
  }, [sel, inFeed, lastOpen, opened, runs]);
  const run = inFeed ?? (opened?.id === sel ? opened : lastOpen);
  // an opened run goes to the recent things of the palette
  useEffect(() => {
    if (run) remember(me, { kind: "run", id: run.id, title: `${run.agent} · ${run.scenario}`, subtitle: run.status });
  }, [me, run?.id]); // eslint-disable-line react-hooks/exhaustive-deps
  // the panel of a run slides in and out with its column: a closed panel keeps its last run on screen
  // while the column closes (PANEL_MS), then goes
  const [closing, setClosing] = useState<JournalRun>();
  if (run && closing) setClosing(undefined);
  const [lastPanel, setLastPanel] = useState(run);
  if (run && lastPanel !== run) setLastPanel(run);
  if (!run && lastPanel && !closing) {
    setClosing(lastPanel);
    setLastPanel(undefined);
  }
  useEffect(() => {
    if (!closing) return;
    const t = setTimeout(() => setClosing(undefined), PANEL_MS);
    return () => clearTimeout(t);
  }, [closing]);
  const panel = run ?? closing;

  const select = (id?: string) => setParams({ run: id ?? null, step: null, steps: null }, true);
  const step = (d: -1 | 1) => {
    if (!runs?.length) return;
    const i = runs.findIndex((r) => r.id === sel);
    select(runs[Math.min(runs.length - 1, Math.max(0, i + d))].id);
  };
  const toggleStatus = (s: string) => {
    // running runs have no status of their own: they are the category of running and stuck runs
    if (s === "running") {
      const on = query.keep.category?.includes("running");
      setQuery({ ...query, keep: { ...query.keep, category: on ? [] : ["running", "stuck"] } });
      return;
    }
    const keep = query.keep.status ?? [];
    setQuery({ ...query, keep: { ...query.keep, status: keep.includes(s) ? keep.filter((x) => x !== s) : [...keep, s] } });
  };
  const kept = [...(query.keep.status ?? []), ...(query.keep.category?.includes("running") ? ["running"] : [])];
  const count = picked(query);

  // what the screen shows now is what a return to the tab draws first
  useEffect(() => {
    if (runs) shown = { qs, runs, cursor, facets, stats, hist, asOf: asOf.current };
  }, [qs, runs, cursor, facets, stats, hist]);

  // the first answers of the tab come as one screen, not panel by panel
  if (!runs && !error)
    return <Pending label={t.app.loadingJournal} />;

  return (
    <main className="flex min-h-0 flex-1 flex-col">
      <Toolbar
        period={query.period}
        absolute={absolute}
        onPeriod={(p: Period) => {
          rememberPeriod(p);
          setQuery({ ...query, period: p, from: undefined, to: undefined }, true);
        }}
        live={liveOn}
        canLive={canLive}
        onLive={(on) => {
          setLive(on);
          setPaused(false);
          // live updates watch the window up to now: a picked stretch goes back to the period
          if (on && absolute) setQuery({ ...query, from: undefined, to: undefined });
        }}
        paused={paused}
        pending={pending.length}
        onPause={(p) => {
          setPaused(p);
          if (!p && pending.length && atTop.current && !sel) {
            join(pending);
            setPending([]);
          }
        }}
        hidden={hidden}
        onHidden={(c) => {
          setHidden(c);
          saveHidden(c);
        }}
        filters={count}
        onFilters={() => setSheet(true)}
      />
      <div
        className={cn(
          // on a desktop the three columns fill the window to one bottom line, each scrolls inside itself;
          // the columns of the filters and of a run open and close by their width, the feed gives way
          "grid min-h-0 flex-1 gap-3 p-3 sm:p-4 lg:grid-cols-[var(--facets)_minmax(0,1fr)_var(--panel)] lg:grid-rows-[minmax(0,1fr)] lg:gap-x-0 lg:overflow-clip",
          "transition-[grid-template-columns] duration-[260ms] ease-[cubic-bezier(.2,.8,.2,1)]",
        )}
        style={{ "--facets": collapsed ? "52px" : "220px", "--panel": run ? "572px" : "0px" } as CSSProperties}
      >
        {collapsed ? (
          <div className="hidden min-h-0 lg:mr-3 lg:flex">
            <FacetsRail count={count} onOpen={() => collapse(false)} />
          </div>
        ) : (
          <aside className="relative hidden min-h-0 overflow-hidden rounded-xl border bg-card shadow-panel lg:mr-3 lg:flex lg:flex-col">
            <div ref={fadeY} className="no-scrollbar scroll-fade-y min-h-0 flex-1 overflow-y-auto overscroll-contain p-3">
              <Facets data={facets} query={query} onQuery={(q) => setQuery(q)} onCollapse={() => collapse(true)} />
            </div>
          </aside>
        )}
        <div className="flex min-w-0 flex-col gap-3 lg:min-h-0">
          <StatStrip stats={stats} windowDays={windowMs(query) / 864e5} blocked={BENEFIT_BLOCKERS.some((f) => query.keep[f]?.length || query.drop[f]?.length)} />
          <Histogram
            data={hist}
            kept={kept}
            absolute={absolute}
            onWindow={(from, to, status) => {
              setLive(false);
              // with an outcome the stretch keeps only it; running runs are the category of running and stuck ones
              const keep = !status ? query.keep : status === "running" ? { ...query.keep, status: [], category: ["running", "stuck"] } : { ...query.keep, status: [status] };
              setQuery({ ...query, from, to, keep });
            }}
            onReset={() => setQuery({ ...query, from: undefined, to: undefined })}
            onStatus={toggleStatus}
          />
          <section className="h-fit min-w-0 overflow-hidden rounded-xl border bg-card shadow-panel lg:flex lg:h-auto lg:min-h-0 lg:flex-1 lg:flex-col">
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
            ) : runs.length === 0 && !pending.length ? (
              <EmptyState icon={<ScrollText />} title={t.journal.empty} description={count ? t.journal.emptyFiltered : t.journal.emptyHint} className="m-4" />
            ) : (
              <Feed
                runs={runs}
                selected={sel}
                onSelect={(id) => select(id)}
                compact={!!run}
                more={!!cursor}
                loadingMore={loadingMore}
                onMore={more}
                refreshing={refreshing}
                onRefresh={refresh}
                newer={pending.length}
                hidden={hidden}
                onAtTop={(top) => (atTop.current = top)}
                now={now}
              />
            )}
          </section>
        </div>
        {panel && (
          <div
            className={cn(
              "min-w-0 lg:flex lg:min-h-0 lg:justify-end lg:overflow-hidden",
              // the panel keeps its width and slides in from its edge as the column opens
              "lg:[&>*]:w-[560px] lg:[&>*]:shrink-0 lg:[&>*]:transition-[translate,opacity] lg:[&>*]:duration-[260ms] lg:[&>*]:ease-[cubic-bezier(.2,.8,.2,1)]",
              !run && "lg:[&>*]:translate-x-6 lg:[&>*]:opacity-0",
              run && "lg:[&>*]:starting:translate-x-6 lg:[&>*]:starting:opacity-0",
            )}
          >
          <RunPanel
            run={panel}
            onClose={() => select(undefined)}
            onStep={step}
            onOpen={(r) => {
              setOpened(r);
              select(r.id);
            }}
            step={stepSeq}
            onStepSelect={(seq) => setParams({ step: String(seq) })}
            view={stepsView}
            onView={(v) => setParams({ steps: v === "tree" ? null : v })}
          />
          </div>
        )}
      </div>
      {sheet && (
        <div className="fixed inset-0 z-30 overflow-y-auto bg-card p-4 lg:hidden">
          <Facets data={facets} query={query} onQuery={(q) => setQuery(q)} onClose={() => setSheet(false)} />
        </div>
      )}
    </main>
  );
}
