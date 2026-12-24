import { ArrowLeft, ArrowUpRight, Hand, Play, VideoOff } from "lucide-react";
import { lazy, Suspense, useEffect, useRef, useState, type CSSProperties } from "react";
import { Button } from "../arc/button/button";
import { Cube } from "../agents/Cube";
import { useLang, useT } from "@/i18n";
import { clock, LESSONS, mediaOf, nextTo, pick, SECTIONS, type Lesson, type Words } from "@/lib/learn";
import { useDraft } from "@/lib/store";
import { setParams, useSearch } from "@/lib/url";
import "./watch.css";

// The section Learn: the lessons, and the page of one as people know it from video sites – the film, its chapters,
// the other lessons aside – with the same lesson in words under it. The words need no internet: without the films
// (CHARTER_LEARN_MEDIA is off, or its address does not answer) the lesson is read.

const files = import.meta.glob<Words>("../../../../learn/*/*.json", { eager: true, import: "default" });
const WORDS: Record<string, Record<string, Words>> = {};
for (const [path, words] of Object.entries(files)) {
  const [id, file] = path.split("/").slice(-2);
  (WORDS[id] ??= {})[file.replace(".json", "")] = words;
}
const useWords = () => {
  const lang = useLang();
  return (l: Lesson) => pick(WORDS[l.id], lang);
};

const Scene = lazy(() => import("./Scene"));

const open = (id: string | null) => setParams({ lesson: id, try: null }, true);

export default function Learn() {
  const search = useSearch();
  const lesson = LESSONS.find((l) => l.id === search.get("lesson") && l.film);
  const lang = useLang();
  const box = useRef<HTMLElement>(null);
  const scene = !!lesson?.practice && search.get("try") === "1";
  useEffect(() => {
    box.current?.scrollTo(0, 0); // in braces: a browser may return a promise, and React would take it for a cleanup
  }, [lesson?.id, scene]);
  return (
    <main ref={box} className="relative min-h-0 flex-1 overflow-y-auto [scrollbar-gutter:stable]">
      {!lesson ? <Home /> : scene ? <Suspense><Scene onClose={() => setParams({ try: null }, true)} /></Suspense> : <Watch key={`${lesson.id}${lang}`} lesson={lesson} />}
    </main>
  );
}

// ---- all lessons ----
function Home() {
  const u = useT().learn;
  const words = useWords();
  return (
    <div className="mx-auto w-full max-w-[1320px] px-4 pb-20 pt-8 sm:px-6 sm:pt-10">
      <h1 className="text-[30px] font-medium leading-tight tracking-[-0.035em] sm:text-[40px]">{u.title}</h1>
      <p className="mt-2 max-w-[560px] text-body leading-relaxed text-muted-foreground sm:text-body">{u.lead}</p>
      {SECTIONS.map((s) => (
        <section key={s} aria-labelledby={`learn-${s}`} className="mt-12 first-of-type:mt-9">
          <h2 id={`learn-${s}`} className="text-title font-medium tracking-[-0.02em]">{u.sections[s].title}</h2>
          <p className="mt-1 max-w-[560px] text-item leading-relaxed text-muted-foreground">{u.sections[s].lead}</p>
          <ul className="mt-5 grid gap-x-5 gap-y-9 sm:grid-cols-2 lg:grid-cols-3">
            {LESSONS.filter((l) => l.section === s).map((l) => {
              const w = words(l);
              const body = (
                <>
                  <Cover lesson={l} size="lg" />
                  <span className="mt-3 block text-body font-medium leading-snug">{w.title}</span>
                  <span className="mt-1 block text-item leading-relaxed text-muted-foreground">{w.lead}</span>
                </>
              );
              return (
                <li key={l.id}>
                  {l.film ? (
                    <button type="button" className="watch-card block w-full text-left" onClick={() => open(l.id)}>
                      {body}
                    </button>
                  ) : (
                    body
                  )}
                </li>
              );
            })}
          </ul>
        </section>
      ))}
    </div>
  );
}

// The cover is drawn: the word of the lesson and the cube of its colour, so a new lesson needs no picture.
function Cover({ lesson, size }: { lesson: Lesson; size: "lg" | "sm" }) {
  const u = useT().learn;
  const words = useWords();
  return (
    <span className="watch-cover" data-size={size} data-soon={!lesson.film || undefined} style={{ "--cover": `var(--cube-${lesson.color})` } as CSSProperties}>
      <span className="watch-cover-word">{words(lesson).cover}</span>
      <Cube name={lesson.id} color={lesson.color} state={lesson.film ? "done" : "idle"} size={size === "lg" ? 146 : 54} still={size === "sm"} className="watch-cover-cube" />
      <span className="watch-cover-tag">{lesson.film ? clock(lesson.film.seconds) : u.soon}</span>
      {lesson.film && size === "lg" && (
        <span className="watch-cover-play" aria-hidden>
          <Play size={20} fill="currentColor" />
        </span>
      )}
    </span>
  );
}

// ---- one lesson ----
function Watch({ lesson }: { lesson: Lesson }) {
  const u = useT().learn;
  const lang = useLang();
  const words = useWords();
  const w = words(lesson);
  const film = lesson.film!;
  const base = useDraft().learnMedia ?? "";
  const [broken, setBroken] = useState(false); // the address of the films does not answer
  const media = broken ? undefined : mediaOf(base, lesson, lang);
  const video = useRef<HTMLVideoElement>(null);
  const strip = useRef<HTMLOListElement>(null);
  const [now, setNow] = useState(0); // the chapter on the screen
  const from = (at: number) => {
    const v = video.current;
    if (!v) return;
    v.currentTime = at + 0.05;
    void v.play();
    const calm = document.documentElement.classList.contains("reduce-motion") || matchMedia("(prefers-reduced-motion: reduce)").matches;
    v.scrollIntoView({ block: "center", behavior: calm ? "auto" : "smooth" });
  };
  useEffect(() => {
    // the chapter on the screen stays in sight: only its row moves, never the page
    const row = strip.current;
    const it = row?.children[now] as HTMLElement | undefined;
    if (row && it) row.scrollTo({ left: it.offsetLeft - (row.clientWidth - it.offsetWidth) / 2, behavior: "smooth" });
  }, [now]);
  const chapters = w.chapters ?? [];
  return (
    <div className="mx-auto grid w-full max-w-[1320px] gap-x-8 px-4 pb-24 pt-4 sm:px-6 lg:grid-cols-[minmax(0,1fr)_320px]">
      <button type="button" onClick={() => open(null)} className="watch-link mb-3 justify-self-start text-ui text-muted-foreground hover:text-foreground lg:col-span-2">
        <ArrowLeft size={14} aria-hidden /> {u.home}
      </button>
      {media ? (
        <div className="watch-player lg:col-start-1">
          <video
            ref={video}
            controls
            playsInline
            preload="metadata"
            poster={media.poster}
            src={media.film}
            aria-label={w.title}
            onError={() => setBroken(true)}
            onTimeUpdate={(e) => {
              const t = e.currentTarget.currentTime;
              setNow(film.chapters.reduce((k, at, i) => (t >= at ? i : k), 0));
            }}
          />
        </div>
      ) : (
        <p role="status" className="flex items-center gap-2.5 rounded-[10px] border bg-card px-4 py-3 text-item text-muted-foreground lg:col-start-1">
          <VideoOff size={16} className="shrink-0" aria-hidden /> {base ? u.noFilm : u.filmsOff}
        </p>
      )}

      <div className="min-w-0 lg:col-start-1">
        <h1 className="mt-5 text-[26px] font-medium leading-tight tracking-[-0.03em] sm:text-[32px]">{w.title}</h1>
        <p className="mt-1.5 text-body leading-relaxed text-muted-foreground sm:text-body">{w.lead}</p>

        {media && (
          <ol ref={strip} aria-label={u.chapters} className="watch-chapters">
            {chapters.map((c, i) => (
              <li key={i}>
                <button type="button" aria-current={i === now || undefined} onClick={() => from(film.chapters[i])}>
                  <img src={media.picture(i)} alt="" width={1280} height={586} loading="lazy" />
                  <span>{c.title}</span>
                  <time>{clock(film.chapters[i])}</time>
                </button>
              </li>
            ))}
          </ol>
        )}

        <article className="watch-text">
          <p className="watch-summary">{w.summary}</p>
          {chapters.map((c, i) => {
            const label = u.from(clock(film.chapters[i]));
            return (
              <section key={i}>
                <h2>{c.title}</h2>
                <p>{c.text}</p>
                {media && (
                  <button type="button" className="watch-shot" aria-label={`${label}: ${c.title}`} onClick={() => from(film.chapters[i])}>
                    <img src={media.picture(i)} alt="" width={1280} height={586} loading="lazy" />
                    <span>
                      <Play size={12} fill="currentColor" aria-hidden /> {label}
                    </span>
                  </button>
                )}
              </section>
            );
          })}

          {lesson.practice && (
            <div className="watch-practice">
              <Hand size={20} className="mt-0.5 shrink-0 text-muted-foreground" aria-hidden />
              <div className="min-w-0 flex-1">
                <h2>{u.practice}</h2>
                <p>{w.practice}</p>
              </div>
              <Button onClick={() => setParams({ try: "1" }, true)}>{u.practiceGo}</Button>
            </div>
          )}

          {!!w.links?.length && (
            <>
              <h2 className="watch-deeper">{u.deeper}</h2>
              <ul className="watch-links">
                {w.links.map((l) => (
                  <li key={l.href}>
                    <a href={l.href} target="_blank" rel="noreferrer" className="watch-link">
                      {l.label} <ArrowUpRight size={15} className="text-faint" aria-hidden />
                    </a>
                  </li>
                ))}
              </ul>
            </>
          )}
        </article>
      </div>

      <aside className="max-lg:mt-12 lg:col-start-2 lg:row-span-2 lg:row-start-2">
        <h2 className="mb-3 text-item font-medium">{u.others}</h2>
        <ul className="grid gap-3">
          {nextTo(lesson).map((l) => {
            const body = (
              <>
                <Cover lesson={l} size="sm" />
                <span className="min-w-0 pt-0.5">
                  <span className="block text-item font-medium leading-snug">{words(l).title}</span>
                  {!l.film && <span className="mt-0.5 block text-small text-faint">{u.soon}</span>}
                </span>
              </>
            );
            return (
              <li key={l.id}>
                {l.film ? (
                  <button type="button" className="watch-card flex w-full gap-3 text-left" onClick={() => open(l.id)}>
                    {body}
                  </button>
                ) : (
                  <div className="flex gap-3">{body}</div>
                )}
              </li>
            );
          })}
        </ul>
      </aside>
    </div>
  );
}
