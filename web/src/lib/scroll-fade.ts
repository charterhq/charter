// FADE is how far the content fades into the edge it goes under, in pixels.
const FADE = 28;

// scrollFade is the ref of a scrolling list that fades at the edges its content goes under (with the
// class scroll-fade-y or scroll-fade-x): an edge with nothing past it stays sharp, the fade grows with
// the first pixels scrolled. The rows of the journal do not fade: a line of a log is read whole.
const scrollFade =
  (axis: "x" | "y") =>
  (el: HTMLElement | null): (() => void) | void => {
    if (!el) return;
    let frame = 0;
    const set = () => {
      frame = 0;
      const pos = axis === "y" ? el.scrollTop : el.scrollLeft;
      const rest = axis === "y" ? el.scrollHeight - el.clientHeight - pos : el.scrollWidth - el.clientWidth - pos;
      el.style.setProperty("--fade-start", `${Math.max(0, Math.min(pos, FADE))}px`);
      el.style.setProperty("--fade-end", `${Math.max(0, Math.min(rest, FADE))}px`);
    };
    const later = () => void (frame ||= requestAnimationFrame(set));
    set();
    el.addEventListener("scroll", later, { passive: true });
    // the list grows or shrinks inside a box of the same size: its children say so
    const ro = new ResizeObserver(later);
    const watch = () => {
      ro.observe(el);
      for (const c of el.children) ro.observe(c);
    };
    watch();
    const mo = new MutationObserver(() => {
      watch();
      later();
    });
    mo.observe(el, { childList: true });
    return () => {
      cancelAnimationFrame(frame);
      el.removeEventListener("scroll", later);
      ro.disconnect();
      mo.disconnect();
    };
  };

export const fadeY = scrollFade("y");
export const fadeX = scrollFade("x");
