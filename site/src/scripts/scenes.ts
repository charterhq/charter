// The scroll scenes of the landing (brand/DESIGN.md, Motion): smooth scroll, the light and the cubes
// of the hero, the product frame straightening, the dock, the feature cards, the footer fan.
import gsap from 'gsap'
import { ScrollTrigger } from 'gsap/ScrollTrigger'
import Lenis from 'lenis'

gsap.registerPlugin(ScrollTrigger)
const $ = <T extends HTMLElement>(s: string) => document.querySelector<T>(s)
const $$ = <T extends HTMLElement>(s: string) => [...document.querySelectorAll<T>(s)]

export function smoothScroll() {
  const lenis = new Lenis({ autoRaf: false, lerp: 0.17, wheelMultiplier: 1.15 })
  lenis.on('scroll', ScrollTrigger.update)
  gsap.ticker.add((t) => lenis.raf(t * 1000))
  gsap.ticker.lagSmoothing(0)
}

// The light drifts with the pointer and sinks as the page scrolls; the cubes float up at their own speed.
export function hero() {
  const beams = $('[data-beams]')
  if (beams) {
    const bx = gsap.quickTo(beams, 'x', { duration: 1.2, ease: 'power3.out' })
    const by = gsap.quickTo(beams, 'y', { duration: 1.2, ease: 'power3.out' })
    addEventListener('pointermove', (e) => {
      bx((e.clientX / innerWidth - 0.5) * -40)
      by((e.clientY / innerHeight - 0.5) * -24)
    })
  }
  const range = { trigger: '.hero', start: 'top top', end: 'bottom top', scrub: true }
  gsap.to('.beams-in', { yPercent: 18, opacity: 0.35, ease: 'none', scrollTrigger: range })
  $$('[data-float]').forEach((c) => gsap.to(c, { y: Number(c.dataset.float), ease: 'none', scrollTrigger: range }))
  gsap.to('.hero-copy', { y: -60, opacity: 0, ease: 'none', scrollTrigger: { ...range, start: '30% top' } })
}

// The product frame comes up tilted 26° and is straight by the time its top reaches 20% of the screen.
export function frame() {
  gsap.fromTo(
    '[data-frame]',
    { rotateX: 26, scale: 0.88, y: 80, opacity: 0.6 },
    { rotateX: 0, scale: 1, y: 0, opacity: 1, ease: 'none', scrollTrigger: { trigger: '[data-frame-wrap]', start: 'top 100%', end: 'top 20%', scrub: true } },
  )
}

// The dock switches the screens; it walks through them every 4.5 s on its own until someone clicks.
export function dock(auto: boolean) {
  const data = $('[data-screens]')
  const caption = $('[data-caption]')
  if (!data || !caption) return
  const screens = JSON.parse(data.textContent!) as { key: string; title: string; text: string }[]
  let i = 0
  // a screen gets its image only when it is about to be shown
  const load = (k: number) => {
    const img = $$('[data-screen]').find((x) => x.dataset.screen === screens[k].key)
    if (img?.dataset.srcset && !img.srcset) img.srcset = img.dataset.srcset
  }
  load(1)
  const show = (k: number) => {
    i = k
    load(k)
    load((k + 1) % screens.length)
    const s = screens[k]
    $$('[data-screen]').forEach((img) => img.classList.toggle('on', img.dataset.screen === s.key))
    $$('[data-tab]').forEach((b) => {
      b.classList.toggle('on', b.dataset.tab === s.key)
      b.setAttribute('aria-selected', String(b.dataset.tab === s.key))
    })
    const strong = document.createElement('strong')
    strong.textContent = s.title
    const span = document.createElement('span')
    span.textContent = s.text
    caption.replaceChildren(strong, ' ', span)
    if (auto) gsap.fromTo(caption, { opacity: 0, y: 8 }, { opacity: 1, y: 0, duration: 0.45 })
  }
  $$('[data-tab]').forEach((b, k) =>
    b.addEventListener('click', () => {
      auto = false
      show(k)
    }),
  )
  setInterval(() => auto && show((i + 1) % screens.length), 4500)
}

// The light under the pointer on a card, and the cards rising as they come in. A card already on
// screen when this runs is left alone, so nothing flashes.
export function cards(motion: boolean) {
  $$('[data-spot]').forEach((c) =>
    c.addEventListener('pointermove', (e) => {
      const r = c.getBoundingClientRect()
      c.style.setProperty('--mx', `${e.clientX - r.left}px`)
      c.style.setProperty('--my', `${e.clientY - r.top}px`)
    }),
  )
  if (!motion) return
  $$('[data-reveal]')
    .filter((el) => el.getBoundingClientRect().top > innerHeight)
    .forEach((el, k) =>
      gsap.from(el, { y: 40, opacity: 0, duration: 0.9, ease: 'power3.out', delay: (k % 3) * 0.08, scrollTrigger: { trigger: el, start: 'top 88%' } }),
    )
}

// The footer wordmark: the letters lie flat and stand up one after another, hinged at their bottom
// edge, once the top of the word reaches 92% of the screen; they fold back on the way up. Played in
// time, not scrubbed: the footer ends the page and its scroll range is too short to see a scrub.
export function wordmark() {
  const letters = '[data-wordmark] span'
  gsap.set(letters, { rotateX: -92, opacity: 0.15 })
  gsap.to(letters, {
    rotateX: 0,
    opacity: 1,
    duration: 0.9,
    ease: 'back.out(1.6)',
    stagger: 0.09,
    scrollTrigger: { trigger: '[data-wordmark]', start: 'top 92%', toggleActions: 'play none none reverse' },
  })
}
