// Takes the screenshots of the site from the demo stand (site/scripts/demo/seed.sh): four screens of
// the product frame at 2000 and 1000 wide, three crops for the feature cards, and the link preview
// from the /og page of a running site. Only WebP and og.png land in site/public; the PNGs stay in a
// temporary folder. Run from the repo root:
//   node site/scripts/demo/shoot.mjs [ui url] [site url]
//   defaults: http://127.0.0.1:8096/ui/ and http://127.0.0.1:4321/
// Needs Google Chrome or the Chromium of Playwright (npx playwright install chromium).
import { mkdtempSync } from 'node:fs'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright-core'
import sharp from 'sharp'

const [ui = 'http://127.0.0.1:8096/ui/', site = 'http://127.0.0.1:4321/'] = process.argv.slice(2)
const shots = fileURLToPath(new URL('../../public/shots/', import.meta.url))
const pub = fileURLToPath(new URL('../../public/', import.meta.url))
const tmp = mkdtempSync(join(tmpdir(), 'charter-shots-'))
const browser = await chromium.launch({ channel: 'chrome' }).catch(() => chromium.launch())

const screen = async (page, name) => {
  const png = join(tmp, `${name}.png`)
  await page.screenshot({ path: png })
  await sharp(png).resize(2000).webp({ quality: 78 }).toFile(join(shots, `${name}.webp`))
  await sharp(png).resize(1400).webp({ quality: 78 }).toFile(join(shots, `${name}-1400.webp`))
  await sharp(png).resize(1000).webp({ quality: 76 }).toFile(join(shots, `${name}-1000.webp`))
  console.log(`screen ${name}`)
}
// a crop of an element; maxWidth cuts it from the left, the card fades the rest out anyway
const crop = async (page, name, locator, pad = 1, maxWidth = Infinity) => {
  await locator.waitFor()
  const b = await locator.boundingBox()
  const png = join(tmp, `${name}.png`)
  await page.screenshot({ path: png, clip: { x: b.x - pad, y: b.y - pad, width: Math.min(maxWidth, b.width + pad * 2), height: b.height + pad * 2 } })
  await sharp(png).webp({ quality: 82 }).toFile(join(shots, `${name}.webp`))
  console.log(`crop ${name} ${Math.round(b.width)}×${Math.round(b.height)}`)
}

try {
  const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, colorScheme: 'dark' })
  const page = await context.newPage()
  page.setDefaultTimeout(15000)
  await page.goto(ui)
  await page.fill('input[type=password]', 'ops-token-0123456789')
  await page.getByRole('button', { name: /Sign in/ }).click()
  await page.waitForTimeout(2500)

  // the builder: a fresh draft shows the greeting of the builder and the map of the brief
  // the UI keeps a live connection, so the network never goes idle: wait for the DOM and a beat
  const view = (q) => page.goto(new URL(q, ui).href, { waitUntil: 'domcontentloaded' })
  await view('./')
  await page.getByRole('button', { name: /Create an agent/ }).click().catch(() => {})
  await page.waitForTimeout(2500)
  await screen(page, 'builder')

  await view('?view=agents')
  await page.waitForTimeout(1500)
  await screen(page, 'agents')
  await crop(page, 'c-waits', page.getByText('Waiting for you').first().locator('xpath=ancestor::*[contains(@class,"rounded")][1]'), 1, 660)

  await page.keyboard.press('Meta+k')
  await page.waitForTimeout(1200)
  await screen(page, 'palette')
  await page.keyboard.press('Escape')

  // a paused agent: its header with the reason
  await view('?view=agents&agent=incident-digest')
  await page.waitForTimeout(1500)
  const title = page.locator('h1:visible', { hasText: 'incident-digest' })
  await crop(page, 'c-paused', title.locator('xpath=ancestor::*[.//*[starts-with(normalize-space(.), "Paused by")]][1]'), 12, 680)

  // the journal with one run open; the steps of the run
  await view('?view=journal')
  await page.waitForTimeout(1500)
  await page.getByText('ticket-router', { exact: true }).nth(1).click()
  await page.waitForTimeout(2000)
  await screen(page, 'journal')
  await crop(page, 'c-run', page.getByText('Steps', { exact: true }).first().locator('xpath=ancestor::*[contains(@class,"rounded")][1]'))
  await context.close()

  // the link preview
  const og = await browser.newPage({ viewport: { width: 1200, height: 630 } })
  await og.goto(new URL('/og', site).href, { waitUntil: 'networkidle' })
  await og.screenshot({ path: join(pub, 'og.png') })
  console.log('og.png')
} finally {
  await browser.close()
}
