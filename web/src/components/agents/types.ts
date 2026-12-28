// The shapes of the section "Agents" as the core gives them (spec 012, contracts/api.md). The mockup runs
// on mocks of these shapes, so the screen does not change when the mocks give way to the API.

export type AgentState = "stopped" | "paused" | "broken" | "waiting" | "working" | "idle" | "unknown";
export type AgentMode = "awaiting_grant" | "live" | "shadow" | "mixed" | "";

export type Switch = { connection: string; state: "on" | "paused_owner" | "paused_platform" | "off_owner" | "off_platform"; reason?: string; changed_by?: string; changed_at?: string };

export type AgentRow = {
  name: string;
  team?: string;
  owner: { id: string; name: string };
  version: string;
  digest?: string;
  description?: string;
  alias: string;
  color: string;
  switches: Switch[];
  state: AgentState;
  mode: AgentMode;
  now: { scenario: string; label: string; running: number } | null;
  day: { runs: number; failed: number } | null;
  open: { running: number; stuck: number; waiting: number } | null;
  last_run_at: string | null;
  last_finished: { run_id: string; status: string; at: string } | null;
  // how each connection runs (016): what its latest version declares, how it runs, what waits for a grant
  connections?: { name: string; declared: string; effective: string; pending: string[]; version?: string; reply_redirect: boolean }[];
};

export type WaitRow = {
  id: string;
  as: "platform" | "owner" | "author" | "member";
  agent: { name: string; alias?: string; color?: string };
  scenario?: string;
  kind: "transition" | "action";
  label: string;
  object: { id: string; title: string; stage: string } | null;
  // the talk of the person the wait is in
  conversation?: string;
  run_id?: string;
  // the system the action changes with the key of the owner: answered in its run
  system?: string;
  initiator: string;
  since: string;
};

// The switch of the whole agent: the row without a connection.
export const agentSwitch = (a: AgentRow) => a.switches.find((s) => s.connection === "");
// holdOf is what a switch does: on, paused (new runs do not start, begun ones finish) or off (stopped).
export const holdOf = (s: Switch | undefined): "on" | "paused" | "off" => (!s || s.state === "on" ? "on" : s.state.startsWith("paused_") ? "paused" : "off");

// STATE_DOT is the colour of the dot of a state, as the box and the palette draw it.
export const STATE_DOT: Record<AgentState, string> = {
  working: "bg-info",
  waiting: "bg-warning",
  broken: "bg-destructive",
  stopped: "bg-faint",
  paused: "bg-faint",
  idle: "bg-border",
  unknown: "bg-border",
};

// failedBefore says that a run goes on or waits now, and the one before it failed: the state is of now, so this is said apart.
export const failedBefore = (a: Pick<AgentRow, "state" | "last_finished">) =>
  (a.state === "working" || a.state === "waiting") && ["failed", "invalid", "budget_exceeded"].includes(a.last_finished?.status ?? "");
