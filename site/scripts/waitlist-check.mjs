// The whole way of the waitlist in a browser: sign up, open the letter, answer, leave. It runs the
// built page with the function, a local base and a fake mail service; no real letter goes out.
//   npm run build && node scripts/waitlist-check.mjs /tmp/waitlist-check
import { execFileSync, spawn } from 'node:child_process'
import { mkdirSync, mkdtempSync, rmSync } from 'node:fs'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import assert from 'node:assert/strict'
import { chromium } from 'playwright-core'

const out = process.argv[2] ?? '/tmp/waitlist-check'
const PORT = 8791
const MAIL = 8792
const base = `http://127.0.0.1:${PORT}`
const wrangler = ['--yes', 'wrangler@4.149.0']
const state = mkdtempSync(join(tmpdir(), 'waitlist-'))
mkdirSync(out, { recursive: true })

const letters = []
let refuse = false
const mail = createServer((req, res) => {
  let body = ''
  req.on('data', (d) => (body += d))
  req.on('end', () => {
    if (!refuse) letters.push(JSON.parse(body))
    res.writeHead(refuse ? 500 : 200, { 'Content-Type': 'application/json' }).end('{"id":"1"}')
  })
}).listen(MAIL, '127.0.0.1')

const server = spawn(
  'npx',
  [...wrangler, 'pages', 'dev', 'dist', '--ip', '127.0.0.1', '--port', String(PORT), '--persist-to', state, '--compatibility-date', '2026-10-01',
    '--d1', 'DB=waitlist', '-b', 'RESEND_API_KEY=test', '-b', 'TELEGRAM_WEBHOOK_SECRET=hush', '-b', 'WAITLIST_FROM=Charter <test@example.com>', '-b', `RESEND_URL=http://127.0.0.1:${MAIL}`],
  { stdio: ['ignore', 'pipe', 'pipe'], detached: true },
)
let log = ''
server.stdout.on('data', (d) => (log += d))
server.stderr.on('data', (d) => (log += d))

const call = (method, body, origin = base) =>
  fetch(`${base}/api/waitlist`, { method, headers: { Origin: origin, 'Content-Type': 'application/json' }, body: JSON.stringify(body) })

let browser
try {
  for (let i = 0; ; i++) {
    if (await fetch(base).then((r) => r.ok, () => false)) break
    assert(server.exitCode === null && i < 60, `the server did not start\n${log}`)
    await new Promise((r) => setTimeout(r, 500))
  }
  // the first request makes the file of the local base, then the table goes into it
  await call('PATCH', { token: 'x' })
  const files = execFileSync('/usr/bin/find', [join(state, 'v3/d1'), '-name', '*.sqlite', '-not', '-name', 'metadata.sqlite'], { encoding: 'utf8' }).trim().split('\n')
  assert.equal(files.length, 1, files.join())
  const sql = (q) => execFileSync('sqlite3', ['-cmd', '.timeout 5000', files[0], q], { encoding: 'utf8' }).trim()
  sql('.read db/waitlist.sql')

  browser = await chromium.launch({ channel: 'chrome' }).catch(() => chromium.launch())
  for (const [w, h] of [[1440, 900], [390, 844]]) {
    const email = `ann${w}@example.com`
    const page = await browser.newPage({ viewport: { width: w, height: h } })
    const errors = []
    page.on('pageerror', (e) => errors.push(e.message))
    const hero = page.locator('.hero .wait')
    const shot = async (name) => (await page.waitForTimeout(1200), page.screenshot({ path: `${out}/${w}-${name}.png` }))
    await page.goto(base, { waitUntil: 'load', timeout: 10_000 })
    await shot('1-hero')
    await hero.locator('summary').click()
    await shot('2-privacy')
    await hero.locator('summary').click()
    await hero.locator('input[type=email]').fill(email)
    await hero.locator('[data-join] button').click()
    await hero.getByText('Check your inbox').waitFor()
    await shot('3-sent')
    const { to, text } = letters.at(-1)
    assert.deepEqual(to, [email])
    assert.equal(sql(`SELECT confirmed_at IS NULL FROM waitlist WHERE email='${email}'`), '1')

    await page.goto('about:blank')
    await page.goto(text.match(/\S+#waitlist=\S+/)[0], { waitUntil: 'load', timeout: 10_000 })
    await hero.getByText('You are on the list').waitFor()
    assert.equal(new URL(page.url()).hash, '')
    await shot('4-joined')
    await hero.locator('input[name=answer]').fill("Sort the support inbox; don't drop it")
    await hero.locator('[data-ask] button').click()
    await hero.getByText('Thank you').waitFor()
    assert.equal(sql(`SELECT confirmed_at IS NOT NULL, answer FROM waitlist WHERE email='${email}'`), "1|Sort the support inbox; don't drop it")

    await page.goto('about:blank')
    await page.goto(text.match(/\S+#leave=\S+/)[0], { waitUntil: 'load', timeout: 10_000 })
    await hero.getByText('is removed').waitFor()
    assert.equal(sql(`SELECT count(*) FROM waitlist WHERE email='${email}'`), '0')

    const foot = page.locator('.cta .wait')
    await foot.scrollIntoViewIfNeeded()
    await foot.locator('input[type=email]').fill(`foot${w}@example.com`)
    await foot.locator('[data-join] button').click()
    await foot.getByText('Check your inbox').waitFor()
    assert.equal(sql(`SELECT place FROM waitlist WHERE email='foot${w}@example.com'`), 'end')
    await page.goto(base, { waitUntil: 'load', timeout: 10_000 })
    await page.evaluate(() => scrollTo(0, document.body.scrollHeight))
    await shot('5-end')
    assert(await page.evaluate(() => [...document.querySelectorAll('.wait *:not(.wait-trap)')].every((e) => e.getBoundingClientRect().right <= innerWidth)), `${w}: the form is wider than the screen`)
    assert.deepEqual(errors, [])
    await page.close()
  }

  // the bot: join from the site, answer, leave; a block takes the person off the list as well
  const tell = (update, secret = 'hush') =>
    fetch(`${base}/api/telegram`, { method: 'POST', headers: { 'X-Telegram-Bot-Api-Secret-Token': secret }, body: JSON.stringify(update) })
  const write = async (text, type = 'private') => (await tell({ message: { chat: { id: 7, type }, text } })).text()
  const listed = () => sql('SELECT place, answer FROM telegram WHERE chat_id=7')
  assert.equal((await tell({}, 'guess')).status, 403)
  assert.match(await write('Hello'), /puts you on/)
  assert.equal(await write('/start hero', 'group'), '')
  assert.equal(listed(), '')
  const joined = JSON.parse(await write('/start hero'))
  assert.equal(joined.method, 'sendMessage')
  assert.equal(joined.chat_id, 7)
  assert.match(await write('Read the logs'), /Thank you/)
  await write('/start')
  assert.equal(listed(), 'hero|Read the logs')
  assert.match(await write('/stop'), /off the list/)
  assert.equal(listed(), '')
  await write('/start')
  assert.equal(listed(), 'bot|')
  await tell({ my_chat_member: { chat: { id: 7, type: 'private' }, new_chat_member: { status: 'kicked' } } })
  assert.equal(listed(), '')

  // two quick requests send one letter, and the same answer comes to both
  let n = letters.length
  const twice = await Promise.all([1, 2].map(() => call('POST', { email: 'Two@Example.com' })))
  assert.deepEqual(twice.map((r) => r.status), [200, 200])
  assert.equal(letters.length, n + 1)
  // a refused letter is said so, and the next try sends it
  refuse = true
  assert.equal((await call('POST', { email: 'late@example.com' })).status, 502)
  refuse = false
  assert.equal((await call('POST', { email: 'late@example.com' })).status, 200)
  assert.equal(letters.at(-1).to[0], 'late@example.com')
  n = letters.length
  assert.equal((await call('POST', { email: 'no' })).status, 400)
  assert.equal((await call('POST', { email: 'a@example.com' }, 'https://evil.example')).status, 400)
  assert.equal((await call('POST', { email: 'bot@example.com', company: 'x' })).status, 200)
  assert.equal((await call('PATCH', { token: 'nobody' })).status, 404)
  // the cap of letters a day
  sql(`WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM c WHERE i<90) INSERT INTO waitlist SELECT 'c'||i, 'c'||i, 'hero', ${Date.now()}, ${Date.now()}, NULL, NULL FROM c`)
  assert.equal((await call('POST', { email: 'over@example.com' })).status, 429)
  assert.equal(letters.length, n)
  console.log(`ok, shots: ${out}`)
} catch (e) {
  console.error(log.slice(-3000))
  throw e
} finally {
  await browser?.close()
  mail.close()
  if (server.exitCode === null) process.kill(-server.pid)
  rmSync(state, { recursive: true, force: true })
}
