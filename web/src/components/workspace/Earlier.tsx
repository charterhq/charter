import { useEffect, useRef, useState } from "react";
import { loadEarlier } from "@/lib/store";

// Earlier stands before the first message read of a long thread and brings the page before it: by itself as the
// person comes near (auto), or pressed. A page that did not come waits for a press. The caller keys it by the first
// message, so each page has its own.
export function Earlier({ room, label, auto }: { room: string; label: string; auto?: boolean }) {
  const ref = useRef<HTMLButtonElement>(null);
  const [busy, setBusy] = useState(false);
  const read = useRef(() => {
    setBusy(true);
    void loadEarlier(room).then(() => setBusy(false));
  });
  useEffect(() => {
    const el = ref.current;
    if (!auto || !el) return;
    const io = new IntersectionObserver(
      ([e]) => {
        if (!e.isIntersecting) return;
        io.disconnect();
        read.current();
      },
      { root: el.closest(".overflow-y-auto"), rootMargin: "1500px 0px 0px" },
    );
    io.observe(el);
    return () => io.disconnect();
  }, [auto]);
  return (
    <button ref={ref} type="button" disabled={busy} aria-busy={busy} onClick={read.current} className="mx-auto block h-8 shrink-0 rounded-lg px-3 text-small text-muted-foreground hover:bg-accent hover:text-foreground disabled:opacity-60">
      {label}
    </button>
  );
}
