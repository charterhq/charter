import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";
import { LESSONS, mediaOf, nextTo, pick, SECTIONS, type Lesson, type Words } from "./learn.ts";

const root = new URL("../../../learn/", import.meta.url);
const words = (id: string, lang: string) => JSON.parse(readFileSync(new URL(`${id}/${lang}.json`, root), "utf8")) as Words;

test("every lesson has its English words, and every other language the same parts", () => {
  for (const l of LESSONS) {
    assert.ok(existsSync(new URL(`${l.id}/en.json`, root)), l.id);
    const en = words(l.id, "en");
    for (const f of readdirSync(new URL(`${l.id}/`, root))) {
      const w = words(l.id, f.replace(".json", ""));
      const at = `${l.id}/${f}`;
      assert.ok(w.title && w.lead && w.cover, at);
      assert.equal(w.chapters?.length, l.film?.chapters.length, at);
      assert.equal(w.links?.length, en.links?.length, at);
      assert.equal(!!w.practice, !!l.practice, at);
    }
  }
});

test("every lesson is in a section, and a section stays together", () => {
  for (const l of LESSONS) assert.ok(SECTIONS.includes(l.section), l.id);
  assert.deepEqual(LESSONS.map((l) => l.section).filter((s, i, all) => s !== all[i - 1]), [...SECTIONS]);
});

test("beside a lesson its own section goes first and the coming lessons last", () => {
  const film = { version: 1, published: "2026-12-24", languages: ["en"], seconds: 5, chapters: [0] };
  const l = (id: string, section: Lesson["section"], ready = true): Lesson => ({ id, section, color: "sky", film: ready ? film : undefined });
  const all = [l("a", "work"), l("b", "work", false), l("c", "basics"), l("d", "basics")];
  assert.deepEqual(nextTo(all[2], all).map((x) => x.id), ["d", "a", "b"]);
});

test("chapters go in order and inside the film", () => {
  for (const { id, film } of LESSONS) {
    if (!film) continue;
    assert.equal(film.chapters[0], 0, id);
    film.chapters.forEach((s, i) => assert.ok(s < film.seconds && (i === 0 || s > film.chapters[i - 1]), id));
    assert.ok(film.languages.includes("en"), id);
  }
});

test("a language without its own film or words gets the English one", () => {
  const l: Lesson = { id: "mcp", section: "basics", color: "sky", film: { version: 2, published: "2026-12-24", languages: ["en", "ru"], seconds: 5, chapters: [0] } };
  assert.equal(mediaOf("https://m.example.com/learn", l, "ru")?.film, "https://m.example.com/learn/mcp/2/ru.mp4");
  assert.equal(mediaOf("https://m.example.com/learn", l, "de")?.picture(0), "https://m.example.com/learn/mcp/2/en-1.webp");
  assert.equal(mediaOf("", l, "en"), undefined);
  assert.equal(pick({ en: 1, ru: 2 }, "de"), 1);
});
