import { useSyncExternalStore } from "react";
import { api } from "./api";

// Entitlements are what the installation lets the signed-in person do now (GET /v1/entitlements,
// spec 021). The core decides; the UI only shows what is not available and why.
export type EntitlementReason = "disabled" | "limit" | "org_state";
export type Entitlement = {
  name: string;
  kind: "switch" | "gauge" | "meter";
  title: string;
  allowed: boolean;
  reason: EntitlementReason | null;
  source: "resolver" | "admin" | null;
  limits: { limit: number; used: number | null; period: "day" | "month" | null; per: string }[];
};

let byName = new Map<string, Entitlement>();
const listeners = new Set<() => void>();

function emit() {
  for (const l of listeners) l();
}

// loadEntitlements reads them again; the store calls it with /me, so the first screen knows them.
export async function loadEntitlements(): Promise<void> {
  try {
    const { entitlements } = await api<{ entitlements: Entitlement[] }>("GET", "/entitlements");
    byName = new Map(entitlements.map((e) => [e.name, e]));
  } catch {
    // a core before entitlements, or a caller that reads none: everything stays allowed, the core
    // still refuses what it refuses
    byName = new Map();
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
