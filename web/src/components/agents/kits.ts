import type { Live } from "./Crew";
import {
  ACCESS_REVIEW,
  CONNECTIONS_REVIEW,
  CONNECTIONS_TRIAGE,
  FLOW_REVIEW,
  NODES_REVIEW,
  NODES_TRIAGE,
  OBJECTS_REVIEW,
  TOPO_REVIEW,
  TOPO_TRIAGE,
  type Connection,
  type FlowStats,
  type Nodes,
  type ObjectRow,
  type PackageFile,
  type ScenarioAccess,
  type Topology,
  type VersionRow,
} from "./topo-data";
import type { AgentRow, WaitRow } from "./types";
import { MOCK_WAITS } from "./mocks";

// A whole made-up agent for the mockup: its row, package, counters, access, the life of its object and a
// run that goes on. Every agent of the mockup gets its own, so a page never shows another agent's data.

export type MockKit = {
  agent: AgentRow;
  topo: Topology;
  nodes: Nodes;
  access: ScenarioAccess[];
  connections: Connection[];
  objects: ObjectRow[];
  waits: WaitRow[];
  script: (Live & { hold: number })[];
  flow?: FlowStats;
  files?: PackageFile[];
  versions?: VersionRow[];
};

const ago = (min: number) => new Date(Date.now() - min * 60_000).toISOString();
const rest: MockKit["script"] = [{ scenarios: {}, hold: 4000 }];

const REVIEW_SCRIPT: MockKit["script"] = [
  { scenarios: { review: { doing: "Reading: Payment limits for new clients", step: 1, elapsed: 4, cost: 0.01 } }, hold: 1600 },
  { scenarios: { review: { doing: "Reading the standard", step: 2, elapsed: 12, cost: 0.02 } }, calling: { scenario: "review", system: "tracker" }, hold: 2400 },
  {
    scenarios: { review: { doing: "Looking up the linked tasks", step: 3, elapsed: 19, cost: 0.04, handoff: { to: "tracker", what: "search: payment limits" } } },
    calling: { scenario: "review", system: "tracker" },
    hold: 2200,
  },
  { scenarios: { review: { doing: "Comparing with the standard", step: 4, elapsed: 27, cost: 0.05 } }, hold: 1500 },
  { scenarios: { review: { doing: "Writing the gaps", step: 5, elapsed: 36, cost: 0.07 } }, hold: 3200 },
];

const TRIAGE_SCRIPT: MockKit["script"] = [
  { scenarios: { classify: { doing: "Ticket 4471: “Charged twice for March”", step: 1, elapsed: 3, cost: 0.004 } }, hold: 2000 },
  { scenarios: { classify: { doing: "Choosing the queue", step: 2, elapsed: 9, cost: 0.01, handoff: { to: "answer", what: "billing · double charge" } } }, hold: 2800 },
];

// an agent on alerts, broken: one run hangs, and paging the on-call waits for a person
const TOPO_ALERT: Topology = {
  agent: "alert-triage",
  version: "2.1.0",
  digest: "d3",
  description: "sorts an alert, finds the likely cause and posts it to the on-call channel",
  fallback: "the on-call engineer gets the bare alert, as before",
  object: null,
  scenarios: [
    {
      name: "triage",
      description: "reads the alert, the metrics and the logs around it, names the likely cause",
      kind: "scenario",
      label: "Sort an alert",
      triggers: [{ type: "webhook", source: "alerts" }],
      rail: [
        { step: "preparing", by: "core", fields: [{ name: "alert", title: "Alert", type: "object", required: true }] },
        {
          step: "model",
          by: "model",
          class: "reasoning",
          autonomy: "act",
          max_steps: 12,
          max_tool_calls: 20,
          tools: [
            { name: "metrics.query", kind: "function" },
            { name: "logs.query", kind: "function" },
          ],
        },
        { step: "validating", by: "core", fields: [{ name: "cause", title: "Likely cause", type: "string", required: true }, { name: "severity", type: "string", required: true }] },
        { step: "executing", by: "core", function: "chat.post_message" },
      ],
    },
    {
      name: "page",
      description: "pages the on-call engineer when the cause is critical",
      kind: "scenario",
      label: "Page the on-call",
      triggers: [{ type: "call" }],
      rail: [
        { step: "preparing", by: "core", fields: [{ name: "cause", type: "string", required: true }] },
        { step: "approving", by: "person", approvers: ["owner", "on-call lead"], timeout: "15m" },
        { step: "executing", by: "core", function: "pager.page" },
      ],
    },
  ],
};

const ALERT: Omit<MockKit, "agent"> = {
  topo: TOPO_ALERT,
  nodes: {
    stages: [],
    scenarios: [
      { scenario: "triage", running: 0, stuck: 1, waiting: 0, day_runs: 92, day_failed: 11, last_run_at: ago(6) },
      { scenario: "page", running: 0, stuck: 0, waiting: 1, day_runs: 4, day_failed: 0, last_run_at: ago(31) },
    ],
  },
  access: [
    {
      scenario: "triage",
      declared: ["metrics.query", "logs.query", "chat.post_message"],
      visible: ["metrics.query", "chat.post_message"],
      read: ["metrics.query"],
      missing: [{ function: "logs.query", reason: "the logs server is not reachable", hint: "The platform checks the connection of the logs server" }],
    },
    { scenario: "page", declared: ["pager.page"], visible: ["pager.page"], read: [], missing: [] },
  ],
  connections: [{ name: "on-call", effective: "active", version: "2.1.0" }],
  objects: [],
  waits: MOCK_WAITS.filter((w) => w.agent.name === "alert-triage"),
  script: rest,
};

// any other agent of the mockup: one scenario named after what it does, counters from its row
function plain(a: AgentRow): Omit<MockKit, "agent"> {
  const name = a.now?.scenario ?? "main";
  const open = a.open ?? { running: 0, stuck: 0, waiting: 0 };
  return {
    topo: {
      agent: a.name,
      version: a.version,
      digest: a.digest ?? a.version,
      description: a.description,
      object: null,
      scenarios: [
        {
          name,
          kind: "scenario",
          label: a.now?.label,
          triggers: [{ type: name === "answer" ? "conversation" : "webhook" }],
          rail: [
            { step: "preparing", by: "core", fields: [] },
            { step: "model", by: "model", class: "fast", autonomy: "advise", max_steps: 4, tools: [] },
            { step: "responding", by: "core", reply: true },
          ],
        },
      ],
    },
    nodes: {
      stages: [],
      scenarios: [{ scenario: name, running: open.running, stuck: open.stuck, waiting: open.waiting, day_runs: a.day?.runs ?? 0, day_failed: a.day?.failed ?? 0, last_run_at: a.last_run_at }],
    },
    access: [],
    connections:
      a.mode === ""
        ? []
        : [{ name: "main", effective: a.mode === "live" || a.mode === "mixed" ? "active" : "shadow", version: a.version, pending: a.mode === "awaiting_grant" ? { version: a.version, fields: ["mode"] } : undefined }],
    objects: [],
    waits: MOCK_WAITS.filter((w) => w.agent.name === a.name),
    script: open.running ? [{ scenarios: { [name]: { doing: a.now?.label ?? name, step: 1 } }, hold: 3000 }, { scenarios: { [name]: { doing: a.now?.label ?? name, step: 2 } }, hold: 3600 }] : rest,
  };
}

export function kitFor(a: AgentRow): MockKit {
  if (a.name === "req-review")
    return {
      agent: a,
      topo: TOPO_REVIEW,
      nodes: NODES_REVIEW,
      access: ACCESS_REVIEW,
      connections: CONNECTIONS_REVIEW,
      objects: OBJECTS_REVIEW,
      waits: MOCK_WAITS,
      script: REVIEW_SCRIPT,
      flow: FLOW_REVIEW,
    };
  if (a.name === "ticket-triage")
    return { agent: a, topo: TOPO_TRIAGE, nodes: NODES_TRIAGE, access: [], connections: CONNECTIONS_TRIAGE, objects: [], waits: [], script: TRIAGE_SCRIPT };
  if (a.name === "alert-triage") return { agent: a, ...ALERT };
  return { agent: a, ...plain(a) };
}
