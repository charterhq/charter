import { api, auditExportUrl } from "./api";

// The members of an organization (its administrators) and the organizations of the installation (its
// operator), spec 022.

export type Role = "admin" | "member";
export type Member = { account: string; username: string; name: string; role: Role; joined_at: string };
export type OrgState = "active" | "read_only" | "stopped";
export type OrgRow = { id: string; name: string; slug: string; state: OrgState; members: number; agents: number; runs_30d: number };
// a person at the login of the installation: the core takes the issuer of its login
export type Person = { username: string; subject: string };

export async function members(): Promise<Member[]> {
  return (await api<{ members: Member[] }>("GET", "/organization/members")).members;
}

// TransferTarget is a member an administrator can hand an agent to.
export type TransferTarget = { id: string; username: string; name: string };
export async function transferTargets(): Promise<TransferTarget[]> {
  return (await members()).map((m) => ({ id: m.account, username: m.username, name: m.name }));
}

export const addMember = (p: Person, role: Role) => api<void>("POST", "/organization/members", { ...p, role });
export const setRole = (account: string, role: Role) => api<void>("PUT", `/organization/members/${account}`, { role });
export const removeMember = (account: string) => api<void>("DELETE", `/organization/members/${account}`);

export async function organizations(): Promise<OrgRow[]> {
  return (await api<{ organizations: OrgRow[] }>("GET", "/operator/organizations")).organizations;
}

export const createOrganization = (name: string, slug: string, admin: Person) =>
  api<{ id: string }>("POST", "/operator/organizations", { name, slug, admin });

export const setOrgState = (id: string, state: OrgState, reason: string) =>
  api<unknown>("PUT", `/operator/organizations/${id}/state`, { state, reason });

// A row of the audit log (spec 022): who did what; names are read from the accounts of now.
export type AuditRow = {
  id: number;
  at: string;
  actor_kind: "person" | "agent" | "token" | "operator" | "system";
  actor_account: string | null;
  actor_name: string;
  actor_token: string;
  on_behalf_account: string | null;
  on_behalf_name: string;
  agent: string;
  run_id: string | null;
  action: string;
  target: string;
  outcome: "ok" | "denied";
  source: "ui" | "api" | "cli" | "chat" | "schedule" | "system";
  details: Record<string, unknown>;
};
export type AuditFilter = { from?: string; action?: string; outcome?: string };

const auditQuery = (f: AuditFilter) => {
  const q = new URLSearchParams();
  for (const [k, v] of Object.entries(f)) if (v) q.set(k, v);
  return q;
};

export async function auditLog(f: AuditFilter, cursor?: string): Promise<{ items: AuditRow[]; next: string | null }> {
  const q = auditQuery(f);
  q.set("limit", "50");
  if (cursor) q.set("cursor", cursor);
  return api<{ items: AuditRow[]; next: string | null }>("GET", `/audit?${q}`);
}

export const auditExport = (f: AuditFilter) => auditExportUrl(auditQuery(f));
