// The topology of an agent as the core gives it (spec 012, contracts/api.md: GET /v1/agents/{name}/topology)
// and the live counters of its nodes (GET /v1/agents/{name}: nodes). Mocks for the mockup below.

export type RailStep =
  // tools are what the core reads before the model
  | { step: "preparing"; by: "core"; fields: { name: string; title?: string; type: string; required: boolean }[]; tools?: { name: string; kind: "function" }[] }
  | { step: "model"; by: "model"; class: string; autonomy: string; max_steps?: number; max_tool_calls?: number; tools: { name: string; kind: "function" | "pattern" | "builtin" }[] }
  | { step: "validating"; by: "core"; fields: { name: string; title?: string; type: string; required: boolean }[]; outcomes?: { id: string; label: string; polarity: string }[] }
  | { step: "checking"; by: "core"; checks: true }
  | { step: "approving"; by: "person"; approvers: string[]; distinct_approver?: boolean; timeout?: string }
  | { step: "executing"; by: "core"; function: string; builtin?: boolean }
  | { step: "responding"; by: "core"; reply: true };

export type TopoScenario = {
  name: string;
  description?: string;
  kind: "scenario" | "transition" | "object_action";
  label?: string;
  triggers: { type: string; source?: string; schedule?: string }[];
  rail: RailStep[];
};

export type Topology = {
  agent: string;
  version: string;
  digest: string;
  description?: string;
  fallback?: string;
  object: { stages: { id: string; title: string }[]; transitions: { scenario: string; from: string; to: string; label?: string }[] } | null;
  scenarios: TopoScenario[];
};

export type Nodes = {
  stages: { id: string; objects: number }[];
  scenarios: { scenario: string; running: number; stuck: number; waiting: number; day_runs: number; day_failed: number; last_run_at: string | null }[];
};

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();

// an agent over an object: a requirements document goes from new to reviewed, a person sends the comment
export const TOPO_REVIEW: Topology = {
  agent: "req-review",
  version: "0.3.0",
  digest: "d1",
  description: "reviews a requirements document and comments the gaps in the tracker",
  fallback: "the analyst reviews the document by hand, as today",
  object: {
    stages: [
      { id: "new", title: "New" },
      { id: "review", title: "Under review" },
      { id: "commented", title: "Commented" },
      { id: "closed", title: "Closed" },
    ],
    transitions: [
      { scenario: "@transition/review", from: "new", to: "review", label: "Start the review" },
      { scenario: "@transition/commented", from: "review", to: "commented", label: "Post the comment" },
      { scenario: "@transition/closed", from: "commented", to: "closed", label: "Close" },
      { scenario: "@transition/new", from: "review", to: "new", label: "Send back for edits" },
    ],
  },
  scenarios: [
    {
      name: "intake",
      description: "takes a new requirements task from the tracker",
      kind: "scenario",
      label: "New task in the tracker",
      triggers: [{ type: "webhook", source: "tracker" }],
      rail: [
        { step: "preparing", by: "core", fields: [{ name: "issue", title: "Task", type: "string", required: true }] },
        { step: "model", by: "model", class: "fast", autonomy: "advise", max_steps: 2, tools: [{ name: "tracker.get_issue", kind: "function" }] },
        { step: "validating", by: "core", fields: [{ name: "summary", type: "string", required: true }] },
        { step: "responding", by: "core", reply: true },
      ],
    },
    {
      name: "review",
      description: "reads the document and lists the gaps",
      kind: "object_action",
      label: "Review the document",
      triggers: [{ type: "object" }],
      rail: [
        { step: "preparing", by: "core", fields: [{ name: "document", title: "Document", type: "string", required: true }, { name: "standard", title: "Standard", type: "string", required: false }] },
        { step: "model", by: "model", class: "reasoning", autonomy: "advise", max_steps: 6, max_tool_calls: 12, tools: [{ name: "wiki.get_page", kind: "function" }, { name: "tracker.*", kind: "pattern" }, { name: "@quote", kind: "builtin" }] },
        { step: "validating", by: "core", fields: [{ name: "gaps", title: "Gaps", type: "array", required: true }, { name: "verdict", type: "string", required: true }], outcomes: [{ id: "ok", label: "No gaps", polarity: "positive" }, { id: "gaps", label: "Gaps found", polarity: "negative" }] },
        { step: "checking", by: "core", checks: true },
        { step: "responding", by: "core", reply: true },
      ],
    },
    {
      name: "@transition/commented",
      kind: "transition",
      label: "Post the comment",
      triggers: [],
      rail: [
        { step: "preparing", by: "core", fields: [{ name: "comment", type: "string", required: true }] },
        { step: "approving", by: "person", approvers: ["owner", "analyst"], distinct_approver: true, timeout: "24h" },
        { step: "executing", by: "core", function: "tracker.add_comment" },
      ],
    },
    {
      name: "digest",
      description: "a weekly list of reviewed documents for the team",
      kind: "scenario",
      label: "Weekly digest",
      triggers: [{ type: "schedule", schedule: "Mon 09:00" }],
      rail: [
        { step: "preparing", by: "core", fields: [] },
        { step: "model", by: "model", class: "fast", autonomy: "act", tools: [] },
        { step: "responding", by: "core", reply: true },
      ],
    },
  ],
};

export const NODES_REVIEW: Nodes = {
  stages: [
    { id: "new", objects: 4 },
    { id: "review", objects: 2 },
    { id: "commented", objects: 11 },
    { id: "closed", objects: 37 },
    { id: "archive", objects: 3 },
  ],
  scenarios: [
    { scenario: "intake", running: 0, stuck: 0, waiting: 0, day_runs: 6, day_failed: 0, last_run_at: ago(40) },
    { scenario: "review", running: 1, stuck: 0, waiting: 0, day_runs: 9, day_failed: 0, last_run_at: ago(0.3) },
    { scenario: "@transition/commented", running: 0, stuck: 0, waiting: 2, day_runs: 3, day_failed: 0, last_run_at: ago(42) },
    { scenario: "digest", running: 0, stuck: 0, waiting: 0, day_runs: 0, day_failed: 0, last_run_at: ago(60 * 24 * 3) },
  ],
};

// an agent without an object: a ticket comes in by a webhook, the answer goes back
export const TOPO_TRIAGE: Topology = {
  agent: "ticket-triage",
  version: "1.4.2",
  digest: "d2",
  description: "classifies an incoming support ticket and suggests the queue",
  fallback: "the ticket stays in the default queue without a suggestion",
  object: null,
  scenarios: [
    {
      name: "classify",
      description: "classifies one ticket and suggests the queue",
      kind: "scenario",
      label: "Classify a ticket",
      triggers: [{ type: "webhook", source: "helpdesk" }, { type: "conversation", source: "web" }],
      rail: [
        { step: "preparing", by: "core", fields: [{ name: "subject", title: "Subject", type: "string", required: true }, { name: "body", title: "Text", type: "string", required: true }] },
        { step: "model", by: "model", class: "fast", autonomy: "advise", max_steps: 2, tools: [] },
        { step: "validating", by: "core", fields: [{ name: "category", title: "Category", type: "string", required: true }, { name: "queue", title: "Queue", type: "string", required: true }, { name: "reason", type: "string", required: false }] },
        { step: "checking", by: "core", checks: true },
        { step: "responding", by: "core", reply: true },
      ],
    },
  ],
};

export const NODES_TRIAGE: Nodes = {
  stages: [],
  scenarios: [{ scenario: "classify", running: 3, stuck: 0, waiting: 0, day_runs: 412, day_failed: 3, last_run_at: ago(0.2) }],
};

// ---- the life of the object over a period (an addition to the contract of 012): how many objects
// reached each stage, stand on it now, were sent back from it; how often each transition ran ----

export type FlowPeriod = "24h" | "7d" | "30d";
export type FlowData = { stages: { id: string; reached: number; here: number; back: number }[]; transitions: { scenario: string; count: number }[] };
export type FlowStats = FlowData & { period: FlowPeriod; periods?: Partial<Record<FlowPeriod, FlowData>> };

const FLOW_7D: FlowData = {
  stages: [
    { id: "new", reached: 54, here: 4, back: 0 },
    { id: "review", reached: 50, here: 2, back: 6 },
    { id: "commented", reached: 42, here: 11, back: 0 },
    { id: "closed", reached: 31, here: 31, back: 0 },
  ],
  transitions: [
    { scenario: "@transition/review", count: 50 },
    { scenario: "@transition/commented", count: 42 },
    { scenario: "@transition/closed", count: 31 },
    { scenario: "@transition/new", count: 6 },
  ],
};
export const FLOW_REVIEW: FlowStats = {
  period: "7d",
  ...FLOW_7D,
  periods: {
    "24h": {
      stages: [
        { id: "new", reached: 9, here: 4, back: 0 },
        { id: "review", reached: 5, here: 2, back: 1 },
        { id: "commented", reached: 2, here: 2, back: 0 },
        { id: "closed", reached: 0, here: 0, back: 0 },
      ],
      transitions: [
        { scenario: "@transition/review", count: 5 },
        { scenario: "@transition/commented", count: 2 },
        { scenario: "@transition/closed", count: 0 },
        { scenario: "@transition/new", count: 1 },
      ],
    },
    "7d": FLOW_7D,
    "30d": {
      stages: [
        { id: "new", reached: 212, here: 4, back: 0 },
        { id: "review", reached: 205, here: 2, back: 23 },
        { id: "commented", reached: 180, here: 11, back: 0 },
        { id: "closed", reached: 169, here: 37, back: 0 },
      ],
      transitions: [
        { scenario: "@transition/review", count: 205 },
        { scenario: "@transition/commented", count: 180 },
        { scenario: "@transition/closed", count: 169 },
        { scenario: "@transition/new", count: 23 },
      ],
    },
  },
};

// ---- access of the agent (GET /v1/integrations/access?agent=, with read from spec 012) ----

export type ScenarioAccess = {
  scenario: string;
  declared: string[];
  visible: string[];
  read: string[];
  missing: { function: string; reason: string; hint?: string }[];
  acts_without_approval?: string[];
};

export const ACCESS_REVIEW: ScenarioAccess[] = [
  { scenario: "intake", declared: ["tracker.get_issue"], visible: ["tracker.get_issue"], read: ["tracker.get_issue"], missing: [] },
  {
    scenario: "review",
    declared: ["wiki.get_page", "tracker.*"],
    visible: ["tracker.get_issue", "tracker.search"],
    read: ["tracker.get_issue", "tracker.search"],
    missing: [{ function: "wiki.get_page", reason: "no access granted", hint: "The platform grants it in Settings → Access" }],
  },
  { scenario: "@transition/commented", declared: ["tracker.add_comment"], visible: ["tracker.add_comment"], read: [], missing: [] },
  { scenario: "digest", declared: [], visible: [], read: [], missing: [] },
];

// ---- connections of the agent and their mode (GET /v1/agents/{name}: connections) ----

export type Connection = {
  name: string;
  effective: "active" | "shadow" | "ungranted" | "paused";
  version: string;
  pending?: { version: string; fields: string[] };
  reply_redirect?: boolean;
  // the switch of this connection when it holds: paused_* or off_*, by the owner or the platform, with why
  off?: { state: string; reason?: string };
};

export const CONNECTIONS_REVIEW: Connection[] = [
  { name: "qa-team", effective: "shadow", version: "0.3.0", pending: { version: "0.3.0", fields: ["mode", "functions"] } },
  { name: "sandbox", effective: "ungranted", version: "0.3.0" },
];
export const CONNECTIONS_TRIAGE: Connection[] = [{ name: "helpdesk", effective: "active", version: "1.4.2" }];

// ---- what is inside: the files of the current version and the versions (spec 012, story 8) ----
// The core keeps every version in agent_versions (version, git_sha, digest, created_at, published_by,
// source_object); the files as the owner wrote them are an addition to the stored package.

// content: undefined – not read yet; null – not text (size only); truncated – the beginning only
export type PackageFile = { path: string; content?: string | null; size?: number; truncated?: boolean };
export type VersionRow = {
  version: string;
  git_sha: string;
  created_at: string;
  published_by: string;
  from_draft?: boolean;
  current: boolean;

  // files the version changed against the one before it
  changed: { status: "A" | "M" | "D"; path: string }[];
};

// ---- objects of the agent (GET /v1/agents/{agent}/objects?stage=) ----

// members and waiting are of the mockup only: the list of the core does not give them (EGM 18.12, M12)
export type ObjectRow = { id: string; title: string; stage: string; updated_at: string; members?: string[]; waiting?: number };

export const OBJECTS_REVIEW: ObjectRow[] = [
  { id: "o1", title: "Payment limits for new clients", stage: "review", updated_at: ago(42), members: ["carol", "alice"], waiting: 1 },
  { id: "o4", title: "Refund flow for partial orders", stage: "review", updated_at: ago(70), members: ["dave"], waiting: 1 },
  { id: "o5", title: "KYC document checklist", stage: "new", updated_at: ago(15), members: ["erin"], waiting: 0 },
  { id: "o6", title: "Card limits for teenagers", stage: "new", updated_at: ago(130), members: ["carol"], waiting: 0 },
  { id: "o7", title: "Merchant onboarding v2", stage: "commented", updated_at: ago(60 * 5), members: ["frank", "alice"], waiting: 0 },
  { id: "o8", title: "Statement export to PDF", stage: "closed", updated_at: ago(60 * 30), members: ["gina"], waiting: 0 },
  { id: "o9", title: "Old pricing page", stage: "archive", updated_at: ago(60 * 24 * 12), members: ["bob"], waiting: 0 },
];

export const ACCOUNTS = [
  { id: "a1", username: "alice", name: "Alice Moore" },
  { id: "b1", username: "bob", name: "Bob Stone" },
  { id: "c1", username: "carol", name: "Carol Diaz" },
  { id: "d1", username: "dave", name: "Dave Kim" },
];
