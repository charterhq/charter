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
  // follows the pointer; look trails it a little
  follows: boolean
  look: { x: number; y: number; turn: number; jump: number }
  // when the joy began, in milliseconds; 0 when the cube is calm
  joy: number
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
    follows: 'look' in host.dataset,
    look: { x: 0, y: 0, turn: 0, jump: 0 },
    joy: 0,
  }))
  const io = new IntersectionObserver((es) => {
    for (const e of es) {
      const c = cubes.find((x) => x.host === e.target)
      if (c) c.on = e.isIntersecting
    }
  })
  cubes.forEach((c) => io.observe(c.host))

  // a field in use is more interesting than the pointer
  let field: Element | null = null
  addEventListener('focusin', (e) => (field = (e.target as Element).matches('input[type=email]') ? (e.target as Element) : null))
  addEventListener('focusout', () => (field = null))
  let pointer: { x: number; y: number } | null = null
  addEventListener('pointermove', (e) => e.pointerType === 'mouse' && (pointer = { x: e.clientX, y: e.clientY }), { passive: true })

  // a click makes a cube happy, a new person on the waitlist makes all of them happy, one after another
  const happy = cubes.filter((c) => 'joy' in c.host.dataset)
  const cheer = (c: Cube) => {
    if (c.joy) return
    c.joy = performance.now()
    c.host.classList.add('joy')
  }
  happy.forEach((c) => c.host.addEventListener('click', () => cheer(c)))
  addEventListener('charter:joy', () => happy.forEach((c, i) => setTimeout(cheer, i * 110, c)))

  // On their own: all of them once when the page is there, then now and then a random one, never the
  // same twice in a row. They keep still while nobody sees them and while a person fills in the form.
  const greet = 700
  happy.forEach((c, i) => setTimeout(() => c.on && cheer(c), greet + i * 140))
  let before: Cube | undefined
  const now = () => {
    const free = happy.filter((c) => c.on && !c.joy && c !== before)
    if (free.length && !field && !document.hidden) cheer((before = free[Math.floor(Math.random() * free.length)]))
    setTimeout(now, 1800 + Math.random() * 2700)
  }
  setTimeout(now, greet + happy.length * 140 + 2500)

  let last = 0
  const loop = (ms: number) => {
    requestAnimationFrame(loop)
    if (ms - last < 33) return
    last = ms
    const on = cubes.filter((c) => c.on)
    // every place is read before anything is drawn, so the page is laid out once
    const box = field?.getBoundingClientRect()
    const at = box ? { x: box.left + box.width / 2, y: box.top + box.height / 2 } : pointer
    const goals = on.map((c) => {
      if (!c.follows || !at) return null
      const r = c.host.getBoundingClientRect()
      const near = (d: number) => Math.max(-1, Math.min(1, d / 320))
      return { x: near(at.x - r.left - r.width / 2), y: near(at.y - r.top - r.height / 2) }
    })
    on.forEach((c, i) => {
      const goal = goals[i]
      if (goal) {
        c.look.x += (goal.x - c.look.x) * 0.18
        c.look.y += (goal.y - c.look.y) * 0.18
      }
      rejoice(c, ms)
      draw(c, ms / 1000)
    })
  }
  requestAnimationFrame(loop)
}

const JOY = 900
function rejoice(c: Cube, ms: number) {
  if (!c.joy) return
  const p = Math.max(0, Math.min(1, (ms - c.joy) / JOY))
  c.look.turn = 360 * (1 - Math.pow(1 - p, 3))
  c.look.jump = 0.75 * Math.sin(Math.PI * Math.min(1, p * 1.25)) + (p > 0.8 ? 0.14 * Math.sin((Math.PI * (p - 0.8)) / 0.2) : 0)
  if (p < 1) return
  c.look.turn = c.look.jump = c.joy = 0
  c.host.classList.remove('joy')
}

function draw(c: Cube, t: number) {
  const s = shape(t, c.seed, c.sway, c.look)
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
  c.face.style.display = s.faces ? '' : 'none'
  s.eyes.forEach((e, j) => EYE.forEach((k) => c.eyes[j].setAttribute(k, e[k])))
}
