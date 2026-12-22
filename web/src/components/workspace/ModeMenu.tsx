import * as PopoverPrimitive from "@radix-ui/react-popover";
import { Check, ChevronDown, MessageSquare, Wrench } from "lucide-react";
import { useState } from "react";
import { useT } from "@/i18n";
import { cn } from "@/lib/utils";

// Who answers in the thread: the agent itself or the one who changes it. It sits in the prompt box, where
// other chats keep their tools, and says under each choice what it means.

export type Mode = "work" | "edit";
export const modeIcon = { work: MessageSquare, edit: Wrench };

export function ModeMenu({ mode, locked, started, onPick }: { mode: Mode; locked: Partial<Record<Mode, string>>; started: boolean; onPick: (m: Mode) => void }) {
  const t = useT();
  const [open, setOpen] = useState(false);
  const Icon = modeIcon[mode];
  return (
    <PopoverPrimitive.Root open={open} onOpenChange={setOpen}>
      <PopoverPrimitive.Trigger asChild>
        <button type="button" title={t.ws.modeAsk} className="flex h-8 shrink-0 items-center gap-1.5 rounded-full px-2.5 text-[13px] text-muted-foreground transition-colors hover:bg-surface hover:text-foreground data-[state=open]:bg-surface data-[state=open]:text-foreground">
          <Icon size={15} aria-hidden />
          {t.ws.mode[mode]}
          <ChevronDown size={13} aria-hidden className={cn("text-faint transition-transform duration-200 ease-[cubic-bezier(.22,1,.36,1)]", open && "rotate-180")} />
        </button>
      </PopoverPrimitive.Trigger>
      <PopoverPrimitive.Portal>
        <PopoverPrimitive.Content side="top" align="start" sideOffset={6} collisionPadding={10} aria-label={t.ws.modeAsk} className="ws-menu z-50 w-[min(24rem,calc(100vw-20px))] rounded-xl border bg-popover p-1.5 shadow-floating outline-none">
          <p className="px-2 pt-1 pb-1.5 text-[12.5px] text-faint">{t.ws.modeAsk}</p>
          {(["work", "edit"] as const).map((id) => {
            const Row = modeIcon[id];
            return (
              <button
                key={id}
                type="button"
                aria-pressed={mode === id}
                disabled={!!locked[id]}
                onClick={() => {
                  setOpen(false);
                  if (id !== mode) onPick(id);
                }}
                className="flex w-full items-start gap-2.5 rounded-lg px-2 py-1.5 text-left transition-colors hover:bg-accent disabled:cursor-not-allowed disabled:opacity-60 disabled:hover:bg-transparent"
              >
                <Row size={15} aria-hidden className="mt-[3px] shrink-0 text-muted-foreground" />
                <span className="min-w-0 flex-1">
                  <span className="block text-[13.5px] text-foreground">{t.ws.mode[id]}</span>
                  <span className="block text-[12.5px] text-faint">{locked[id] ?? t.ws.modeHint[id]}</span>
                </span>
                {mode === id && <Check size={15} aria-hidden className="mt-[3px] shrink-0" />}
              </button>
            );
          })}
          {started && <p className="mt-1 border-t px-2 pt-2 pb-1 text-[12px] text-faint">{t.ws.opensNew}</p>}
        </PopoverPrimitive.Content>
      </PopoverPrimitive.Portal>
    </PopoverPrimitive.Root>
  );
}
