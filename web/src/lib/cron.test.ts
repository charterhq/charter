import assert from "node:assert/strict";
import { test } from "node:test";
import { whenOf } from "./cron.ts";

test("said exactly", () => {
  const cases: [string, unknown][] = [
    ["0 9 * * *", { kind: "days", times: ["09:00"] }],
    ["30 9,18 * * *", { kind: "days", times: ["09:30", "18:30"] }],
    ["0 9 * * 1-5", { kind: "days", days: [1, 2, 3, 4, 5], times: ["09:00"] }],
    ["0 9 * * MON-FRI", { kind: "days", days: [1, 2, 3, 4, 5], times: ["09:00"] }],
    ["5 7 ? * 0,6", { kind: "days", days: [0, 6], times: ["07:05"] }],
    ["5 7 * * 7", { kind: "days", days: [0], times: ["07:05"] }],
    ["0 9 * * 0-6", { kind: "days", times: ["09:00"] }],
    ["0 0 1 * *", { kind: "month", day: 1, times: ["00:00"] }],
    ["*/15 * * * *", { kind: "minutes", every: 15 }],
    ["* * * * *", { kind: "minutes", every: 1 }],
    ["10 * * * *", { kind: "hours", every: 1, minute: 10 }],
    ["0 */6 * * *", { kind: "hours", every: 6, minute: 0 }],
    ["0 9-11 * * *", { kind: "days", times: ["09:00", "10:00", "11:00"] }],
  ];
  for (const [cron, want] of cases) assert.deepEqual(whenOf(cron), want, cron);
});

test("not said at all", () => {
  for (const cron of ["", "@daily", "0 9 * *", "0 9 1 * 1", "0 9 * 1 *", "*/7 * * * *", "0 */5 * * *", "0,30 9 * * *", "0 9 1,15 * *", "0 9 * * 1#2", "0 9 L * *", "0 25 * * *", "61 9 * * *", "0 9 * * 5-1", "1-5 9 * * *", "0 0 9 * * *"])
    assert.equal(whenOf(cron), undefined, cron);
});
