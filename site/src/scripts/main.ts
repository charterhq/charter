// The order of things on the landing page. The first screen is HTML and CSS: the text rises by a CSS
// animation and the cubes are drawn at build time. The light comes right after the first frame;
// smooth scroll, the scenes and the breathing of the cubes wait until the browser is idle, so a slow
// phone paints the headline first. Under reduced motion nothing moves (brand/DESIGN.md, Motion).
import { drawBeams } from './beams'
import { animateCubes } from './cube'
import { shimmer } from './ascii'

const motion = !matchMedia('(prefers-reduced-motion: reduce)').matches

copyButtons()
toStart()
requestAnimationFrame(() => setTimeout(drawBeams, 0))

const later = (f: () => void) => ('requestIdleCallback' in window ? requestIdleCallback(f, { timeout: 1500 }) : setTimeout(f, 300))
later(async () => {
  const scenes = await import('./scenes')
  scenes.dock(motion)
  scenes.cards(motion)
  if (!motion) return
  scenes.smoothScroll()
  scenes.hero()
  scenes.frame()
  scenes.wordmark()
  animateCubes()
  const pre = document.querySelector<HTMLElement>('[data-ascii]')
  if (pre) whenNear(pre, () => shimmer(pre))
})

function copyButtons() {
  for (const b of document.querySelectorAll<HTMLButtonElement>('[data-copy]')) {
    b.addEventListener('click', async () => {
      await navigator.clipboard.writeText(b.dataset.copy!)
      const label = b.textContent
      b.textContent = b.dataset.copied ?? 'Copied'
      setTimeout(() => (b.textContent = label), 1400)
    })
  }
}

// The links to the waitlist open the cloud side of the panel and put the cursor into its field.
function toStart() {
  const field = document.querySelector<HTMLInputElement>('#start input[type=email]')
  const cloud = document.querySelector<HTMLInputElement>('#start [value=cloud]')
  if (!field || !cloud) return
  for (const a of document.querySelectorAll('[data-to-start]'))
    a.addEventListener('click', (e) => {
      e.preventDefault()
      cloud.checked = true
      field.focus({ preventScroll: true })
      field.scrollIntoView({ block: 'center', behavior: motion ? 'smooth' : 'auto' })
    })
}

function whenNear(el: HTMLElement, f: () => void) {
  const io = new IntersectionObserver(
    (es) => {
      if (!es.some((e) => e.isIntersecting)) return
      io.disconnect()
      f()
    },
    { rootMargin: '800px 0px' },
  )
  io.observe(el)
}
