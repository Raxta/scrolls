import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'

const [, , base] = process.argv
const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
const tickets = base + '/tickets?project=demo-active&status=review'
const errors = []

async function checkLanguage(page, lang) {
  const ru = lang === 'ru'
  await page.locator('html[lang="' + lang + '"]').waitFor()
  const text = await page.evaluate(() => [
    document.title,
    document.body.innerText,
    ...Array.from(document.querySelectorAll('[aria-label], [placeholder], [title]'))
      .flatMap(el => [el.ariaLabel, el.placeholder, el.title]),
  ].join('\n'))
  assert.doesNotMatch(text, /\b(?:nav|common|tickets|stream|epics|search|error|links|status|count)\.\w+|\{\w+\}|\bundefined\b/)
  assert.doesNotMatch(text, ru
    ? /\b(?:Dashboard|Tickets|Epics|Docs|Collections|Audit|Kanban|Table|Assignee|Unassigned|Priority|Live|Search|Reconnecting|Blocked|Canceled|Backlog|Review|Retry)\b/i
    : /[а-яё]/i)
}

async function checkTickets(page, lang) {
  await page.getByRole('row').filter({ hasText: 'APP-059' }).waitFor()
  assert.equal(await page.title(), lang === 'ru' ? 'Тикеты — Scrolls' : 'Tickets — Scrolls')
  assert.equal(await page.locator('#filter-status').inputValue(), 'review')
  assert.equal(await page.locator('#filter-status option:checked').textContent(), lang === 'ru' ? 'На проверке' : 'Review')
  await page.getByRole('navigation', { name: lang === 'ru' ? 'Главное меню' : 'Primary navigation' }).waitFor()
  await page.getByRole('tab', { name: lang === 'ru' ? 'Канбан' : 'Kanban' }).waitFor()
  assert.equal(page.url(), tickets)
  await checkLanguage(page, lang)
}

async function changeLanguage(page, value) {
  await page.evaluate(language => {
    Object.defineProperty(navigator, 'language', { configurable: true, value: language })
    window.dispatchEvent(new Event('languagechange'))
  }, value)
}

try {
  for (const [locale, expected, saved] of [
    ['ru-RU', 'ru'], ['en-US', 'en'], ['de-DE', 'en'], ['en-US', 'ru', 'ru'], ['ru-RU', 'en', 'en'],
  ]) {
    const page = await browser.newPage({ locale })
    page.setDefaultTimeout(8000)
    page.on('pageerror', error => errors.push(error.message))
    if (saved) {
      await page.addInitScript(language => {
        localStorage.setItem('scrolls.preferences', JSON.stringify({ version: 1, language }))
      }, saved)
    }
    await page.goto(tickets)
    await checkTickets(page, expected)
    if (saved) {
      await changeLanguage(page, locale)
      await checkTickets(page, expected)
    }
    if (locale === 'ru-RU' && !saved) {
      const row = await page.locator('tbody tr').elementHandle()
      await changeLanguage(page, 'en-US')
      await checkTickets(page, 'en')
      assert.equal(await row.evaluate(el => el.isConnected), true)
      await page.keyboard.press('Control+k')
      await page.getByRole('dialog', { name: 'Global search' }).waitFor()
      await changeLanguage(page, 'ru-RU')
      await page.getByRole('dialog', { name: 'Общий поиск' }).waitFor()
      await checkLanguage(page, 'ru')
      await page.keyboard.press('Escape')
      await page.getByRole('tab', { name: 'Канбан' }).click()
      await page.getByLabel('Канбан-доска только для чтения').waitFor()
      await checkLanguage(page, 'ru')
      await page.getByRole('link', { name: /APP-059.*Check export dialog/ }).click()
      await page.getByRole('heading', { name: 'Check export dialog' }).waitFor()
      const content = page.locator('.markdown-body')
      const before = await content.allTextContents()
      assert.match(before.join(' '), /Снимок/)
      await changeLanguage(page, 'en-US')
      await page.getByRole('link', { name: 'Back to Tickets' }).waitFor()
      assert.deepEqual(await content.allTextContents(), before)
      assert.match(await page.title(), /APP-059.*Check export dialog.*Ticket/)
      await page.goto(base + '/epics/EPIC-001?project=demo-active')
      await page.getByText('15 из 17', { exact: true }).first().waitFor()
      await page.getByRole('progressbar', { name: 'Ход выполнения EPIC-001' }).waitFor()
      await page.goto(base + '/audit?project=demo-active&tab=links')
      await page.getByRole('combobox', { name: 'Причина' }).selectOption('missing_fragment')
      await page.waitForURL(/reason=missing_fragment/)
      await changeLanguage(page, 'en-US')
      assert.equal(await page.getByRole('combobox', { name: 'Reason' }).inputValue(), 'missing_fragment')
      await page.route('**/api/v1/entities/*', route => route.fulfill({
        status: 503, json: { code: 'NEW_ERROR', message: 'Technical detail 503' },
      }))
      await page.goto(base + '/entities/demo-active:ticket:APP-059')
      const details = page.getByRole('main')
      await details.getByText('Не удалось загрузить объект').waitFor()
      await changeLanguage(page, 'en-US')
      await details.getByText('Failed to load entity').waitFor()
      assert.match(await details.textContent(), /NEW_ERROR.*Technical detail 503/s)
    }
    await page.close()
    console.log(locale, saved ?? 'browser', '→', expected)
  }
  assert.deepEqual(errors, [])
} finally {
  await browser.close()
}
