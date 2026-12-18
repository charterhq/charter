import { useEffect, useState, type ReactNode } from "react";

// Later shows what it holds only when a wait has lasted: a file read in a blink never flashes "Loading".
export function Later({ children }: { children: ReactNode }) {
  const [on, setOn] = useState(false);
  useEffect(() => {
    const t = setTimeout(() => setOn(true), 400);
    return () => clearTimeout(t);
  }, []);
  return on ? children : null;
}
