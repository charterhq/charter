import { api } from "./api";

// The journal of runs for the platform (GET /v1/journal/*, contracts/journal-api.md of spec 004).

export type RunStatus = "" | "ok" | "invalid" | "failed" | "skipped" | "budget_exceeded" | "suspended" | "cancelled";

export type JournalRun = {
  id: string;
  received_at: string;
  started_at: string | null;
  finished_at: string | null;
  state: string;
  status: RunStatus;
  agent: string;
  scenario: string;
  connection: string;
  trigger: string;
  model: string;
  duration_ms: number | null;
  wait_ms: number;
  cost: number;
  cost_unknown: boolean;
  tokens_in: number;
  tokens_out: number;
  // the result of a run comes with a later slice of the journal; null until then
  outcome: string | null;
  outcome_label: string | null;
  outcome_polarity: "positive" | "negative" | "neutral" | null;
  outcome_source: string | null;
  polarity: "positive" | "negative" | "neutral" | null;
  has_error: boolean;
  object_id: string | null;
  conversation_id: string | null;
};

export type Feed = { runs: JournalRun[]; next_cursor: string | null; as_of: string };

export type StepKind = "stage" | "model_call" | "tool_call" | "action" | "delivery";
export type StepStatus = "running" | "ok" | "failed" | "interrupted";

export type Sum = { cost: number; tokens_in: number; tokens_out: number; cost_unknown: boolean };

export type Step = {
  seq: number;
  parent_seq: number | null;
  kind: StepKind;
  state: string;
  entry: number;
  attempt: number;
  status: StepStatus;
  name: string;
  error: string;
  model: string | null;
  provider: string | null;
  started_at: string;
  finished_at: string | null;
  tokens_in: number | null;
  tokens_out: number | null;
  tokens_cached: number | null;
  tokens_reasoning: number | null;
  cost: number | null;
  body: "none" | "stored" | "expired";
  sum: Sum;
};

export type JournalEvent = { id: number; at: string; kind: string; step_seq: number | null; data: Record<string, unknown> };

export type RunDetail = {
  run: JournalRun & {
    error: string;
    tokens_cached: number;
    tokens_reasoning: number;
    tool_calls: number;
    tool_errors: number;
    provider: string;
    finish_reason: string;
    version: string;
    object_key: string;
    step_count: number | null;
  };
  wait: { id: string; kind: string; deadline: string; state: string } | null;
  steps: Step[];
  steps_total: number;
  steps_truncated: boolean;
  events: JournalEvent[];
  legacy: boolean;
  as_of: string;
};

export function journalRuns(limit = 50): Promise<Feed> {
  return api<Feed>("GET", `/journal/runs?limit=${limit}`);
}

// since: only the steps and events that changed after it (a poll of a running run).
export function journalRun(id: string, since?: string): Promise<RunDetail> {
  const q = since ? `?since=${encodeURIComponent(since)}` : "";
  return api<RunDetail>("GET", `/journal/runs/${encodeURIComponent(id)}${q}`);
}

// mergeSteps adds what a poll with since brought to the steps already shown.
export function mergeSteps(old: Step[], fresh: Step[]): Step[] {
  const by = new Map(old.map((s) => [s.seq, s]));
  for (const s of fresh) by.set(s.seq, s);
  return [...by.values()].sort((a, b) => a.seq - b.seq);
}

export function mergeEvents(old: JournalEvent[], fresh: JournalEvent[]): JournalEvent[] {
  const by = new Map(old.map((e) => [e.id, e]));
  for (const e of fresh) by.set(e.id, e);
  return [...by.values()].sort((a, b) => a.id - b.id);
}
