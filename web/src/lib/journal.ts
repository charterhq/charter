import { api, type StepEnd } from "./api";

// The journal of runs for the platform (GET /v1/journal/*, contracts/journal-api.md of spec 004).

export type RunStatus = "" | "ok" | "invalid" | "failed" | "skipped" | "budget_exceeded" | "suspended" | "cancelled" | "partial";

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
  // the username of the owner of the agent; shown to the platform
  owner: string;
};

export type Feed = { runs: JournalRun[]; next_cursor: string | null; as_of: string };

export type StepKind = "stage" | "gather" | "model_call" | "tool_call" | "action" | "delivery" | "message";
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

// SkillInfo is a skill of the version a run ran on: a folder of the package (source "") or of a skill
// source at a tag.
// owner_version is metadata.version of its SKILL.md, apart from the version of the package or the tag.
export type SkillInfo = { name: string; source: string; path: string; version: string; commit: string; digest: string; owner_version?: string };

export type OutcomeView = { id: string; label: string | null; polarity: "positive" | "negative" | "neutral"; source: string; accepted?: boolean; at: string };

export type JournalEvent = { id: number; at: string; kind: string; step_seq: number | null; data: Record<string, unknown> };

// RatingView is a row of the history of ratings: a thumb up or down, or a rating taken back.
export type RatingView = { person: string; value: "up" | "down" | null; at: string; revoked: boolean };

export type RunDetail = {
  run: JournalRun & {
    // it answers in a talk of a person (conversation_id); content_closed: of another one, so what was said,
    // the errors and the data of the events are not given
    talk?: boolean;
    shadow?: boolean;
    content_closed?: boolean;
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
    skills?: SkillInfo[];
  };
  wait: { id: string; kind: string; deadline: string; state: string } | null;
  // the steps of a run that makes several changes
  changes?: StepEnd[];
  outcome: OutcomeView | null;
  outcome_history: OutcomeView[];
  ratings: RatingView[];
  steps: Step[];
  steps_total: number;
  steps_truncated: boolean;
  events: JournalEvent[];
  legacy: boolean;
  as_of: string;
};

export type Category = "running" | "stuck" | "positive" | "negative" | "neutral" | "failed" | "conversation" | "undeclared" | "no_outcome";
export type Period = "15m" | "1h" | "24h" | "7d" | "30d" | "90d";
// owner is the platform's: others neither see the facet nor send the filter
export const FIELDS = ["status", "category", "polarity", "outcome", "outcome_source", "agent", "scenario", "connection", "trigger", "model", "error", "owner"] as const;
export type Field = (typeof FIELDS)[number];

// The window and the filters of the journal: kept values and excluded ones per field. from and to – an
// absolute window picked on the histogram, in place of the period.
export type Query = {
  period: Period;
  from?: string;
  to?: string;
  keep: Partial<Record<Field, string[]>>;
  drop: Partial<Record<Field, string[]>>;
};

export const PERIODS: Period[] = ["15m", "1h", "24h", "7d", "30d", "90d"];
const PERIOD_MS: Record<Period, number> = { "15m": 9e5, "1h": 36e5, "24h": 864e5, "7d": 6048e5, "30d": 2592e6, "90d": 7776e6 };

// windowMs is how long the window of a query is.
export function windowMs(q: Query): number {
  return q.from && q.to ? Date.parse(q.to) - Date.parse(q.from) : PERIOD_MS[q.period];
}

// The default window lives in the browser, never in the address.
const PERIOD_KEY = "journal.period";
export function defaultPeriod(): Period {
  try {
    const v = localStorage.getItem(PERIOD_KEY) as Period | null;
    return v && PERIODS.includes(v) ? v : "24h";
  } catch {
    return "24h";
  }
}
export function rememberPeriod(p: Period) {
  try {
    localStorage.setItem(PERIOD_KEY, p);
  } catch {
    // the choice holds for this visit
  }
}

// The parameters of the address that belong to the journal.
const OWN = new Set<string>(["period", "from", "to", "run", "step", "steps", "error", ...FIELDS.flatMap((f) => [f, `${f}!`])]);
export const journalParam = (k: string) => OWN.has(k);

// A run without the value of a field (no trigger, no model) is "" in the facets and "-" in a filter: an
// empty value cannot travel in a list of values.
const NO_VALUE = "-";
const enc = (vs: string[]) => vs.map((v) => v || NO_VALUE).join(",");
const dec = (s: string) => s.split(",").map((v) => (v === NO_VALUE ? "" : v));

// readQuery reads the window and the filters from the address.
export function readQuery(sp: URLSearchParams): Query {
  const p = sp.get("period") as Period | null;
  const q: Query = { period: p && PERIODS.includes(p) ? p : defaultPeriod(), keep: {}, drop: {} };
  const from = sp.get("from"), to = sp.get("to");
  if (from && to && !isNaN(Date.parse(from)) && Date.parse(from) < Date.parse(to)) Object.assign(q, { from, to });
  for (const f of FIELDS) {
    const keep = sp.get(f), drop = sp.get(`${f}!`);
    if (keep) q.keep[f] = dec(keep);
    if (drop) q.drop[f] = dec(drop);
  }
  return q;
}

// writeQuery is the window and the filters as parameters of the address; a period that is the
// default stays out of it.
export function writeQuery(q: Query, explicitPeriod: boolean): URLSearchParams {
  const p = new URLSearchParams();
  if (q.from && q.to) {
    p.set("from", q.from);
    p.set("to", q.to);
  } else if (explicitPeriod) p.set("period", q.period);
  for (const f of FIELDS) {
    if (q.keep[f]?.length) p.set(f, enc(q.keep[f]!));
    if (q.drop[f]?.length) p.set(`${f}!`, enc(q.drop[f]!));
  }
  return p;
}

export function queryString(q: Query, extra: Record<string, string> = {}): string {
  const tz = Intl.DateTimeFormat().resolvedOptions().timeZone || "UTC";
  const p = new URLSearchParams(q.from && q.to ? { from: q.from, to: q.to, tz } : { period: q.period, tz });
  for (const f of FIELDS) {
    if (q.keep[f]?.length) p.set(f, enc(q.keep[f]!));
    if (q.drop[f]?.length) p.set(`${f}!`, enc(q.drop[f]!));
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

export type Numbers = {
  runs: number;
  finished: number;
  ok: number;
  p50_ms: number;
  p95_ms: number;
  tokens_in: number;
  tokens_out: number;
  cost: number;
  cost_unknown_runs: number;
  stuck: number;
  benefit_base: number;
  positive: number;
  positive_cost: number;
  positive_known: number;
  no_outcome: number;
  declared_cost: number;
  declared_positive: number;
  declared_base: number;
};
export type Stats = { window: Numbers; previous: Numbers; retention_days: number; as_of: string };

// The numbers of the window and of the window of the same length before it.
export function journalStats(q: Query): Promise<Stats> {
  return api<Stats>("GET", `/journal/stats?${queryString(q)}`);
}

export type Histogram = { bucket: number; buckets: { t: string; by: Record<string, number> }[] };

export function journalHistogram(q: Query): Promise<Histogram> {
  return api<Histogram>("GET", `/journal/histogram?${queryString(q, { group: "status" })}`);
}

export type FacetValue = { value: string; count: number; label: string | null };
export type Facets = { fields: Partial<Record<Field, { values: FacetValue[]; other: number }>> };

export function journalFacets(q: Query, fields?: Field[]): Promise<Facets> {
  return api<Facets>("GET", `/journal/facets?${queryString(q, fields ? { fields: fields.join(",") } : {})}`);
}

// since: only the steps and events that changed after it (a poll of a running run).
export function journalRun(id: string, since?: string, signal?: AbortSignal): Promise<RunDetail> {
  const q = since ? `?since=${encodeURIComponent(since)}` : "";
  return api<RunDetail>("GET", `/journal/runs/${encodeURIComponent(id)}${q}`, undefined, { signal });
}

// cancelRun stops a run before its action; the platform only.
export function cancelRun(id: string, reason: string): Promise<{ status: string; already: boolean; by: string; reason: string }> {
  return api("POST", `/runs/${encodeURIComponent(id)}/cancel`, { reason });
}

// States before the action: a run there can be stopped.
export const STOPPABLE = new Set(["accepted", "filtering", "preparing", "model", "validating", "checking", "approving", "executing"]);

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
