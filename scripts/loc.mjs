// Counts the lines of code of each brick, without comments, blank lines and tests, and
// writes them, folded, between the loc markers of README.md.
//
//   node scripts/loc.mjs            from the files, into README.md
//   node scripts/loc.mjs --print    from the files, on the screen
//   node scripts/loc.mjs --staged   from what is about to be committed, into it: the hook
import { execFileSync } from 'node:child_process'
import { readFileSync, writeFileSync } from 'node:fs'
import { basename, join } from 'node:path'

// A hook gets paths of Git that are relative to this folder.
const root = join(import.meta.dirname, '..')
const git = (args, input) => execFileSync('git', args, { cwd: root, input, maxBuffer: 1 << 28 })
const readme = 'README.md'

// A file belongs to the first brick that matches it.
const bricks = [
  ['Raw engine', 'moteur', /^engine\//],
  ['Scope and rate', 'scope', /^internal\/scope\//],
  ['Sitemap', 'sitemap', /^internal\/sitemap\/|^internal\/service\/(surface|mapped)\.go|\/sitemap\.go$/],
  ['Callbacks', 'oob', /^internal\/hookd\/|^internal\/service\/(hooks|callbacks)\.go|\/(oob|hookd)\.go$/],
  ['Agent interface', 'interface-agent', /^internal\/mcp\/|^internal\/store\/call\.go|^internal\/service\/(journal|words)\.go|\/(activity|agents)\.go$/],
  ['Identities and masking', 'identites', /^internal\/mask\/|^internal\/store\/(secrets|blank)\.go|^internal\/service\/(mask|placeholder)\.go|\/identity\.go$/],
  ['Live proxy', 'proxy', /^internal\/proxy\/|^internal\/service\/(proxy|breakpoint)\.go|^internal\/store\/(live|flow|asking|answering|queue)\.go/],
  ['Repeater', 'repeater', /^internal\/(edit|compare|jsonpath)\/|^internal\/service\/(replay|draft|send|sequences|stream)\.go|^cmd\/voight\/sequences\.go/],
  ['History', 'historique', /^internal\/(store|decode)\/|^internal\/service\/(read|sides|raw|note|search|view|message|answer|har|watch)\.go/],
  ['Web interface', 'ui', /^web\//],
  ['Shared: daemon, API, command line', '', /^(internal|cmd)\//],
]

// Left out: the tests and what only they use, the components copied from shadcn-svelte.
const left = /_test\.go$|\.test\.ts$|\/testdata\/|^internal\/hookd\/hookdtest\/|^web\/src\/lib\/components\/ui\//
const source = /^(engine|internal|cmd)\/.*\.go$|^web\/[^/]+\.go$|^web\/src\/.*\.(ts|svelte|css|html)$/
const counted = (path) => source.test(path) && !left.test(path)

/** Counts the lines that have something else than a space or a comment. */
function count(text, path) {
  const markup = /\.(svelte|html)$/.test(path)
  const go = path.endsWith('.go')
  let lines = 0
  let code = false
  let until = '' // the end of the comment or of the string that we are in
  let comment = false
  for (let i = 0; i < text.length; i++) {
    const c = text[i]
    if (c === '\n') {
      if (code) lines++
      code = false
      if (until === '\n' || until === '"' || until === "'") until = ''
      if (!until) comment = false
      continue
    }
    if (until) {
      if (!comment && c.trim()) code = true
      if (!comment && c === '\\' && text[i + 1] !== '\n' && !(go && until === '`')) i++
      else if (text.startsWith(until, i)) {
        i += until.length - 1
        until = ''
        comment = false
      }
      continue
    }
    const two = text.slice(i, i + 2)
    if (two === '//' || two === '/*' || (markup && text.startsWith('<!--', i))) {
      comment = true
      until = two === '//' ? '\n' : two === '/*' ? '*/' : '-->'
      i++
      continue
    }
    if (c.trim()) code = true
    if (c === '"' || c === "'" || c === '`') until = c
  }
  return lines + (code ? 1 : 0)
}

/** Gives the content of each file, by its path. */
function files(staged) {
  if (!staged) {
    const paths = git(['ls-files', '-z', '--full-name', '--cached', '--others', '--exclude-standard']).toString().split('\0')
    return paths.filter(counted).flatMap((path) => {
      try {
        return [[path, readFileSync(join(root, path), 'utf8')]]
      } catch {
        return [] // deleted, and not committed yet
      }
    })
  }
  const entries = git(['ls-files', '-z', '--full-name', '--stage']).toString().split('\0').filter(Boolean)
  const wanted = entries.map((e) => [e.split('\t')[1], e.split(' ')[1]]).filter(([path]) => counted(path))
  const all = git(['cat-file', '--batch'], wanted.map(([, id]) => id + '\n').join(''))
  let at = 0
  return wanted.map(([path]) => {
    const head = all.indexOf(10, at)
    const size = Number(all.toString('latin1', at, head).split(' ')[2])
    at = head + 1 + size + 1
    return [path, all.toString('utf8', head + 1, head + 1 + size)]
  })
}

function table(staged) {
  const sums = bricks.map(() => 0)
  for (const [path, text] of files(staged)) {
    sums[bricks.findIndex(([, , match]) => match.test(path))] += count(text, path)
  }
  const number = (n) => n.toLocaleString('en-US')
  const rows = bricks
    .map(([name, page], i) => ({ name: page ? `[${name}](docs/briques/${page}.md)` : name, sum: sums[i] }))
    .sort((a, b) => b.sum - a.sum)
    .map(({ name, sum }) => `| ${name} | ${number(sum)} |`)
  // GitHub reads Markdown in a folded part only after an empty line.
  return [
    '<details>',
    `<summary>${number(sums.reduce((a, b) => a + b))} lines of code, by part</summary>`,
    '',
    '| Part | Lines |',
    '| --- | ---: |',
    ...rows,
    '',
    'Without tests, comments, blank lines and copied components.',
    '',
    '</details>',
  ].join('\n')
}

const start = '<!-- loc:start -->'
const end = '<!-- loc:end -->'

function filled(text, rows) {
  const from = text.indexOf(start)
  const to = text.indexOf(end)
  if (from < 0 || to < from) throw new Error(`${readme} has no ${start} and ${end}`)
  return text.slice(0, from + start.length) + '\n' + rows + '\n' + text.slice(to)
}

/** Writes the table in the README of the working folder, and leaves its other changes. */
function write(rows) {
  const path = join(root, readme)
  const text = readFileSync(path, 'utf8')
  if (filled(text, rows) !== text) writeFileSync(path, filled(text, rows))
}

const option = process.argv[2]
if (option === '--print') {
  console.log(table(false))
} else if (option === '--staged') {
  // "git commit FILE" commits from an index of its own. The next commit will do.
  if (!basename(process.env.GIT_INDEX_FILE ?? '').startsWith('next-index')) {
    const rows = table(true)
    const text = git(['show', `:${readme}`]).toString()
    if (filled(text, rows) !== text) {
      const id = git(['hash-object', '-w', '--stdin'], filled(text, rows)).toString().trim()
      git(['update-index', '--cacheinfo', `100644,${id},${readme}`])
      write(rows)
    }
  }
} else if (!option) {
  write(table(false))
} else {
  console.error(`unknown option ${option}`)
  process.exit(2)
}
