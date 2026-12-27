// Takes the pictures of the README from the demo stand (site/scripts/demo/seed.sh): screens with a few
// agent cubes looking out from behind their edges, on a transparent background, so one picture fits both
// themes of GitHub. They land in .github/readme. Run from the repo root:
//   node site/scripts/demo/readme.mjs          the builder, the agents, the journal
//   node site/scripts/demo/readme.mjs map      the map of an agent, after site/scripts/demo/map.sh
//   node site/scripts/demo/readme.mjs cubes    only places the cubes anew over the screens taken before
// CHARTER_DEMO_UI is the address of the UI, http://127.0.0.1:8096/ui/ by default.
// Needs Node 22.18 or newer and Google Chrome or the Chromium of Playwright.
import { existsSync, mkdirSync, readFileSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright-core'
import sharp from 'sharp'
import { shape } from '../../src/scripts/cube-geometry.ts'

const ui = process.env.CHARTER_DEMO_UI ?? 'http://127.0.0.1:8096/ui/'
const mode = process.argv[2]
const map = mode === 'map'
const root = fileURLToPath(new URL('../../../', import.meta.url))
const out = join(root, '.github/readme')
const taken = join(tmpdir(), 'charter-readme') // the bare screens
mkdirSync(out, { recursive: true })
mkdirSync(taken, { recursive: true })

const W = 1440
const SIDE = 34 // room at both sides of every picture, so the screens stay equally wide
const GAP = 12 // room above or below a screen without a cube there
const colors = Object.fromEntries(
  [...readFileSync(join(root, 'brand/DESIGN.md'), 'utf8').matchAll(/^ {4}(\w+): (oklch\([^)]*\))/gm)].map((m) => [m[1], m[2]]),
)

// Few cubes, and never two where one picture meets the next. at is the middle of a cube along its edge,
// out is how much of its body shows, look is where it looks, -1 to 1.
const CUBES = {
  builder: [
    { edge: 'top', at: 1130, size: 140, out: 0.86, color: 'amber', look: [-0.8, -0.4] },
    { edge: 'left', at: 640, size: 142, out: 0.31, color: 'teal', look: [-0.6, -0.2] },
  ],
  agents: [{ edge: 'right', at: 330, size: 142, out: 0.31, color: 'rose', look: [-0.6, 0.2] }],
  map: [{ edge: 'top', at: 320, size: 146, out: 0.86, color: 'orchid', look: [0.7, -0.5] }],
  journal: [
    { edge: 'left', at: 300, size: 136, out: 0.31, color: 'violet', look: [-0.6, 0.3] },
    { edge: 'bottom', at: 960, size: 142, out: 0.62, color: 'green', look: [-0.4, 0.8] },
  ],
}

// the body of a cube in its box of 100
const BODY = { left: 14, right: 86, top: 13, bottom: 87 }
const room = (cubes, edge) => Math.max(GAP, ...cubes.filter((c) => c.edge === edge).map((c) => ((c.size * (BODY.bottom - BODY.top)) / 100) * c.out + 6))

function cube({ edge, at, size, out: part, color, look }, i, top, height) {
  if (!colors[color]) throw new Error(`no cube colour ${color} in brand/DESIGN.md`)
  const s = shape(1, i, 0, { x: look[0], y: look[1], turn: 0, jump: 0 })
  const k = size / 100
  const wide = (BODY.right - BODY.left) * k * part
  const tall = (BODY.bottom - BODY.top) * k * part
  const x = { top: SIDE + at - size / 2, bottom: SIDE + at - size / 2, left: SIDE - wide - BODY.left * k, right: SIDE + W + wide - (100 - BODY.left) * k }[edge]
  const y = { top: top - tall - BODY.top * k, bottom: top + height + tall - BODY.bottom * k, left: top + at - size / 2, right: top + at - size / 2 }[edge]
  // the face is on the left side of a cube: behind the right edge it is mirrored to look out
  return `<svg viewBox="0 0 100 100" style="left:${x}px;top:${y}px;width:${size}px;--cube-front:${colors[color]};${edge === 'right' ? 'transform:scaleX(-1)' : ''}">
    <clipPath id="c${i}"><path d="${s.outline}"/></clipPath><g clip-path="url(#c${i})"><path d="${s.outline}" fill="var(--cube-side)"/>
    ${s.sides.map((side) => (side ? `<path d="${side.d}" style="fill:${side.fill}"/>` : '')).join('')}
    <g transform="${s.face}">${s.eyes.map((e) => `<rect ${Object.entries(e).map(([k, v]) => `${k}="${v}"`).join(' ')} fill="#fff"/>`).join('')}</g></g></svg>`
}

const browser = await chromium.launch({ channel: 'chrome' }).catch(() => chromium.launch())
try {
  const frame = await browser.newPage({ deviceScaleFactor: 2 })
  const compose = async (name) => {
    const png = readFileSync(join(taken, `${name}.png`))
    const height = (await sharp(png).metadata()).height / 2
    const top = room(CUBES[name], 'top')
    await frame.setViewportSize({ width: W + 2 * SIDE, height: Math.ceil(top + height + room(CUBES[name], 'bottom')) })
    const box = `position: absolute; left: ${SIDE}px; top: ${top}px; width: ${W}px; height: ${height}px; border-radius: 16px`
    await frame.setContent(`<style>
      body { margin: 0; overflow: hidden; background: transparent }
      svg { position: absolute; --cube-top: color-mix(in oklab, var(--cube-front), white 26%); --cube-side: color-mix(in oklab, var(--cube-front), black 38%) }
      img { ${box} } i { ${box}; box-shadow: inset 0 0 0 1px #ffffff24 }
      </style>${CUBES[name].map((c, i) => cube(c, i, top, height)).join('')}<img src="data:image/png;base64,${png.toString('base64')}"><i></i>`)
    await frame.evaluate(() => document.querySelector('img').decode())
    const picture = await frame.screenshot({ omitBackground: true })
    const { size } = await sharp(picture).resize(2140).webp({ quality: 82 }).toFile(join(out, `${name}.webp`))
    console.log(`${name}.webp ${Math.round(size / 1024)} KB`)
  }
  if (mode === 'cubes') {
    for (const name of Object.keys(CUBES)) if (existsSync(join(taken, `${name}.png`))) await compose(name)
    await browser.close()
    process.exit()
  }

  const context = await browser.newContext({ viewport: { width: W, height: map ? 1010 : 930 }, deviceScaleFactor: 2, colorScheme: 'dark' })
  const page = await context.newPage()
  page.setDefaultTimeout(15000)
  const save = async (name) => {
    await page.screenshot({ path: join(taken, `${name}.png`) })
    await compose(name)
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
