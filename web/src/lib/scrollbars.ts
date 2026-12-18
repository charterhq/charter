// Scrollbars show only while something scrolls: a scroll anywhere marks its element, and a second of
// quiet takes the mark off. At rest the thumb is clear, its gutter stays, so the text never moves.

const QUIET_MS = 1000;
const timers = new WeakMap<Element, number>();

function mark(e: Event) {
  const el = e.target === document ? document.scrollingElement : e.target;
  if (!(el instanceof Element)) return;
  const was = timers.get(el);
  if (was) clearTimeout(was);
  else el.setAttribute("data-scrolling", "");
  timers.set(
    el,
    window.setTimeout(() => {
      timers.delete(el);
      el.removeAttribute("data-scrolling");
    }, QUIET_MS),
  );
}

export function quietScrollbars() {
  document.addEventListener("scroll", mark, { capture: true, passive: true });
}
