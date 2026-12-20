// The Charter boat: the mascot on a 12×12 grid without its two rows of water (brand/DESIGN.md, Boat).
// f sail, r flag, k mast, d hull, s porthole band, w eyes.
export const BOAT = [
  '......f.....',
  '.....ff.....',
  '....fff.....',
  '...ffff.r...',
  '..fffff.rr..',
  '.ffffff.rrr.',
  '......k.....',
  'ddddddddddd.',
  '.dsswsswssd.',
  '..dddddddd..',
]

export const cells = BOAT.flatMap((row, y) => [...row].map((c, x) => ({ c, x, y })).filter((v) => v.c !== '.'))
