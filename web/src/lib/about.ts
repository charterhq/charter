import { dialogSwitch } from "./dialog-switch";

const REPO = "https://github.com/charterhq/charter";

// Where Charter lives outside the installation. The community goes through the site: an invitation can
// change, and the versions people already run keep the address.
export const LINKS = {
  docs: "https://docs.charterhq.io",
  issues: `${REPO}/issues`,
  community: "https://charterhq.io/discord",
  site: "https://charterhq.io",
  source: REPO,
  license: `${REPO}/blob/main/LICENSING.md`,
};

// releaseNotes leads to the notes of a released version, and to all of them from any other build.
export const releaseNotes = (version: string) =>
  /^v?\d+\.\d+\.\d+$/.test(version) ? `${REPO}/releases/tag/v${version.replace(/^v/, "")}` : `${REPO}/releases`;

export const openLink = (url: string) => void window.open(url, "_blank", "noopener,noreferrer");

// "About Charter" is opened from the menu of the avatar and from the palette.
export const { open: openAbout, close: closeAbout, useOpen: useAboutOpen } = dialogSwitch();
