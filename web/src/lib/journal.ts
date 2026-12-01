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
  category: Category;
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

export type Category = "running" | "stuck" | "failed" | "conversation" | "undeclared";
export type Period = "15m" | "1h" | "24h" | "7d" | "30d" | "90d";
export const FIELDS = ["status", "category", "agent", "scenario", "connection", "trigger", "model", "error"] as const;
export type Field = (typeof FIELDS)[number];

// The window and the filters of the journal: kept values and excluded ones per field.
export type Query = { period: Period; keep: Partial<Record<Field, string[]>>; drop: Partial<Record<Field, string[]>> };

export function queryString(q: Query, extra: Record<string, string> = {}): string {
  const p = new URLSearchParams({ period: q.period, tz: Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC" });
  for (const f of FIELDS) {
    if (q.keep[f]?.length) p.set(f, q.keep[f]!.join(","));
    if (q.drop[f]?.length) p.set(`${f}!`, q.drop[f]!.join(","));
  }
  for (const [k, v] of Object.entries(extra)) p.set(k, v);
  return p.toString();
}

export function journalRuns(q: Query, page: { limit?: number; cursor?: string; since?: string } = {}): Promise<Feed> {
  const extra: Record<string, string> = { limit: String(page.limit ?? 50) };
  if (page.cursor) extra.cursor = page.cursor;
  if (page.since) extra.since = page.since;
  return api<Feed>("GET", `/journal/runs?${queryString(q, extra)}`);
}

export type FacetValue = { value: string; count: number; label: string | null };
export type Facets = { fields: Partial<Record<Field, { values: FacetValue[]; other: number }>> };

export function journalFacets(q: Query, fields?: Field[]): Promise<Facets> {
  return api<Facets>("GET", `/journal/facets?${queryString(q, fields ? { fields: fields.join(",") } : {})}`);
}

// since: only the steps and events that changed after it (a poll of a running run).
export function journalRun(id: string, since?: string): Promise<RunDetail> {
  const q = since ? `?since=${encodeURIComponent(since)}` : "";
  return api<RunDetail>("GET", `/journal/runs/${encodeURIComponent(id)}${q}`);
}

export type StepBodyDoc = {
  state: "stored" | "expired" | "none";
  input: string | null;
  output: string | null;
  input_bytes: number;
  output_bytes: number;
  input_truncated: boolean;
  output_truncated: boolean;
};

// The body of a step; each read is recorded in the audit of the core.
export function journalBody(id: string, seq: number): Promise<StepBodyDoc> {
  return api<StepBodyDoc>("GET", `/journal/runs/${encodeURIComponent(id)}/steps/${seq}/body`);
}

export type CallContext = {
  instructions: string | null;
  input: string | null;
  input_truncated: boolean;
  calls: { seq: number; input: string | null; output: string | null; truncated?: boolean }[];
  dropped: number;
  partial: boolean;
};

// What a model call saw: instructions, the run input while the first call of its stage keeps its body,
// the calls of the same attempt up to it with tool results in place. Each read is in the audit.
export function journalContext(id: string, seq: number): Promise<CallContext> {
  return api<CallContext>("GET", `/journal/runs/${encodeURIComponent(id)}/steps/${seq}/context`);
}

export type Neighbors = { by: { kind: "object" | "conversation"; key: string } | null; before: JournalRun[]; after: JournalRun[] };

// The runs just before and after a run of the same object or conversation, nearest first.
export function journalNeighbors(id: string): Promise<Neighbors> {
  return api<Neighbors>("GET", `/journal/runs/${encodeURIComponent(id)}/neighbors`);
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
