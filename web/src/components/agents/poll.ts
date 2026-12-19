import { useCallback, useEffect, useRef, useState } from "react";

// usePoll asks the core again every interval while the tab is seen (spec 012, R3: a poll, not a stream).
// - A hidden tab does not ask; showing it again asks at once.
// - refresh() asks now: after one's own action the screen does not wait for the next beat.
// - An error keeps the last answer and waits longer each time, up to 30 s; an answer resets the wait.
// - An answer equal to the last one does not redraw (compared by its JSON).
// - An answer that comes after a newer question is dropped.
// deps change what is asked: the last answer is dropped and the core asked at once.

export type Poll<T> = { data: T | undefined; error: unknown; refresh: () => void };

const MAX_BACKOFF = 30_000;

export function usePoll<T>(fetcher: () => Promise<T>, deps: readonly unknown[], { interval = 3000, enabled = true } = {}): Poll<T> {
  const [data, setData] = useState<T>();
  const [error, setError] = useState<unknown>();
  const last = useRef<string>(undefined);
  const seq = useRef(0);
  const timer = useRef<number>(undefined);
  const wait = useRef(interval);
  const ask = useRef<() => void>(() => {});
  const fetchRef = useRef(fetcher);
  fetchRef.current = fetcher;

  useEffect(() => {
    if (!enabled) return;
    let alive = true;
    last.current = undefined;
    setData(undefined);
    setError(undefined);
    wait.current = interval;
    const schedule = () => {
      window.clearTimeout(timer.current);
      if (alive && document.visibilityState === "visible") timer.current = window.setTimeout(run, wait.current);
    };
    const run = () => {
      const n = ++seq.current;
      fetchRef.current().then(
        (d) => {
          if (!alive || n !== seq.current) return;
          wait.current = interval;
          setError(undefined);
          const json = JSON.stringify(d);
          if (json !== last.current) {
            last.current = json;
            setData(d);
          }
          schedule();
        },
        (e) => {
          if (!alive || n !== seq.current) return;
          wait.current = Math.min(wait.current * 2, MAX_BACKOFF);
          setError(e);
          schedule();
        },
      );
    };
    ask.current = () => {
      window.clearTimeout(timer.current);
      run();
    };
    const onVisible = () => {
      if (document.visibilityState === "visible") ask.current();
      else window.clearTimeout(timer.current);
    };
    document.addEventListener("visibilitychange", onVisible);
    run();
    return () => {
      alive = false;
      window.clearTimeout(timer.current);
      document.removeEventListener("visibilitychange", onVisible);
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [enabled, interval, ...deps]);

  const refresh = useCallback(() => ask.current(), []);
  return { data, error, refresh };
}
