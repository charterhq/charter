// Every word of the landing page in one place: the visible text, links, alt texts, labels and the
// meta of the page. Draft copy from the prototype; the copy task changes this file only.

export const DOCS = 'https://docs.charterhq.io'
export const REPO = 'https://github.com/charterhq/charter'
export const QUICKSTART = `${DOCS}/`
export const RUN = 'docker compose -f deploy/compose/quickstart.yml up -d'

export const meta = {
  title: 'Charter – AI agents you can trust with real work',
  description:
    'Charter is a self-hosted, open-source platform for AI agents: packages in git, one path for every run, approvals by people, hard budgets and a journal of every step.',
  ogAlt: 'Charter – AI agents you can trust with real work',
}

export const nav = {
  brand: 'Charter',
  links: [
    { label: 'Product', href: '#product' },
    { label: 'Features', href: '#features' },
    { label: 'Docs', href: DOCS },
    { label: 'GitHub', href: REPO },
  ],
  cta: { label: 'Get started', href: QUICKSTART },
}

export const hero = {
  title: 'AI agents you can trust',
  titleDim: 'with real work.',
  lead: 'Describe the job. Charter ships an agent that runs the same way every time, asks a person before it acts and records every step. Open source, on your servers.',
  cta: { label: 'Get started', href: QUICKSTART },
  command: { label: 'docker compose up', copy: RUN, copied: 'Copied', copyLabel: 'docker compose up – copy the command that starts Charter' },
  pill: { title: 'The builder is here', text: 'Describe a job, get a tested agent →', href: `${DOCS}/packages/` },
}

export const product = {
  kicker: 'One place for every agent.',
  kickerDim: 'Build, run, approve and audit.',
  dockLabel: 'Screens of Charter',
  screens: [
    { key: 'builder', color: 'sky', title: 'Describe the job.', text: 'The builder asks about a real case and drafts the package with you.', alt: 'Charter: the builder drafts a new agent in a conversation' },
    { key: 'agents', color: 'teal', title: 'See every agent.', text: 'Who works, who waits for you and who sleeps, in one place.', alt: 'Charter: every agent with its state, mode and runs of the day' },
    { key: 'palette', color: 'amber', title: 'Decide in a keystroke.', text: '⌘K shows what waits for you and opens it.', alt: 'Charter: the command palette with the decisions waiting for you' },
    { key: 'journal', color: 'violet', title: 'Every run on record.', text: 'Steps, tokens and cost of every run, on a timeline.', alt: 'Charter: the journal of runs with the steps of one run' },
  ],
}

export const features = {
  title: "Built for work you can't get wrong.",
  lead: 'An agent in Charter is a package with limits, not a prompt with hopes.',
  approve: {
    title: 'People decide',
    text: 'An approval is bound to the exact action. If the draft changes, the old approval is void.',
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
    text: 'A package lives in git, has versions and goes through review like any other code. One path for every run: accept, filter, prepare, model, validate, check, approve, act, respond, record.',
  },
  stack: {
    title: 'Your stack',
    text: 'Any OpenAI-compatible model, tools over MCP, Postgres. Self-hosted, your data stays with you.',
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
  title: 'Ship your first agent today.',
  lead: 'Three commands, Docker and a model provider.',
  primary: { label: 'Read the quick start', href: QUICKSTART },
  secondary: { label: 'Star on GitHub', href: REPO },
}

export const footer = {
  wordmark: 'charter',
  note: '© 2026 Charter · AGPL-3.0',
  links: [
    { label: 'Docs', href: DOCS },
    { label: 'GitHub', href: REPO },
    { label: 'Releases', href: `${REPO}/releases` },
    { label: 'Security', href: `${REPO}/blob/main/SECURITY.md` },
  ],
}

export const notFound = {
  title: 'This page sailed away.',
  lead: 'The address is wrong or the page moved to the guide.',
  home: 'Back to Charter',
  docs: 'Open the guide',
}
