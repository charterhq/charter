import type { ReactNode } from "react";
import { Tabs, TabsList, TabsTrigger } from "./arc/tabs/tabs";
import { setParams, useSearch } from "@/lib/url";

// Sections are the parts of a section of the settings, as tabs over the screen of the part; the part is
// kept in the address (?part=), so a reload and a link come back to it.
// width is the width of the screens of the parts, so the tabs stand over them.
export function Sections<K extends string>(props: { width: "max-w-4xl" | "max-w-6xl"; parts: { key: K; label: string; screen: () => ReactNode }[] }) {
  const asked = useSearch().get("part");
  const part = props.parts.find((p) => p.key === asked) ?? props.parts[0];
  return (
    <div className="flex min-h-0 flex-1 flex-col">
      {props.parts.length > 1 && (
        <div className={`mx-auto w-full ${props.width} px-4 pt-4 md:px-6`}>
          <Tabs value={part.key} onValueChange={(v) => setParams({ part: v === props.parts[0].key ? null : v })}>
            <TabsList>
              {props.parts.map((p) => (
                <TabsTrigger key={p.key} value={p.key}>
                  {p.label}
                </TabsTrigger>
              ))}
            </TabsList>
          </Tabs>
        </div>
      )}
      {part.screen()}
    </div>
  );
}
