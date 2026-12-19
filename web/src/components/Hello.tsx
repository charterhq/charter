import { useEffect, useState } from "react";
import { useT } from "@/i18n";
import { Boat } from "./Mascot";

// The greeting on the person's first visit: the boat assembles itself, "Hello" rises under it, then the
// whole sheet slides up and the interface is under it. Once per person per browser; a click or a key
// skips it. Under Reduce motion the sheet only holds a moment and fades. The sheet is a frosted glass
// over the interface loading under it: one blur layer, a faint sheen of the accent, a lit lower edge.
const SEEN_KEY = "charter.hello";

export function greeted(person: string): boolean {
  try {
    return localStorage.getItem(`${SEEN_KEY}.${person}`) === "1";
  } catch {
    // no storage: greeting on every visit would be worse than none
    return true;
  }
}

function markGreeted(person: string) {
  try {
    localStorage.setItem(`${SEEN_KEY}.${person}`, "1");
  } catch {
    // the greeting just repeats next time
  }
}

const reduced = () =>
  document.documentElement.classList.contains("reduce-motion") || matchMedia("(prefers-reduced-motion: reduce)").matches;

const HOLD = 2300; // the boat (~0.75s), the word (from 0.8s), a beat to read it
const LEAVE = 750;

export function Hello({ person, onDone }: { person: string; onDone: () => void }) {
  const t = useT();
  const [leaving, setLeaving] = useState(false);
  const still = reduced();

  useEffect(() => markGreeted(person), [person]);

  useEffect(() => {
    if (leaving) {
      const done = setTimeout(onDone, still ? 200 : LEAVE);
      return () => clearTimeout(done);
    }
    const hold = setTimeout(() => setLeaving(true), still ? 900 : HOLD);
    const skip = () => setLeaving(true);
    window.addEventListener("keydown", skip);
    return () => {
      clearTimeout(hold);
      window.removeEventListener("keydown", skip);
    };
  }, [leaving, still, onDone]);

  return (
    <div
      role="status"
      aria-label={t.hello.title}
      title={t.hello.skip}
      onClick={() => setLeaving(true)}
      className="hello hello-glass fixed inset-0 z-[100] grid cursor-pointer place-items-center"
      style={{
        transition: still
          ? "opacity 200ms ease"
          : `transform ${LEAVE}ms cubic-bezier(.76,0,.24,1), border-radius ${LEAVE}ms cubic-bezier(.76,0,.24,1)`,
        transform: leaving && !still ? "translateY(-100%)" : undefined,
        borderRadius: leaving && !still ? "0 0 32px 32px" : undefined,
        opacity: leaving && still ? 0 : 1,
        willChange: "transform",
      }}
    >
      <div className="relative flex flex-col items-center gap-6">
        <Boat size={112} reveal />
        <h1
          className="bg-[image:var(--gradient-ink)] bg-clip-text text-5xl font-semibold tracking-tight text-transparent sm:text-6xl"
          style={{ animation: "hello-in 700ms cubic-bezier(.2,.8,.2,1) 800ms both" }}
        >
          {t.hello.title}
        </h1>
      </div>
    </div>
  );
}
