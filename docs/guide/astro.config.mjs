// @ts-check
import { defineConfig } from 'astro/config'
import starlight from '@astrojs/starlight'

export default defineConfig({
  // the brand tokens live in ../../brand, outside the project
  vite: { server: { fs: { allow: ['../..'] } } },
  site: 'https://docs.charterhq.io',
  integrations: [
    starlight({
      title: 'Charter',
      description: 'Documentation for Charter, a self-hosted platform for AI agents you can trust with real work.',
      social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/charterhq/charter' }],
      editLink: { baseUrl: 'https://github.com/charterhq/charter/edit/main/docs/guide/' },
      customCss: ['@fontsource-variable/geist', '@fontsource-variable/geist-mono', '../../brand/tokens.css', './src/styles/charter.css'],
      components: {
        PageTitle: './src/components/PageTitle.astro',
      },
      sidebar: [
        { label: 'Get started', items: ['index'] },
        { label: 'Agents', items: ['packages', 'objects', 'journal'] },
        { label: 'Tools and systems', items: [{ label: 'Overview', slug: 'tools' }, 'connect-system', 'agent-rights', 'secrets', 'scripts', 'integrations', 'integrations-file'] },
        { label: 'Self-hosting', items: ['operations', 'access', 'architecture'] },
      ],
    }),
  ],
})
