// The pages of /learn: the cubes breathe, the letters of the footer unfold; on a lesson the chapters move the film.
// Without JavaScript the film plays by its own controls and the text is all there.
import { animateCubes } from './cube'

const calm = matchMedia('(prefers-reduced-motion: reduce)').matches
const later = (f: () => void) => ('requestIdleCallback' in window ? requestIdleCallback(f, { timeout: 1500 }) : setTimeout(f, 300))
if (!calm)
  later(async () => {
    animateCubes()
    ;(await import('./scenes')).wordmark()
  })

const film = document.querySelector<HTMLVideoElement>('[data-film]')
if (film) lesson(film)

function lesson(film: HTMLVideoElement) {
  const row = document.querySelector<HTMLElement>('.chapters')!
  const chapters = [...row.querySelectorAll<HTMLAnchorElement>('[data-at]')]
  const starts = chapters.map((a) => Number(a.dataset.at))
  let now = -1
  const mark = (i: number) => {
    if (i === now) return
    now = i
    chapters.forEach((a, k) => (k === i ? a.setAttribute('aria-current', 'true') : a.removeAttribute('aria-current')))
    const li = chapters[i].parentElement!
    row.scrollTo({ left: li.offsetLeft - (row.clientWidth - li.offsetWidth) / 2, behavior: calm ? 'auto' : 'smooth' })
  }
  mark(0)
  film.addEventListener('timeupdate', () => mark(starts.reduce((k, at, i) => (film.currentTime >= at ? i : k), 0)))
  film.addEventListener('error', () => {
    film.hidden = true
    document.querySelector<HTMLElement>('.lesson-broken')!.hidden = false
  })
  const from = (at: number) => {
    const go = () => (film.currentTime = at + 0.05)
    if (film.readyState) go()
    else {
      film.addEventListener('loadedmetadata', go, { once: true })
      film.preload = 'metadata' // a play the browser refuses would load nothing
      film.load()
    }
    film.play().catch(() => {}) // a browser may ask for a press first: the film stands at the moment
    film.scrollIntoView({ block: 'center', behavior: calm ? 'auto' : 'smooth' })
  }
  for (const a of document.querySelectorAll<HTMLAnchorElement>('[data-at]'))
    a.addEventListener('click', (e) => {
      if (e.metaKey || e.ctrlKey || e.shiftKey) return
      e.preventDefault()
      from(Number(a.dataset.at))
    })
  const t = Number(new URLSearchParams(location.search).get('t'))
  if (t > 0 && t < Number.MAX_SAFE_INTEGER) from(t)
}
