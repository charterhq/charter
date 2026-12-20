// Files the site serves next to its pages: the icons of this checkout, and the redirects
// that send charterhq.io/<guide page> to the guide.
import { copyFileSync, readdirSync, writeFileSync } from 'node:fs'

const DOCS = 'https://docs.charterhq.io'

for (const name of ['favicon.svg', 'favicon.ico', 'apple-touch-icon.png']) {
  copyFileSync(`../web/public/${name}`, `public/${name}`)
}

const own = new Set(readdirSync('src/pages').map((file) => file.replace(/\.astro$/, '')))
const pages = readdirSync('../docs/guide/src/content/docs')
  .map((file) => file.replace(/\.mdx?$/, ''))
  .filter((page) => page !== 'index' && !own.has(page))
  .sort()

const lines = [
  '/docs https://docs.charterhq.io/ 302',
  '/docs/* https://docs.charterhq.io/:splat 302',
  ...pages.flatMap((page) => [`/${page} ${DOCS}/${page}/ 302`, `/${page}/ ${DOCS}/${page}/ 302`]),
]
writeFileSync('public/_redirects', `${lines.join('\n')}\n`)
