import { useEffect, useState, type ReactNode } from "react";
import { Button } from "../arc/button/button";
import { useT } from "@/i18n";

// Later shows what it holds only when a wait has lasted: a file read in a blink never flashes "Loading".
export function Later({ children }: { children: ReactNode }) {
  const [on, setOn] = useState(false);
  useEffect(() => {
    const t = setTimeout(() => setOn(true), 400);
    return () => clearTimeout(t);
  }, []);
  return on ? children : null;
}

// LoadFailed is the place of a tab whose answer the core did not give: said so, with a way to ask again –
// never an empty state, which would tell something the core did not say.
export function LoadFailed({ onRetry, className = "min-h-[16rem]" }: { onRetry?: () => void; className?: string }) {
  const u = useT().agentUi;
  return (
    <div role="alert" className={`grid place-items-center text-center ${className}`}>
      <div className="flex flex-col items-center gap-3 text-[14px] text-faint">
        {u.loadFailed}
        {onRetry && (
          <Button variant="secondary" size="sm" onClick={onRetry}>
            {u.retry}
          </Button>
        )}
      </div>
    </div>
  );
}
