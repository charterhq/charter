import { type ClassValue, clsx } from "clsx";
import { extendTailwindMerge } from "tailwind-merge";

// The type scale of index.css: without it twMerge reads text-ui as a color and drops one of the two.
const twMerge = extendTailwindMerge({
  extend: { theme: { text: ["micro", "caption", "small", "ui", "item", "body", "heading", "title", "headline"] } },
});

export function cn(...inputs: ClassValue[]) {
  return twMerge(clsx(inputs));
}
