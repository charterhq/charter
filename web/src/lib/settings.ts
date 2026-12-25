import type { Messages } from "@/i18n";

// The parts of the settings (037), in one list for the menu, its search and the palette: what is of the person, what
// an administrator runs in the organization, what the platform team runs in the installation.
export type Part = "profile" | "integrations" | "members" | "keys" | "limits" | "audit" | "accounts" | "organizations";
export type PartGroup = "own" | "org" | "platform";
export const PARTS: { key: Part; group: PartGroup }[] = [
  { key: "integrations", group: "own" },
  { key: "profile", group: "own" },
  { key: "members", group: "org" },
  { key: "keys", group: "org" },
  { key: "limits", group: "org" },
  { key: "audit", group: "org" },
  { key: "accounts", group: "platform" },
  { key: "organizations", group: "platform" },
];

// partsOf are the parts the person may open.
export const partsOf = (who: { admin?: boolean; platform?: boolean }) => PARTS.filter((p) => p.group === "own" || (p.group === "org" ? who.admin : who.platform));

// matches says whether the word finds the part: by its name, its group or what people call it.
export function matches(t: Messages, p: { key: Part; group: PartGroup }, word: string) {
  const words = `${t.settingsPages.parts[p.key]} ${t.settingsPages.groups[p.group]} ${t.settingsPages.words[p.key]}`.toLowerCase().split(/\s+/);
  // from the start of a word: a part of one finds what nobody meant
  return word.toLowerCase().split(/\s+/).every((w) => words.some((x) => x.startsWith(w)));
}
