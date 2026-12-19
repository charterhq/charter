import { test } from "node:test";
import assert from "node:assert/strict";
import { parse, splitTab } from "./parse.ts";

const agents = [
  { name: "agent-07", alias: "Ticket Sorter" },
  { name: "alert-triage", alias: "" },
];

test("the tab of an agent at the end of a query, in both languages", () => {
  assert.deepEqual(splitTab("ticket-triage версии"), { rest: "ticket-triage", tab: "versions" });
  assert.deepEqual(splitTab("ticket sorter vers"), { rest: "ticket sorter", tab: "versions" });
  assert.deepEqual(splitTab("qa обз"), { rest: "qa", tab: "overview" });
  assert.deepEqual(splitTab("alert-triage objects"), { rest: "alert-triage", tab: "objects" });
});

test("a lone word or a short one is no tab", () => {
  assert.deepEqual(splitTab("versions"), { rest: "versions" });
  assert.deepEqual(splitTab("agent ve"), { rest: "agent ve" });
  assert.deepEqual(splitTab("agent-07"), { rest: "agent-07" });
});

test("a state of agents in both languages, with endings and fillers", () => {
  for (const [q, state] of [
    ["сломан", "broken"],
    ["сломаны", "broken"],
    ["broken", "broken"],
    ["на паузе", "paused"],
    ["paused", "paused"],
    ["ждут", "waiting"],
    ["work", "working"],
    ["остановлены", "stopped"],
    ["спит", "idle"],
  ] as const)
    assert.deepEqual(parse(q), [{ kind: "state", state }], q);
});

test("one or two letters are no state", () => {
  assert.deepEqual(parse("w"), []);
  assert.deepEqual(parse("wo"), []);
  assert.deepEqual(parse("agent-07"), []);
});

test("the journal with errors, an agent and a period", () => {
  assert.deepEqual(parse("ошибки за час"), [{ kind: "journal", error: true, period: "1h" }]);
  assert.deepEqual(parse("ошибки agent-07 7d", agents), [{ kind: "journal", error: true, period: "7d", agent: "agent-07" }]);
  assert.deepEqual(parse("прогоны ticket sorter за неделю", agents), [{ kind: "journal", error: false, period: "7d", agent: "agent-07" }]);
  assert.deepEqual(parse("failed 24h"), [{ kind: "journal", error: true, period: "24h" }]);
  assert.deepEqual(parse("errors alert-triage 15 min", agents), [{ kind: "journal", error: true, period: "15m", agent: "alert-triage" }]);
  assert.deepEqual(parse("runs 30 дней"), [{ kind: "journal", error: false, period: "30d" }]);
  assert.deepEqual(parse("ошибки"), [{ kind: "journal", error: true }]);
});

test("a pasted id, in any case, wherever it stands", () => {
  const id = "84B83D43-BAE2-4109-BB0A-AC20DBB0F238";
  assert.deepEqual(parse(id), [{ kind: "uuid", id: id.toLowerCase() }]);
  assert.deepEqual(parse(`run ${id} failed`), [{ kind: "uuid", id: id.toLowerCase() }]);
  assert.deepEqual(parse("84b83d43-bae2-4109"), []);
});
