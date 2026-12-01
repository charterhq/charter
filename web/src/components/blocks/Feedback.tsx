import { ThumbsDown, ThumbsUp } from "lucide-react";
import type { ReactNode } from "react";

import { useT } from "@/i18n";
import { cn } from "@/lib/utils";

export type Rating = "up" | "down";

// Feedback is the thumb up and down under an answer: a pressed thumb pressed again takes the rating back.
export function Feedback({ value, onChange, disabled }: { value?: Rating; onChange: (v: Rating | undefined) => void; disabled?: boolean }) {
  const t = useT();
  return (
    <>
      <Action label={t.blocks.goodResponse} pressed={value === "up"} disabled={disabled} onClick={() => onChange(value === "up" ? undefined : "up")}>
        <ThumbsUp size={14} aria-hidden className={cn(value === "up" && "fill-current")} />
      </Action>
      <Action label={t.blocks.badResponse} pressed={value === "down"} disabled={disabled} onClick={() => onChange(value === "down" ? undefined : "down")}>
        <ThumbsDown size={14} aria-hidden className={cn(value === "down" && "fill-current")} />
      </Action>
    </>
  );
}

// Action is a small icon button of an answer's row of actions.
export function Action({ label, pressed, disabled, onClick, children }: { label: string; pressed?: boolean; disabled?: boolean; onClick: () => void; children: ReactNode }) {
  return (
    <button
      type="button"
      onClick={onClick}
      disabled={disabled}
      aria-label={label}
      aria-pressed={pressed}
      title={label}
      className={cn(
        "grid size-8 place-items-center rounded-md transition-colors hover:bg-surface hover:text-foreground disabled:pointer-events-none",
        pressed ? "text-foreground" : "text-muted-foreground",
      )}
    >
      {children}
    </button>
  );
}
