// Every word of the landing page in one place: the visible text, links, alt texts, labels and the
// meta of the page. Change the words here only.

export const DOCS = 'https://docs.charterhq.io'
export const REPO = 'https://github.com/charterhq/charter'
export const QUICKSTART = `${DOCS}/`
export const RUN = 'docker compose -f deploy/compose/quickstart.yml up -d'

export const meta = {
  title: 'Charter – run AI agents you can trust with real work',
  description:
    'Charter is an open-source platform for AI agents on your own servers. An agent is a package in git with tests, budgets and approvals, and every run is recorded step by step.',
  ogAlt: 'Charter – AI agents you can trust with real work',
}

export const nav = {
  links: [
    { label: 'Product', href: '/#product' },
    { label: 'Features', href: '/#features' },
    { label: 'Learn', href: '/learn/', narrow: true }, // stays in the bar on a phone
    { label: 'Docs', href: DOCS },
    { label: 'GitHub', href: REPO },
  ],
  cta: { label: 'Get started', href: QUICKSTART },
}

export const hero = {
  title: 'AI agents you can trust',
  titleDim: 'with real work.',
  lead: 'Describe the job, and Charter drafts an agent with tests, limits and the actions a person must approve. It runs the same way every time and records every step. Open source, on your servers.',
  cta: { label: 'Get started', href: QUICKSTART },
  command: { label: 'docker compose up', copy: RUN, copied: 'Copied', copyLabel: 'docker compose up: copy the command that starts Charter' },
  pill: { title: 'New: the builder', text: 'Describe a job in a chat, get an agent package →', href: `${DOCS}/packages/` },
}

export const waitlist = {
  turnstile: '0x4AAAAAAHEJuCMF3tYm_lUO', // the public key of the check for bots
  title: 'Charter Cloud is on the way.',
  lead: 'Join the waitlist and get 10% off your first 3 months.',
  label: 'Your email for the Charter Cloud waitlist',
  placeholder: 'you@example.com',
  button: 'Join the waitlist',
  ask: { label: 'What would you hand to an agent first?', placeholder: 'Sort the support inbox', button: 'Send' },
  close: 'Back to the page',
  done: {
    joined: 'Thank you, you are on the list.',
    left: 'You are off the list.',
    failed: 'The link did not work.',
  },
  or: 'Or wait in',
  telegram: { label: 'Telegram', href: 'https://t.me/charter_ai?start=' },
  discord: { label: 'Discord', href: '/discord' },
  details: {
    label: 'Details',
    text: [
      'The discount is for everyone who joins the waitlist before Charter Cloud opens, by email, in Telegram or on Discord. It applies to the subscription, not to model usage.',
      'We keep your address, when and where on the site you left it, and your answer if you give one. The list is stored at Cloudflare and Resend sends the letters. We write only about Charter Cloud, and the link in the letter removes your address. In Telegram we keep the number of your chat and your answer until you send /stop. Cloudflare Turnstile checks that you are not a bot, and for a day we keep a hash of your network to stop floods.',
    ],
  },
  states: {
    sending: 'One moment…',
    sent: 'Check your inbox and open the link in our letter. You are on the list after that. No letter? Look in Promotions and Spam.',
    joined: 'We will write to you when Charter Cloud opens. Your 10% off the first 3 months is saved.',
    thanks: 'Thank you, we read every answer.',
    left: 'Your address is removed from the list.',
    email: 'This address does not look right. Check it and try again.',
    tick: 'Tick the box to show that you are a person.',
    human: 'We could not check that you are not a bot. Try again, or wait with us in Telegram.',
    limit: 'Too many sign-ups from your network today. Try again tomorrow, or wait with us in Telegram.',
    busy: 'Too many people signed up today. Try again tomorrow, or wait with us on Discord.',
    link: 'This link no longer works. Enter your address again to get a new one.',
    failed: 'It did not work. Try again a little later, or wait with us on Discord.',
  },
}

export const product = {
  kicker: 'One place for every agent.',
  kickerDim: 'Build, run, approve and audit.',
  dockLabel: 'Screens of Charter',
  screens: [
    { key: 'builder', color: 'sky', title: 'Describe the job.', text: 'The builder asks about a real case and drafts the package with you.', alt: 'Charter: the builder drafts a new agent in a conversation' },
    { key: 'agents', color: 'teal', title: 'See every agent.', text: 'Which agents work, which wait for you and which are paused.', alt: 'Charter: every agent with its state, mode and runs of the day' },
    { key: 'palette', color: 'amber', title: 'Decide in a keystroke.', text: '⌘K lists what waits for your decision and opens it.', alt: 'Charter: the command palette with the decisions waiting for you' },
    { key: 'journal', color: 'violet', title: 'Every run on record.', text: 'The steps, tokens and cost of each run on a timeline.', alt: 'Charter: the journal of runs with the steps of one run' },
  ],
}

export const features = {
  title: "Built for work you can't get wrong.",
  lead: 'An agent in Charter is a package with limits, not a prompt with hopes.',
  approve: {
    title: 'People decide',
    text: 'A new agent starts in shadow mode and acts only when you let it. An approval covers the exact action; if the draft changes, it no longer counts.',
    alt: 'Charter: two actions wait for a person',
    button: 'Approve',
    done: 'Approved',
  },
  limits: {
    title: 'Limits that hold',
    text: 'Budgets of time, steps, tokens and runs per day stop a run. A kill switch stops an agent at once.',
    alt: 'Charter: an agent paused by its owner, with the reason',
    meter: 'runs today 1,940 of 2,000',
  },
  journal: {
    title: 'A journal of everything',
    text: 'Every model call, tool call, token and dollar, as a tree and a timeline.',
    alt: 'Charter: the steps of a run with their time and cost',
  },
  code: {
    title: 'Agents as code',
    text: 'A package lives in git, with versions, tests and review like any other code. Every run takes the same ten steps: accept, filter, prepare, model, validate, check, approve, act, respond, record.',
  },
  stack: {
    title: 'Your stack',
    text: 'Any OpenAI-compatible model, tools over MCP, Postgres. Charter runs on your servers, so your data stays with you.',
    items: ['PostgreSQL', 'MCP servers', 'OpenAI-compatible models', 'Vault', 'OpenID Connect', 'Mattermost', 'ClickHouse', 'Docker Compose', 'Git'],
  },
}

export const facts = [
  { label: 'License', value: 'AGPL-3.0' },
  { label: 'Runs on', value: 'Your servers' },
  { label: 'Models', value: 'Any OpenAI-compatible' },
  { label: 'Every run', value: '10 steps, on record' },
]

export const cta = {
  title: 'Run your first agent today.',
  lead: 'You need Docker, a model provider and one compose file.',
  primary: { label: 'Read the quick start', href: QUICKSTART },
  secondary: { label: 'Star on GitHub', href: REPO },
}

export const footer = {
  note: '© 2026 Charter · AGPL-3.0',
  links: [
    { label: 'Learn', href: '/learn/' },
    { label: 'Docs', href: DOCS },
    { label: 'GitHub', href: REPO },
    { label: 'Releases', href: `${REPO}/releases` },
    { label: 'Security', href: `${REPO}/blob/main/SECURITY.md` },
  ],
}

export const learn = {
  title: 'Learn to work with AI agents',
  lead: 'Short films with a text under each: how to get good answers from an agent, how it is built and what stays under your control.',
  sections: [
    { id: 'work', title: 'Working with agents', lead: 'How to talk to an agent, find out why it answers the way it does, and make it better.' },
    { id: 'basics', title: "What's what", lead: 'Agent, MCP, skill, package, team, standards: one short lesson about each.' },
  ],
  description: 'Short lessons about AI agents: what to do when an agent gets it wrong, how an agent differs from a chat, how MCP connects it to your systems, and who decides what it may do.',
  crumb: 'Learn',
  soon: 'Soon',
  chapters: 'Chapters',
  others: 'Other lessons',
  from: (time: string) => `Watch from ${time}`,
  broken: 'The film did not load. The whole lesson is in the text below.',
  deeper: 'Go deeper',
  tryIt: { title: 'Build your own agent', text: 'Charter is open source and runs on your servers. Describe the job, and it drafts the agent with tests, limits and approvals.' },
}

export const notFound = {
  title: 'This page sailed away.',
  lead: 'The address is wrong or the page moved to the guide.',
  home: 'Back to Charter',
  docs: 'Open the guide',
}
