import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'
import { contrast } from './contrast.mjs'

const [, , base] = process.argv
const channel = process.env.SCROLLS_BROWSER
const shots = process.env.SCROLLS_SCREENSHOTS
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
const wide = { width: 1600, height: 1080 }
const narrow = { width: 360, height: 740 }
const errors = []

async function run(language, theme, viewport) {
  const ru = language === 'ru'
  const mobile = viewport === narrow
  const project = 'atlas-' + language
  const id = ru ? 'GEO-001' : 'MAP-001'
  const key = language + '-' + theme + (mobile ? '-mobile' : '')
  const page = await browser.newPage({ viewport, locale: ru ? 'ru-RU' : 'en-US', colorScheme: theme })
  page.setDefaultTimeout(8000)
  page.on('pageerror', e => errors.push([key, e.message]))
  const main = page.getByRole('main')
  const dialog = page.getByRole('dialog')
  const menu = page.getByRole('button', { name: ru ? 'Открыть меню' : 'Open navigation' })
  const settings = page.getByRole('button', { name: ru ? 'Настройки' : 'Settings', exact: true })
  const focus = el => el.and(page.locator(':focus-visible')).waitFor()
  async function check(name, target) {
    await target.waitFor()
    await page.locator('html[lang="' + language + '"][data-theme="' + theme + '"]').waitFor()
    await page.evaluate(() => Promise.allSettled(document.getAnimations().filter(a => a instanceof CSSTransition).map(a => a.finished)))
    const { text, selection, weakest, focus } = await page.evaluate(contrast)
    if (text < 4.5 || selection < 4.5) errors.push([key, name, text, selection, weakest])
    if ((name === 'search' || name === 'settings') && focus < 3) errors.push([key, name, focus])
    const overflow = await page.evaluate(checkWidths)
    if (overflow.length) errors.push([key, name, overflow])
    if (shots) await page.screenshot({ path: path.join(shots, name + '-' + key + '.png'), animations: 'disabled' })
    console.log(key, name, 'text', text.toFixed(2), 'selection', selection.toFixed(2), 'focus', focus ? focus.toFixed(2) : '—')
  }

  const url = base + '/tickets?project=' + project
  await page.goto(url)
  await check('table', main.locator('tbody tr').first())
  await page.getByRole('tab', { name: ru ? 'Канбан' : 'Kanban' }).click()
  const card = page.locator('article a[data-ticket-focus]').filter({ hasText: id })
  await check('kanban', card)
  await page.locator('#filter-label').selectOption('mobile')
  await page.waitForURL(/label=mobile/)
  const filtered = page.url()
  await card.press('Enter')
  await check('ticket', main.locator('dd').getByText('mira'))
  await main.getByRole('link', { name: ru ? 'К тикетам' : 'Back to Tickets' }).press('Enter')
  await card.waitFor()
  assert.equal(page.url(), filtered)
  assert.equal(await page.inputValue('#filter-label'), 'mobile')
  await focus(card)
  await page.keyboard.press('Control+k')
  const input = dialog.getByRole('textbox')
  await focus(input)
  await input.fill(ru ? 'карту' : 'map')
  await check('search', dialog.getByRole('option').first())
  await input.press('ArrowDown')
  assert.equal(await dialog.getByRole('option').nth(1).getAttribute('aria-selected'), 'true')
  await page.keyboard.press('Tab')
  await focus(dialog.getByRole('button', { name: ru ? 'Очистить' : 'Clear', exact: true }))
  await page.keyboard.press('Enter')
  assert.equal(await input.inputValue(), '')
  await focus(input)
  await page.keyboard.press('Escape')
  await dialog.waitFor({ state: 'hidden' })
  await focus(card)

  if (mobile) await menu.press('Enter')
  await settings.press('Enter')
  await check('settings', dialog)
  await dialog.getByRole('combobox', { name: ru ? 'Тема' : 'Theme' }).selectOption(theme)
  await dialog.getByRole('combobox', { name: ru ? 'Язык' : 'Language' }).selectOption(language)
  await page.keyboard.press('Escape')
  await focus(mobile ? menu : settings)
  await page.emulateMedia({ colorScheme: theme === 'dark' ? 'light' : 'dark' })
  if (mobile) await menu.press('Enter')
  await page.selectOption('#project-switcher', 'empty')
  if (mobile) await page.getByRole('button', { name: ru ? 'Закрыть меню' : 'Close navigation' }).click()
  await check('empty', main.getByText(/create_ticket/))
  await page.goto(url)
  await card.waitFor()
  assert.equal(await page.inputValue('#filter-label'), '')
  await page.goto(base + '/')
  await check('dashboard', main.getByRole('progressbar').first())
  await page.goto(base + '/epics')
  const epic = main.getByRole('link').filter({ hasText: 'EPIC-001' })
  await check('epics', epic)
  await epic.click()
  await check('epic', main.getByRole('progressbar'))
  await page.goto(base + '/docs?project=' + project + '&doc=docs/guide')
  await check('docs', main.locator('.markdown-body').first())
  await main.getByRole('link', { name: ru ? 'История версий' : 'Version history' }).click()
  await check('diff', main.getByRole('table', { name: ru ? 'Сравнение Markdown' : 'Markdown diff' }))
  await page.goto(base + '/adrs?project=' + project)
  const adr = main.getByRole('link', { name: 'ADR-001' })
  await check('adrs', adr)
  await adr.click()
  await check('adr', main.locator('.markdown-body').first())
  await page.goto(base + '/projects/' + project + '/views')
  const list = main.getByRole('link').filter({ hasText: 'mobile' })
  await check('collections', list)
  await list.click()
  await check('collection', main.getByRole('link').filter({ hasText: id }))
  await page.goto(base + '/audit')
  await check('audit', main.locator('tbody tr').first())
  await page.goto(base + '/entities/' + project + ':ticket:BAD-999')
  await check('error', main.getByText(ru ? 'Не удалось загрузить объект' : 'Failed to load entity'))
  await page.close()
}

function checkWidths() {
  // The table and the Kanban strip can scroll inside the page.
  const roots = document.querySelectorAll(
    'main, header, dialog, dialog > div, [role="tablist"], [data-status-column], button:not(.truncate), a[href*="status=blocked"] span',
  )
  const issues = []
  const original = document.documentElement.style.fontSize
  for (const size of ['', '200%']) {
    document.documentElement.style.fontSize = size
    for (const el of roots) {
      if (el.clientWidth && el.scrollWidth > el.clientWidth + 1) {
        issues.push([size, el.tagName, el.innerText.slice(0, 32), el.scrollWidth - el.clientWidth])
      }
    }
  }
  document.documentElement.style.fontSize = original
  return issues
}

async function checkMenu() {
  const page = await browser.newPage({ viewport: narrow, locale: 'en-US' })
  page.setDefaultTimeout(5000)
  page.on('pageerror', e => errors.push(e.message))
  const menu = page.getByRole('button', { name: 'Open navigation' })
  const close = page.getByRole('button', { name: 'Close navigation' })
  const brand = page.getByRole('link', { name: /Scrolls/ })
  const settings = page.getByRole('button', { name: 'Settings' })
  const focus = el => el.and(page.locator(':focus-visible')).waitFor()
  await page.goto(base + '/tickets?project=atlas-en')
  await page.locator('header').getByText('Live').waitFor()
  await menu.press('Enter')
  await focus(close)
  await page.keyboard.press('Shift+Tab')
  await focus(brand)
  await page.keyboard.press('Shift+Tab')
  await focus(settings)
  await page.keyboard.press('Tab')
  await focus(brand)
  await page.keyboard.press('Escape')
  await focus(menu)
  await menu.press('Enter')
  await focus(close)
  await page.setViewportSize(wide)
  await page.locator('header button[aria-expanded="false"]').waitFor({ state: 'attached' })
  await page.getByRole('main').waitFor()
  await settings.press('Tab')
  await focus(page.locator('header button:visible'))
  await page.setViewportSize(narrow)
  await menu.waitFor()
  assert.equal(await menu.getAttribute('aria-expanded'), 'false')
  await page.close()
  console.log('Navigation wraps keyboard focus, returns it on Escape and releases it on desktop.')
}

async function checkDashboardRefresh() {
  const page = await browser.newPage({ viewport: narrow, locale: 'en-US' })
  page.setDefaultTimeout(5000)
  page.on('pageerror', e => errors.push(e.message))
  await page.addInitScript(() => {
    localStorage.setItem('scrolls.selectedProject', 'atlas-en')
    window.EventSource = class extends EventSource {
      constructor(...args) {
        super(...args)
        window.stream = this
      }
    }
  })
  const audit = () => page.waitForResponse(response => {
    const url = new URL(response.url())
    return url.pathname === '/api/v1/audit' && url.searchParams.get('project') === 'atlas-en' && response.ok()
  })
  await Promise.all([audit(), page.goto(base + '/')])
  const header = page.locator('header').first()
  await header.getByText('Live').waitFor()
  await page.evaluate(() => window.stream.dispatchEvent(new Event('error')))
  await header.getByText('Reconnecting').waitFor()
  const menu = page.getByRole('button', { name: 'Open navigation' })
  const settings = page.getByRole('button', { name: 'Settings' })
  const retry = page.getByRole('button', { name: 'Retry' })
  await menu.press('Enter')
  await settings.press('Tab')
  await retry.and(page.locator(':focus-visible')).waitFor()
  const refreshed = audit()
  await page.evaluate(() => {
    window.stream.dispatchEvent(new Event('open'))
    setTimeout(() => window.stream.dispatchEvent(new MessageEvent('entity.updated', {
      data: JSON.stringify({ project: 'atlas-ru' }),
    })), 50)
  })
  await refreshed
  await retry.waitFor({ state: 'detached' })
  await settings.and(page.locator(':focus-visible')).waitFor()
  await page.keyboard.press('Escape')
  await menu.and(page.locator(':focus-visible')).waitFor()
  console.log('When Retry disappeared, focus moved to Settings. Escape returned focus to the menu button.')
  await page.close()
  console.log('A different project event 50 ms after reconnect preserved the dashboard audit refresh.')
}

async function reconnect(language, theme, viewport) {
  const ru = language === 'ru'
  const page = await browser.newPage({ viewport, locale: ru ? 'ru-RU' : 'en-US', colorScheme: theme })
  page.setDefaultTimeout(6000)
  page.on('pageerror', e => errors.push(e.message))
  const stream = '**/api/v1/events'
  // End the first stream. Hold the next connection until the missed write is visible in the API.
  let resume
  const gate = new Promise(resolve => { resume = resolve })
  await page.route(stream, async route => {
    await gate
    await route.continue()
  })
  await page.route(stream, route => route.fulfill({ contentType: 'text/event-stream', body: 'retry: 100\n\n' }), { times: 1 })
  await page.goto(base + '/tickets?project=atlas-en')
  const documentRoot = await page.locator('html').elementHandle()
  const row = page.getByRole('row').filter({ hasText: 'MAP-001' })
  await row.getByText('mira').waitFor()
  await page.locator('header').getByText(ru ? 'Подключение…' : 'Reconnecting').waitFor()
  console.log('Offline')
  await page.waitForFunction(async () => {
    const res = await fetch('/api/v1/entities/atlas-en%3Aticket%3AMAP-001')
    return (await res.json()).assignee === 'alex'
  })
  resume()
  await page.locator('header').getByText(ru ? 'На связи' : 'Live').waitFor()
  await row.getByText('alex').waitFor()
  console.log('Live')
  await row.getByText('mira').waitFor()
  assert.equal(await documentRoot.evaluate(el => el.isConnected), true)
  await page.close()
}

try {
  console.log('Chrome', browser.version())
  await checkMenu()
  await checkDashboardRefresh()
  for (const check of [run, reconnect]) {
    for (const viewport of [wide, narrow]) {
      for (const language of ['en', 'ru']) {
        for (const theme of ['light', 'dark']) await check(language, theme, viewport)
      }
    }
  }
  assert.deepEqual(errors, [])
} finally {
  await browser.close()
}
