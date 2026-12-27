// The address of a screenshot. Browsers and the CDN keep /shots for a week (public/_headers), so the
// version changes with every new set of screenshots: it is the release they were taken from.
const VERSION = '0.40.0'
export const shot = (name: string) => `/shots/${name}.webp?v=${VERSION}`
