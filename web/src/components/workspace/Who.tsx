import * as PopoverPrimitive from "@radix-ui/react-popover";
import type { ReactNode } from "react";

// Who answers in the thread, on the shelf under the prompt box: the mark and the name. What it does and why it does
// nothing real is a press away; badge is what must be seen without one.
export function Who({ mark, name, badge, about, why }: { mark: ReactNode; name: string; badge?: string; about?: string; why?: string }) {
  const face = (
    <>
      <span className="flex shrink-0">{mark}</span>
      <b className="min-w-0 truncate font-medium text-foreground">{name}</b>
      {badge && <span className="shrink-0 rounded-md border px-1.5 text-caption">{badge}</span>}
    </>
  );
  if (!about) return <span className="flex min-w-0 items-center gap-2">{face}</span>;
  return (
    <PopoverPrimitive.Root>
      <PopoverPrimitive.Trigger className="-ml-1.5 flex h-8 min-w-0 items-center gap-2 rounded-lg px-1.5 transition-colors hover:bg-accent data-[state=open]:bg-accent">{face}</PopoverPrimitive.Trigger>
      <PopoverPrimitive.Portal>
        <PopoverPrimitive.Content side="top" align="start" sideOffset={6} collisionPadding={10} aria-label={name} className="ws-menu z-50 w-[min(18rem,calc(100vw-20px))] rounded-xl border bg-popover px-3.5 py-3 text-ui shadow-floating outline-none">
          <p className="font-medium [overflow-wrap:anywhere]">{name}</p>
          <p className="mt-0.5 text-muted-foreground first-letter:uppercase">{about}</p>
          {why && <p className="mt-2 text-small text-faint">{why}</p>}
        </PopoverPrimitive.Content>
      </PopoverPrimitive.Portal>
    </PopoverPrimitive.Root>
  );
}
