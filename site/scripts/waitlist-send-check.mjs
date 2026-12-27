// Checks scripts/waitlist-send.mjs against fake services: node scripts/waitlist-send-check.mjs
import { spawn } from 'node:child_process'
import { cpSync, mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from 'node:fs'
import { createServer } from 'node:http'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { fileURLToPath } from 'node:url'
import assert from 'node:assert/strict'

const dir = mkdtempSync(join(tmpdir(), 'send-'))
const here = fileURLToPath(new URL('..', import.meta.url))
mkdirSync(join(dir, 'scripts'))
mkdirSync(join(dir, 'src/content'), { recursive: true })
cpSync(join(here, 'scripts/waitlist-send.mjs'), join(dir, 'scripts/waitlist-send.mjs'))
const words = readFileSync(join(here, 'src/content/launch.ts'), 'utf8')
const put = (link) => writeFileSync(join(dir, 'src/content/launch.ts'), words.replace(/link: '[^']*'/, `link: '${link}'`))

let got = []
let quota = Infinity
let slow = true
const server = createServer((req, res) => {
  let body = ''
  req.on('data', (d) => (body += d))
  req.on('end', () => {
    const b = JSON.parse(body)
    const say = (status, o) => res.writeHead(status, { 'Content-Type': 'application/json' }).end(JSON.stringify(o))
    if (b.chat_id === 2) return say(403, { ok: false, description: 'Forbidden: bot was blocked by the user' })
    if (b.chat_id === 3 && slow) return (slow = false), say(429, { ok: false, parameters: { retry_after: 0.1 } })
    if (b.chat_id === 4) return req.socket.destroy()
    if (b.to && got.filter((x) => x.to).length >= quota) return say(429, { name: 'daily_quota_exceeded' })
    got.push({ ...b, idem: req.headers['idempotency-key'] })
    say(200, { ok: true })
  })
}).listen(0, '127.0.0.1')
await new Promise((r) => server.once('listening', r))
const url = `http://127.0.0.1:${server.address().port}`
const file = join(dir, 'list.json')
writeFileSync(file, JSON.stringify({
  emails: ['ann@example.com', 'ann+news@example.com', 'bob@example.com', 'eve@example.com'].map((email, i) => ({ email, token: `t${i}` })),
  chats: [1, 2, 3, 4].map((chat_id) => ({ chat_id })),
}))
const run = (...args) =>
  new Promise((resolve) => {
    const p = spawn('node', ['--no-warnings', join(dir, 'scripts/waitlist-send.mjs'), ...args], {
      env: { ...process.env, WAITLIST_LIST: file, RESEND_URL: url, TELEGRAM_URL: url, RESEND_API_TOKEN: 'x', TELEGRAM_API_TOKEN: 'x', WAITLIST_TEST_EMAIL: 'bob@example.com', WAITLIST_TEST_CHAT: '1' },
    })
    let out = ''
    p.stdout.on('data', (d) => (out += d))
    p.stderr.on('data', (d) => (out += d))
    p.on('close', (code) => resolve({ code, out }))
  })
const journal = join(dir, 'journal.jsonl')
try {
  put('')
  assert.match((await run()).out, /3 mailboxes \(4 addresses\) and 4 chats: 7 people/)
  assert.match((await run('--send', '7', '--journal', journal)).out, /set the link/)
  assert.equal(got.length, 0)
  assert.equal((await run('--test')).code, 0)
  assert.deepEqual(got.map((x) => x.to?.[0] ?? x.chat_id), ['bob@example.com', 1])
  assert.match(got[0].subject, /^\[Test\]/)
  got = []
  put('https://cloud.example/')
  assert.match((await run('--send', '7')).out, /--journal/)
  assert.match((await run('--send', '6', '--journal', journal)).out, /--send 7/)
  assert.equal(got.length, 0)
  quota = 2
  assert.match((await run('--send', '7', '--journal', journal)).out, /quota[\s\S]*sent 4, sent before 0, blocked the bot 1, refused 0, no answer 1/)
  quota = Infinity
  assert.match((await run('--send', '7', '--journal', journal)).out, /sent 1, sent before 5, blocked the bot 0, refused 0, no answer 1/)
  assert.deepEqual(got.map((x) => x.to?.[0] ?? x.chat_id).sort(), [1, 3, 'ann@example.com', 'bob@example.com', 'eve@example.com'])
  assert.equal(got.find((x) => x.to).idem, 'launch/t0')
  assert(!readFileSync(journal, 'utf8').includes('@'))
  console.log('ok')
} finally {
  server.close()
  rmSync(dir, { recursive: true, force: true })
}
