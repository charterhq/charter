import { useSyncExternalStore } from "react";

// dialogSwitch is one switch for a dialog opened from several places, such as a menu and the palette.
// undefined until first opened (the dialog loads then and stays, so it can animate out).
export function dialogSwitch() {
  let open: boolean | undefined;
  const listeners = new Set<() => void>();
  const set = (v: boolean) => {
    open = v;
    listeners.forEach((f) => f());
  };
  const subscribe = (f: () => void) => {
    listeners.add(f);
    return () => void listeners.delete(f);
  };
  return { open: () => set(true), close: () => set(false), useOpen: () => useSyncExternalStore(subscribe, () => open) };
}
