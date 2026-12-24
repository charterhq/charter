import list from "../../../learn/lessons.json" with { type: "json" };

// The lessons of the section Learn. Their words come with the build, so they are read without the internet and
// match this version of the UI; films and pictures come from the address the core gives (CHARTER_LEARN_MEDIA).

export type Words = { title: string; lead: string; cover: string; summary?: string; chapters?: { title: string; text: string }[]; practice?: string; links?: { label: string; href: string }[] };
export type Film = { version: number; published: string; languages: string[]; seconds: number; chapters: number[] };
export type Lesson = { id: string; section: Section; color: string; film?: Film; practice?: boolean };

export const SECTIONS = ["work", "basics"] as const;
export type Section = (typeof SECTIONS)[number];
export const LESSONS = list as Lesson[];
// nextTo gives the other lessons for the page of one: those of its section first, the coming ones last
export const nextTo = (lesson: Lesson, all = LESSONS) => {
  const far = (l: Lesson) => (l.film ? 0 : 2) + (l.section === lesson.section ? 0 : 1);
  return all.filter((l) => l.id !== lesson.id).sort((a, b) => far(a) - far(b));
};
export const SOURCE = "en";

// pick takes the language asked for, else the source one
export const pick = <T>(by: Record<string, T | undefined>, lang: string): T => (by[lang] ?? by[SOURCE]) as T;

export function mediaOf(base: string, lesson: Lesson, lang: string): { film: string; poster: string; picture: (chapter: number) => string } | undefined {
  if (!base || !lesson.film) return undefined;
  const at = `${base}/${lesson.id}/${lesson.film.version}/${lesson.film.languages.includes(lang) ? lang : SOURCE}`;
  return { film: `${at}.mp4`, poster: `${at}-poster.webp`, picture: (i) => `${at}-${i + 1}.webp` };
}

export const clock = (s: number) => `${Math.floor(s / 60)}:${String(Math.floor(s % 60)).padStart(2, "0")}`;
