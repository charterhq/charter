import { test } from "node:test";
import assert from "node:assert/strict";
import { drop, push, type Recent } from "./recent.ts";

const e = (kind: Recent["kind"], id: string): Recent => ({ kind, id, title: id, at: "2026-12-19T00:00:00Z" });

test("the newest first, one line per thing, at most 8", () => {
  let list: Recent[] = [];
  for (let i = 0; i < 10; i++) list = push(list, e("agent", `a${i}`));
  assert.equal(list.length, 8);
  assert.equal(list[0].id, "a9");
  list = push(list, e("agent", "a5"));
  assert.deepEqual(list.slice(0, 2).map((r) => r.id), ["a5", "a9"]);
  assert.equal(list.filter((r) => r.id === "a5").length, 1);
});

test("the same id of another kind is another thing", () => {
  const list = push(push([], e("run", "x")), e("object", "x"));
  assert.equal(list.length, 2);
  assert.deepEqual(drop(list, "run", "x").map((r) => r.kind), ["object"]);
});
