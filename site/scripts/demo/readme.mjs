// Takes the pictures of the README from the demo stand (site/scripts/demo/seed.sh): screens with
// agent cubes looking out from behind the top and the bottom edge, on a transparent background, so one
// picture fits both themes of GitHub. They land in .github/readme. Run from the repo root:
//   node site/scripts/demo/readme.mjs          the builder, the agents, the journal
//   node site/scripts/demo/readme.mjs map      the map of an agent, after site/scripts/demo/map.sh
// CHARTER_DEMO_UI is the address of the UI, http://127.0.0.1:8096/ui/ by default.
// Needs Node 22.18 or newer and Google Chrome or the Chromium of Playwright.
import { mkdirSync, readFileSync } from 'node:fs'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright-core'
import sharp from 'sharp'
import { shape } from '../../src/scripts/cube-geometry.ts'

const ui = process.env.CHARTER_DEMO_UI ?? 'http://127.0.0.1:8096/ui/'
const map = process.argv[2] === 'map'
const root = fileURLToPath(new URL('../../../', import.meta.url))
const out = join(root, '.github/readme')
mkdirSync(out, { recursive: true })

const W = 1440
const H = map ? 1010 : 930
const PAD = 116 // room above and below the screen for the cubes
const colors = Object.fromEntries(
  [...readFileSync(join(root, 'brand/DESIGN.md'), 'utf8').matchAll(/^ {4}(\w+): (oklch\([^)]*\))/gm)].map((m) => [m[1], m[2]]),
)

// x is the middle of a cube, out is how much of it shows, look is where it looks, -1 to 1
const CUBES = {
  builder: [
    { edge: 'top', x: 250, size: 150, out: 0.86, color: 'teal', look: [0.8, -0.6] },
    { edge: 'top', x: 1150, size: 124, out: 0.86, color: 'amber', look: [-0.8, -0.4] },
    { edge: 'bottom', x: 860, size: 140, out: 0.6, color: 'violet', look: [-0.4, 0.8] },
  ],
  agents: [
    { edge: 'top', x: 930, size: 146, out: 0.86, color: 'orchid', look: [-0.6, -0.6] },
    { edge: 'bottom', x: 270, size: 128, out: 0.6, color: 'sky', look: [0.7, 0.6] },
    { edge: 'bottom', x: 1190, size: 146, out: 0.62, color: 'rose', look: [-0.8, 0.7] },
  ],
  map: [
    { edge: 'top', x: 330, size: 146, out: 0.86, color: 'rose', look: [0.7, -0.5] },
    { edge: 'top', x: 1010, size: 124, out: 0.86, color: 'teal', look: [-0.7, -0.5] },
    { edge: 'bottom', x: 1090, size: 144, out: 0.6, color: 'orchid', look: [-0.6, 0.8] },
  ],
  journal: [
    { edge: 'top', x: 420, size: 128, out: 0.86, color: 'violet', look: [0.7, -0.5] },
    { edge: 'top', x: 1080, size: 150, out: 0.86, color: 'green', look: [-0.6, -0.7] },
    { edge: 'bottom', x: 620, size: 142, out: 0.6, color: 'amber', look: [0.5, 0.8] },
  ],
}

function cube({ edge, x, size, out: part, color, look }, i) {
  if (!colors[color]) throw new Error(`no cube colour ${color} in brand/DESIGN.md`)
  const s = shape(1, i, 0, { x: look[0], y: look[1], turn: 0, jump: 0 })
  // the body takes about 15 to 87 of the box of 100
  const shown = 0.72 * size * part
  const top = edge === 'top' ? PAD - shown - 0.15 * size : PAD + H + shown - 0.87 * size
  return `<svg viewBox="0 0 100 100" style="left:${x - size / 2}px;top:${top}px;width:${size}px;--cube-front:${colors[color]}">
    <clipPath id="c${i}"><path d="${s.outline}"/></clipPath><g clip-path="url(#c${i})"><path d="${s.outline}" fill="var(--cube-side)"/>
    ${s.sides.map((side) => (side ? `<path d="${side.d}" style="fill:${side.fill}"/>` : '')).join('')}
    <g transform="${s.face}">${s.eyes.map((e) => `<rect ${Object.entries(e).map(([k, v]) => `${k}="${v}"`).join(' ')} fill="#fff"/>`).join('')}</g></g></svg>`
}

const browser = await chromium.launch({ channel: 'chrome' }).catch(() => chromium.launch())
try {
  const context = await browser.newContext({ viewport: { width: W, height: H }, deviceScaleFactor: 2, colorScheme: 'dark' })
  const page = await context.newPage()
  page.setDefaultTimeout(15000)
  const frame = await context.newPage()
  await frame.setViewportSize({ width: W, height: H + 2 * PAD })

  const save = async (name) => {
    const png = (await page.screenshot()).toString('base64')
    await frame.setContent(`<style>
      body { margin: 0; background: transparent }
      svg { position: absolute; --cube-top: color-mix(in oklab, var(--cube-front), white 26%); --cube-side: color-mix(in oklab, var(--cube-front), black 38%) }
      img { position: absolute; left: 0; top: ${PAD}px; width: ${W}px; height: ${H}px; border-radius: 16px }
      i { position: absolute; left: 0; top: ${PAD}px; width: ${W}px; height: ${H}px; border-radius: 16px; box-shadow: inset 0 0 0 1px #ffffff24 }
      </style>${CUBES[name].map(cube).join('')}<img src="data:image/png;base64,${png}"><i></i>`)
    await frame.evaluate(() => document.querySelector('img').decode())
    const picture = await frame.screenshot({ omitBackground: true })
    const { size } = await sharp(picture).resize(2000).webp({ quality: 82 }).toFile(join(out, `${name}.webp`))
    console.log(`${name}.webp ${Math.round(size / 1024)} KB`)
  }
  // the UI keeps a live connection, so the network never goes idle: wait for the DOM and a beat
  const view = (q) => page.goto(new URL(q, ui).href, { waitUntil: 'domcontentloaded' })

  await view('./')
  await page.fill('input[type=password]', 'ops-token-0123456789')
  await page.getByRole('button', { name: /Sign in/ }).click()
  await page.getByText('On-call helper').first().waitFor()

  if (map) {
    await view('?view=agents&agent=support-desk')
    await page.getByText('3 scenarios').waitFor()
    await page.waitForTimeout(2500)
    await save('map')
    await browser.close()
    process.exit()
  }

  await page.getByText('On-call helper').first().click()
  await page.getByText('Should it answer every alert').waitFor()
  await page.waitForTimeout(1500)
  await save('builder')

  await view('?view=agents')
  await page.getByText('Waiting for you').first().waitFor()
  await page.waitForTimeout(1500)
  await save('agents')

  await view('?view=journal')
  await page.waitForTimeout(1500)
  await page.getByText('ticket-router', { exact: true }).nth(1).click()
  await page.getByText('Steps', { exact: true }).first().waitFor()
  await page.waitForTimeout(1500)
  await save('journal')
} finally {
  await browser.close()
}
