import type { Message, MessagePart } from "./api";

// The one next step of a draft: whose button is the main one on the screen (032). Every button that moves the
// draft on takes its looks from here, so two of them never call at once.

export type Step =
  | { kind: "confirm" | "preparing" | "questions" | "answering" | "blocked" | "move" | "none" }
  // connect: the first connection of the last answer still to make; offer: what it offers to start or to look at
  | { kind: "connect" | "offer"; id: string };

export type StepFacts = {
  // a decision waits for people
  waits: boolean;
  preparing: boolean;
  // the preparation asks what only the person knows
  questions: boolean;
  // the agent writes its answer
  answering: boolean;
  // of the last answer of the thread, nobody wrote after it
  connect?: string;
  offer?: string;
  // the preparation came to its end and something holds the transition
  blocked: boolean;
  // the transition can start now
  open: boolean;
};

export function stepOf(f: StepFacts): Step {
  if (f.waits) return { kind: "confirm" };
  if (f.preparing) return { kind: "preparing" };
  // what they write to the agent may be the answer: the card gives way until it is read
  if (f.questions) return { kind: f.answering ? "answering" : "questions" };
  // the card of a connection stands before the words of the answer are written
  if (f.connect) return { kind: "connect", id: f.connect };
  if (f.answering) return { kind: "answering" };
  if (f.offer) return { kind: "offer", id: f.offer };
  if (f.blocked) return { kind: "blocked" };
  return { kind: f.open ? "move" : "none" };
}

// lastAnswer is the answer the person has before them; nothing once they wrote after it.
export function lastAnswer(messages: Message[]): Message | undefined {
  const m = messages.at(-1);
  return m?.role === "agent" ? m : undefined;
}

type Call = Extract<MessagePart, { type: "tool-call" }>;

// callsOf are the calls of a tool in an answer that did not fail.
export const callsOf = (m: Message | undefined, tool: string): Call[] => (m?.parts ?? []).filter((p): p is Call => p.type === "tool-call" && p.tool === tool && !p.error);
