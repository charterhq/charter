import { useSyncExternalStore } from "react";
import { api } from "./api";

// Entitlements are what the installation lets the signed-in person do now (GET /v1/entitlements,
// spec 021). The core decides; the UI only shows what is not available and why.
export type EntitlementReason = "disabled" | "admin_only" | "limit" | "org_state";
export type Period = "day" | "month";
export type Limit = { limit: number; period: Period | null; per: string };
export type Entitlement = {
  name: string;
  kind: "switch" | "gauge" | "meter";
  title: string;
  allowed: boolean;
  reason: EntitlementReason | null;
  source: "resolver" | "admin" | null;
  limits: (Limit & { used: number | null; source: "resolver" | "admin" })[];
  // what a limit of the name may be counted over and for
  periods: Period[];
  pers: string[];
};

// An override is what the admin of the organization set on a name: it only restricts.
export type Override = { name: string; enabled: boolean; admin_only: boolean; limits: Limit[]; set_by: string | null; set_at: string };

// entitlementsNow is the list as the core answers it now, for the screen of the platform.
export async function entitlementsNow(): Promise<Entitlement[]> {
  return (await api<{ entitlements: Entitlement[] }>("GET", "/entitlements")).entitlements;
}

export async function overrides(): Promise<Override[]> {
  return api<Override[]>("GET", "/entitlements/overrides");
}

// putOverride replaces the override of name whole.
export async function putOverride(name: string, o: Pick<Override, "enabled" | "admin_only" | "limits">): Promise<Override> {
  return api<Override>("PUT", `/entitlements/overrides/${encodeURIComponent(name)}`, o);
}

export async function deleteOverride(name: string): Promise<void> {
  await api("DELETE", `/entitlements/overrides/${encodeURIComponent(name)}`);
}

// The organization of the signed-in person and the state it acts in.
export type Organization = {
  id: string | null;
  name: string;
  state: "active" | "read_only" | "stopped";
  effective_state: "active" | "read_only" | "stopped";
  state_source: "admin" | "resolver" | null;
  reason: string | null;
};

let byName = new Map<string, Entitlement>();
let org: Organization | undefined;
const listeners = new Set<() => void>();

function emit() {
  for (const l of listeners) l();
}

// loadEntitlements reads them again; the store calls it with /me, so the first screen knows them.
export async function loadEntitlements(): Promise<void> {
  try {
    const { entitlements, organization } = await api<{ entitlements: Entitlement[]; organization?: Organization }>("GET", "/entitlements");
    byName = new Map(entitlements.map((e) => [e.name, e]));
    org = organization;
  } catch {
    // a core before entitlements, or a caller that reads none: everything stays allowed, the core
    // still refuses what it refuses
    byName = new Map();
    org = undefined;
  }
  emit();
}

// allowedNow says whether name is allowed by what the core said last; unknown names are allowed.
export function allowedNow(name: string): { allowed: boolean; reason: EntitlementReason | null } {
  const e = byName.get(name);
  return e ? { allowed: e.allowed, reason: e.reason } : { allowed: true, reason: null };
}

function subscribe(l: () => void) {
  listeners.add(l);
  return () => listeners.delete(l);
}

// useEntitlement is allowedNow that re-renders when the core says something new; limit is the first
// limit with what it uses, for "7 of 20".
export function useEntitlement(name: string) {
  const e = useSyncExternalStore(subscribe, () => byName.get(name));
  const limit = e?.limits.find((l) => l.used !== null) ?? null;
  return e ? { allowed: e.allowed, reason: e.reason, limit } : { allowed: true, reason: null as EntitlementReason | null, limit: null };
}

// useOrganization is the organization as the core said last; undefined before it said.
export function useOrganization(): Organization | undefined {
  return useSyncExternalStore(subscribe, () => org);
}
