import { Search } from "lucide-react";
import { Input } from "../arc/input/input";
import { cn } from "@/lib/utils";

// SearchField is one field to look a list through.
export function SearchField({ label, value, onValue, className }: { label: string; value: string; onValue: (v: string) => void; className?: string }) {
  return (
    <div className={cn("relative", className)}>
      <Search size={14} className="pointer-events-none absolute left-3 top-1/2 z-10 -translate-y-1/2 text-faint" aria-hidden />
      <Input label={label} hideLabel type="search" placeholder={label} value={value} onChange={(e) => onValue(e.target.value)} className="!pl-9" />
    </div>
  );
}
