import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'

const [, , base] = process.argv
const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
const errors = []
const pages = []
const failOnce = (page, path) => page.route(path, route => route.fulfill({
  status: 503, json: { code: 'UNAVAILABLE', message: 'Temporary failure' },
}), { times: 1 })

try {
  for (const locale of ['ru-RU', 'en-US']) {
    const ru = locale === 'ru-RU'
    const page = await browser.newPage({ locale })
    page.setDefaultTimeout(8000)
    page.on('pageerror', error => errors.push(error.message))
    page.on('request', request => {
      if (request.method() !== 'GET') errors.push(request.method())
    })
    const main = page.getByRole('main')
    const retry = main.getByRole('button', { name: ru ? 'Повторить' : 'Retry' })
    const empty = main.getByRole('heading', { name: ru ? 'Проектов пока нет' : 'No projects yet' })
    await failOnce(page, '**/api/v1/projects')
    await page.goto(base)
    await main.getByRole('alert').filter({ hasText: ru ? 'Не удалось загрузить проекты' : 'Failed to load projects' }).waitFor()
    assert.equal(await empty.count(), 0)
    assert.equal(await page.locator('#project-switcher option').innerText(), ru ? 'Список недоступен' : 'List unavailable')
    await retry.click()
    await empty.waitFor()
    await main.getByText(base + '/mcp/harness').waitFor()
    await main.getByText(/create_project.*create_epic.*create_ticket/)
      .filter({ hasText: ru ? 'first-run.ru.md' : 'first-run.md' }).waitFor()
    await page.getByRole('navigation').getByRole('link', { name: ru ? 'Тикеты' : 'Tickets' }).click()
    await empty.waitFor()
    await page.locator('header').getByText(ru ? 'На связи' : 'Live').waitFor()
    pages.push({ page, ru, main, empty, retry })
  }

  console.log('Create project')
  for (const { page, main, ru, empty } of pages) {
    await main.getByText(ru ? 'В проекте пока нет тикетов' : 'This project has no tickets yet').waitFor()
    await empty.waitFor({ state: 'detached' })
    assert.equal(await page.inputValue('#project-switcher'), 'demo')
  }
  console.log('Create ticket')
  for (const { page, ru, main, retry } of pages) {
    const row = main.getByRole('row').filter({ hasText: 'DEMO-001' })
    await row.getByText('alex').waitFor()
    await row.getByText(ru ? 'К работе' : 'Ready').waitFor()
    await row.getByText('EPIC-001').waitFor()
    await page.selectOption('#filter-status', 'review')
    const filtered = main.getByText(ru ? 'По этим фильтрам тикетов нет.' : 'No tickets match the current filters.')
    await filtered.waitFor()
    await main.getByRole('tab', { name: ru ? 'Канбан' : 'Kanban' }).click()
    await main.locator('[data-status-column="review"]').waitFor()
    await filtered.waitFor()
    await failOnce(page, '**/api/v1/projects/demo/entities?*')
    await page.reload()
    await main.getByRole('alert').filter({ hasText: ru ? 'Не удалось загрузить тикеты' : 'Failed to load tickets' }).waitFor()
    assert.equal(await filtered.count(), 0)
    await retry.click()
    await filtered.waitFor()
    await main.getByRole('button', { name: ru ? 'Сбросить фильтры' : 'Reset filters' }).click()
    await main.locator('article').getByText('DEMO-001').waitFor()
  }
  assert.deepEqual(errors, [])
} finally {
  await browser.close()
}
