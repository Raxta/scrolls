import assert from 'node:assert/strict'
import { existsSync, readFileSync, readdirSync } from 'node:fs'
import { dirname, join, relative, resolve } from 'node:path'
import MarkdownIt from 'markdown-it'

const root = resolve(import.meta.dirname, '..')
const docs = join(root, 'docs')
const markdown = new MarkdownIt()
const guides = new Map()
const read = file => readFileSync(file, 'utf8').replaceAll('\r\n', '\n')

// Check public guides only. Test fixtures and local review inputs are separate.
const files = [
  ...readdirSync(root).filter(name => name.endsWith('.md') && name !== 'scrolls-fixes-spec.md')
    .map(name => join(root, name)),
  ...readdirSync(docs, { recursive: true }).filter(name => name.endsWith('.md'))
    .map(name => join(docs, name)),
]
for (const file of files) {
  const source = read(file).replace(/^---\n[\s\S]*?\n---\n/, '')
  const tokens = markdown.parse(source, {})
  const anchors = new Set()
  const links = []
  const examples = []
  for (const [i, token] of tokens.entries()) {
    if (token.type === 'heading_open') {
      const text = tokens[i + 1].children.map(child => child.content).join('')
      const slug = text.toLowerCase().replace(/[^\p{L}\p{N}\p{M} _-]/gu, '').replaceAll(' ', '-')
      let id = slug
      for (let n = 1; anchors.has(id); n++) id = slug + '-' + n
      anchors.add(id)
    }
    if (token.type === 'fence' && /^(json|sh|bash|powershell)$/.test(token.info)) {
      examples.push(token.info === 'json' ? JSON.parse(token.content) : token.content.replace(/^#.*\n/gm, ''))
    }
    for (const child of token.children ?? []) {
      const href = child.attrGet('href') ?? child.attrGet('src')
      if (href && !/^([a-z][a-z0-9+.-]*:|\/\/)/i.test(href)) links.push(href)
    }
  }
  guides.set(file, { anchors, links, examples })
}

function hasAnchor(file, fragment) {
  if (!fragment) return true
  if (file.endsWith('.json') && fragment.startsWith('/')) {
    const parts = fragment.slice(1).split('/').map(s => s.replaceAll('~1', '/').replaceAll('~0', '~'))
    let value = JSON.parse(read(file))
    for (const key of parts) {
      if (value == null || !Object.hasOwn(value, key)) return false
      value = value[key]
    }
    return true
  }
  return guides.get(file)?.anchors.has(fragment)
}

assert(guides.has(join(root, 'README.md')), 'Missing README.md')
let checked = 0
// Release notes use revision-pinned GitHub URLs. Check them against
// the same checkout that supplies the ZIP, without going online.
const notes = join(root, '.github', 'notes')
const revision = 'a'.repeat(40)
const prefix = 'https://github.com/Raxta/scrolls/blob/' + revision + '/'
for (const name of readdirSync(notes).filter(name => name.endsWith('.md'))) {
  const source = read(join(notes, name)).replaceAll('{revision}', revision)
  for (const token of markdown.parse(source, {})) {
    for (const child of token.children ?? []) {
      const href = child.attrGet('href')
      if (!href?.startsWith('https://github.com/Raxta/scrolls/blob/')) continue
      assert(href.startsWith(prefix), name + ': expected {revision} in ' + href)
      const [path, fragment] = href.slice(prefix.length).split('#')
      const target = resolve(root, decodeURIComponent(path))
      assert(!relative(root, target).startsWith('..') && existsSync(target), name + ': broken link ' + href)
      assert(hasAnchor(target, decodeURIComponent(fragment ?? '')), name + ': missing anchor ' + href)
      checked++
    }
  }
}
for (const [file, { links, examples }] of guides) {
  const name = relative(root, file)
  const ru = file.endsWith('.ru.md')
  const other = ru ? file.slice(0, -6) + '.md' : file.slice(0, -3) + '.ru.md'
  assert(guides.has(other), name + ': missing translation ' + relative(root, other))
  if (!ru) assert.deepEqual(examples, guides.get(other).examples, name + ': examples differ between translations')
  const targets = links.map(href => {
    const [url, fragment = ''] = href.split('#')
    const path = decodeURIComponent(url.split('?')[0])
    const target = path ? resolve(dirname(file), path) : file
    assert(!relative(root, target).startsWith('..') && existsSync(target), name + ': broken link ' + href)
    assert(hasAnchor(target, decodeURIComponent(fragment)), name + ': missing anchor ' + href)
    checked++
    return target
  })
  assert(targets.includes(other), name + ': missing link to translation')
}

// TestMCPContract checks the English table against the running server.
const matrix = file => read(join(docs, file)).split('\n')
  .filter(line => /^\| `[^`]+` \| (да|yes) \| /.test(line))
  .map(line => line.split(' | ').slice(0, 4).join(' | ').replaceAll('да', 'yes').replaceAll('нет', 'no'))
const roles = matrix('integration.md')
assert(roles.length, 'Missing MCP role table')
assert.deepEqual(roles, matrix('integration.ru.md'), 'MCP role tables differ')
console.log('Checked %d guide pairs and %d links', guides.size / 2, checked)
