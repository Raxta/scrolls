import assert from 'node:assert/strict'
import { after, test } from 'node:test'
import { createServer } from 'vite'
import { h } from 'vue'
import { renderToString } from 'vue/server-renderer'

Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: { getItem: () => null, setItem: () => {}, removeItem: () => {} } })

const vite = await createServer({
  server: { middlewareMode: true, watch: null, hmr: false },
  optimizeDeps: { noDiscovery: true },
})
after(() => vite.close())

const { useBrowserPreferences } = await vite.ssrLoadModule('/src/composables/usePreferences.ts')
const { default: EpicProgress } = await vite.ssrLoadModule('/src/components/EpicProgress.vue')
const { loadEpicPages, loadEpicView } = await vite.ssrLoadModule('/src/utils/epicPages.ts')

test('progress rounds the visible percent and excludes canceled tickets', async () => {
  const render = (done, total, canceled, progress) =>
    renderToString(h(EpicProgress, { epic: { id: 'EPIC-001', done, total, canceled, progress } }))
  useBrowserPreferences().update({ language: 'ru' })
  const android = await render(15, 17, 0, 15 / 17)
  assert.match(android, /15 из 17/)
  assert.match(android, />88\u00a0%</)
  assert.ok(android.includes(`aria-valuenow="${15 / 17 * 100}"`))
  for (const canceled of [0, 2]) {
    const empty = await render(0, canceled, canceled, null)
    assert.match(empty, /Нет задач для расчёта/)
    assert.doesNotMatch(empty, /progressbar/)
  }
  const complete = await render(2, 3, 1, 1)
  assert.match(complete, /2 из 2/)
  assert.match(complete, />100\u00a0%</)
  useBrowserPreferences().update({ language: 'en' })
  const english = await render(15, 17, 0, 15 / 17)
  assert.match(english, /15 of 17/)
  assert.match(english, />88%</)
  assert.match(english, /aria-label="EPIC-001 progress"/)
  assert.match(await render(0, 2, 2, null), /No tickets to measure/)
})

function page(ids, total, next_cursor) {
  return { items: ids.map((uid) => ({ uid })), total, next_cursor }
}

const first = {
  epic: { progress: 0.5, total: 2, done: 1 },
  tickets: page(['t1'], 2, 't1'),
  dependencies: page(['dep1'], 2, 'dep1'),
  docs: page(['d1'], 2, 'd1'),
  adrs: page(['a1'], 2, 'a1'),
  artifacts: page(['f1'], 2, 'f1'),
}

test('each cursor advances only its own list and preserves the summary', async () => {
  let current = first
  for (const key of ['tickets', 'dependencies', 'docs', 'adrs', 'artifacts']) {
    const cursor = first[key].next_cursor
    const next = await loadEpicPages(async (params) => {
      assert.deepEqual(params, { [`${key}_cursor`]: cursor })
      return { ...first, [key]: page(['second'], 2) }
    }, current, key)
    assert.deepEqual(next, { ...current, [key]: page([cursor, 'second'], 2) })
    current = next
  }
  await loadEpicPages(assert.fail, current, 'tickets')
})

test('live refresh replaces stale items and restores expanded lists with fresh cursors', async () => {
  const expanded = {
    ...first,
    tickets: page(['t1', 't2'], 2),
    docs: page(['d1', 'd2'], 2),
    artifacts: page(['f1', 'f2'], 2),
  }
  const fresh = {
    ...first,
    epic: { progress: 1, total: 1, done: 1 },
    tickets: page(['t2'], 1),
    docs: page(['d0'], 3, 'd0'),
    artifacts: page(['f2'], 2, 'f2'),
  }
  const requests = []
  const result = await loadEpicPages(async (params) => {
    requests.push(params)
    if (requests.length === 1) return fresh
    assert.equal(requests.length, 2)
    return { ...fresh, docs: page(['d1'], 3, 'd1'), artifacts: page(['f3'], 2) }
  }, expanded)
  assert.deepEqual(requests, [{}, { docs_cursor: 'd0', artifacts_cursor: 'f2' }])
  assert.deepEqual(result, {
    ...fresh,
    docs: page(['d0', 'd1'], 3, 'd1'),
    artifacts: page(['f2', 'f3'], 2),
  })
})

test('ticket groups use independent cursors and refresh to the previous visible depth', async () => {
  const requests = []
  const rows = Array.from({ length: 25 }, (_, i) => ({ uid: String(i + 1), status: i % 2 ? 'ready' : 'done' }))
  const fetchPage = async ({ ticket_status, tickets_cursor }) => {
    requests.push([ticket_status, tickets_cursor])
    const filtered = rows.filter((item) => !ticket_status || item.status === ticket_status)
    const start = filtered.findIndex((item) => item.uid === tickets_cursor) + 1
    const items = filtered.slice(start, start + 10)
    return {
      ...first,
      epic: { by_status: { ready: 12, done: 13 } },
      tickets: { items, total: filtered.length, next_cursor: start + 10 < filtered.length ? items.at(-1).uid : undefined },
    }
  }
  const initial = await loadEpicView(fetchPage, null)
  assert.deepEqual(initial.groups.map((group) => group.items.length), [10, 10])
  requests.length = 0
  const expanded = await loadEpicView(fetchPage, initial, { status: 'done' })
  assert.deepEqual(requests, [['done', '19']])
  assert.deepEqual(expanded.groups[0], initial.groups[0])
  assert.deepEqual(expanded.groups[1].items, rows.filter((item) => item.status === 'done'))
  rows.shift()
  rows.push({ uid: '26', status: 'done' })
  const refreshed = await loadEpicView(fetchPage, expanded)
  assert.equal(refreshed.groups[0].items.length, 10)
  assert.deepEqual(refreshed.groups[1].items, rows.filter((item) => item.status === 'done'))
  assert.deepEqual(requests.at(-1), ['done', '21'])
})
