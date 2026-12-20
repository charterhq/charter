// Breathing of the agent cubes: Cube.astro draws the first frame at build time, this redraws the
// same SVG at 30 frames a second, only for cubes on screen, never under reduced motion.
import { shape } from './cube-geometry'

type Cube = {
  host: HTMLElement
  clip: SVGPathElement
  under: SVGPathElement
  sides: SVGPathElement[]
  face: SVGGElement
  eyes: SVGRectElement[]
  seed: number
  sway: number
  on: boolean
}

const EYE = ['x', 'y', 'width', 'height', 'rx'] as const

export function animateCubes() {
  if (matchMedia('(prefers-reduced-motion: reduce)').matches) return
  const cubes: Cube[] = [...document.querySelectorAll<HTMLElement>('[data-cube]')].map((host) => ({
    host,
    clip: host.querySelector('clipPath path')!,
    under: host.querySelector('.cube-under')!,
    sides: [...host.querySelectorAll<SVGPathElement>('.cube-side')],
    face: host.querySelector('.cube-face')!,
    eyes: [...host.querySelectorAll<SVGRectElement>('.cube-eye')],
    seed: Number(host.dataset.seed || 0),
    sway: Number(host.dataset.sway || 0),
    on: false,
  }))
  const io = new IntersectionObserver((es) => {
    for (const e of es) {
      const c = cubes.find((x) => x.host === e.target)
      if (c) c.on = e.isIntersecting
    }
  })
  cubes.forEach((c) => io.observe(c.host))

  let last = 0
  const loop = (ms: number) => {
    requestAnimationFrame(loop)
    if (ms - last < 33) return
    last = ms
    for (const c of cubes) if (c.on) draw(c, ms / 1000)
  }
  requestAnimationFrame(loop)
}

function draw(c: Cube, t: number) {
  const s = shape(t, c.seed, c.sway)
  c.clip.setAttribute('d', s.outline)
  c.under.setAttribute('d', s.outline)
  s.sides.forEach((side, i) => {
    const el = c.sides[i]
    if (!side) return el.setAttribute('display', 'none')
    el.removeAttribute('display')
    el.setAttribute('d', side.d)
    el.style.fill = side.fill
  })
  c.face.setAttribute('transform', s.face)
  s.eyes.forEach((e, j) => EYE.forEach((k) => c.eyes[j].setAttribute(k, e[k])))
}
