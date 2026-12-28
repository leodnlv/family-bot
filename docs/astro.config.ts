import { defineConfig } from 'astro/config';
import starlight from '@astrojs/starlight';
import lucode from 'lucode-starlight';

const pages = (...slugs: string[]) => slugs.map((slug) => ({ slug }));

export default defineConfig({
  site: 'https://family-bot.leodnlv.com',
  integrations: [
    starlight({
      title: 'family-bot',
      description:
        'A Telegram assistant for a family group. It keeps shared lists like birthdays, sends reminders, and chats, powered by Claude through pi.',
      favicon: '/favicon.svg',
      customCss: ['./src/styles/theme.css'],
      social: [{ icon: 'github', label: 'GitHub', href: 'https://github.com/leodnlv/family-bot' }],
      editLink: { baseUrl: 'https://github.com/leodnlv/family-bot/edit/main/docs/' },
      plugins: [
        lucode({
          navLinks: [
            { label: 'Docs', link: '/start/overview/' },
            { label: 'Guides', link: '/guides/chatting/' },
            { label: 'Reference', link: '/reference/commands/' },
          ],
          footerText:
            '© 2026 Leonid Danilov. Built with [Astro Starlight](https://starlight.astro.build) and [Lucode](https://github.com/lucas-labs/lucode-starlight-theme).',
        }),
      ],
      sidebar: [
        {
          label: 'Start Here',
          items: pages('start/overview', 'start/installation', 'start/quick-start'),
        },
        {
          label: 'Guides',
          items: pages(
            'guides/chatting',
            'guides/directories',
            'guides/reminders',
            'guides/voice-messages',
            'guides/persona',
            'guides/pausing-and-resetting',
            'guides/backups',
          ),
        },
        {
          label: 'Concepts',
          items: pages(
            'concepts/architecture',
            'concepts/workers-and-sessions',
            'concepts/confirmations',
            'concepts/sandboxing',
          ),
        },
        {
          label: 'Reference',
          items: pages(
            'reference/commands',
            'reference/configuration',
            'reference/templates',
            'reference/agent-tools',
            'reference/data-directory',
            'reference/limitations',
          ),
        },
        { label: 'Contributing', items: pages('development') },
      ],
    }),
  ],
});
