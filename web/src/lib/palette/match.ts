// match ranks items by a query typed in the palette (spec 018, FR-010): the query is cut into words and
// every word must meet one field of an item. A word meets a field exactly, at its start, at the start of
// one of its words, inside it, or – a word of 5 letters and more – with one typo (a letter changed, added,
// dropped or two neighbours swapped). It is matched as typed and in the other keyboard layout (йцукен ↔
// qwerty). Earlier fields weigh more (an alias before a name before a description), then the kind of the
// meeting, then the length of the first field.
//
// Pure: no React, no dictionaries, no aliases of paths – node --test runs it as it is.

const EN = "qwertyuiop[]asdfghjkl;'zxcvbnm,.`";
const RU = "йцукенгшщзхъфывапролджэячсмитьбюё";
const toRu = new Map([...EN].map((c, i) => [c, RU[i]]));
const toEn = new Map([...RU].map((c, i) => [c, EN[i]]));
const swap = (s: string, m: Map<string, string>) => [...s].map((c) => m.get(c) ?? c).join("");

// variants are the word as typed and in the other layout
export function variants(word: string): string[] {
  const out = [word];
  for (const v of [swap(word, toRu), swap(word, toEn)]) if (v !== word && !out.includes(v)) out.push(v);
  return out;
}

export const words = (s: string) => s.toLowerCase().split(/[\s\-_./:·,]+/).filter(Boolean);

// within1 says a and b differ by at most one edit: a letter changed, added, dropped, or two neighbours swapped.
export function within1(a: string, b: string): boolean {
  if (a === b) return true;
  const la = a.length;
  const lb = b.length;
  if (Math.abs(la - lb) > 1) return false;
  let i = 0;
  while (i < la && i < lb && a[i] === b[i]) i++;
  if (la === lb) {
    if (a.slice(i + 1) === b.slice(i + 1)) return true; // one changed
    return a[i] === b[i + 1] && a[i + 1] === b[i] && a.slice(i + 2) === b.slice(i + 2); // two swapped
  }
  return la > lb ? a.slice(i + 1) === b.slice(i) : a.slice(i) === b.slice(i + 1);
}

// Kinds of a meeting, the best first.
export const EXACT = 0;
export const START = 1;
export const WORD = 2;
export const INSIDE = 3;
export const TYPO = 4;

// meet is how a word of the query meets a field (lower case), or -1.
export function meet(word: string, field: string, fieldWords: string[] = words(field)): number {
  if (!word || !field) return -1;
  if (field === word) return EXACT;
  if (field.startsWith(word)) return START;
  if (fieldWords.some((w) => w.startsWith(word))) return WORD;
  if (field.includes(word)) return INSIDE;
  if (word.length >= 5 && fieldWords.some((w) => within1(word, w) || (w.length > word.length && within1(word, w.slice(0, word.length))))) return TYPO;
  return -1;
}

// score of an item for the words of a query: lower is better, null when a word meets no field.
export function score(queryWords: string[], fields: string[]): number | null {
  const lowered = fields.map((f) => (f ?? "").toLowerCase());
  const split = lowered.map((f) => words(f));
  let total = 0;
  for (const qw of queryWords) {
    let best = -1;
    for (const v of variants(qw)) {
      for (let i = 0; i < lowered.length; i++) {
        const k = meet(v, lowered[i], split[i]);
        if (k < 0) continue;
        const s = i * 10 + k;
        if (best < 0 || s < best) best = s;
      }
    }
    if (best < 0) return null;
    total += best;
  }
  return total;
}

// match returns the items whose fields meet every word of the query, the best first; an empty query keeps
// them all in their order. fields gives an item's fields, the weightiest first.
export function match<T>(query: string, items: readonly T[], fields: (t: T) => string[]): T[] {
  const qw = words(query);
  if (!qw.length) return [...items];
  const ranked: { t: T; s: number; len: number; i: number }[] = [];
  items.forEach((t, i) => {
    const f = fields(t);
    const s = score(qw, f);
    if (s !== null) ranked.push({ t, s, len: (f.find(Boolean) ?? "").length, i });
  });
  ranked.sort((a, b) => a.s - b.s || a.len - b.len || a.i - b.i);
  return ranked.map((r) => r.t);
}
