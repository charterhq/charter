// The ASCII boat of the final section is written at build time (Cta.astro); this only makes it live:
// a few characters of the boat change all the time and the two rows of waves run under the hull.
export function shimmer(pre: HTMLElement) {
  const runs = [...pre.querySelectorAll<HTMLElement>('[data-set]')]
  const waves = [...pre.querySelectorAll<HTMLElement>('[data-wave]')]
  const width = waves[0]?.textContent?.length ?? 0
  let t = 0
  setInterval(() => {
    t++
    for (let k = 0; k < 6; k++) {
      const run = runs[Math.floor(Math.random() * runs.length)]
      const set = run.dataset.set!
      const text = [...run.textContent!]
      const i = Math.floor(Math.random() * text.length)
      text[i] = set[Math.floor(Math.random() * set.length)]
      run.textContent = text.join('')
    }
    waves.forEach((el) => {
      const r = Number(el.dataset.wave)
      let s = ''
      for (let x = 0; x < width; x++) {
        const v = Math.sin((x + t * (r ? -0.6 : 0.8)) * 0.45 + r)
        s += v > 0.55 ? '~' : v > -0.2 ? '-' : r ? '_' : ' '
      }
      el.textContent = s
    })
  }, 110)
}
