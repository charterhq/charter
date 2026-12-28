import type { JournalEvent } from "@/lib/journal";

// What the core read for a run before its model: a source with its numbers, the records are in the body of its step.
type GatheredSource = { id: string; count: number; total?: number; complete: boolean; why?: string; absent?: string[] };

export const gatheredIn = (e: JournalEvent) => (Array.isArray(e.data.sources) ? (e.data.sources as GatheredSource[]) : []);

// plain says that an event tells of nothing to look at: everything asked for was read
export const plain = (e: JournalEvent) => e.kind === "run.gathered" && gatheredIn(e).every((s) => s.complete && !s.absent?.length);
