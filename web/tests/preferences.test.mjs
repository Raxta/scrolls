import assert from 'node:assert/strict'
import { after, test } from 'node:test'
import { createServer } from 'vite'
import { computed } from 'vue'

const vite = await createServer({
  server: { middlewareMode: true, watch: null, hmr: false, ws: false },
  optimizeDeps: { noDiscovery: true },
})
const original = Object.getOwnPropertyDescriptor(globalThis, 'localStorage')
const records = new Map([
  ['scrolls.selectedProject', 'first'],
  ['scrolls.preferences', '{"version":1,"theme":"dark","language":"ru","extra":"ignored"}'],
])
const storage = {
  getItem: key => records.get(key) ?? null,
  setItem: (key, value) => records.set(key, value),
  removeItem: key => records.delete(key),
}
Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: storage })
after(async () => {
  if (original) Object.defineProperty(globalThis, 'localStorage', original)
  else delete globalThis.localStorage
  await vite.close()
})

const { useBrowserPreferences, useProjectPreferences } =
  await vite.ssrLoadModule('/src/composables/usePreferences.ts')
const defaults = { view: 'table', collapsed: [] }

test('browser and project updates are reactive, allowlisted and reset independently', () => {
  const browser = useBrowserPreferences()
  const first = useProjectPreferences('first')
  const second = useProjectPreferences('second')
  const theme = computed(() => useBrowserPreferences().settings.value.theme)
  assert.equal(theme.value, 'dark')
  browser.update({ theme: 'light', token: 'ignored' })
  assert.equal(theme.value, 'light')
  assert.deepEqual(JSON.parse(records.get('scrolls.preferences')), {
    version: 1, theme: 'light', language: 'ru',
  })
  first.update({ view: 'kanban', collapsed: ['done', 'unknown', 'done'], ticket: 'ignored' })
  second.update({ collapsed: ['ready'] })
  assert.deepEqual(JSON.parse(records.get('scrolls.preferences.first')), {
    version: 1, view: 'kanban', collapsed: ['done'],
  })
  first.reset()
  assert.deepEqual(first.settings.value, defaults)
  assert.equal(records.has('scrolls.preferences.first'), false)
  assert.equal(theme.value, 'light')
  browser.reset()
  assert.deepEqual(browser.settings.value, { theme: 'system', language: 'browser' })
  assert.equal(records.has('scrolls.preferences'), false)
  assert.deepEqual(second.settings.value, { view: 'table', collapsed: ['ready'] })
  assert.equal(records.get('scrolls.selectedProject'), 'first')
})

test('invalid versions, JSON, field types and enum values fall back to safe defaults', () => {
  for (const [id, raw] of [
    ['future', '{"version":2,"view":"kanban","collapsed":["ready"]}'],
    ['broken', '{'],
    ['empty', 'null'],
    ['invalid', '{"version":1,"view":"other","collapsed":"ready"}'],
  ]) {
    records.set('scrolls.preferences.' + id, raw)
    assert.deepEqual(useProjectPreferences(id).settings.value, defaults)
    assert.equal(records.get('scrolls.preferences.' + id), raw)
  }
  const browser = useBrowserPreferences()
  browser.update({ theme: 'bad', language: 4 })
  assert.deepEqual(browser.settings.value, { theme: 'system', language: 'browser' })
})

test('editing a column does not overwrite a newer view saved by another tab', () => {
  const project = useProjectPreferences('shared')
  project.update({ view: 'kanban' })
  records.set('scrolls.preferences.shared', '{"version":1,"view":"table","collapsed":[]}')
  project.update({ collapsed: ['review'] })
  assert.deepEqual(JSON.parse(records.get('scrolls.preferences.shared')), {
    version: 1, view: 'table', collapsed: ['review'],
  })
})

test('blocked storage keeps changes and resets in memory', t => {
  const denied = () => { throw new Error('denied') }
  for (const method of Object.keys(storage)) t.mock.method(storage, method, denied)
  const project = useProjectPreferences('private')
  assert.equal(project.persistent.value, false)
  assert.deepEqual(project.settings.value, defaults)
  project.update({ view: 'kanban' })
  project.update({ collapsed: ['blocked'] })
  assert.deepEqual(useProjectPreferences('private').settings.value, {
    view: 'kanban', collapsed: ['blocked'],
  })
  assert.equal(project.persistent.value, false)
  project.reset()
  assert.deepEqual(project.settings.value, defaults)
  assert.equal(project.persistent.value, false)
})
