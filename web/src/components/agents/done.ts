import { useEffect, useRef, useState } from "react";

import type { CubeState } from "./Cube";
import type { AgentRow } from "./types";

// How long a cube shows "done" before it rests as idle: the settle of the pose and a moment to see it.
export const DONE_MS = 3000;

// useCubeState is the state a cube shows (FR-011): the state of the core, and "done" for a moment when
// the core reports a finished run the cube has not seen yet, its status ok, and the agent idle now. The
// run is known by its id, not guessed from two polls: a run that began and ended between them counts,
// and one that ended while another went on counts when the agent comes to rest. The run finished before
// the cube was drawn does not count – a cube that appears does not cheer for the past.
export function useCubeState(a: Pick<AgentRow, "state" | "last_finished">): CubeState {
  const seen = useRef(a.last_finished?.run_id);
  const [doneFor, setDoneFor] = useState<string>();
  const id = a.last_finished?.run_id;
  const ok = a.last_finished?.status === "ok";

  useEffect(() => {
    if (a.state !== "idle" || !id || id === seen.current) return;
    seen.current = id;
    if (ok) setDoneFor(id);
  }, [a.state, id, ok]);

  useEffect(() => {
    if (!doneFor) return;
    const t = window.setTimeout(() => setDoneFor(undefined), DONE_MS);
    return () => window.clearTimeout(t);
  }, [doneFor]);

  // a new run or a wait takes over at once; done is only ever the rest after work
  return a.state === "idle" && doneFor !== undefined && doneFor === id ? "done" : a.state;
}
