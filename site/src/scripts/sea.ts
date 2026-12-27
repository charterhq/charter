// The night sea: soft bands of light across a blue glow. A band is its place and width in percent, the
// strength of its light and the seconds of its slow sway.
export const bands: { x: number; w: number; light: number; s: number; warm?: boolean }[] = [
  { x: 14, w: 11, light: 0.533, s: 26 },
  { x: 26, w: 17, light: 0.817, s: 34 },
  { x: 44, w: 8, light: 0.516, s: 29 },
  { x: 52, w: 5.5, light: 0.731, s: 31, warm: true },
  { x: 58, w: 16, light: 0.817, s: 37 },
  { x: 75, w: 11, light: 0.602, s: 28 },
]
// how the light rises and falls across a band: where, the part of its strength, the cool and the warm colour
export const profile: [number, number, string, string][] = [
  [0, 0, '34,66,122', '128,66,62'],
  [12, 0.116, '34,66,122', '128,66,62'],
  [26, 0.395, '34,66,122', '128,66,62'],
  [42, 0.767, '46,78,131', '136,72,67'],
  [56, 1, '77,109,154', '158,86,78'],
  [68, 0.93, '99,131,171', '173,96,86'],
  [77, 0.721, '104,136,174', '176,98,88'],
  [86, 0.349, '104,136,174', '176,98,88'],
  [93, 0.104, '104,136,174', '176,98,88'],
  [100, 0, '104,136,174', '176,98,88'],
]

const TILT = (40 * Math.PI) / 180
const SWAY = 26 // pixels each way, across the bands
const EDGE = 32 // how far the canvas goes over the edge of the hero, so the sway shows no border
const SCALE = 0.5 // the light is soft: half the pixels are enough

// The page comes with the bands as CSS under two masks. Drawn like that, every frame of a cube beside
// them paints the masks again (Firefox fell to 46 frames of 120), so the browser draws the same
// picture once into two canvases, the even and the odd bands, and then only moves them.
export function sea() {
  const box = document.querySelector<HTMLElement>('.sea')
  const css = box?.querySelector<HTMLElement>('.sea-fade')
  if (!box || !css) return
  const layers = [0, 1].map((odd) => {
    const canvas = document.createElement('canvas')
    canvas.className = odd ? 'odd' : 'even'
    return { canvas, bands: bands.filter((_, i) => i % 2 === odd) }
  })
  let size = ''
  const draw = () => {
    const W = box.clientWidth
    const H = box.clientHeight
    if (!W || size === `${W} ${H}`) return
    size = `${W} ${H}`
    for (const layer of layers) paint(layer.canvas, layer.bands, W, H)
  }
  draw()
  if (!size) return
  css.before(...layers.map((l) => l.canvas))
  css.remove()
  let wait = 0
  new ResizeObserver(() => {
    clearTimeout(wait)
    wait = window.setTimeout(draw, 150)
  }).observe(box)
}

function paint(canvas: HTMLCanvasElement, list: typeof bands, W: number, H: number) {
  canvas.width = Math.ceil((W + 2 * EDGE) * SCALE)
  canvas.height = Math.ceil((H + 2 * EDGE) * SCALE)
  const ctx = canvas.getContext('2d')
  if (!ctx) return
  const base = () => ctx.setTransform(SCALE, 0, 0, SCALE, EDGE * SCALE, EDGE * SCALE)
  for (const b of list) {
    base()
    ctx.translate(W / 2, H / 2)
    ctx.rotate(TILT)
    const x = (b.x / 100 - 0.5) * 1.6 * W
    const w = (b.w / 100) * 1.6 * W
    const g = ctx.createLinearGradient(x, 0, x + w, 0)
    for (const [at, part, cool, warm] of profile) g.addColorStop(at / 100, `rgba(${b.warm ? warm : cool},${part * b.light})`)
    ctx.fillStyle = g
    ctx.fillRect(x, -1.5 * (W + H), w, 3 * (W + H))
  }
  // the two masks of .sea-fade and .sea-calm
  ctx.globalCompositeOperation = 'destination-in'
  base()
  const down = ctx.createLinearGradient(0, 0, 0, H)
  for (const [at, a] of [[0, 0.55], [0.22, 1], [0.58, 1], [0.8, 0.5], [1, 0]]) down.addColorStop(at, `rgba(0,0,0,${a})`)
  ctx.fillStyle = down
  ctx.fillRect(-EDGE, -EDGE, W + 2 * EDGE, H + 2 * EDGE)
  ctx.translate(W / 2, 0.49 * H)
  ctx.scale(0.47 * W, 0.5 * H)
  const calm = ctx.createRadialGradient(0, 0, 0, 0, 0, 1)
  for (const [at, a] of [[0, 0.16], [0.48, 0.18], [0.72, 0.42], [0.9, 0.8], [1, 1]]) calm.addColorStop(at, `rgba(0,0,0,${a})`)
  ctx.fillStyle = calm
  ctx.fillRect(-3, -3, 6, 6)
  canvas.style.setProperty('--dx', `${(SWAY * Math.cos(TILT)).toFixed(1)}px`)
  canvas.style.setProperty('--dy', `${(SWAY * Math.sin(TILT)).toFixed(1)}px`)
}
