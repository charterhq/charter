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
      logo: { dark: '../../brand/logo/charter-horizontal-dark.svg', light: '../../brand/logo/charter-horizontal-light.svg', alt: 'Charter', replacesTitle: true },
      description: 'Documentation for Charter, a self-hosted platform for AI agents you can trust with real work.',
      social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/charterhq/charter' }],
      editLink: { baseUrl: 'https://github.com/charterhq/charter/edit/main/docs/guide/' },
      customCss: ['@fontsource-variable/ibm-plex-sans', '@fontsource/ibm-plex-mono/400.css', '@fontsource/ibm-plex-mono/500.css', '@fontsource/ibm-plex-mono/600.css', '../../brand/tokens.css', './src/styles/charter.css'],
      components: {
        PageTitle: './src/components/PageTitle.astro',
      },
      sidebar: [
        { label: 'Get started', items: ['index'] },
        { label: 'Build an agent', items: ['packages', 'knowledge', 'check-results', 'evaluate'] },
        { label: 'Start and talk', collapsed: true, items: ['launches', 'webhooks', 'conversations', 'conversation-tools', 'attachments', 'actions'] },
        {
          label: 'Tools and systems', collapsed: true,
          items: [{ label: 'Overview', slug: 'tools' }, 'connect-system', 'gather', 'agent-rights', 'secrets', 'scripts', 'integrations', 'generated-code', 'package-systems', 'integrations-file'],
        },
        { label: 'Objects and drafts', collapsed: true, items: ['objects', 'object-scenarios', 'object-transitions', 'agent-drafts', 'try-agent', 'publish-from-object', 'objects-api'] },
        { label: 'Journal', collapsed: true, items: ['journal', 'run-results', 'journal-api'] },
        { label: 'Run Charter', collapsed: true, items: ['operations', 'model-provider', 'login', 'access', 'manage-agents', 'updates', 'high-availability', 'monitoring', 'settings', 'agents-api', 'architecture'] },
      ],
    }),
  ],
})
