// parse reads what a query in the palette asks besides a search (spec 018, FR-020–022, FR-025,
// data-model "Слова разбора"): a state of agents ("сломан"), the journal with a filter ("ошибки agent-07
// за неделю"), an id pasted in, the tab of an agent's page. Words are known in both languages whatever the
// interface speaks, by their start from 3 letters, endings of Russian words aside ("сломаны", "паузе").
// Pure: node --test runs it as it is.

export type AgentTab = "overview" | "objects" | "package" | "versions" | "settings";
export type HintState = "broken" | "paused" | "waiting" | "working" | "stopped" | "idle";
export type Period = "15m" | "1h" | "24h" | "7d" | "30d" | "90d";

export type Hint =
  | { kind: "state"; state: HintState }
  | { kind: "journal"; error: boolean; agent?: string; period?: Period }
  | { kind: "uuid"; id: string };

const TAB_WORDS: [AgentTab, string[]][] = [
  ["overview", ["обзор", "overview"]],
  ["objects", ["объекты", "объект", "objects", "object"]],
  ["package", ["пакет", "package", "файлы", "files"]],
  ["versions", ["версии", "версия", "versions", "version"]],
  ["settings", ["настройки", "доступ", "доступы", "settings", "access"]],
];

const STATE_WORDS: [HintState, string[]][] = [
  ["broken", ["сломан", "сломаны", "сломанные", "broken"]],
  ["paused", ["пауза", "paused", "pause"]],
  ["waiting", ["ждет", "ждут", "ожидает", "waiting"]],
  ["working", ["работает", "работают", "working"]],
  ["stopped", ["остановлен", "остановлены", "stopped"]],
  ["idle", ["спит", "спят", "idle"]],
];

const ERROR_WORDS = ["ошибки", "ошибка", "упавшие", "упал", "errors", "error", "failed"];
const RUN_WORDS = ["прогоны", "прогон", "журнал", "runs", "journal"];
const FILLER = new Set(["за", "на", "в", "по", "у", "for", "in", "the", "last", "of"]);

const PERIOD_WORDS: [Period, string[]][] = [
  ["1h", ["час", "hour"]],
  ["24h", ["сутки", "день", "day", "today", "сегодня"]],
  ["7d", ["неделя", "week"]],
  ["30d", ["месяц", "month"]],
];
const PERIODS: Period[] = ["15m", "1h", "24h", "7d", "30d", "90d"];
const UNITS: [string, string[]][] = [
  ["m", ["мин", "min", "m"]],
  ["h", ["час", "ч", "hour", "h"]],
  ["d", ["дней", "дня", "день", "дн", "day", "days", "d"]],
];

const UUID = /\b[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}\b/i;

// known says a word of a query stands for one of the words: by its start from 3 letters, or by the
// stem of a word (all but its last two letters, 3 at least) – "паузе" for "пауза", "часа" for "час"
export const known = (word: string, list: string[]) =>
  word.length >= 3 && list.some((w) => w.startsWith(word) || word.startsWith(w.slice(0, Math.max(3, w.length - 2))));

// splitTab takes the name of a tab off the end of a query: "ticket-triage версии" → the rest and the tab.
export function splitTab(query: string): { rest: string; tab?: AgentTab } {
  const parts = query.trim().split(/\s+/);
  if (parts.length < 2) return { rest: query.trim() };
  const last = parts[parts.length - 1].toLowerCase();
  const hit = TAB_WORDS.find(([, ws]) => known(last, ws));
  return hit ? { rest: parts.slice(0, -1).join(" "), tab: hit[0] } : { rest: query.trim() };
}

// period reads a period from the words: "7d", "неделю", "7 дней", "15 мин"; it takes the words it used.
function period(tokens: string[], used: Set<number>): Period | undefined {
  for (let i = 0; i < tokens.length; i++) {
    const w = tokens[i];
    if ((PERIODS as string[]).includes(w)) {
      used.add(i);
      return w as Period;
    }
    const n = /^(\d+)\s*([a-zа-я]*)$/.exec(w);
    if (n) {
      const unitWord = n[2] || tokens[i + 1] || "";
      const unit = UNITS.find(([, ws]) => ws.includes(unitWord) || (unitWord.length >= 3 && known(unitWord, ws)))?.[0];
      const p = unit && `${n[1]}${unit}`;
      if (p && (PERIODS as string[]).includes(p)) {
        used.add(i);
        if (!n[2]) used.add(i + 1);
        return p as Period;
      }
    }
    const word = PERIOD_WORDS.find(([, ws]) => known(w, ws));
    if (word) {
      used.add(i);
      return word[0];
    }
  }
  return undefined;
}

// agentIn finds the agent named in the words: the longest run of words equal to a name or an alias.
function agentIn(tokens: string[], agents: { name: string; alias?: string }[], used: Set<number>): string | undefined {
  let best: { name: string; at: number; len: number } | undefined;
  for (const a of agents)
    for (const label of [a.name, a.alias ?? ""]) {
      const ws = label.toLowerCase().split(/\s+/).filter(Boolean);
      if (!ws.length) continue;
      for (let i = 0; i + ws.length <= tokens.length; i++)
        if (ws.every((w, k) => tokens[i + k] === w) && (!best || ws.length > best.len)) best = { name: a.name, at: i, len: ws.length };
    }
  if (!best) return undefined;
  for (let k = 0; k < best.len; k++) used.add(best.at + k);
  return best.name;
}

// parse gives the hints a query asks for, the most certain first. agents name the agents a query may name.
export function parse(input: string, agents: { name: string; alias?: string }[] = []): Hint[] {
  const q = input.trim();
  if (!q) return [];
  const id = UUID.exec(q);
  if (id) return [{ kind: "uuid", id: id[0].toLowerCase() }];
  const tokens = q.toLowerCase().split(/\s+/).filter(Boolean);
  const hints: Hint[] = [];
  const meaningful = tokens.filter((w) => !FILLER.has(w));

  // a state of agents: the whole query is one state, fillers aside ("на паузе", "broken")
  if (meaningful.length === 1) {
    const s = STATE_WORDS.find(([, ws]) => known(meaningful[0], ws));
    if (s) hints.push({ kind: "state", state: s[0] });
  }

  // the journal: a word of errors or runs, with an agent and a period if they are named
  const err = tokens.findIndex((w) => known(w, ERROR_WORDS));
  const runs = tokens.findIndex((w) => known(w, RUN_WORDS));
  if (err >= 0 || runs >= 0) {
    const used = new Set<number>([err, runs].filter((i) => i >= 0));
    const hint: Hint = { kind: "journal", error: err >= 0 };
    const p = period(tokens, used);
    if (p) hint.period = p;
    const a = agentIn(tokens, agents, used);
    if (a) hint.agent = a;
    hints.push(hint);
  }
  return hints;
}
