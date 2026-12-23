import assert from "node:assert/strict";
import { existsSync, readdirSync, readFileSync } from "node:fs";
import { test } from "node:test";
import { LESSONS, mediaOf, pick, type Words } from "./learn.ts";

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

test("chapters go in order and inside the film", () => {
  for (const { id, film } of LESSONS) {
    if (!film) continue;
    assert.equal(film.chapters[0], 0, id);
    film.chapters.forEach((s, i) => assert.ok(s < film.seconds && (i === 0 || s > film.chapters[i - 1]), id));
    assert.ok(film.languages.includes("en"), id);
  }
});

test("a language without its own film or words gets the English one", () => {
  const l = { id: "mcp", color: "sky", film: { version: 2, published: "2026-12-24", languages: ["en", "ru"], seconds: 5, chapters: [0] } };
  assert.equal(mediaOf("https://m.example.com/learn", l, "ru")?.film, "https://m.example.com/learn/mcp/2/ru.mp4");
  assert.equal(mediaOf("https://m.example.com/learn", l, "de")?.picture(0), "https://m.example.com/learn/mcp/2/en-1.webp");
  assert.equal(mediaOf("", l, "en"), undefined);
  assert.equal(pick({ en: 1, ru: 2 }, "de"), 1);
});
