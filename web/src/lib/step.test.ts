import assert from "node:assert/strict";
import { test } from "node:test";
import type { Message } from "./api.ts";
import { callsOf, lastAnswer, stepOf, type StepFacts } from "./step.ts";

const all: StepFacts = { waits: true, preparing: true, questions: true, answering: true, connect: "system jira", offer: "c1", blocked: true, open: true };

test("one step at a time, in this order", () => {
  const rest = { ...all };
  const seen = [stepOf(rest)];
  for (const [k, off] of [["waits", false], ["preparing", false], ["questions", false], ["connect", undefined], ["answering", false], ["offer", undefined], ["blocked", false], ["open", false]] as const) {
    Object.assign(rest, { [k]: off });
    seen.push(stepOf(rest));
  }
  assert.deepEqual(seen, [
    { kind: "confirm" },
    { kind: "preparing" },
    { kind: "answering" },
    { kind: "connect", id: "system jira" },
    { kind: "answering" },
    { kind: "offer", id: "c1" },
    { kind: "blocked" },
    { kind: "move" },
    { kind: "none" },
  ]);
});

test("the questions of the preparation come before what the answer offers", () => {
  assert.deepEqual(stepOf({ ...all, waits: false, preparing: false, answering: false }), { kind: "questions" });
});

const m = (role: "user" | "agent", parts: unknown[] = []) => ({ role, parts }) as unknown as Message;

test("an answer is the last one until the person writes after it", () => {
  const answer = m("agent");
  assert.equal(lastAnswer([m("user"), answer]), answer);
  assert.equal(lastAnswer([answer, m("user")]), undefined);
  assert.equal(lastAnswer([]), undefined);
});

test("a call that failed offers nothing", () => {
  const ok = { type: "tool-call", id: "a", tool: "start", state: "input-available" };
  assert.deepEqual(callsOf(m("agent", [{ type: "text", text: "x" }, ok, { ...ok, id: "b", error: "no" }, { ...ok, id: "c", tool: "other" }]), "start"), [ok]);
  assert.deepEqual(callsOf(undefined, "start"), []);
});
