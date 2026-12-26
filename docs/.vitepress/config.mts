import { readFileSync } from 'node:fs'
import { join, posix } from 'node:path'
import { defineConfig, type DefaultTheme } from 'vitepress'

const root = join(import.meta.dirname, '..')

function title(file: string): string {
  const h1 = readFileSync(join(root, file), 'utf8').match(/^# (.+)$/m)
  return h1 ? h1[1] : file
}

function item(file: string): DefaultTheme.SidebarItem {
  return { text: title(file), link: '/' + file.replace(/(README)?\.md$/, '') }
}

// Each part's reading order is the order of the links in its README.md.
function links(readme: string): string[] {
  const dir = posix.dirname(readme)
  const found = [...readFileSync(join(root, readme), 'utf8').matchAll(/\]\(([\w./-]+\.md)\)/g)]
    .map((m) => posix.normalize(posix.join(dir, m[1])))
  return [...new Set(found)]
}

function ownerSidebar(): DefaultTheme.SidebarItem[] {
  const pages = links('README.md').filter((f) => !f.startsWith('agents/'))
  return [
    { text: 'Accueil', link: '/' },
    { text: 'Projet', items: pages.filter((f) => !f.includes('/')).map(item) },
    { text: 'Briques', items: pages.filter((f) => f.startsWith('briques/')).map(item) },
  ]
}

function agentsSidebar(): DefaultTheme.SidebarItem[] {
  const pages = links('agents/README.md').filter((f) => f.startsWith('agents/'))
  return [
    { text: 'Overview', link: '/agents/' },
    { text: 'Build', items: pages.map(item) },
  ]
}

// The site and the interface have the same drawings.
const drawing = (file: string) => 'data:image/svg+xml,' + encodeURIComponent(readFileSync(join(root, file), 'utf8'))

export default defineConfig({
  lang: 'fr-FR',
  title: 'Voight',
  description: 'Proxy HTTP offensif, pensé pour être piloté par un LLM',
  cleanUrls: true,
  head: [['link', { rel: 'icon', type: 'image/svg+xml', href: drawing('../web/static/favicon.svg') }]],
  rewrites: { 'README.md': 'index.md', 'agents/README.md': 'agents/index.md' },
  srcExclude: ['node_modules/**'],
  vite: { server: { watch: { ignored: ['**/.vitepress/dist/**'] } } },
  markdown: {
    config(md) {
      const fence = md.renderer.rules.fence!
      md.renderer.rules.fence = (tokens, idx, options, env, self) => {
        const token = tokens[idx]
        if (token.info.trim() === 'mermaid') {
          return `<Mermaid code="${encodeURIComponent(token.content)}" />`
        }
        return fence(tokens, idx, options, env, self)
      }
      // Inline code is shown as written: Vue would read {{alice.cookie}} as an expression.
      const inline = md.renderer.rules.code_inline!
      md.renderer.rules.code_inline = (tokens, idx, options, env, self) =>
        inline(tokens, idx, options, env, self).replace(/^<code/, '<code v-pre')
      // VitePress leaves links to a rewritten page alone: README.md is served as the index.
      const link = md.renderer.rules.link_open!
      md.renderer.rules.link_open = (tokens, idx, options, env, self) =>
        link(tokens, idx, options, env, self).replace(/(href="[^":]*?)README(?=["#])/, '$1')
    },
  },
  themeConfig: {
    logo: drawing('assets/logo.svg'),
    outline: { level: [2, 3], label: 'Sur cette page' },
    docFooter: { prev: 'Page précédente', next: 'Page suivante' },
    darkModeSwitchLabel: 'Apparence',
    sidebarMenuLabel: 'Menu',
    returnToTopLabel: 'Haut de page',
    search: {
      provider: 'local',
      options: {
        translations: {
          button: { buttonText: 'Rechercher', buttonAriaLabel: 'Rechercher' },
          modal: {
            noResultsText: 'Aucun résultat pour',
            resetButtonTitle: 'Effacer',
            footer: { selectText: 'ouvrir', navigateText: 'naviguer', closeText: 'fermer' },
          },
        },
      },
    },
    nav: [
      { text: 'Projet', link: '/', activeMatch: '^/(?!agents/)' },
      { text: 'Pour les agents', link: '/agents/', activeMatch: '^/agents/' },
    ],
    sidebar: {
      '/agents/': agentsSidebar(),
      '/': ownerSidebar(),
    },
  },
})
