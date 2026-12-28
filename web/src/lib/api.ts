import type { SignInWay } from "./sign-in";
// The core's public API: the UI talks to nothing else. People sign in through the core's OIDC
// login; the session is an HttpOnly cookie the UI never sees.

import { orgId, type Org } from "./org";

// The API sits next to the UI: /charter/ui/ → /charter/v1/, /ui/ → /v1/. The base of the document is
// the root of the UI also at an address of an organization (…/ui/o/<slug>/, index.html).
const BASE = new URL("../v1/", new URL(".", document.baseURI)).pathname.replace(/\/$/, "");

// The UI before the provider login kept an API token in localStorage: drop it.
try {
  localStorage.removeItem("charter.token");
} catch {
  // storage is off: nothing was kept either
}

// login sends the browser to the provider; it comes back to the page it left.
export function login() {
  location.href = `${BASE}/auth/login?return_to=${encodeURIComponent(location.pathname + location.search)}`;
}

// missing names the settings that would open a login when the core offers none.
export type AuthConfig = { oidc: boolean; token: boolean; missing?: string[] };

// authConfig says which logins the core offers.
export async function authConfig(): Promise<AuthConfig> {
  return api<AuthConfig>("GET", "/auth/config");
}

// Status is what the installation runs with (GET /v1/status, for the platform only).
export type PortStatus = { configured: boolean; missing: string[] };
export type Status = {
  version: string;
  drivers: { model: PortStatus; tools: PortStatus; channels: PortStatus; journal: { store: "postgres" | "postgres+clickhouse" } };
  retention_days: number;
  // how organizations are kept apart in the database (spec 022): "bypassed" – the role of the core passes
  // the policies by (one role, fine for one organization); reason "owner" – it owns the tables
  tenancy?: Tenancy;
};
export type Tenancy = { rls: "on" | "bypassed"; reason: "" | "superuser" | "bypassrls" | "owner"; organizations: number };

// poolUnsafe says organizations are not kept apart by the database: several of them, and a role of the
// core that passes the policies by or could lift them.
export function poolUnsafe(t?: Tenancy): boolean {
  return !!t && t.organizations > 1 && (t.rls !== "on" || t.reason === "owner");
}

export async function status(): Promise<Status> {
  return api<Status>("GET", "/status");
}

// Me is who signed in (GET /v1/me): account is null for a service token; a platform token and the
// session it opened are the service account of the platform.
export type Account = { id: string; username: string; name: string; email: string };
// organizations are the person's (spec 022), organization the one the request worked in – null for a
// person who is a member of none; role is the role there; operator – the operator of the installation.
export type Me = {
  person: string;
  account: Account | null;
  kind: "person" | "system";
  groups: string[];
  platform: boolean;
  operator: boolean;
  organizations: Org[];
  organization: { id: string; name: string; slug?: string; role: string | null } | null;
  role: "admin" | "member" | null;
  // where the films of the lessons are; empty – they are off
  learn_media?: string;
  // the version of the core
  version?: string;
};

// AccountRow is an account in the list of the platform (GET /v1/accounts): idle_days is null for the
// service account, platform_source says where the role comes from.
export type AccountRow = Account & {
  last_login_at: string | null;
  idle_days: number | null;
  agents: number;
  service: boolean;
  platform: boolean;
  platform_source?: "core" | "group";
};

export async function accounts(): Promise<AccountRow[]> {
  return (await api<{ accounts: AccountRow[] }>("GET", "/accounts")).accounts;
}

// tokenLogin trades a platform token for a session cookie; the token is not kept anywhere.
export async function tokenLogin(token: string): Promise<void> {
  const res = await fetch(`${BASE}/auth/token`, {
    method: "POST",
    headers: { "X-Charter-Request": "1", Authorization: `Bearer ${token}` },
  });
  const data = (await res.json().catch(() => ({}))) as Record<string, unknown>;
  if (!res.ok) throw new ApiError(res.status, String(data.code ?? "internal"), String(data.error ?? res.statusText), data);
}

// logout ends the session in the core, then at the provider.
export async function logout() {
  const out = await api<{ logout_url?: string }>("POST", "/auth/logout", { return_to: location.pathname }).catch(() => ({}) as { logout_url?: string });
  if (out.logout_url) location.href = out.logout_url;
  else location.reload();
}

// entitlementDenied is called when the core refuses an action by an entitlement.
let entitlementDenied = () => {};
export function onEntitlementDenied(f: () => void) {
  entitlementDenied = f;
}

// sessionEnded is called when the core says the session is gone (401): the store shows the login.
let sessionEnded = () => {};
export function onSessionEnd(f: () => void) {
  sessionEnded = f;
}

export class ApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    message: string,
    public body: Record<string, unknown> = {},
  ) {
    super(message);
  }
}

function headers(json: boolean): HeadersInit {
  // with the session cookie the core takes changes only with this header (CSRF)
  const h: Record<string, string> = { "X-Charter-Request": "1" };
  if (json) h["Content-Type"] = "application/json";
  // the organization of the tab (spec 022)
  const org = orgId();
  if (org) h["X-Charter-Org"] = org;
  return h;
}

// opts.signal drops a question that is no longer wanted (a newer one was typed): it rejects with AbortError.
export async function api<T>(method: string, path: string, body?: unknown, opts: { signal?: AbortSignal } = {}): Promise<T> {
  const res = await fetch(BASE + path, {
    method,
    headers: headers(body !== undefined),
    body: body === undefined ? undefined : JSON.stringify(body),
    signal: opts.signal,
  });
  const data = (await res.json().catch(() => ({}))) as Record<string, unknown>;
  // what is read with /me at start answers 401 before a login: that is not a session that ended
  if (res.status === 401 && path !== "/me" && path !== "/entitlements") sessionEnded();
  // a refusal of an entitlement: what the UI knows of them is stale, read them again
  if (res.status === 403 && data.code === "entitlement_denied") entitlementDenied();
  if (!res.ok) throw new ApiError(res.status, String(data.code ?? "internal"), String(data.error ?? res.statusText), data);
  return data as T;
}

// Shapes of the core's answers (internal/run/object.go).

export type Field = {
  name: string;
  title?: string;
  question?: string;
  type?: string;
  required?: boolean;
  collection?: boolean;
  min_items?: number;
  readonly_model?: boolean;
  // Where the field sits when the state is drawn as a flow (x-charter-node in the schema).
  // "none": not drawn in the flow; a view of the object leads to it.
  node?: "input" | "subject" | "limits" | "output" | "check" | "note" | "none";
  // The label where the title does not fit (x-charter-short).
  short?: string;
};

export type FieldSource = {
  rev: number;
  source: "conversation" | "person";
  conversation_id?: string;
  run_id?: string;
  by: string;
  at: string;
};

export type Stage = { id: string; title: string; artifacts?: { kind: string; title: string }[] };
export type Member = { person: string; role: "owner" | "member" };
// A move to the next stage a person starts; people in approvers confirm its parameters.
// label is the button that starts it, hint what happens once it is confirmed – both from the package.
// problems: what keeps it from starting now, by the package's checks.
export type Transition = { from: string; to: string; requires?: string; approvers: string[]; action: string; on?: "message"; label?: string; hint?: string; problems?: string[]; arguments?: string[]; midway?: DraftMidway[]; prepare?: PrepareSpec; notes?: string[]; questions?: Question[] };
// arguments of a transition: those of its problems that a preparation mends, for a connected system takes other arguments.
// What only a person can answer before a preparation goes on; it is open while it has no answer. own: one's own words are taken
// beside the options. about: the field of the state the answer makes more exact.
export type Question = { id: string; text: string; hint?: string; options: { label: string; suggested?: boolean }[]; own: boolean; about?: string; answer?: string };
export type Answered = { preparation?: Preparation; left: number; refused?: string };
// What the core runs before a transition on one command, one step after another; notes of the transition are
// what could be better and holds nothing.
export type PrepareSpec = { label: string; steps: { scenario: string; label: string }[]; repair?: string };
// The latest preparation. reason: changed, interrupted, invalid or error, detail: what the step failed with; problems: what holds the transition.
export type Preparation = {
  id: string;
  to: string;
  state: "running" | "ready" | "blocked" | "stopped" | "failed";
  step?: string;
  // a scenario that ran before the steps: it mends what they are made of
  first?: string;
  repairing?: boolean;
  repaired?: boolean;
  restored?: boolean;
  reason?: string;
  detail?: string;
  problems?: string[];
  // the trials on real inputs it started, and why there are fewer than inputs
  trials?: { total: number; done: number; failed: number };
  trials_held?: "limit" | "package" | "error";
  // the revision of the object it speaks of
  rev: number;
  by: string;
  at: string;
};
// What the draft answers on a real input: an event that came, or what a person gave (spec 031). For its creator alone.
export type InputTrial = {
  id: string;
  scenario: string;
  origin: "event" | "prepare" | "asked";
  title: string;
  input: unknown;
  at: string;
  state: "queued" | "running" | "done" | "failed";
  reason?: string;
  detail?: string;
  outcome?: { id: string; label: string; polarity: string };
  answer?: string;
  // its scenario may act: without a tool it would do nothing on this input
  acts?: boolean;
  // the changes a run would go on to on this input, in their order
  actions?: { id: string; title: string; function: string; args: Record<string, unknown> | null }[];
  stale?: boolean;
};
export type InputTrials = { can_try: boolean; takes: { scenario: string; title: string; text: boolean; schema?: unknown }[]; items: InputTrial[] };
export const draftTrials = (object: string) => api<InputTrials>("GET", `/objects/${object}/draft/trials`);
export const tryOnInput = (object: string, body: { scenario?: string; text?: string; input?: unknown; real?: boolean }) =>
  api<{ ids: string[] | null; held: string }>("POST", `/objects/${object}/draft/trials`, body);
// A scenario people start over the object, a review say: ran is the revision its last successful run left (0 – never).
// stale: a field it reads changed after that run.
export type ObjectAction = { scenario: string; label: string; ran: number; running: boolean; stale?: boolean; problems?: string[] };
// The words the package uses for the object; empty ones fall back to the UI's neutral ones.
export type ObjectLabels = { frozen?: string };
// A read-only rendering of the object by a template of the package; a line ending in " #@<field>" leads to that field.
export type ObjectViewText = { id: string; title: string; text: string; error?: string };
// Something a transition made outside: an MR, an epic.
export type Artifact = { system: string; ref: string; run_id: string; created_at: string; kind?: string; title?: string; url?: string; stage?: string };
// An open approval: the parameters people confirm, with the fingerprint that ties the answer to them.
export type Wait = {
  id: string;
  run_id: string;
  action: Record<string, unknown>;
  fingerprint: string;
  deadline: string;
  tool?: string;
  from?: string;
  to?: string;
  approvers?: string[];
  initiator?: string;
  // whoever asked does not answer it
  distinct?: boolean;
  // what a built-in action will do, in words people check: for @publish the agent and what it may call
  summary?: PublishSummary;
  // a change of a system with the key of the owner of the agent: only they answer it
  change?: WaitChange;
  // the plan of a run that makes several changes: the waiting steps are asked about, a tick each
  steps?: ChangeStep[];
};
export type WaitChange = { title: string; function_title: string; acts_as?: string; address: string; target?: string; target_from?: string; recipient?: string; recipient_title?: string };
// A step of the plan: what became of it and why. detail is the id of the step the reason is about, or what refused it.
export type StepState = "planned" | "waiting" | "done" | "refused" | "unknown" | "skipped" | "rejected" | "declined" | "not_run";
export type StepEnd = { id: string; title: string; function: string; important: boolean; state: StepState | ""; reason?: string; detail?: string; by?: "list" | "model"; target?: string };
export type ChangeStep = StepEnd & { args: Record<string, unknown> | null; shown?: Record<string, string>; later?: LaterValue[]; needs?: string[]; change?: WaitChange };
// LaterValue is a value the arguments lack yet: mark stands in its place, step gives it.
export type LaterValue = { mark: string; arg: string; whole?: boolean; step: string; field: string };
// PublishSummary is what publishing a package from the object does in this installation.
export type PublishSummary = {
  access?: WebAccess;
  agent: string;
  version: string;
  new: boolean;
  connections: { name: string; declared: string; effective: string; pending: string[] }[];
  launches: string[];
  tools: { tool: string; functions: string[] }[];
  identities: string[];
  model_class: string;
  skills?: { name: string; source: string; version: string; commit?: string; digest?: string; owner_version?: string }[];
  // Package scripts: what code runs, from where and what it reads through the core.
  functions?: {
    name: string;
    skill?: string;
    path: string;
    commit?: string;
    digest: string;
    runtime: string;
    pools?: { name: string; runner: "ready" | "missing" | "unknown" }[];
    endpoints: { name: string; origin: string; prefixes: string[]; methods: string[]; secret: string }[];
    own_files: boolean;
    visible: boolean;
    reason: string;
  }[];
  // Systems the agent will read with the owner's access (019): rights from the operations, who sees it,
  // samples of the owner's own data.
  integrations?: PublishIntegration[];
  // The same in words (032); a wait opened by an older core has none of them.
  schedules?: { scenario: string; connection: string; cron: string; tz: string }[];
  // mode of a change: approval – it asks each time, auto – it goes by itself
  systems?: { name: string; title: string; functions: { name: string; title: string; effect: "read" | "change"; mode?: string }[] }[];
  places?: PublishPlace[];
  warnings?: string[];
};
// Where a connection answers: channel in shadow (none – the journal alone), reply once it is live. A title is told of a
// channel the draft has a right to; direct messages are "@login".
export type PublishPlace = { connection: string; channel?: string; title?: string; needed: boolean; reply?: string; reply_title?: string };
export type PublishIntegration = {
  name: string;
  title: string;
  origin: string;
  domain: string;
  rights: IntegrationRight[];
  visible_to: string[];
  // system – the package describes it by requests; missing are the fields it did not give
  kind?: "system";
  samples: { function: string; data: string; cut?: boolean; missing?: string[]; records?: number }[];
};
export type Conversation = { id: string; title: string; opened_by: string; created_at: string };

// How much of a conversation its agent remembers: up to boundary_seq by the summary only, after it word for word.
export type Notes = Partial<Record<"goal" | "constraints" | "decided" | "facts" | "open" | "done", string[]>>;
export type TalkMemory = { conversation: string; used: number; boundary_seq: number | null; missing: boolean; summary?: Notes; updated_at: string | null };

export type Message = {
  seq: number;
  message_id?: string;
  conversation: string;
  role: "user" | "agent";
  author: string;
  text: string;
  run_id?: string;
  fields: string[];
  at: string;
  // An agent's answer in parts, and whether it is still being written (.tmp design: answer in parts).
  // Without parts the answer is its text and the fields it wrote.
  status?: "running" | "done" | "stopped" | "failed";
  parts?: MessagePart[];
  // The reader's own rating of an agent's answer.
  rating?: "up" | "down";
};

// Parts follow the AI SDK names, so another stream format is a thin translation away.
export type MessagePart =
  | { type: "text"; id?: string; text: string }
  | { type: "reasoning"; id?: string; text: string }
  | {
      type: "tool-call";
      id: string;
      tool: string;
      state: "input-available" | "approval-requested" | "output-available" | "output-error" | "output-denied";
      input?: Record<string, unknown>;
      output?: unknown;
      error?: string;
    }
  | { type: "source"; id: string; url: string; title?: string }
  | { type: "data"; id?: string; name: string; text?: string; data: unknown }
  // In a person's message: a file they attached and a link.
  | { type: "file"; id: string; name: string; media_type: string; size: number; pasted?: boolean }
  | { type: "link"; url: string }
  // An answer of the published agent the draft changes, as the core read it.
  | { type: "quote"; id: string; quote: QuotedAnswer };

export type QuotedAnswer = { agent: string; run_id: string; question?: string; answer?: string; calls?: { id: string; tool: string; input?: unknown; output?: unknown; error?: string }[] };

// What a person sends along with the text of a message.
export type SentPart = { type: "file"; id: string } | { type: "link"; url: string } | { type: "quote"; conversation: string; run_id: string; omit: string[] };

export type UploadedFile = { id: string; name: string; kind: "image" | "text" | "pdf"; media_type: string; size: number };

// uploadFile sends one file as the body; XMLHttpRequest because fetch reports no upload progress.
export function uploadFile(objectId: string, roomId: string, file: File, onProgress: (share: number) => void, signal: AbortSignal, pasted = false): Promise<UploadedFile> {
  return new Promise((resolve, reject) => {
    const x = new XMLHttpRequest();
    x.open("POST", `${BASE}/objects/${objectId}/conversations/${roomId}/files?name=${encodeURIComponent(file.name)}${pasted ? "&pasted=1" : ""}`);
    x.setRequestHeader("X-Charter-Request", "1");
    const org = orgId();
    if (org) x.setRequestHeader("X-Charter-Org", org);
    x.setRequestHeader("Content-Type", "application/octet-stream");
    x.responseType = "json";
    x.upload.onprogress = (e) => e.lengthComputable && onProgress(e.loaded / e.total);
    x.onload = () => {
      const data = (x.response ?? {}) as Record<string, unknown>;
      if (x.status === 401) sessionEnded();
      if (x.status >= 200 && x.status < 300) resolve(data as UploadedFile);
      else reject(new ApiError(x.status, String(data.code ?? "internal"), String(data.error ?? x.statusText), data));
    };
    x.onerror = () => reject(new ApiError(0, "network", "network error"));
    x.onabort = () => reject(new DOMException("aborted", "AbortError"));
    signal.addEventListener("abort", () => x.abort(), { once: true });
    x.send(file);
  });
}

// the export of the audit log is a download, which sends no headers: the organization rides in ?org=
export const auditExportUrl = (q: URLSearchParams) => {
  const org = orgId();
  if (org) q.set("org", org);
  return `${BASE}/audit/export?${q}`;
};

// a file goes into <img> and <a download>, which send no headers: the organization rides in ?org=
export const fileUrl = (objectId: string, fileId: string) => {
  const org = orgId();
  return `${BASE}/objects/${objectId}/files/${fileId}${org ? `?org=${org}` : ""}`;
};

export type ObjectView = {
  id: string;
  agent: string;
  connection: string;
  title: string;
  attrs: Record<string, unknown>;
  state: Record<string, unknown>;
  rev: number;
  fields: Field[];
  missing: string[];
  sources: Record<string, FieldSource>;
  stage: string;
  stages: Stage[];
  transitions: Transition[];
  labels?: ObjectLabels;
  views?: ObjectViewText[];
  actions?: ObjectAction[];
  preparation?: Preparation;
  artifacts: Artifact[];
  waits: Wait[];
  members: Member[];
  conversations: Conversation[];
  // the object is the draft of a published agent, on this version of it
  base?: { agent: string; version: string };
  last_seq: number;
  created_by: string;
  archived_at?: string;
};

// The list of the chat (GET /v1/chat, spec 025). builder is the agent that writes agents, as the
// installation names it; null – none, or this person may not talk to it. agent of a draft is the agent
// whose current version was published from it.
export type Builder = { agent: string; connection: string };
export type ChatDraft = { id: string; title: string; stage: string; agent: string | null; updated_at: string };
// A thread: about a draft (object), or a talk with an agent (agent); waiting – a run of it waits for a person.
export type ChatTalk = { id: string; object?: string; agent?: string; title: string; updated_at: string; running: boolean; waiting?: boolean };
// Where a person talks to an agent and how. shadow: it answers and does nothing, why says why; closed: nothing
// can be said now – paused, stopped, no_talk (nothing starts by a message), object (it has a screen of its own).
export type TalkPlace = { connection?: string; mode?: "active" | "shadow"; why?: "shadow" | "ungranted" | "no_web"; closed?: "paused" | "stopped" | "no_talk" | "object" };
export type ChatAgent = { name: string; alias?: string; color?: string; own: boolean; talk: TalkPlace };
export type TalkView = { id: string; agent: string; connection: string; title: string; opened_by: string; running: boolean; waits: Wait[]; last_seq: number; own: boolean };
export type ChatList = { builder: Builder | null; drafts: ChatDraft[]; conversations: ChatTalk[]; agents: ChatAgent[]; next: string | null };

// The draft of a published agent (spec 025, S2): what it changes and what it stands on.
export type DraftChange = { path: string; status: "A" | "M" | "D" };
export type AgentDraft = {
  object_id: string;
  agent: string;
  base: string;
  current: string;
  stale: boolean;
  next_version: string;
  files: DraftChange[];
  conflicts: string[];
  problems: string[];
};
export type DraftFile = { path: string; status?: string; binary?: boolean; base: string | null; draft: string | null };

export const openAgentDraft = (agent: string) => api<AgentDraft>("POST", `/agents/${encodeURIComponent(agent)}/draft`);
export const agentDraft = (object: string) => api<AgentDraft>("GET", `/objects/${object}/draft`);
// DraftStep is a change of a draft: held is why it asks whatever is chosen.
export type DraftStep = { id: string; title: string; function: string; asks: boolean; important: boolean; needs: string[]; by_hand: boolean; held?: "system" | "created" | "agreement" };
export type DraftMidway = { function: string; title: string; max: number; held?: "system" | "created" | "agreement" };
export type DraftSteps = { scenarios: { name: string; steps: DraftStep[]; midway?: DraftMidway[] }[]; closed: boolean };
export const draftSteps = (object: string) => api<DraftSteps>("GET", `/objects/${object}/draft/steps`);
export const setDraftStep = (object: string, body: { scenario: string; step: string; asks?: boolean; important?: boolean }) => api<DraftSteps>("PATCH", `/objects/${object}/draft/steps`, body);
export const draftFile = (object: string, path: string) => api<DraftFile>("GET", `/objects/${object}/draft/files?path=${encodeURIComponent(path)}`);
export const rebaseDraft = (object: string) => api<AgentDraft>("POST", `/objects/${object}/draft/rebase`);
export const resolveDraft = (object: string, path: string, take: "draft" | "base") => api<AgentDraft>("POST", `/objects/${object}/draft/resolve`, { path, take });
export const resetDraft = (object: string, path?: string) => api<AgentDraft>("POST", `/objects/${object}/draft/reset`, path ? { path } : {});

export type ObjectEvent = { seq: number; type: string; data: any };

// Server-sent events over fetch, to send the CSRF header and read statuses. The stream resumes after the
// last event it saw; "reset" means events were lost and the snapshot must be read again.
// of is what the stream is of: "/objects/<id>" or "/conversations/<id>".
export function subscribe(
  of: string,
  after: number,
  on: { event: (e: ObjectEvent) => void; reset: () => void; status?: (live: boolean) => void },
): () => void {
  const ctl = new AbortController();
  let last = after;
  let delay = 500;
  const run = async () => {
    while (!ctl.signal.aborted) {
      try {
        const res = await fetch(`${BASE}${of}/events?after=${last}`, {
          headers: { ...headers(false), Accept: "text/event-stream" },
          signal: ctl.signal,
        });
        if (res.status === 401) {
          sessionEnded();
          return;
        }
        if (!res.ok || !res.body) throw new Error(`events: ${res.status}`);
        on.status?.(true);
        delay = 500;
        const reader = res.body.pipeThrough(new TextDecoderStream()).getReader();
        let buf = "";
        for (;;) {
          const { value, done } = await reader.read();
          if (done) break;
          buf += value;
          let i: number;
          while ((i = buf.indexOf("\n\n")) >= 0) {
            const block = buf.slice(0, i);
            buf = buf.slice(i + 2);
            let id = "";
            let type = "";
            let data = "";
            for (const line of block.split("\n")) {
              if (line.startsWith("id: ")) id = line.slice(4);
              else if (line.startsWith("event: ")) type = line.slice(7);
              else if (line.startsWith("data: ")) data += line.slice(6);
            }
            // reset: events were lost; end: the core closed the stream because access ended –
            // reading the snapshot again shows the login or the error
            if (type === "reset" || type === "end") {
              on.reset();
              return;
            }
            if (!type) continue;
            if (id) last = Number(id);
            on.event({ seq: last, type, data: data ? JSON.parse(data) : null });
          }
        }
      } catch {
        if (ctl.signal.aborted) return;
      }
      on.status?.(false);
      await new Promise((r) => setTimeout(r, delay));
      delay = Math.min(delay * 2, 10_000);
    }
  };
  void run();
  return () => ctl.abort();
}

// The section "Agents" (spec 012, contracts/api.md).

export type AgentsList = { agents: import("@/components/agents/types").AgentRow[]; as_of?: string };

export const agents = () => api<AgentsList>("GET", "/agents");

export const stopAgent = (name: string, reason: string, connection = "") =>
  api<{ cancelled_waits?: number; cancelled_runs?: number }>("POST", `/agents/${encodeURIComponent(name)}/stop`, { connection, reason });
export const pauseAgent = (name: string, reason: string, connection = "") =>
  api<unknown>("POST", `/agents/${encodeURIComponent(name)}/pause`, { connection, reason });
export const resumeAgent = (name: string, reason: string, connection = "") =>
  api<unknown>("POST", `/agents/${encodeURIComponent(name)}/resume`, { connection, reason });
export const transferAgent = (name: string, account: string) => api<unknown>("POST", `/agents/${encodeURIComponent(name)}/transfer`, { account });

type WaitsPage = { waits: import("@/components/agents/types").WaitRow[]; total: number; next?: string };
export const waits = (agent?: string, after?: string) => {
  const q = new URLSearchParams();
  if (agent) q.set("agent", agent);
  if (after) q.set("after", after);
  return api<WaitsPage>("GET", `/waits${q.size ? `?${q}` : ""}`);
};

// waitPages are the first pages of the waits read one after another, so a list shown past its first
// page is asked again whole; pages is how many came, next is there when more are left.
export async function waitPages(pages: number, agent?: string): Promise<WaitsPage & { pages: number }> {
  let page = await waits(agent);
  const all = [...page.waits];
  let n = 1;
  for (; n < pages && page.next; n++) {
    page = await waits(agent, page.next);
    all.push(...page.waits);
  }
  return { waits: all, total: all.length - page.waits.length + page.total, next: page.next, pages: n };
}

// One agent as its page reads it: the row of the list with the live counters of its nodes.
export type AgentPageDoc = import("@/components/agents/types").AgentRow & {
  nodes: import("@/components/agents/topo-data").Nodes & {
    scenarios: (import("@/components/agents/topo-data").Nodes["scenarios"][number] & {
      live: { run_id: string; doing: string; step: number; elapsed_s: number; cost?: number; call: { system: string; function: string } | null } | null;
    })[];
  };
};
export const agentPage = (name: string) => api<AgentPageDoc>("GET", `/agents/${encodeURIComponent(name)}`);
export const topology = (name: string) => api<import("@/components/agents/topo-data").Topology>("GET", `/agents/${encodeURIComponent(name)}/topology`);

// The access of an agent's scenarios (005): what each declared, sees, reads and misses.
type AccessDoc = {
  scenarios: { scenario: string; declared: string[]; visible: { action: string[]; loop: string[] } | string[]; read?: string[]; missing: { function: string; reason: string; hint?: string }[]; acts_without_approval?: string[] }[];
};
export async function agentAccess(name: string): Promise<import("@/components/agents/topo-data").ScenarioAccess[]> {
  const doc = await api<AccessDoc>("GET", `/integrations/access?agent=${encodeURIComponent(name)}`);
  return doc.scenarios.map((s) => ({
    ...s,
    visible: Array.isArray(s.visible) ? s.visible : [...s.visible.action, ...s.visible.loop],
    read: s.read ?? [],
  }));
}

// The objects of an agent, the most recently changed first; stage narrows them to one stage (012).
export const agentObjects = (agent: string, stage?: string) =>
  api<{ objects: import("@/components/agents/topo-data").ObjectRow[] }>(
    "GET",
    `/agents/${encodeURIComponent(agent)}/objects?limit=100${stage ? `&stage=${encodeURIComponent(stage)}` : ""}`,
  ).then((r) => r.objects ?? []);
// The life of the object of an agent over a period.
export const agentFlow = (agent: string, period: "24h" | "7d" | "30d") =>
  api<import("@/components/agents/topo-data").FlowData & { period: string }>("GET", `/agents/${encodeURIComponent(agent)}/flow?period=${period}`);

export const patchAgent = (name: string, body: { alias?: string | null; color?: string | null; visible_to?: "owner" | "org" | "installation" }) =>
  api<import("@/components/agents/types").AgentRow>("PATCH", `/agents/${encodeURIComponent(name)}`, body);

// The versions of an agent with what each changed, and the files of one: a list, or one with its content.
export const agentVersions = (agent: string) =>
  api<{ versions: import("@/components/agents/topo-data").VersionRow[]; total: number }>("GET", `/agents/${encodeURIComponent(agent)}/versions`);
export const versionFiles = (agent: string, version: string) =>
  api<{ files: import("@/components/agents/topo-data").PackageFile[] }>("GET", `/agents/${encodeURIComponent(agent)}/versions/${encodeURIComponent(version)}/files`).then((r) => r.files);
export const versionFile = (agent: string, version: string, path: string) =>
  api<import("@/components/agents/topo-data").PackageFile>(
    "GET",
    `/agents/${encodeURIComponent(agent)}/versions/${encodeURIComponent(version)}/files?path=${encodeURIComponent(path)}`,
  );

// FoundObject is an object the search of the core found (GET /v1/search, spec 018).
export type FoundObject = { id: string; agent: string; key: string; title: string; stage: string; updated_at: string; archived: boolean };

// FoundRun is a run the search found; match says by what.
export type FoundRun = {
  id: string;
  agent: string;
  scenario: string;
  state: string;
  status: string;
  received_at: string;
  object_key: string;
  error: string;
  match: "id" | "object_key" | "delivery_id" | "trace_id" | "error";
};

export type Found = { objects: FoundObject[]; runs: FoundRun[] };

// search asks the core for what the person sees by a query, one kind at a time (spec 018): a slow
// search of runs does not hold the objects back.
export const search = <K extends keyof Found>(kind: K, q: string, signal?: AbortSignal) =>
  api<Partial<Found>>("GET", `/search?kinds=${kind}&q=${encodeURIComponent(q)}`, undefined, { signal }).then((r) => (r[kind] ?? []) as Found[K]);

// objectView reads one object (its snapshot) – for a look at it, not to open it.
export const objectView = (id: string, signal?: AbortSignal) => api<ObjectView>("GET", `/objects/${encodeURIComponent(id)}`, undefined, { signal });

// Webhooks of an agent (026): the addresses other systems send events to, with what came.
export type WebhookMode = "header" | "signature" | "url";
export type WebhookEvent = {
  id: string;
  at: string;
  // trial and sample are of a draft: tried on it, or kept while it makes no package
  outcome: "accepted" | "duplicate" | "filtered" | "rejected" | "held" | "trial" | "sample";
  reason?: string;
  detail?: string;
  object_key?: string;
  sender?: string;
  runs: string[];
  trials?: string[];
  body_bytes: number;
  has_body: boolean;
  replay_of?: string;
};
export type WebhookItem = {
  connection: string;
  source: string;
  state: "no_key" | "waiting" | "ok" | "rejected" | "held" | "unused";
  id: string | null;
  url?: string;
  key: { mode: WebhookMode; set_by?: string; set_at: string; last_used_at: string | null } | null;
  last_refused_at: string | null;
  dropped_at: string | null;
  last_event: WebhookEvent | null;
  event: { input: Record<string, unknown> } | null;
  input_schema?: unknown;
  warnings: string[];
};
// The key comes in this answer only.
export type IssuedKey = { id: string; mode: WebhookMode; url: string; key?: string };
// Of is whose connections they are: an agent, or the draft (object) of one that is not published yet.
// functions and scenario ask for a system the draft does not name yet (030)
export type Of = { agent: string; object?: string; functions?: string[]; scenario?: string };
const ofQuery = (of: Of, more = "") => (of.object ? `?object=${of.object}${more && `&${more}`}` : more && `?${more}`);
const hookPath = (of: Of, w: { connection: string; source: string }, tail: string, more?: string) =>
  `/agents/${encodeURIComponent(of.agent)}/webhooks/${encodeURIComponent(w.connection)}/${encodeURIComponent(w.source)}${tail}${ofQuery(of, more)}`;
export const agentWebhooks = (of: Of) => api<{ items: WebhookItem[]; modes: WebhookMode[] }>("GET", `/agents/${encodeURIComponent(of.agent)}/webhooks${ofQuery(of)}`);
export const putWebhookKey = (of: Of, w: WebhookItem, mode: WebhookMode, secret?: string) =>
  api<IssuedKey>("PUT", hookPath(of, w, "/key"), { mode, replaces: w.key?.set_at ?? null, secret });
export const deleteWebhookKey = (of: Of, w: WebhookItem) => api<void>("DELETE", hookPath(of, w, "/key"));
export const webhookEvents = (of: Of, w: WebhookItem) => api<{ items: WebhookEvent[] }>("GET", hookPath(of, w, "/events", "limit=8")).then((r) => r.items);
export const replayWebhookEvent = (of: Of, w: WebhookItem, event: string) =>
  api<unknown>("POST", hookPath(of, w, `/events/${event}/replay`), { request_id: crypto.randomUUID() }).then(() => undefined);
export const clearWebhookEvents = (of: Of, w: WebhookItem) => api<void>("DELETE", hookPath(of, w, "/events"));
// What the draft would do on an event; the core tells it to the creator of the draft alone.
export type TrialResult = {
  id: string;
  state: "queued" | "running" | "done" | "failed";
  reason?: string;
  detail?: string;
  answer?: string;
  result?: { problem?: string; action: boolean; action_args?: unknown };
};
export const webhookTrials = (of: Of, w: { connection: string; source: string }, event: string) =>
  api<{ results?: TrialResult[] }>("GET", hookPath(of, w, `/events/${event}`)).then((r) => r.results ?? []);

// The cases of an agent or of its draft, tried without any action (025, story 5).
export type Example = {
  scenario: string;
  title?: string;
  connection: string;
  case: string;
  input: unknown;
  expects: { check: string; pass?: boolean; detail?: string }[];
  // why it runs in agentctl eval only
  unfit?: "stand" | "object";
  last?: {
    id: string;
    state: "queued" | "running" | "done" | "failed";
    reason?: string;
    detail?: string;
    answer?: string;
    result?: { output?: unknown; problem?: string; action: boolean; action_args?: unknown };
    // the draft has changed since
    stale?: boolean;
    // the action a run would go on to
    tool?: string;
  };
};
export type ExampleList = { can_try: boolean; items: Example[] };
export const agentExamples = (name: string) => api<ExampleList>("GET", `/agents/${encodeURIComponent(name)}/examples`);
export const draftExamples = (object: string) => api<ExampleList>("GET", `/objects/${object}/draft/examples`);
export const tryAgent = (name: string, x: Example) => api<{ id: string }>("POST", `/agents/${encodeURIComponent(name)}/trials`, { scenario: x.scenario, case: x.case });
export const tryDraft = (object: string, x: Example) => api<{ id: string }>("POST", `/objects/${object}/draft/trials`, { scenario: x.scenario, case: x.case });

// Settings of an agent (026): how its connections run, and a change of the package shown before it is made.
export type SettingsConnection = {
  name: string;
  declared: string;
  effective: "active" | "shadow" | "ungranted" | "paused";
  pending: string[];
  version?: string;
  off_by_owner: boolean;
  granted: boolean;
  shadow_channel: { value: string; allowed: boolean } | null;
  needs: SettingsNeed[];
  // what the connection may do, as the version says: what starts it and what it does
  surface?: { actions: { function: string; approval: boolean; distinct_approver: boolean }[]; sources: { source: string; kind: string }[]; schedules: { scenario: string; cron: string }[] } | null;
};
export type SettingsNeed = { connection: string; kind: string; name: string; reason?: string; ask?: string };
// who sees the agent in the chat besides its owner and the administrators; the people a source names narrow it
export type WebAccess = {
  visible_to: "owner" | "org" | "installation";
  sources: { connection: string; source: string; users: string[]; groups: string[] }[];
  // a connection with a chat was turned on: until then nobody but the owner sees the agent
  live: boolean;
};
export type AgentSettings = {
  // absent from an older core
  access?: WebAccess;
  version: string;
  editable: { code: string; message: string } | null;
  live_by: "owner" | "admin";
  connections: SettingsConnection[];
};
export type SettingChange = { connection: string; field: "status" | "channels.shadow"; value: string };
export type SettingsPlan = {
  base: string;
  version: string | null;
  files: { path: string; line: number; before: string | null; after: string }[];
  effects: { connection: string; from: string; to: string; takes: string[] }[];
  needs: SettingsNeed[];
  warnings: string[];
  digest: string;
  problem: { code: string; message: string; problems: string[] } | null;
};
const agentPath = (name: string) => `/agents/${encodeURIComponent(name)}`;
export const agentSettings = (name: string) => api<AgentSettings>("GET", `${agentPath(name)}/settings`);
export const previewSettings = (name: string, base: string, changes: SettingChange[]) => api<SettingsPlan>("POST", `${agentPath(name)}/settings/preview`, { base, changes });
export const saveSettings = (name: string, base: string, changes: SettingChange[], digest: string) =>
  api<{ version: string | null; problem: { code: string; message: string } | null }>("POST", `${agentPath(name)}/settings`, { base, changes, digest });
// The channel the code went to: "@me" asks for the direct messages with the caller, whose id comes back.
// channel is a link, a name, an id or "@me"; confirmed – the right is there already and no code went out. object: of a draft.
// waiting – a code sent before is still good.
export type PlaceAsked = { channel: string; title: string; confirmed?: boolean; waiting?: boolean };
const ofDraft = (object?: string) => (object ? `?object=${object}` : "");
export const sendPlaceCode = (name: string, channel: string, object?: string) => api<PlaceAsked>("POST", `${agentPath(name)}/channels${ofDraft(object)}`, { channel });
// lookPlace says what a link or a name leads to and sends nothing.
export const lookPlace = (name: string, channel: string, object?: string) => api<PlaceAsked>("POST", `${agentPath(name)}/channels${ofDraft(object)}`, { channel, check: true });
export const confirmPlace = (name: string, channel: string, code: string, object?: string) => api<unknown>("POST", `${agentPath(name)}/channels/confirm${ofDraft(object)}`, { channel, code }).then(() => undefined);

// Integrations of an agent (019): the systems its package reads, with the access the owner entered.
export type IntegrationRight = { host: string; path: string; text: string; label?: string; change?: "added" | "removed" };
export type IntegrationItem = {
  name: string;
  title: string;
  state: "no_access" | "needs_consent" | "refused" | "broken" | "ok";
  origin?: string;
  domain?: string;
  rights: IntegrationRight[];
  visible_to: string[];
  hint: string;
  host_domain?: string;
  fields: { name: string; label?: string; secret: boolean }[];
  ops_digest: string;
  checked_at?: string;
  check_reason?: string;
  canary?: IntegrationCanary;
};
// The last run of the canaries of the published version: ok, fails in a row, what they found without values.
export type IntegrationCanary = {
  ok: boolean | null;
  fails: number;
  broken: boolean;
  problems: { canary: string; reason: string; path?: string }[];
  checked_at?: string;
  version: string;
};
export type AccessResult = { state: "ok" | "refused"; origin: string; domain: string; check: { ok: boolean; status: number; reason: string } };
const accessPath = (agent: string, integration: string) => `/accesses/${encodeURIComponent(agent)}/${encodeURIComponent(integration)}`;
export const agentIntegrations = (name: string) => api<IntegrationItem[]>("GET", `/agents/${encodeURIComponent(name)}/integrations`);
export const previewAccess = (of: Of, integration: string) => api<IntegrationItem>("GET", `${accessPath(of.agent, integration)}/preview${ofQuery(of)}`);
export const putAccess = (agent: string, integration: string, body: { url: string; fields: Record<string, string>; ops_digest: string; object?: string }) =>
  api<AccessResult>("PUT", accessPath(agent, integration), body);
export const deleteAccess = (agent: string, integration: string, object?: string) => api<void>("DELETE", accessPath(agent, integration) + ofQuery({ agent, object }));
export const checkAccess = (agent: string, integration: string, object?: string) => api<AccessResult>("POST", `${accessPath(agent, integration)}/check${ofQuery({ agent, object })}`);
// a system of the installation an agent works in with the key of its owner (027)
export type SystemFunction = {
  name: string;
  title: string;
  effect: "read" | "change";
  undo: boolean;
  // only the server of the system names it; words are its own
  listed?: boolean;
  words?: string;
  state: "ok" | "needs_consent" | "changed" | "forbidden";
  reason?: string;
  mode?: "approval" | "auto";
  auto_allowed: boolean;
  auto_reason?: string;
  // it is a message: without asking it goes only to whom the owner names
  needs_recipient?: boolean;
  recipient?: { arg: string; value: string; title: string };
  // it is off for every agent of the owner, whatever is agreed here (038)
  off?: "owner" | "new" | "organization";
  // where the target of a change without asking comes from
  origins?: string[];
  // what the core sends itself, and the names of what the agent gets of the answer
  request?: string;
  answer?: string[];
};
export type SystemItem = {
  kind: "system";
  name: string;
  title: string;
  state: "ok" | "no_access" | "revoked" | "refused";
  acts_as?: string;
  address?: string;
  addresses: string[];
  // the owner enters the address of their system
  own_address?: boolean;
  hint?: string;
  fields: { name: string; label?: string; secret: boolean }[];
  shared_with_live?: boolean;
  digest?: string;
  checked_at?: string;
  // why people stopped the system here; absent – it works
  stopped?: string;
  // the key is of another account than the one agreed for: the owner agrees anew
  held_reason?: string;
  // the key of the owner it works with; only they see it
  key?: { id: string; name: string };
  // the system takes the key of one person here, and somebody else has one
  taken?: boolean;
  // an administrator added the system: where the key goes, and who added it
  server?: string;
  added_by?: string;
  // its server did not show that it looks at keys
  unproved?: boolean;
  // nobody enters a key there: everybody acts as one account
  keyless?: boolean;
  // the person may sign in on the page of the service instead of pasting a key
  sign_in?: SignInWay;
  // the package of the agent describes the system: its key is of this agent alone and has no name
  own?: boolean;
  // the owner was removed from the organization and the key was erased
  owner_left?: boolean;
  // what is allowed more than before works once every connection of the agent runs its latest version
  waits?: boolean;
  // the latest version asks for nothing there, the key is still kept
  unused?: boolean;
  // where the core writes the system in the draft once it is agreed to
  placement?: { scenario: string; files: string[] };
  functions: SystemFunction[];
};
const systemPath = (of: Of, name: string, tail = "") => `/agents/${encodeURIComponent(of.agent)}/systems/${encodeURIComponent(name)}${tail}${ofQuery(of, wished(of))}`;
const wished = (of: Of) =>
  of.functions?.length ? `functions=${of.functions.map(encodeURIComponent).join(",")}${of.scenario ? `&scenario=${encodeURIComponent(of.scenario)}` : ""}` : "";
export type CatalogSystem = {
  name: string;
  title: string;
  // what kind of system it is and one line of what agents do there, when the installation says
  category?: string;
  about?: string;
  stopped?: boolean;
  stopped_reason?: string;
  // the functions the server shows are of the system too
  all_tools?: boolean;
  taken?: boolean;
  // nobody enters a key there: everybody acts as one account
  keyless?: boolean;
  // the person may sign in on the page of the service instead of pasting a key
  sign_in?: SignInWay;
  // organization – an administrator added it by its address; the rest is only of such a system
  source?: "file" | "organization";
  server?: string;
  added_by?: string;
  keys?: "one" | "each";
  // an administrator said whose keys it takes
  keys_asked?: boolean;
  proof?: "list" | "function" | "none";
  addresses: string[];
  own_address?: boolean;
  hint?: string;
  fields: { name: string; label?: string; secret: boolean }[];
  functions: { name: string; title: string; effect: "read" | "change"; allowed: boolean; reason?: string; listed?: boolean; words?: string }[];
};
export const catalogSystems = () => api<{ items: CatalogSystem[] }>("GET", "/systems");
export const agentSystems = (of: Of) => api<{ items: SystemItem[] }>("GET", `/agents/${encodeURIComponent(of.agent)}/systems${ofQuery(of)}`);
export const agentSystem = (of: Of, name: string) => api<SystemItem>("GET", systemPath(of, name));
// The key of an agent: one the person has, or a new one with the name they give it.
export type KeyGiven = ({ key: string } | { name?: string; address: string; fields: Record<string, string> } | { name?: string; sign_in: string }) & { account?: "same" | "other" };
export const putSystem = (of: Of, name: string, body: KeyGiven) => api<SystemItem>("PUT", systemPath(of, name), body);
export const agreeSystem = (of: Of, name: string, body: { digest: string; functions: Record<string, SystemChoice> }) =>
  api<SystemItem>("POST", systemPath(of, name, "/consent"), body);
export type SystemChoice = { mode?: "approval" | "auto"; recipient?: string; when?: string };
export const checkSystem = (of: Of, name: string) => api<SystemItem>("POST", systemPath(of, name, "/check"));
// What came of reading a system the draft describes: an outcome for each function, names of fields and no value. fix is
// the scenario that mends the description.
export type SystemCall = { function: string; outcome: string; statuses: number[]; missing?: string[]; ambiguous?: string[]; records?: number; of?: string };
export type SystemFix = { scenario: string; label: string; rev: number; to?: string };
export type SystemTried = { state: string; calls: SystemCall[]; fix?: SystemFix };
// startFix mends the description of a system, and the preparation of the agent goes on after it when there is one.
export const startFix = (object: string, f: SystemFix) =>
  f.to ? api<unknown>("POST", `/objects/${object}/prepare`, { to: f.to, first: f.scenario }) : api<unknown>("POST", `/objects/${object}/runs`, { scenario: f.scenario, rev: f.rev });
export const trySystem = (of: Of, name: string) => api<SystemTried>("POST", systemPath(of, name, "/try"));
export const deleteSystem = (of: Of, name: string) => api<void>("DELETE", systemPath(of, name));
// What reads the links a person sends (028, 037): one of their keys for each address of a system. choose – they have
// several and said nothing yet.
export type LinkReads = { address: string; state: "ok" | "refused" | "choose" | "no_key"; key?: { id: string; name: string } };
export type LinkItem = Pick<SystemItem, "name" | "title" | "stopped" | "hint" | "fields" | "addresses"> & { reads: LinkReads[] };
const mine = (name: string) => `/me/systems/${encodeURIComponent(name)}`;
export const mySystems = () => api<{ items: LinkItem[] }>("GET", "/me/systems").then((r) => r.items);
export const mySystem = (name: string) => api<LinkItem>("GET", mine(name));
export const putMySystem = (name: string, key: string) => api<LinkItem>("PUT", mine(name), { key });
export const consentAccess = (agent: string, integration: string, ops_digest: string, object?: string) =>
  api<void>("POST", `${accessPath(agent, integration)}/consent`, { ops_digest, object });
