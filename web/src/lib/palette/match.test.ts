import { test } from "node:test";
import assert from "node:assert/strict";
import { match, meet, variants, within1, EXACT, START, WORD, INSIDE, TYPO } from "./match.ts";

type A = { name: string; alias: string; description: string };
const fields = (a: A) => [a.alias, a.name, a.description];
const agents: A[] = [
  { name: "agent-07", alias: "Ticket Sorter", description: "sorts tickets into queues" },
  { name: "qa-review", alias: "QA Reviewer", description: "reviews requirements" },
  { name: "alert-triage", alias: "", description: "classifies alerts and pages the on-call" },
  { name: "ticket-triage", alias: "", description: "classifies a ticket and returns a category" },
  { name: "agent-17", alias: "", description: "" },
];
const names = (q: string) => match(q, agents, fields).map((a) => a.name);

test("an alias, a package name, a word of the alias", () => {
  assert.equal(names("sorter")[0], "agent-07");
  assert.equal(names("agent-07")[0], "agent-07");
  assert.equal(names("Ticket Sorter")[0], "agent-07");
});

test("every word of the query must meet a field", () => {
  assert.deepEqual(names("qa rev"), ["qa-review"]);
  assert.deepEqual(names("ticket triage"), ["ticket-triage"]);
  assert.deepEqual(names("qa sorter"), []);
});

test("the alias weighs more than the name, the name more than the description", () => {
  // "ticket" meets the alias of agent-07 and the name of ticket-triage
  assert.deepEqual(names("ticket").slice(0, 2), ["agent-07", "ticket-triage"]);
  // a word only in a description still finds
  assert.deepEqual(names("queues"), ["agent-07"]);
});

test("the other keyboard layout", () => {
  assert.deepEqual(variants("фпуте"), ["фпуте", "agent"]);
  assert.ok(names("фпуте-07").includes("agent-07"));
  assert.equal(names("ыщкеук")[0], "agent-07"); // "sorter" typed in the Russian layout
});

test("one typo in a word of five letters and more", () => {
  assert.equal(names("sotrer")[0], "agent-07"); // swapped
  assert.equal(names("triagr")[0], "alert-triage"); // changed
  assert.deepEqual(names("sotr"), []); // too short for a typo
});

test("kinds of a meeting", () => {
  assert.equal(meet("agent-07", "agent-07"), EXACT);
  assert.equal(meet("age", "agent-07"), START);
  assert.equal(meet("sor", "ticket sorter"), WORD);
  assert.equal(meet("rter", "ticket sorter"), INSIDE);
  assert.equal(meet("sortre", "ticket sorter"), TYPO);
  assert.equal(meet("zzz", "ticket sorter"), -1);
  assert.ok(within1("sorter", "sortr") && within1("sorter", "sorterx") && !within1("sorter", "sotrre"));
});

test("an empty query keeps every item in order", () => {
  assert.deepEqual(names("  "), agents.map((a) => a.name));
});

test("1000 agents ranked well within a frame budget", () => {
  const many: A[] = Array.from({ length: 1000 }, (_, i) => ({ name: `agent-${i}`, alias: i % 3 ? "" : `Helper ${i}`, description: `does thing number ${i} for the team` }));
  const t0 = performance.now();
  for (const q of ["helper 9", "agnet-99", "thing", "zzz"]) match(q, many, fields);
  const each = (performance.now() - t0) / 4;
  assert.ok(each < 50, `${each.toFixed(1)} ms a query`);
});
