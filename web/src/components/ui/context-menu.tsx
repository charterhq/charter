import * as Menu from "@radix-ui/react-context-menu";
import { ChevronRight } from "lucide-react";
import { useSyncExternalStore, type ReactNode } from "react";

import { cn } from "@/lib/utils";

// A menu of our own on a right click (or a long press): items, separators, a second level. It knows
// nothing of agents; the caller builds the items for the place that was clicked.

export type MenuEntry = {
  label: string;
  icon?: ReactNode;
  /** At the end of the row: a count, a time, a shortcut. */
  hint?: ReactNode;
  onSelect?: () => void;
  disabled?: boolean;
  separatorBefore?: boolean;
  /** A second level: the row opens it instead of acting. */
  items?: MenuEntry[];
};

const panel = "z-50 min-w-52 overflow-hidden rounded-[10px] border bg-popover p-1 text-[13px] text-popover-foreground shadow-floating animate-[fade-in_.12s_ease-out]";
const row =
  "flex h-8 cursor-default select-none items-center gap-2 rounded-[7px] px-2.5 outline-none data-[disabled]:pointer-events-none data-[disabled]:opacity-50 data-[highlighted]:bg-surface data-[state=open]:bg-surface";

// On a narrow screen a second level has no room beside the menu: its items come inline, under a label.
const NARROW = "(max-width: 639px)";
const narrowNow = () => window.matchMedia(NARROW).matches;
const onNarrow = (f: () => void) => {
  const m = window.matchMedia(NARROW);
  m.addEventListener("change", f);
  return () => m.removeEventListener("change", f);
};

function Entries({ items, narrow }: { items: MenuEntry[]; narrow: boolean }) {
  return items.map((e, i) => (
    <div key={e.label + i} className="contents">
      {e.separatorBefore && i > 0 && <Menu.Separator className="-mx-1 my-1 h-px bg-border" />}
      {e.items && narrow ? (
        <Menu.Group>
          <Menu.Separator className="-mx-1 my-1 h-px bg-border" />
          <Menu.Label className="flex h-7 items-center gap-2 px-2.5 text-[12px] text-muted-foreground">
            {e.icon && <span className="grid size-4 place-items-center">{e.icon}</span>}
            {e.label}
          </Menu.Label>
          <div className="pl-4">
            <Entries items={e.items} narrow />
          </div>
        </Menu.Group>
      ) : e.items ? (
        <Menu.Sub>
          <Menu.SubTrigger className={row} disabled={e.disabled || e.items.length === 0}>
            {e.icon && <span className="grid size-4 place-items-center text-muted-foreground">{e.icon}</span>}
            <span className="flex-1 truncate">{e.label}</span>
            <ChevronRight size={14} className="text-faint" aria-hidden />
          </Menu.SubTrigger>
          <Menu.Portal>
            <Menu.SubContent className={panel} sideOffset={4} alignOffset={-4} collisionPadding={8}>
              <Entries items={e.items} narrow={false} />
            </Menu.SubContent>
          </Menu.Portal>
        </Menu.Sub>
      ) : (
        <Menu.Item className={row} disabled={e.disabled} onSelect={e.onSelect}>
          {e.icon && <span className="grid size-4 place-items-center text-muted-foreground">{e.icon}</span>}
          <span className="flex-1 truncate">{e.label}</span>
          {e.hint !== undefined && <span className="shrink-0 tabular-nums text-faint">{e.hint}</span>}
        </Menu.Item>
      )}
    </div>
  ));
}

export function ContextMenu({ items, label, children, onOpenChange }: { items: MenuEntry[]; label: string; children: ReactNode; onOpenChange?: (open: boolean) => void }) {
  const narrow = useSyncExternalStore(onNarrow, narrowNow, () => false);
  return (
    <Menu.Root onOpenChange={onOpenChange} modal={false}>
      <Menu.Trigger asChild>{children}</Menu.Trigger>
      <Menu.Portal>
        <Menu.Content aria-label={label} className={cn(panel)} collisionPadding={8}>
          <Entries items={items} narrow={narrow} />
        </Menu.Content>
      </Menu.Portal>
    </Menu.Root>
  );
}
