// Visual check of the landing page: every section at 2560, 1440 and 390 wide, in three modes – normal,
// reduced motion, without JavaScript – into a folder to look through. With --og it saves the link
// preview from /og into public/og.png instead.
//   node site/scripts/check.mjs http://127.0.0.1:4321/ /tmp/charter-check
//   node site/scripts/check.mjs http://127.0.0.1:4321/ --og
// Needs Google Chrome or the Chromium of Playwright (npx playwright install chromium).
import { mkdirSync } from 'node:fs'
import { fileURLToPath } from 'node:url'
import { chromium } from 'playwright-core'

const [base = 'http://127.0.0.1:4321/', out = '/tmp/charter-check'] = process.argv.slice(2)
const og = process.argv.includes('--og')

const launch = () =>
  chromium.launch({ channel: 'chrome' }).catch(() => chromium.launch())

const sections = ['.hero', '.product', '.features', '.open', '.cta', '.foot']
const modes = [
  { name: 'normal', context: {} },
  { name: 'still', context: { reducedMotion: 'reduce' } },
  { name: 'nojs', context: { javaScriptEnabled: false } },
]
const widths = [
  { w: 2560, h: 1300 },
  { w: 1440, h: 900 },
  { w: 390, h: 844 },
]

const browser = await launch()
try {
  if (og) {
    const page = await browser.newPage({ viewport: { width: 1200, height: 630 } })
    await page.goto(new URL('/og', base).href, { waitUntil: 'networkidle' })
    const file = fileURLToPath(new URL('../public/og.png', import.meta.url))
    await page.screenshot({ path: file, clip: { x: 0, y: 0, width: 1200, height: 630 } })
    console.log(`og: ${file}`)
  } else {
    mkdirSync(out, { recursive: true })
    const problems = []
    for (const mode of modes)
      for (const { w, h } of widths) {
        const context = await browser.newContext({ viewport: { width: w, height: h }, ...mode.context })
        const page = await context.newPage()
        page.on('pageerror', (e) => problems.push(`${mode.name} ${w}: ${e.message}`))
        await page.goto(base, { waitUntil: 'networkidle' })
        await page.waitForTimeout(1500)
        for (const s of sections) {
          const el = page.locator(s).first()
          if (!(await el.count())) {
            problems.push(`${mode.name} ${w}: no ${s}`)
            continue
          }
          // the top of the section to the top of the screen: a section that already shows its first line would not scroll
          await el.evaluate((e) => window.scrollTo({ top: e.getBoundingClientRect().top + window.scrollY, behavior: 'instant' }))
          await page.waitForTimeout(mode.name === 'normal' ? 1600 : 300)
          const box = await el.boundingBox()
          const top = Math.max(0, (await page.evaluate(() => scrollY)) + box.y)
          await page.screenshot({
            path: `${out}/${mode.name}-${w}-${s.slice(1)}.png`,
            clip: { x: 0, y: top - (await page.evaluate(() => scrollY)), width: w, height: Math.min(h, box.height) },
          })
        }
        // the headline is one, and it is visible in every mode
        const h1 = await page.locator('h1').count()
        if (h1 !== 1) problems.push(`${mode.name} ${w}: ${h1} h1`)
        await context.close()
      }
    console.log(`shots: ${out}`)
    if (problems.length) {
      console.error(problems.join('\n'))
      process.exitCode = 1
    }
  }
} finally {
  await browser.close()
}
