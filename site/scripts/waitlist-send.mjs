// Sends src/content/launch.ts to everyone on the waitlist, by email and in Telegram. How to run it is
// in README.md, The waitlist. Without --test or --send it only counts.
import { execFileSync } from 'node:child_process'
import { appendFileSync, existsSync, readFileSync } from 'node:fs'
import { setTimeout as sleep } from 'node:timers/promises'
import { launch } from '../src/content/launch.ts'

const SITE = 'https://charterhq.io'
const { RESEND_API_TOKEN, TELEGRAM_API_TOKEN, WAITLIST_TEST_EMAIL, WAITLIST_TEST_CHAT, WAITLIST_FROM = 'Charter <cloud@charterhq.io>' } = process.env
const MAIL = process.env.RESEND_URL ?? 'https://api.resend.com/emails'
const BOT = `${process.env.TELEGRAM_URL ?? 'https://api.telegram.org'}/bot${TELEGRAM_API_TOKEN}/sendMessage`
const args = process.argv.slice(2)
const value = (name) => (args.includes(name) ? args[args.indexOf(name) + 1] : undefined)
const test = args.includes('--test')
const send = args.includes('--send')
const fail = (text) => {
  console.error(text)
  process.exit(1)
}

// WAITLIST_LIST is a file with the same shape for the check
function list() {
  if (process.env.WAITLIST_LIST) return JSON.parse(readFileSync(process.env.WAITLIST_LIST, 'utf8'))
  const query = (sql) => {
    const out = execFileSync('npx', ['--yes', 'wrangler@4.149.0', 'd1', 'execute', 'charter-waitlist', '--env', 'production', '--remote', '--json', '--command', sql], {
      encoding: 'utf8',
      maxBuffer: 1 << 28,
      cwd: new URL('..', import.meta.url),
      // the login of wrangler, not a token of another job
      env: { ...process.env, CLOUDFLARE_API_TOKEN: undefined },
    })
    return JSON.parse(out)[0].results
  }
  return {
    emails: query('SELECT email, token FROM waitlist WHERE confirmed_at IS NOT NULL ORDER BY confirmed_at'),
    chats: query('SELECT chat_id FROM telegram ORDER BY created_at'),
  }
}

// ann+news@example.com and ann@example.com are one mailbox: the first confirmed one gets the letter
const mailbox = (email) => email.replace(/\+[^@]*@/, '@')

const { emails, chats } = list()
const seen = new Set()
const one = emails.filter((p) => !seen.has(mailbox(p.email)) && seen.add(mailbox(p.email)))
// the journal keeps the tokens of the letters and the numbers of the chats, no addresses
let people = [
  ...one.map((p) => ({ key: `mail:${p.token}`, email: p.email, token: p.token })),
  ...chats.map((c) => ({ key: `chat:${c.chat_id}`, chat: c.chat_id })),
]
console.log(`${one.length} mailboxes (${emails.length} addresses) and ${chats.length} chats: ${people.length} people`)
if (!test && !send) process.exit()
if (!RESEND_API_TOKEN || !TELEGRAM_API_TOKEN) fail('set RESEND_API_TOKEN and TELEGRAM_API_TOKEN')

const journal = value('--journal')
const state = new Map()
const note = (key, what) => {
  state.set(key, what)
  if (journal) appendFileSync(journal, `${JSON.stringify({ name: launch.name, key, what, at: new Date().toISOString() })}\n`)
}
if (test) {
  if (!WAITLIST_TEST_EMAIL && !WAITLIST_TEST_CHAT) fail('set WAITLIST_TEST_EMAIL or WAITLIST_TEST_CHAT')
  // only people of the list, so the links in the letter work
  people = people.filter((p) => (p.email && p.email === WAITLIST_TEST_EMAIL) || (p.chat && String(p.chat) === WAITLIST_TEST_CHAT))
  if (!people.length) fail('the test address and chat are not on the list')
} else {
  if (!launch.link) fail('set the link in src/content/launch.ts')
  if (!journal) fail('--journal <file> is needed: it keeps who has got the message')
  if (Number(value('--send')) !== people.length) fail(`--send ${people.length} is needed to send to all of them`)
  if (existsSync(journal))
    for (const line of readFileSync(journal, 'utf8').split('\n').filter(Boolean)) {
      const e = JSON.parse(line)
      if (e.name === launch.name) state.set(e.key, e.what)
    }
}

const link = launch.link || SITE
const mark = test ? '[Test] ' : ''
const html = (s) => s.replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/https:\/\/\S+/g, (u) => `<a href="${u}">${u}</a>`)

function request(p) {
  if (p.chat)
    return [BOT, {}, { chat_id: p.chat, text: `${mark}⛵ ${launch.text} ${link}\n\n${launch.after}\n\n/stop takes you off the list.`, reply_markup: { inline_keyboard: [[{ text: launch.button, url: link }]] }, link_preview_options: { url: link, prefer_large_media: true, show_above_text: true } }]
  const leave = `${SITE}/#leave=${p.token}`
  return [
    MAIL,
    // Resend sends one letter for one key within a day, even if the answer to the first try was lost
    { Authorization: `Bearer ${RESEND_API_TOKEN}`, ...(test ? {} : { 'Idempotency-Key': `${launch.name}/${p.token}` }) },
    {
      from: WAITLIST_FROM,
      to: [p.email],
      subject: mark + launch.subject,
      headers: { 'List-Unsubscribe': `<${leave}>` },
      text: `Hello,\n\n${launch.text}\n${link}\n\n${launch.after}\n\n${launch.leave} Remove the address: ${leave}\n\nCharter\n`,
      html: `<p>Hello,</p>\n<p>${html(launch.text)}<br>${html(link)}</p>\n<p>${html(launch.after)}</p>\n<p>${html(launch.leave)} <a href="${leave}">Remove the address</a>.</p>\n<p>Charter</p>`,
    },
  ]
}

const count = { sent: 0, before: 0, gone: 0, refused: 0, unknown: 0 }
let quota = false
for (const p of people) {
  const was = state.get(p.key)
  if (was === 'sent' || was === 'gone') {
    count.before++
    continue
  }
  // Telegram has no key against doubles: a chat with a lost answer is left to a person
  if (was === 'trying' && p.chat) {
    count.unknown++
    continue
  }
  if (p.email && quota) continue
  const [url, headers, body] = request(p)
  note(p.key, 'trying')
  for (let attempt = 1; ; attempt++) {
    const r = await fetch(url, { method: 'POST', headers: { 'Content-Type': 'application/json', ...headers }, body: JSON.stringify(body), signal: AbortSignal.timeout(20_000) }).catch(() => null)
    if (!r) {
      count.unknown++
      break
    }
    const answer = await r.json().catch(() => ({}))
    if (r.ok) {
      note(p.key, 'sent')
      count.sent++
      break
    }
    if (r.status === 429 && /quota/.test(answer.name ?? '')) {
      note(p.key, 'refused')
      quota = true
      console.log(`Resend: ${answer.name}. The rest of the letters wait for the next run.`)
      break
    }
    if (r.status === 429 && attempt < 6) {
      await sleep(1000 * (answer.parameters?.retry_after ?? (Number(r.headers.get('retry-after')) || attempt)))
      continue
    }
    // 403 from Telegram: the person blocked the bot
    const gone = p.chat && r.status === 403
    note(p.key, gone ? 'gone' : 'refused')
    count[gone ? 'gone' : 'refused']++
    if (!gone) console.error(`${p.key}: ${r.status} ${answer.name ?? answer.description ?? ''}`)
    break
  }
  await sleep(p.chat ? 50 : 200) // Telegram takes about 30 messages a second, Resend 10 requests
}
console.log(`sent ${count.sent}, sent before ${count.before}, blocked the bot ${count.gone}, refused ${count.refused}, no answer ${count.unknown}`)
if (quota || count.refused || count.unknown) process.exitCode = 1
