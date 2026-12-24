// A timetable in words, only when the words say exactly what the cron does. Anything else is shown as it is: a guess
// about when an agent starts is worse than a cron.

export type When =
  // every day, or on the days of the week (0 – Sunday)
  | { kind: "days"; days?: number[]; times: string[] }
  | { kind: "month"; day: number; times: string[] }
  | { kind: "hours"; every: number; minute: number }
  | { kind: "minutes"; every: number };

const DAYS = ["SUN", "MON", "TUE", "WED", "THU", "FRI", "SAT"];
const number = (s: string, max: number) => (/^\d{1,2}$/.test(s) && +s <= max ? +s : undefined);

// numbers reads "1", "1,3" and "1-5"; undefined for a step, a star or a name it does not know.
function numbers(field: string, max: number, name = (s: string) => s): number[] | undefined {
  const out = new Set<number>();
  for (const part of field.split(",")) {
    const [from, to, more] = part.split("-").map((x) => number(name(x), max));
    if (from === undefined || more !== undefined || (part.includes("-") && (to === undefined || to < from))) return;
    for (let i = from; i <= (to ?? from); i++) out.add(i);
  }
  return [...out].sort((a, b) => a - b);
}

const every = (field: string, of: number) => {
  const n = /^(?:\*|0)\/(\d{1,2})$/.exec(field)?.[1];
  // a step that does not fill the hour or the day starts over at its end: not "every n"
  return n && +n > 0 && +n < of && of % +n === 0 ? +n : undefined;
};

export function whenOf(cron: string): When | undefined {
  const f = cron.trim().split(/\s+/);
  if (f.length !== 5) return;
  const [min, hour, day, month, week] = f;
  if (month !== "*") return;
  const anyDay = day === "*" || day === "?";
  const anyWeek = week === "*" || week === "?";
  if (anyDay && anyWeek && hour === "*") {
    if (min === "*") return { kind: "minutes", every: 1 };
    const n = every(min, 60);
    if (n) return { kind: "minutes", every: n };
  }
  const minute = number(min, 59);
  if (minute === undefined) return;
  if (anyDay && anyWeek) {
    const n = hour === "*" ? 1 : every(hour, 24);
    if (n) return { kind: "hours", every: n, minute };
  }
  const hours = numbers(hour, 23);
  if (!hours) return;
  const times = hours.map((h) => `${String(h).padStart(2, "0")}:${String(minute).padStart(2, "0")}`);
  if (anyWeek) {
    if (anyDay) return { kind: "days", times };
    const d = number(day, 31);
    return d ? { kind: "month", day: d, times } : undefined;
  }
  // with both days given a cron runs on either: no short words say that
  if (!anyDay) return;
  const days = numbers(week, 7, (s) => (DAYS.includes(s.toUpperCase()) ? String(DAYS.indexOf(s.toUpperCase())) : s));
  if (!days) return;
  const set = [...new Set(days.map((x) => x % 7))].sort((a, b) => a - b);
  return set.length === 7 ? { kind: "days", times } : { kind: "days", days: set, times };
}
