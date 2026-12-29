import assert from 'node:assert/strict'
import { after, test } from 'node:test'
import { createServer } from 'vite'
import { createMemoryHistory, createRouter } from 'vue-router'

Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: { getItem: () => null, setItem: () => {}, removeItem: () => {} } })

const vite = await createServer({
  server: { middlewareMode: true, watch: null, hmr: false, ws: false },
  optimizeDeps: { noDiscovery: true },
})
after(() => vite.close())

const { useBrowserPreferences } = await vite.ssrLoadModule('/src/composables/usePreferences.ts')
useBrowserPreferences().update({ language: 'en' })
const { renderMarkdown } = await vite.ssrLoadModule('/src/utils/markdown.ts')
const { schemaDefinition } = await vite.ssrLoadModule('/src/utils/links.ts')
const { apiClient } = await vite.ssrLoadModule('/src/api/client.ts')
const { splitTicketBody, parseWorklogEntries, extractMarkdownHeadings } = await vite.ssrLoadModule('/src/utils/entity.ts')
const router = createRouter({
  history: createMemoryHistory(),
  routes: [
    { name: 'entity-detail', path: '/entities/:uid(.*)', component: {} },
    { name: 'collection', path: '/projects/:project/views/:viewId', component: {} },
  ],
})
const href = (target) => router.resolve(target).href
const image = { target_uid: 'atlas:artifact:art_test', target_type: 'artifact', broken: false }

test('collection URIs reach the server intact and bookmark resolution sends both original addresses', async (t) => {
  const uri = 'scrolls://projects/atlas/views/decisions'
  const view = { type: 'view', view: { canonical_uri: uri, uids: ['atlas:adr:ADR-001'] } }
  const addresses = ['atlas:doc:docs/old', 'docs/old']
  const fetch = t.mock.method(globalThis, 'fetch', async (url, init) => {
    if (init.method === 'GET') {
      assert.equal(url, '/api/v1/entities/' + encodeURIComponent(uri))
      return Response.json(view)
    }
    assert.equal(init.method, 'POST')
    assert.equal(url, '/api/v1/resolve')
    assert.deepEqual(JSON.parse(init.body), {
      project: 'atlas', links: addresses.map((raw) => ({ raw, kind: 'workspace_path' })),
    })
    return Response.json({ results: [image] })
  })
  assert.deepEqual(await apiClient.getEntity(uri), view)
  assert.deepEqual(await apiClient.resolveLinks('atlas', addresses), [image])
  assert.equal(fetch.mock.callCount(), 2)
})

test('link diagnostics pass server filters and a cursor without recalculating page totals', async (t) => {
  const page = { occurrences: 1419, unique_targets: 482, errors: 1419, warnings: 0, issues: [] }
  const filters = { kind: 'markdown_link', severity: 'error', reason: 'missing_target', cursor: 'X-1', limit: 25 }
  t.mock.method(globalThis, 'fetch', async (url) => {
    const parsed = new URL(url, 'http://localhost')
    assert.equal(parsed.pathname, '/api/v1/projects/atlas/broken-links')
    assert.deepEqual(Object.fromEntries(parsed.searchParams), { ...filters, limit: '25' })
    return Response.json(page)
  })
  assert.deepEqual(await apiClient.listBrokenLinks('atlas', filters), page)
})

test('workspace files and info do not render as broken links or local file URLs', () => {
  const raw = ['[source](src/main.go)', '`net/http`', '`docs/future/`']
  const html = renderMarkdown(raw.join('\n'), [
    { raw: raw[0], line: 1, col: 1, kind: 'markdown_link', resolved_by: 'workspace' },
    { raw: raw[1], line: 2, col: 1, kind: 'inline_path', severity: 'info', reason: 'unresolved_hint' },
    { raw: raw[2], line: 3, col: 1, kind: 'inline_path', severity: 'warning', reason: 'unresolved_hint' },
  ], href)
  assert.match(html, /workspace.*>source<\/span>/)
  assert.match(html, /<code>net\/http<\/code><\/span>/)
  assert.match(html, /md-issue warning/)
  assert.equal(html.match(/⚠/g).length, 1)
  assert.doesNotMatch(html, /href=|md-issue error/)
})

test('snapshot links keep formatted labels without loading local paths or using the live link index', () => {
  const raw = '![Diagram](../diagram.png)'
  const body = raw + ' [**source**](src/main.go) [file](/api/v1/health) [link][ref] [docs](https://example.org)\n\n[ref]: report.md'
  const html = renderMarkdown(body, [
    { ...image, kind: 'markdown_image', raw, line: 1, col: 1 },
  ], href, 1, undefined, true)
  assert.match(html, /Diagram <strong>source<\/strong> file link <a href="https:\/\/example.org"/)
  assert.match(html, /rel="noopener noreferrer"/)
  assert.doesNotMatch(html, /<img|main\.go|report\.md|\/api\/|data-source/)
})

test('schema links open the requested definition using an escaped pointer', () => {
  const raw = '`schema.json#/$defs/a~1b~0c`'
  const html = renderMarkdown(raw, [{ ...image, raw, kind: 'inline_path', fragment: '/$defs/a~1b~0c', line: 1, col: 1 }], href)
  assert.ok(html.includes('/entities/atlas:artifact:art_test#/$defs/a~1b~0c'))
  const json = '{"$defs":{"a/b~c":{"type":"string"}},"definitions":{"A":false}}'
  assert.deepEqual(JSON.parse(schemaDefinition(json, '#/$defs/a~1b~0c')), { type: 'string' })
  assert.equal(schemaDefinition(json, '#/definitions/A'), 'false')
  for (const hash of ['#/$defs/not-found', '#/$defs/__proto__', '#/$defs/a~2b', '#/other/A']) {
    assert.equal(schemaDefinition(json, hash), undefined)
  }
})

test('one server target handles a historical path, an image and an explicit artifact reference', () => {
  const path = '`docs/old.png`'
  const explicit = '[artifact:art_test]'
  const inline = '![Diagram](../diagram.png)'
  const content = ['👁 Снимок ' + path, explicit, inline, '~~~', path, '~~~'].join('\n')
  const html = renderMarkdown(content, [
    { ...image, kind: 'inline_path', raw: path, line: 1, col: Array.from('👁 Снимок ').length + 1 },
    { ...image, kind: 'artifact', raw: explicit, line: 2, col: 1 },
    { ...image, kind: 'markdown_image', raw: inline, line: 3, col: 1 },
  ], href)
  assert.equal(html.match(/href="\/entities\/atlas:artifact:art_test"/g)?.length, 3)
  assert.match(html, /<code>docs\/old\.png<\/code><\/a>/)
  assert.ok(html.includes(explicit))
  assert.match(html, /<img src="\/api\/v1\/artifacts\/art_test\/content" alt="Diagram"/)
  assert.match(html, /<pre><code>`docs\/old.png`/)
})

test('resolved aliases preserve formatting and use the destination project and decoded fragment', () => {
  const raw = '[**План**](../old.md#%D1%82%D0%B5%D1%81%D1%82-1)'
  const html = renderMarkdown(raw, [{
    raw, line: 1, col: 1, kind: 'markdown_link', target_uid: 'other:adr:ADR-003',
    target_type: 'adr', resolved_by: 'alias', fragment: 'тест-1',
  }], href)
  assert.match(html, /<strong>План<\/strong>/)
  assert.ok(html.includes('/entities/other:adr:ADR-003#' + encodeURIComponent('тест-1')))
  const view = renderMarkdown('docs/old', [{
    raw: 'docs/old', line: 1, col: 1, target_type: 'view', canonical_uri: 'scrolls://projects/other/views/decisions',
  }], href)
  assert.match(view, /href="\/projects\/other\/views\/decisions"/)
})

test('Worklog offsets and duplicate headings survive CRLF and split rendering', () => {
  const raw = '[к файлу](missing.md)'
  const body = '## Тест\r\n\r\n## Worklog\r\n\r\n### 2026-12-26T12:00:00Z | actor: bot | run: test\r\n\r\n## Тест\r\n' + raw
  const split = splitTicketBody(body)
  const headings = new Map(extractMarkdownHeadings(body).map((h) => [h.line, h.id]))
  const [entry] = parseWorklogEntries(split.worklogRaw, split.worklogLine + 1).entries
  const html = renderMarkdown(entry.body, [{
    raw, line: 8, col: 1, kind: 'markdown_link', section: 'worklog', broken: true,
    target_uid: 'atlas:adr:ADR-002', reason: 'missing_fragment',
  }], href, entry.headerLine + 1, headings)
  assert.match(html, /id="тест-1"/)
  assert.match(html, /data-source="8-1"/)
  assert.match(html, /Heading not found/)
  assert.doesNotMatch(html, /href=/)
})

test('diagnostics use exact occurrences and escape candidates, labels and raw HTML', () => {
  const raw = '[<script>](bad)'
  const html = renderMarkdown(raw + ' ' + raw + '\n\n<script>alert(1)</script>', [
    { raw, line: 1, col: 1, kind: 'markdown_link', reason: 'ambiguous_target', candidates: ['a:doc:docs/x', '"><script>'] },
    { raw, line: 1, col: raw.length + 2, kind: 'markdown_link', reason: 'missing_target' },
  ], href)
  assert.match(html, /Several targets/)
  assert.match(html, /a:doc:docs\/x/)
  assert.match(html, /Target not found/)
  assert.doesNotMatch(html, /<script>|href=/)
  assert.match(html, /&lt;script&gt;/)
})

test('external links stay external and stale source coordinates cannot substitute another link', () => {
  const html = renderMarkdown('[Docs](https://example.org)\n\n`git add docs/old.png`', [
    { ...image, line: 1, col: 1, raw: 'docs/old.png' },
  ], href)
  assert.match(html, /target="_blank" rel="noopener noreferrer"/)
  assert.doesNotMatch(html, /data-source/)
})

test('a mention before a colon stays visible and does not change the heading slug', () => {
  const raw = 'ADR-001'
  const html = renderMarkdown('## ' + raw + '\n\n' + raw + ': note @§0§', [
    { raw, line: 1, col: 4, kind: 'short_id', target_uid: 'earth:adr:ADR-002', target_type: 'adr' },
    { raw, line: 3, col: 1, kind: 'short_id', target_uid: 'earth:adr:ADR-002', target_type: 'adr' },
  ], href)
  assert.match(html, /id="adr-001"/)
  assert.match(html, /ADR-001<\/a>: note @§0§/)
})
