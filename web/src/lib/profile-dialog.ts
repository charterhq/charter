import { useSyncExternalStore } from "react";

// The profile settings are opened from the menu of the avatar and from the palette: one switch for both.
// undefined until first opened (the dialog loads then and stays, so it can animate out).
let open: boolean | undefined;
const listeners = new Set<() => void>();
const set = (v: boolean) => {
  open = v;
  listeners.forEach((f) => f());
};
export const openProfile = () => set(true);
export const closeProfile = () => set(false);
export function useProfileOpen(): boolean | undefined {
  return useSyncExternalStore(
    (f) => {
      listeners.add(f);
      return () => listeners.delete(f);
    },
    () => open,
  );
}
