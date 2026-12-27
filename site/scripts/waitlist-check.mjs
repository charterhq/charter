// The whole way of the waitlist in a browser: sign up, open the letter, answer, leave. It runs the
// built page with the function, a local base, a fake mail service and a fake Turnstile;
// no real letter goes out.
//   npm run build && node scripts/waitlist-check.mjs /tmp/waitlist-check
import { execFileSync, spawn } from 'node:child_process'
import { mkdirSync, mkdtempSync, rmSync } from 'node:fs'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import assert from 'node:assert/strict'
import { chromium, firefox } from 'playwright-core'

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
    if (req.url === '/human') return res.end(JSON.stringify({ success: new URLSearchParams(body).get('response') === 'person' }))
    if (!refuse) letters.push(JSON.parse(body))
    res.writeHead(refuse ? 500 : 200, { 'Content-Type': 'application/json' }).end('{"id":"1"}')
  })
}).listen(MAIL, '127.0.0.1')

const server = spawn(
  'npx',
  [...wrangler, 'pages', 'dev', 'dist', '--ip', '127.0.0.1', '--port', String(PORT), '--persist-to', state, '--compatibility-date', '2026-10-01',
    '--d1', 'DB=waitlist', '-b', 'RESEND_API_KEY=test', '-b', 'TELEGRAM_WEBHOOK_SECRET=hush', '-b', 'WAITLIST_FROM=Charter <test@example.com>', '-b', 'TURNSTILE_SECRET=test', '-b', `TURNSTILE_URL=http://127.0.0.1:${MAIL}/human`, '-b', `RESEND_URL=http://127.0.0.1:${MAIL}`],
  { stdio: ['ignore', 'pipe', 'pipe'], detached: true },
)
let log = ''
server.stdout.on('data', (d) => (log += d))
server.stderr.on('data', (d) => (log += d))

const call = (method, body, origin = base) =>
  fetch(`${base}/api/waitlist`, { method, headers: { Origin: origin, 'Content-Type': 'application/json' }, body: JSON.stringify(method === 'POST' ? { human: 'person', ...body } : body) })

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

  // node scripts/waitlist-check.mjs <folder> firefox
  browser = process.argv[3] === 'firefox' ? await firefox.launch() : await chromium.launch({ channel: 'chrome' }).catch(() => chromium.launch())
  for (const [w, h] of [[1440, 900], [390, 844]]) {
    const email = `ann${w}@example.com`
    const page = await browser.newPage({ viewport: { width: w, height: h } })
    const errors = []
    let answer = 'robot'
    let loads = 0
    await page.route('https://challenges.cloudflare.com/**', (r) => (loads++, r.fulfill({ contentType: 'text/javascript', body: `window.turnstile = { render(el, o) { const ask = '${answer}' === 'robot'; if (ask) o['before-interactive-callback'](); setTimeout(() => o.callback('${answer}'), ask ? 800 : 50); return '1' }, remove() {} }` })))
    page.on('pageerror', (e) => errors.push(e.message))
    const hero = page.locator('.hero .wait')
    const done = page.locator('[data-done]')
    const shot = async (name) => (await page.waitForTimeout(1200), page.screenshot({ path: `${out}/${w}-${name}.png` }))
    await page.goto(base, { waitUntil: 'load', timeout: 10_000 })
    await shot('1-hero')
    assert.equal(loads, 0, 'Turnstile loads before anyone touches the form')
    await hero.locator('summary').click()
    await shot('2-privacy')
    await hero.locator('summary').click()
    await hero.locator('input[type=email]').fill(email)
    await hero.locator('[data-join] button').click()
    await hero.getByText('Tick the box').waitFor()
    await hero.getByText('not a bot. Try again').waitFor()
    assert.equal(await page.locator('.hero').evaluate((e) => ((e.scrollLeft = 50), e.scrollLeft)), 0, 'the hero scrolls sideways')
    assert.equal(sql(`SELECT count(*) FROM waitlist WHERE email='${email}'`), '0')
    answer = 'person'
    await page.reload({ waitUntil: 'load' })
    await hero.locator('input[type=email]').fill(email)
    await hero.locator('[data-join] button').click()
    await hero.getByText('Check your inbox').waitFor()
    await shot('3-sent')
    const { to, text } = letters.at(-1)
    assert.deepEqual(to, [email])
    assert.equal(sql(`SELECT confirmed_at IS NULL FROM waitlist WHERE email='${email}'`), '1')

    await page.goto('about:blank')
    await page.goto(text.match(/\S+#waitlist=\S+/)[0], { waitUntil: 'load', timeout: 10_000 })
    await done.getByText('Thank you, you are on the list').waitFor()
    assert.equal(new URL(page.url()).hash, '')
    await shot('4-joined')
    await done.locator('input[name=answer]').fill("Sort the support inbox; don't drop it")
    await done.locator('[data-ask] button').click()
    await done.getByText('we read every answer').waitFor()
    await done.getByText('Back to the page').click()
    assert(!(await done.isVisible()))
    assert(!(await hero.locator('[data-join]').isVisible()))
    assert.equal(sql(`SELECT confirmed_at IS NOT NULL, answer FROM waitlist WHERE email='${email}'`), "1|Sort the support inbox; don't drop it")

    await page.goto('about:blank')
    await page.goto(text.match(/\S+#leave=\S+/)[0], { waitUntil: 'load', timeout: 10_000 })
    await done.getByText('is removed').waitFor()
    await page.goto('about:blank')
    await page.goto(text.match(/\S+#waitlist=\S+/)[0], { waitUntil: 'load' })
    await done.getByText('no longer works').waitFor()
    await done.getByText('Back to the page').click()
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
  assert.match(await write('Hello'), /puts you on.*Website/)
  assert.match(await write('/help'), /puts you on.*Website/)
  assert.equal(await write('/start hero', 'group'), '')
  assert.equal(listed(), '')
  const joined = JSON.parse(await write('/start hero'))
  assert.equal(joined.method, 'sendMessage')
  assert.equal(joined.chat_id, 7)
  assert(joined.reply_markup.inline_keyboard.flat().some((b) => b.url === 'https://charterhq.io/'))
  assert.equal(joined.link_preview_options.url, 'https://charterhq.io/')
  assert.match(await write('Read the logs'), /Thank you/)
  await write('/start')
  assert.equal(listed(), 'hero|Read the logs')
  assert.match(await write('/stop'), /off the list/)
  assert.equal(listed(), '')
  await write('/start')
  assert.equal(listed(), 'bot|')
  await tell({ my_chat_member: { chat: { id: 7, type: 'private' }, new_chat_member: { status: 'kicked' } } })
  assert.equal(listed(), '')

  sql('DELETE FROM tries')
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
  assert.equal((await call('POST', { email: 'robot@example.com', human: 'robot' })).status, 403)
  assert.equal((await call('POST', { email: 'robot@example.com', human: undefined })).status, 403)
  assert.equal(letters.length, n)
  // one network has ten tries a day, and the base does not hold its address
  sql('DELETE FROM tries')
  const flood = []
  for (let i = 0; i < 12; i++) flood.push((await call('POST', { email: `flood${i}@example.com` })).status)
  assert.deepEqual(flood, [...Array(10).fill(200), 429, 429])
  assert.match(sql('SELECT DISTINCT mark FROM tries'), /^[0-9a-f]{64}$/)
  sql('DELETE FROM tries')
  n = letters.length
  // the cap counts letters: a refused one is not among them, a second one to the same address is
  const count = () => Number(sql('SELECT count(*) FROM letters'))
  assert.equal(count(), letters.length)
  sql("UPDATE waitlist SET sent_at = 0 WHERE email = 'late@example.com'")
  assert.equal((await call('POST', { email: 'late@example.com' })).status, 200)
  assert.equal(count(), n + 1)
  sql(`WITH RECURSIVE c(i) AS (SELECT ${count()} UNION ALL SELECT i+1 FROM c WHERE i<88) INSERT INTO letters (at) SELECT ${Date.now()} FROM c`)
  assert.equal(count(), 89)
  const last = await Promise.all(['x', 'y', 'z'].map((x) => call('POST', { email: `${x}@example.com` })))
  assert.deepEqual(last.map((r) => r.status).sort(), [200, 429, 429])
  assert.equal(letters.length, n + 2)
  // a day later there is room again
  sql(`UPDATE letters SET at = at - 86400001`)
  sql('UPDATE waitlist SET sent_at = 0')
  assert.equal((await call('POST', { email: 'x@example.com' })).status, 200)
  assert.equal(count(), 1)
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
