import { computed, ref } from 'vue'
import { useBrowserPreferences } from '../composables/usePreferences'
import en from './en'
import ru from './ru'

const catalogs = { en, ru }
export type Locale = keyof typeof catalogs
export type MessageKey = keyof typeof en

export function browserLocale(language?: string): Locale {
  return language?.split('-')[0].toLowerCase() === 'ru' ? 'ru' : 'en'
}

const browser = ref(browserLocale(globalThis.navigator?.language))
export function refreshBrowserLocale() {
  browser.value = browserLocale(navigator.language)
}

const { settings } = useBrowserPreferences()
export const locale = computed(() => {
  const { language } = settings.value
  return language === 'browser' ? browser.value : language
})

const numbers = computed(() => new Intl.NumberFormat(locale.value))
const percentages = computed(() => new Intl.NumberFormat(locale.value, { style: 'percent' }))
const byteFormats = computed(() => ['byte', 'kilobyte', 'megabyte', 'gigabyte'].map((unit, power) =>
  new Intl.NumberFormat(locale.value, {
    style: 'unit', unit, unitDisplay: 'short',
    minimumFractionDigits: power ? 1 : 0, maximumFractionDigits: 1,
  }),
))
const plurals = computed(() => new Intl.PluralRules(locale.value))
const dates = computed(() => new Intl.DateTimeFormat(locale.value, {
  year: 'numeric', month: 'short', day: '2-digit',
  hour: '2-digit', minute: '2-digit', second: '2-digit',
}))

export function formatNumber(value: number): string {
  return numbers.value.format(value)
}

export function formatPercent(value: number): string {
  return percentages.value.format(value)
}

export function formatTimestamp(iso?: string | null): string {
  if (!iso) return '—'
  const date = new Date(iso)
  return Number.isNaN(date.getTime()) ? iso : dates.value.format(date)
}

export function formatBytes(bytes: number): string {
  const value = Number.isFinite(bytes) && bytes > 0 ? bytes : 0
  const power = value < 1024 ? 0 : value < 1024 ** 2 ? 1 : value < 1024 ** 3 ? 2 : 3
  return byteFormats.value[power].format(value / 1024 ** power)
}

type Params = Record<string, string | number>

export function t(key: MessageKey, params: Params = {}): string {
  const entry = catalogs[locale.value][key]
  let message: string
  if (typeof entry === 'string') {
    message = entry
  } else {
    const form = plurals.value.select(Number(params.count))
    message = form === 'one' ? entry.one : form === 'few' && 'few' in entry ? entry.few : entry.other
  }
  return message.replace(/\{(\w+)\}/g, (_, name) => {
    const value = params[name]
    return typeof value === 'number' ? formatNumber(value) : value
  })
}

// Unknown API codes remain visible and never become translation keys in the UI.
export function codeLabel(group: 'status' | 'priority' | 'type' | 'kind' | 'severity' | 'section', code?: string): string {
  if (!code) return t('common.unknown')
  const key = `${group}.${code}`
  return Object.hasOwn(en, key) ? t(key as MessageKey) : code
}
