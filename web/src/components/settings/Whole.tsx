import { Button } from "../arc/button/button";
import { Boat } from "../Mascot";
import { useT } from "@/i18n";

// Whole holds the place of a page until its first answer, and says when there is none.
export function Whole({ failed, onRetry }: { failed: boolean; onRetry: () => void }) {
  const u = useT().keys;
  return (
    <main className="grid flex-1 place-items-center p-4 text-center">
      {failed ? (
        <div className="flex flex-col items-center gap-3 text-body text-faint">
          {u.failed}
          <Button variant="secondary" size="sm" onClick={onRetry}>
            {u.retry}
          </Button>
        </div>
      ) : (
        <Boat size={48} bob />
      )}
    </main>
  );
}
