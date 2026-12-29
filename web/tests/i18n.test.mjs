import assert from 'node:assert/strict'
import { after, test } from 'node:test'
import { createServer } from 'vite'
import { computed } from 'vue'

Object.defineProperty(globalThis, 'localStorage', { configurable: true, value: { getItem: () => null, setItem: () => {}, removeItem: () => {} } })

const vite = await createServer({
  server: { middlewareMode: true, watch: null, hmr: false, ws: false },
  optimizeDeps: { noDiscovery: true },
})
after(() => vite.close())

const { default: en } = await vite.ssrLoadModule('/src/i18n/en.ts')
const { default: ru } = await vite.ssrLoadModule('/src/i18n/ru.ts')
const { browserLocale, locale, t, codeLabel, formatBytes, formatTimestamp, formatNumber, formatPercent } =
  await vite.ssrLoadModule('/src/i18n/index.ts')
const { useRequestError } = await vite.ssrLoadModule('/src/i18n/errors.ts')
const { ApiError } = await vite.ssrLoadModule('/src/api/client.ts')
const { useBrowserPreferences } = await vite.ssrLoadModule('/src/composables/usePreferences.ts')
const { linkExplanation, pathHint } = await vite.ssrLoadModule('/src/utils/links.ts')
const preferences = useBrowserPreferences()

test('both catalogs have the same keys and placeholders in every plural form', () => {
  const params = text => (text.match(/\{\w+\}/g) ?? []).sort()
  assert.deepEqual(Object.keys(en).sort(), Object.keys(ru).sort())
  for (const [key, entry] of Object.entries(en)) {
    const expected = params(typeof entry === 'string' ? entry : entry.one)
    for (const [lang, message] of [['en', entry], ['ru', ru[key]]]) {
      assert.equal(typeof message, typeof entry, key)
      if (typeof message !== 'string') {
        assert.deepEqual(Object.keys(message).sort(), lang === 'ru' ? ['few', 'one', 'other'] : ['one', 'other'], key)
        assert.ok(expected.includes('{count}'), key)
      }
      for (const value of typeof message === 'string' ? [message] : Object.values(message)) {
        assert.ok(value.trim(), key)
        assert.deepEqual(params(value), expected, key)
        if (lang === 'en') assert.doesNotMatch(value, /[а-яё]/i, key)
      }
    }
  }
})

test('the primary browser language selects Russian or English, with English as fallback', () => {
  for (const lang of ['ru', 'ru-RU', 'RU-kz']) assert.equal(browserLocale(lang), 'ru')
  for (const lang of ['en-US', 'fr-FR', 'rupee', '', undefined]) assert.equal(browserLocale(lang), 'en')
})

test('open labels, diagnostic hints and errors follow the active preference without changing technical details', () => {
  const status = computed(() => codeLabel('status', 'in_progress'))
  const hint = computed(() => linkExplanation({ reason: 'missing_fragment' }))
  const error = useRequestError('error.tickets')
  error.value = new ApiError(503, 'NEW_ERROR', 'demo:ticket:APP-123 {raw}')
  preferences.update({ language: 'ru' })
  assert.equal(locale.value, 'ru')
  assert.equal(status.value, 'В работе')
  assert.equal(hint.value, 'Заголовок не найден')
  assert.equal(error.value, 'Не удалось загрузить тикеты. NEW_ERROR: demo:ticket:APP-123 {raw}')
  const hintText = 'Missing source_path for demo:doc:docs/x. Verify the original file path. Use import_batch.bindings with this uid, source_path and expected_revision ab123. Refresh the revision with get_entity before writing.'
  assert.match(pathHint(hintText), /Для demo:doc:docs\/x не задан source_path.*import_batch\.bindings.*expected_revision ab123.*get_entity/)
  assert.match(pathHint('demo:doc:docs/x: path leaves the repository root from source_path "docs/x.md".'), /"docs\/x.md" выходит/)
  assert.equal(pathHint('NEW_HINT: data'), 'NEW_HINT: data')
  assert.equal(codeLabel('status', 'custom_value'), 'custom_value')
  assert.equal(t('common.openItem', { name: '{name} $&' }), 'Открыть {name} $&')
  preferences.update({ language: 'en' })
  assert.equal(status.value, 'In Progress')
  assert.equal(hint.value, 'Heading not found')
  assert.equal(pathHint(hintText), hintText)
  assert.equal(error.value, 'Failed to load tickets. NEW_ERROR: demo:ticket:APP-123 {raw}')
  preferences.reset()
  assert.equal(locale.value, browserLocale(globalThis.navigator?.language))
})

test('plural rules, dates, percentages and numbers use the same selected locale', () => {
  const iso = '2026-12-28T10:05:01Z'
  preferences.update({ language: 'ru' })
  for (const [count, noun] of [[0, 'результатов'], [1, 'результат'], [2, 'результата'], [5, 'результатов'],
    [11, 'результатов'], [12, 'результатов'], [21, 'результат'], [24, 'результата']]) {
    assert.equal(t('count.results', { count }), count + ' ' + noun)
  }
  assert.match(formatBytes(1536), /1,5/)
  assert.match(formatTimestamp(iso), /дек/)
  assert.equal(formatPercent(0.235), new Intl.NumberFormat('ru', { style: 'percent' }).format(0.235))
  assert.equal(formatNumber(12345.6), (12345.6).toLocaleString('ru'))
  assert.equal(t('count.results', { count: 12345 }), (12345).toLocaleString('ru') + ' результатов')
  preferences.update({ language: 'en' })
  assert.equal(t('count.results', { count: 1 }), '1 result')
  assert.equal(t('count.results', { count: 11 }), '11 results')
  assert.match(formatBytes(1536), /1\.5/)
  assert.match(formatTimestamp(iso), /Dec/)
  assert.equal(formatTimestamp('raw'), 'raw')
  assert.equal(formatNumber(12345.6), '12,345.6')
  assert.equal(formatPercent(0.235), '24%')
})
