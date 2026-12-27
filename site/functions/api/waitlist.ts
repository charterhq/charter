// The waiting list of Charter Cloud, a Cloudflare Pages Function at /api/waitlist:
//   POST   { email, place, human }  keeps the address and sends a letter with a link; human is
//                                   the token of Cloudflare Turnstile
//   PATCH  { token, answer? }       confirms the address, or keeps the answer to the question
//   DELETE { token }                removes the address
// The link opens the landing page, and the page sends the request: mail scanners that only open
// links confirm and remove nobody. The answer to POST never tells whether an address is on the list.
import { letter } from '../../src/content/letter'

interface Statement {
  bind(...values: unknown[]): Statement
  first<T>(): Promise<T | null>
  run(): Promise<{ meta: { changes: number } }>
}
interface Env {
  DB?: { prepare(sql: string): Statement }
  RESEND_API_KEY?: string
  WAITLIST_FROM?: string
  TURNSTILE_SECRET?: string
  RESEND_URL?: string // the check puts fakes here
  TURNSTILE_URL?: string
}
type Context = { request: Request; env: Env }

const MINUTE = 60_000
const DAY = 24 * 60 * MINUTE
const PAUSE = 60 * MINUTE // between two letters to one address
const LETTERS_A_DAY = 90 // the free plan of Resend sends 100
const TRIES_A_DAY = 10 // from one network
const UNCONFIRMED = 30 * DAY

const reply = (status: number, error?: string) =>
  Response.json(error ? { error } : { ok: true }, { status, headers: { 'Cache-Control': 'no-store' } })

async function read(request: Request): Promise<Record<string, unknown> | null> {
  if (request.headers.get('Origin') !== new URL(request.url).origin) return null
  const text = await request.text()
  if (text.length > 4096) return null
  try {
    const body = JSON.parse(text)
    return body && typeof body === 'object' ? body : null
  } catch {
    return null
  }
}

async function human(env: Env, token: unknown, ip: string): Promise<boolean> {
  if (typeof token !== 'string' || !token || token.length > 2048) return false
  try {
    const r = await fetch(env.TURNSTILE_URL ?? 'https://challenges.cloudflare.com/turnstile/v0/siteverify', {
      method: 'POST',
      body: new URLSearchParams({ secret: env.TURNSTILE_SECRET!, response: token, remoteip: ip }),
      signal: AbortSignal.timeout(10_000),
    })
    return ((await r.json()) as { success?: boolean }).success === true
  } catch (e) {
    console.error('waitlist: Turnstile did not answer', (e as Error).name)
    return false
  }
}

// The mark of a network for one day: a keyed hash, so the base holds no IP address. An IPv6 visitor
// owns the whole /64.
async function markOf(secret: string, ip: string, now: number): Promise<string> {
  let net = ip
  if (ip.includes(':')) {
    const [head, tail] = ip.split('::').map((x) => (x ? x.split(':') : []))
    const all = tail ? [...head, ...Array(Math.max(0, 8 - head.length - tail.length)).fill('0'), ...tail] : head
    net = all.slice(0, 4).join(':')
  }
  const bytes = new TextEncoder()
  const key = await crypto.subtle.importKey('raw', bytes.encode(secret), { name: 'HMAC', hash: 'SHA-256' }, false, ['sign'])
  const hash = await crypto.subtle.sign('HMAC', key, bytes.encode(`${Math.floor(now / DAY)} ${net}`))
  return [...new Uint8Array(hash)].map((b) => b.toString(16).padStart(2, '0')).join('')
}

export async function onRequestPost({ request, env }: Context): Promise<Response> {
  const body = await read(request)
  if (!body) return reply(400, 'request')
  if (body.company) return reply(200) // people do not see this field, bots fill it in
  const email = typeof body.email === 'string' ? body.email.trim().toLowerCase() : ''
  if (email.length > 254 || !/^[^\s@<>",;]+@[^\s@<>",;]+\.[^\s@<>",;.]+$/.test(email)) return reply(400, 'email')
  if (!env.DB || !env.RESEND_API_KEY || !env.WAITLIST_FROM || !env.TURNSTILE_SECRET) return reply(503, 'off')

  const ip = request.headers.get('CF-Connecting-IP') ?? ''
  if (!(await human(env, body.human, ip))) return reply(403, 'human')

  const now = Date.now()
  const mark = await markOf(env.TURNSTILE_SECRET, ip, now)
  await env.DB.prepare('DELETE FROM tries WHERE at < ?').bind(now - DAY).run()
  await env.DB.prepare('INSERT INTO tries (mark, at) VALUES (?, ?)').bind(mark, now).run()
  const tries = await env.DB.prepare('SELECT count(*) AS n FROM tries WHERE mark = ?').bind(mark).first<{ n: number }>()
  if (tries && tries.n > TRIES_A_DAY) return reply(429, 'limit')

  await env.DB.prepare('DELETE FROM waitlist WHERE confirmed_at IS NULL AND created_at < ?').bind(now - UNCONFIRMED).run()

  // one statement takes the right to send, so two quick clicks send one letter
  const row = await env.DB.prepare(
    `INSERT INTO waitlist (email, token, place, created_at, sent_at) VALUES (?1, ?2, ?3, ?4, ?4)
     ON CONFLICT (email) DO UPDATE SET sent_at = ?4 WHERE sent_at < ?5 RETURNING token`,
  )
    .bind(email, crypto.randomUUID(), body.place === 'end' ? 'end' : 'hero', now, now - PAUSE)
    .first<{ token: string }>()
  if (!row) return reply(200)

  // the person may try again at once
  const again = () => env.DB!.prepare('UPDATE waitlist SET sent_at = 0 WHERE email = ?').bind(email).run()

  // the letter takes its place under the cap before it goes out, in one statement
  await env.DB.prepare('DELETE FROM letters WHERE at < ?').bind(now - DAY).run()
  const place = await env.DB.prepare('INSERT INTO letters (at) SELECT ?1 WHERE (SELECT count(*) FROM letters) < ?2 RETURNING id')
    .bind(now, LETTERS_A_DAY)
    .first<{ id: number }>()
  if (!place) {
    await again()
    return reply(429, 'busy')
  }

  const { subject, text, html } = letter(new URL(request.url).origin, row.token)
  const result = await fetch(env.RESEND_URL ?? 'https://api.resend.com/emails', {
    method: 'POST',
    headers: { Authorization: `Bearer ${env.RESEND_API_KEY}`, 'Content-Type': 'application/json' },
    body: JSON.stringify({ from: env.WAITLIST_FROM, to: [email], subject, text, html }),
    signal: AbortSignal.timeout(10_000),
  }).then(
    async (r) => {
      if (!r.ok) console.error('waitlist: the letter was refused', r.status, (await r.json().catch(() => ({})) as { name?: string }).name)
      return r.ok ? 'sent' : 'refused'
    },
    (e) => (console.error('waitlist: the letter did not go out', e.name), 'unknown'),
  )
  if (result === 'sent') return reply(200)
  // a refused letter gives its place back; one without an answer may have gone out and keeps it
  if (result === 'refused') await env.DB.prepare('DELETE FROM letters WHERE id = ?').bind(place.id).run()
  await again()
  return reply(502, 'letter')
}

export async function onRequestPatch({ request, env }: Context): Promise<Response> {
  const body = await read(request)
  if (!body || typeof body.token !== 'string') return reply(400, 'request')
  if (!env.DB) return reply(503, 'off')
  const answer = typeof body.answer === 'string' ? body.answer.trim().slice(0, 500) || null : null
  const { meta } = await env.DB.prepare(
    'UPDATE waitlist SET confirmed_at = coalesce(confirmed_at, ?), answer = coalesce(?, answer) WHERE token = ?',
  )
    .bind(Date.now(), answer, body.token)
    .run()
  return meta.changes ? reply(200) : reply(404, 'link')
}

export async function onRequestDelete({ request, env }: Context): Promise<Response> {
  const body = await read(request)
  if (!body || typeof body.token !== 'string') return reply(400, 'request')
  if (!env.DB) return reply(503, 'off')
  await env.DB.prepare('DELETE FROM waitlist WHERE token = ?').bind(body.token).run()
  return reply(200)
}
