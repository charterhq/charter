// What changed between two texts, by lines: the shortest edit by the longest common subsequence, with the
// runs of same lines folded but for a few around a change.

export type DiffLine = { k: " " | "+" | "-"; text: string } | { k: "…"; n: number };

const CONTEXT = 3;
// past this many pairs of lines the middle is shown as replaced whole: a table of it would be too big
const PAIRS = 4_000_000;

const linesOf = (s: string) => {
  const out = s.split("\n");
  if (out.at(-1) === "") out.pop();
  return out;
};

export function diffLines(before: string, after: string): DiffLine[] {
  const a = linesOf(before);
  const b = linesOf(after);
  let head = 0;
  while (head < a.length && head < b.length && a[head] === b[head]) head++;
  let tail = 0;
  while (tail < a.length - head && tail < b.length - head && a[a.length - 1 - tail] === b[b.length - 1 - tail]) tail++;
  const x = a.slice(head, a.length - tail);
  const y = b.slice(head, b.length - tail);
  const all: { k: " " | "+" | "-"; text: string }[] = a.slice(0, head).map((text) => ({ k: " ", text }));
  if (x.length * y.length > PAIRS) all.push(...x.map((text) => ({ k: "-" as const, text })), ...y.map((text) => ({ k: "+" as const, text })));
  else all.push(...middle(x, y));
  all.push(...a.slice(a.length - tail).map((text) => ({ k: " " as const, text })));
  return fold(all);
}

function middle(x: string[], y: string[]) {
  const w = y.length + 1;
  const len = new Uint32Array((x.length + 1) * w);
  for (let i = x.length - 1; i >= 0; i--)
    for (let j = y.length - 1; j >= 0; j--) len[i * w + j] = x[i] === y[j] ? len[(i + 1) * w + j + 1] + 1 : Math.max(len[(i + 1) * w + j], len[i * w + j + 1]);
  const out: { k: " " | "+" | "-"; text: string }[] = [];
  let i = 0;
  let j = 0;
  while (i < x.length || j < y.length) {
    if (i < x.length && j < y.length && x[i] === y[j]) out.push({ k: " ", text: x[i++] }), j++;
    else if (j >= y.length || (i < x.length && len[(i + 1) * w + j] >= len[i * w + j + 1])) out.push({ k: "-", text: x[i++] });
    else out.push({ k: "+", text: y[j++] });
  }
  return out;
}

function fold(all: { k: " " | "+" | "-"; text: string }[]): DiffLine[] {
  const near = new Uint8Array(all.length);
  all.forEach((l, i) => {
    if (l.k !== " ") near.fill(1, Math.max(0, i - CONTEXT), i + CONTEXT + 1);
  });
  const out: DiffLine[] = [];
  for (let i = 0; i < all.length; ) {
    if (near[i]) {
      out.push(all[i++]);
      continue;
    }
    let end = i;
    while (end < all.length && !near[end]) end++;
    // one line folded takes the place of the line itself
    if (end - i === 1) out.push(all[i]);
    else out.push({ k: "…", n: end - i });
    i = end;
  }
  return out;
}
