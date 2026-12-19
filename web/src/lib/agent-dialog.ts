import { useSyncExternalStore } from "react";
import type { DialogKind } from "@/components/agents/AgentParts";

// The dialog of an agent asked from anywhere – the menu of a card, the palette: pause, stop, start,
// alias and colour, transfer. One host in the app draws it (AgentDialogHost); kind null while it closes,
// so it fades out whole.

export type AgentDialog = { name: string; kind: DialogKind | null };

let current: AgentDialog | undefined;
const listeners = new Set<() => void>();
const subscribe = (f: () => void) => {
  listeners.add(f);
  return () => listeners.delete(f);
};

export function openAgentDialog(name: string, kind: DialogKind) {
  current = { name, kind };
  listeners.forEach((f) => f());
}

export function closeAgentDialog() {
  if (!current) return;
  current = { ...current, kind: null };
  listeners.forEach((f) => f());
}

export function useAgentDialog(): AgentDialog | undefined {
  return useSyncExternalStore(subscribe, () => current);
}
