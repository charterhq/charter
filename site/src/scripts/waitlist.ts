// The waitlist forms. The link of the letter opens the page with #waitlist=<token>, or #leave=<token>
// to remove the address; a window over the page shows what came of it.
type Words = Record<'sending' | 'tick' | 'sent' | 'joined' | 'thanks' | 'left' | 'email' | 'busy' | 'human' | 'limit' | 'link' | 'failed', string>

const blocks = [...document.querySelectorAll<HTMLElement>('[data-waitlist]')]

async function call(method: string, body: object): Promise<string | null> {
  try {
    const r = await fetch('/api/waitlist', { method, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) })
    if (r.ok) return null
    return ((await r.json()) as { error?: string }).error ?? 'failed'
  } catch {
    return 'failed'
  }
}

const words = (block: HTMLElement): Words => JSON.parse(block.dataset.words!)
const part = <T extends HTMLElement>(block: HTMLElement, s: string) => block.querySelector<T>(s)!

function say(block: HTMLElement, key: string, bad = false) {
  const status = part(block, '[data-status]')
  const w = words(block)
  status.textContent = w[key as keyof Words] ?? w.failed
  status.classList.toggle('bad', bad)
}

// Cloudflare Turnstile tells a person from a script. It loads when someone touches the form, so the
// page itself stays light, and shows a box only when it is in doubt.
interface Turnstile {
  render(el: HTMLElement, options: Record<string, unknown>): string
  remove(id: string): void
}
let loading: Promise<Turnstile> | undefined
const turnstile = () =>
  (loading ??= new Promise<Turnstile>((resolve, reject) => {
    const s = document.createElement('script')
    s.src = 'https://challenges.cloudflare.com/turnstile/v0/api.js?render=explicit'
    s.onload = () => resolve((window as unknown as { turnstile: Turnstile }).turnstile)
    s.onerror = () => {
      loading = undefined
      s.remove()
      reject()
    }
    document.head.append(s)
  }))

async function human(block: HTMLElement): Promise<string> {
  const t = await turnstile()
  const el = part(block, '[data-human]')
  let id: string | undefined
  try {
    return await new Promise<string>((resolve, reject) => {
      id = t.render(el, {
        sitekey: block.dataset.key,
        theme: 'dark',
        appearance: 'interaction-only',
        callback: resolve,
        'before-interactive-callback': () => say(block, 'tick'),
        'after-interactive-callback': () => say(block, 'sending'),
        'error-callback': () => reject(),
        'timeout-callback': () => reject(),
      })
    })
  } finally {
    if (id) t.remove(id)
    el.replaceChildren()
  }
}

function onSubmit(block: HTMLElement, form: HTMLFormElement, send: (data: Record<string, string>) => Promise<string | null>, done: string) {
  const button = part<HTMLButtonElement>(form, 'button')
  form.addEventListener('submit', async (e) => {
    e.preventDefault()
    if (button.disabled) return
    button.disabled = true
    say(block, 'sending')
    const error = await send(Object.fromEntries(new FormData(form)) as Record<string, string>)
    button.disabled = false
    if (!error) {
      form.hidden = true
      dispatchEvent(new Event('charter:joy')) // cube.ts
    }
    say(block, error ?? done, !!error)
  })
}

for (const block of blocks) {
  onSubmit(block, part(block, '[data-join]'), async (d) => {
    const token = await human(block).catch(() => '')
    return token ? call('POST', { ...d, place: block.dataset.waitlist, human: token }) : 'human'
  }, 'sent')
  part(block, '[data-join]').addEventListener('focusin', () => turnstile().catch(() => {}), { once: true })
}

const done = document.querySelector<HTMLDialogElement>('[data-done]')
let token = ''

async function fromLetter() {
  const [, action, value] = location.hash.match(/^#(waitlist|leave)=([\w-]+)$/) ?? []
  const block = blocks[0]
  if (!action || !block || !done) return
  history.replaceState(null, '', location.pathname + location.search) // the token stays out of copied links
  token = value
  const error = await call(action === 'leave' ? 'DELETE' : 'PATCH', { token })
  const state = error ? 'failed' : action === 'leave' ? 'left' : 'joined'
  const w = words(block)
  part(done, '[data-title]').textContent = JSON.parse(done.dataset.titles!)[state]
  part(done, '[data-text]').textContent = w[(error ?? state) as keyof Words] ?? w.failed
  part(done, '[data-ask]').hidden = state !== 'joined'
  // someone on the list has nothing to fill in
  if (state === 'joined') {
    for (const b of blocks) {
      part(b, '[data-join]').hidden = true
      say(b, 'joined')
    }
  }
  if (state === 'joined') dispatchEvent(new Event('charter:joy'))
  if (!done.open) done.showModal()
}

if (done) {
  const ask = part<HTMLFormElement>(done, '[data-ask]')
  const button = part<HTMLButtonElement>(ask, 'button')
  ask.addEventListener('submit', async (e) => {
    e.preventDefault()
    if (button.disabled) return
    button.disabled = true
    const error = await call('PATCH', { token, answer: new FormData(ask).get('answer') })
    button.disabled = false
    ask.hidden = !error
    const w = words(blocks[0])
    part(done, '[data-text]').textContent = error ? w.failed : w.thanks
  })
  // a click beside the window closes it
  done.addEventListener('click', (e) => e.target === done && done.close())
}
addEventListener('hashchange', fromLetter)
fromLetter()
