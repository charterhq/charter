// @ts-check
import { defineConfig } from 'astro/config'
import sitemap from '@astrojs/sitemap'

export default defineConfig({
  site: 'https://charterhq.io',
  integrations: [sitemap({ filter: (page) => !/\/(og|404)\/?$/.test(page) })],
  // One page: its styles inline, so the first paint waits for no stylesheet request.
  build: { inlineStylesheets: 'always' },
  // the brand tokens live in ../brand, outside the project
  vite: { server: { fs: { allow: ['..'] } } },
})
