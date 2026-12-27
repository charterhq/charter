// The waitlist forms. The link of the letter opens the page with #waitlist=<token>, or #leave=<token>
// to remove the address; the form at the top shows what came of it.
type Words = Record<'sending' | 'sent' | 'joined' | 'thanks' | 'left' | 'email' | 'busy' | 'link' | 'failed', string>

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

function onSubmit(block: HTMLElement, form: HTMLFormElement, send: (data: Record<string, string>) => Promise<string | null>, done: string) {
  const button = part<HTMLButtonElement>(form, 'button')
  form.addEventListener('submit', async (e) => {
    e.preventDefault()
    if (button.disabled) return
    button.disabled = true
    say(block, 'sending')
    const error = await send(Object.fromEntries(new FormData(form)) as Record<string, string>)
    button.disabled = false
    if (!error) form.hidden = true
    say(block, error ?? done, !!error)
  })
}

let token = ''
for (const block of blocks) {
  onSubmit(block, part(block, '[data-join]'), (d) => call('POST', { ...d, place: block.dataset.waitlist }), 'sent')
  onSubmit(block, part(block, '[data-ask]'), (d) => call('PATCH', { ...d, token }), 'thanks')
}

async function fromLetter() {
  const [, action, value] = location.hash.match(/^#(waitlist|leave)=([\w-]+)$/) ?? []
  const block = blocks[0]
  if (!action || !block) return
  history.replaceState(null, '', location.pathname + location.search) // the token stays out of copied links
  token = value
  say(block, 'sending')
  const error = await call(action === 'leave' ? 'DELETE' : 'PATCH', { token })
  if (!error) {
    part(block, '[data-join]').hidden = true
    part(block, '[data-ask]').hidden = action === 'leave'
  }
  say(block, error ?? (action === 'leave' ? 'left' : 'joined'), !!error)
}
addEventListener('hashchange', fromLetter)
fromLetter()
