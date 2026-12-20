// Checks brand/DESIGN.md with the design.md linter and fails on errors and on text below WCAG AA
// contrast (the linter itself reports contrast as a warning). Run from the repo root after
// `npm ci` in site/: node brand/lint.mjs
import { execFileSync } from 'node:child_process'
import { fileURLToPath } from 'node:url'

const root = fileURLToPath(new URL('..', import.meta.url))
const cli = `${root}site/node_modules/.bin/design.md`
let out
try {
  out = execFileSync(cli, ['lint', `${root}brand/DESIGN.md`], { encoding: 'utf8' })
} catch (e) {
  out = e.stdout?.toString() ?? ''
  if (!out) throw e
}
const { findings } = JSON.parse(out)
const blocking = findings.filter((f) => f.severity === 'error' || f.rule === 'contrast-ratio')
for (const f of findings) {
  if (f.severity === 'info') continue
  const mark = blocking.includes(f) ? 'FAIL' : 'warn'
  console.log(`${mark} ${f.rule}${f.path ? ` ${f.path}` : ''}: ${f.message}`)
}
if (blocking.length) {
  console.error(`DESIGN.md: ${blocking.length} problem(s)`)
  process.exit(1)
}
console.log('DESIGN.md: ok')
