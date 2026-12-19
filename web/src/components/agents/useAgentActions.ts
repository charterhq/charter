import { useMemo } from "react";
import { useToastStack } from "../arc/toast-stack/toast-stack";
import type { AgentActions } from "./AgentParts";
import { useT } from "@/i18n";
import { refresh } from "@/lib/agents-store";
import { grantLive, patchAgent, pauseAgent, resumeAgent, revokeLive, stopAgent, transferAgent } from "@/lib/api";

// useAgentActions are what the dialogs of one agent do, the same from its page, the menu of its card and
// the palette: each answers with a toast and asks the agents again, so the cube shows the new state.
// people name the account an agent is transferred to.
export function useAgentActions(name: string | undefined, people: { id: string; username: string }[]): AgentActions | undefined {
  const u = useT().agentUi;
  const { toast } = useToastStack();
  return useMemo(() => {
    if (!name) return undefined;
    const done = (title: string) => {
      toast({ type: "success", title });
      refresh();
    };
    return {
      pause: async (reason) => {
        await pauseAgent(name, reason);
        done(u.done.paused);
      },
      stop: async (reason) => {
        const r = await stopAgent(name, reason);
        done(u.done.stopped(r.cancelled_waits ?? 0, r.cancelled_runs ?? 0));
      },
      start: async (reason) => {
        await resumeAgent(name, reason);
        done(u.done.started);
      },
      transfer: async (account) => {
        await transferAgent(name, account);
        done(u.done.transferred(people.find((p) => p.id === account)?.username ?? account));
      },
      grant: async (c) => {
        await grantLive(name, c.name, c.pending?.version ?? c.version, c.reply_redirect ?? true);
        done(u.done.granted(c.name));
      },
      revoke: async (c) => done(u.done.revoked(c.name, (await revokeLive(name, c.name)).cancelled_waits ?? 0)),
      settings: async (alias, color) => {
        await patchAgent(name, { alias, color });
        done(u.done.saved);
      },
    } satisfies AgentActions;
  }, [name, people, toast, u]);
}

// accountsToTransfer are the people an agent can be handed to: accounts that are not services.
export const accountsToTransfer = (people: { id: string; username: string; name?: string; service?: boolean }[]) =>
  people.filter((p) => !p.service).map((p) => ({ id: p.id, username: p.username, name: p.name || p.username }));
