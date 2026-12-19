import { useEffect, useState } from "react";
import { Boat } from "./Mascot";

// Pending is the place of a screen whose first answers have not come: empty for 400 ms, so a screen that
// comes in a blink never flashes a loading one, then the boat with what is loaded.
export function Pending({ label }: { label: string }) {
  const [on, setOn] = useState(false);
  useEffect(() => {
    const t = setTimeout(() => setOn(true), 400);
    return () => clearTimeout(t);
  }, []);
  return (
    <main className="grid flex-1 place-items-center p-4 text-[15px] text-faint" aria-busy="true">
      {on && (
        <div className="flex animate-[fade-in_.2s_ease-out] flex-col items-center gap-3">
          <Boat size={48} bob />
          {label}
        </div>
      )}
    </main>
  );
}
