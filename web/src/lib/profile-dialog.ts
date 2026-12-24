import { dialogSwitch } from "./dialog-switch";

// The profile settings are opened from the menu of the avatar and from the palette.
export const { open: openProfile, close: closeProfile, useOpen: useProfileOpen } = dialogSwitch();
