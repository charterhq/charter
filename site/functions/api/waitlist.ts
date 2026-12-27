// The waiting list of Charter Cloud, a Cloudflare Pages Function at /api/waitlist:
//   POST   { email, place }    keeps the address and sends a letter with a link
//   PATCH  { token, answer? }  confirms the address, or keeps the answer to the question
//   DELETE { token }           removes the address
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
  RESEND_URL?: string // the check puts a fake here
}
type Context = { request: Request; env: Env }

const MINUTE = 60_000
const DAY = 24 * 60 * MINUTE
const PAUSE = 10 * MINUTE // between two letters to one address
const LETTERS_A_DAY = 90 // the free plan of Resend sends 100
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

export async function onRequestPost({ request, env }: Context): Promise<Response> {
  const body = await read(request)
  if (!body) return reply(400, 'request')
  if (body.company) return reply(200) // people do not see this field, bots fill it in
  const email = typeof body.email === 'string' ? body.email.trim().toLowerCase() : ''
  if (email.length > 254 || !/^[^\s@<>",;]+@[^\s@<>",;]+\.[^\s@<>",;.]+$/.test(email)) return reply(400, 'email')
  if (!env.DB || !env.RESEND_API_KEY || !env.WAITLIST_FROM) return reply(503, 'off')

  const now = Date.now()
  await env.DB.prepare('DELETE FROM waitlist WHERE confirmed_at IS NULL AND created_at < ?').bind(now - UNCONFIRMED).run()
  const sent = await env.DB.prepare('SELECT count(*) AS n FROM waitlist WHERE sent_at > ?').bind(now - DAY).first<{ n: number }>()
  if (sent && sent.n >= LETTERS_A_DAY) return reply(429, 'busy')

  // one statement takes the right to send, so two quick clicks send one letter
  const row = await env.DB.prepare(
    `INSERT INTO waitlist (email, token, place, created_at, sent_at) VALUES (?1, ?2, ?3, ?4, ?4)
     ON CONFLICT (email) DO UPDATE SET sent_at = ?4 WHERE sent_at < ?5 RETURNING token`,
  )
    .bind(email, crypto.randomUUID(), body.place === 'end' ? 'end' : 'hero', now, now - PAUSE)
    .first<{ token: string }>()
  if (!row) return reply(200)

  const { subject, text, html } = letter(new URL(request.url).origin, row.token)
  const ok = await fetch(env.RESEND_URL ?? 'https://api.resend.com/emails', {
    method: 'POST',
    headers: { Authorization: `Bearer ${env.RESEND_API_KEY}`, 'Content-Type': 'application/json' },
    body: JSON.stringify({ from: env.WAITLIST_FROM, to: [email], subject, text, html }),
    signal: AbortSignal.timeout(10_000),
  }).then(
    async (r) => {
      if (!r.ok) console.error('waitlist: the letter was refused', r.status, (await r.json().catch(() => ({})) as { name?: string }).name)
      return r.ok
    },
    (e) => (console.error('waitlist: the letter did not go out', e.name), false),
  )
  if (ok) return reply(200)
  // the person may try again at once
  await env.DB.prepare('UPDATE waitlist SET sent_at = 0 WHERE email = ?').bind(email).run()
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
