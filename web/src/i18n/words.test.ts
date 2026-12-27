import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { test } from "node:test";

// The words of the interface live in the dictionaries. Russian in the code outside of them shows up in the
// English interface, so only these files may have it.
const src = join(import.meta.dirname, "..");
const ALLOWED = [
  /^i18n\//,
  /^App\.tsx$/, // what people type in the palette to find a command
  /^lib\/palette\//, // the same for the words of a query
  /^lib\/org-systems\.ts$/, // the letters of a transliteration
  /^components\/Kit(Blocks)?\.tsx$/, // the showcase of development, it is not in the build
  /^components\/learn\/scene-copy\.ts$/, // the words of the scenes in both languages
];

test("no Russian outside of the dictionaries", () => {
  const found: string[] = [];
  for (const file of readdirSync(src, { recursive: true, encoding: "utf8" })) {
    if (!/\.tsx?$/.test(file) || ALLOWED.some((a) => a.test(file))) continue;
    readFileSync(join(src, file), "utf8")
      .split("\n")
      .forEach((line, i) => {
        const code = line.replace(/(^|\s)\/\/.*$/, "");
        if (/[а-яё]/i.test(code)) found.push(`${relative("", file)}:${i + 1} ${code.trim()}`);
      });
  }
  assert.deepEqual(found, []);
});
