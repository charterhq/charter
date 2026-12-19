import type { AgentRow } from "@/components/agents/types";

// agentFields are what an agent is found by, the weightiest first: its alias, its package name, its
// description – the same in the palette and in the box.
export const agentFields = (a: Pick<AgentRow, "alias" | "name" | "description">) => [a.alias, a.name, a.description ?? ""];
