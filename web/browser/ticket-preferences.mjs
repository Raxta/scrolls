import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'

const [, , base] = process.argv
const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
try {
  const context = await browser.newContext({ locale: 'en-US' })
  context.setDefaultTimeout(8000)
  const errors = []
  context.on('weberror', error => errors.push(error.error().message))
  context.on('request', request => {
    if (request.method() !== 'GET') errors.push(request.method())
  })
  const page = await context.newPage()
  const tickets = base + '/tickets'
  const active = tickets + '?project=demo-active'
  const column = (page, status) => page.locator(`[data-status-column="${status}"] button`)
  const table = page.locator('tbody tr')
  const backlog = column(page, 'backlog')
  const done = column(page, 'done')
  const switchTo = (page, name) => page.getByRole('tab', { name }).click()

  await page.goto(active)
  await table.waitFor()
  await switchTo(page, 'Kanban')
  await backlog.click()
  await page.goto(tickets)
  await backlog.waitFor()
  assert.equal(await page.inputValue('#project-switcher'), 'demo-active')
  assert.equal(await backlog.getAttribute('aria-expanded'), 'false')
  await page.reload()
  assert.equal(await backlog.getAttribute('aria-expanded'), 'false')

  await page.selectOption('#project-switcher', 'demo-archive')
  await table.getByText('Ticket in demo-archive').waitFor()
  await switchTo(page, 'Kanban')
  assert.equal(await backlog.getAttribute('aria-expanded'), 'true')
  await done.click()
  await page.selectOption('#project-switcher', 'demo-active')
  await page.locator('article').getByText('Ticket in demo-active').waitFor()
  assert.equal(await backlog.getAttribute('aria-expanded'), 'false')
  assert.equal(await done.getAttribute('aria-expanded'), 'true')
  console.log('Reload restored the selected project. Board defaults and collapsed columns are per project.')

  await page.goto(active + '&view=table&priority=high&tag=temporary')
  await page.getByRole('button', { name: 'Reset filters' }).click()
  await table.waitFor()
  assert.equal(page.url(), active + '&view=table')
  assert.equal(await page.inputValue('#filter-label'), '')
  assert.equal(await page.inputValue('#filter-priority'), '')
  assert.deepEqual(await page.evaluate(() => ({ ...localStorage })), {
    'scrolls.selectedProject': 'demo-active',
    'scrolls.preferences.demo-active': JSON.stringify({ version: 1, view: 'kanban', collapsed: ['backlog'] }),
    'scrolls.preferences.demo-archive': JSON.stringify({ version: 1, view: 'kanban', collapsed: ['done'] }),
  })
  await page.goto(active)
  await backlog.waitFor()
  console.log('An explicit table link and Reset filters did not overwrite Kanban or store filters.')

  await page.locator('article a').click()
  const back = page.getByRole('link', { name: 'Back to Tickets' })
  await back.waitFor()
  const other = await context.newPage()
  await other.goto(active)
  await column(other, 'backlog').click()
  await switchTo(other, 'Table')
  await other.waitForURL(active + '&view=table')
  await back.click()
  assert.equal(await backlog.getAttribute('aria-expanded'), 'false')
  assert.equal(page.url(), active)
  await backlog.click()
  await page.reload()
  assert.equal(await backlog.getAttribute('aria-expanded'), 'true')
  await page.selectOption('#filter-closed', '7')
  await page.waitForURL(url => url.searchParams.get('closed') === '7')
  assert.equal(await page.getByRole('tab', { name: 'Kanban' }).getAttribute('aria-selected'), 'true')
  await page.getByRole('button', { name: 'Reset filters' }).click()
  await page.waitForURL(url => !url.searchParams.has('closed'))
  assert.equal(await page.inputValue('#filter-closed'), '14')
  await other.goto(active)
  await other.locator('tbody tr').waitFor()
  console.log('History restored the original tab. Toggling a column preserved the other tab’s default view.')

  await switchTo(page, 'Kanban')
  await page.waitForURL(active + '&view=kanban')
  await page.locator('article a').click()
  await back.click()
  assert.equal(await backlog.getAttribute('aria-expanded'), 'true')
  await page.selectOption('#filter-closed', '7')
  await page.waitForURL(url => url.searchParams.get('closed') === '7')
  await backlog.click()
  await page.getByRole('button', { name: 'Reset filters' }).click()
  await page.waitForURL(active + '&view=kanban')
  await page.reload()
  const afterReset = await backlog.getAttribute('aria-expanded')

  await page.goto(active)
  await backlog.waitFor()
  await other.goto(active + '&view=kanban')
  await switchTo(other, 'Table')
  await other.waitForURL(active + '&view=table')
  await column(page, 'canceled').click()
  const activeView = await page.getByRole('tab', { selected: true }).innerText()
  const storedView = await other.evaluate(() => JSON.parse(localStorage.getItem('scrolls.preferences.demo-active')).view)
  assert.deepEqual({ afterReset, activeView, storedView }, {
    afterReset: 'false', activeView: 'Kanban', storedView: 'table',
  })
  console.log('Reset and reload kept the new collapse state. An open Kanban stayed active without an explicit view.')

  await page.addInitScript(() => {
    Storage.prototype.setItem = () => { throw new DOMException('Denied', 'QuotaExceededError') }
  })
  await page.goto(tickets)
  await table.waitFor()
  await switchTo(page, 'Kanban')
  await done.click()
  await page.selectOption('#project-switcher', 'demo-archive')
  await page.locator('article').getByText('Ticket in demo-archive').waitFor()
  await page.selectOption('#project-switcher', 'demo-active')
  await page.locator('article').getByText('Ticket in demo-active').waitFor()
  assert.equal(await done.getAttribute('aria-expanded'), 'false')
  await page.reload()
  await table.waitFor()
  assert.deepEqual(errors, [])
  console.log('A denied write kept changes in memory until reload. All requests used GET.')
} finally {
  await browser.close()
}
