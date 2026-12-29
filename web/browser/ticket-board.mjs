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
  const table = await context.newPage()
  const kanban = await context.newPage()
  const tableURL = base + '/tickets?project=demo-active&view=table&status=ready&epic_id=EPIC-001&priority=high&assignee=sam&tag=web'
  const kanbanURL = base + '/tickets?view=kanban&status=open&closed=7&without_epic=true&priority=low&assignee=__unassigned__&label=ui'
  const back = page => page.getByRole('link', { name: 'Back to Tickets' })
  const offset = locator => locator.evaluate(el => [el.scrollLeft, el.scrollTop])
  const focused = link => link.evaluate(el => el === document.activeElement)
  const checkFilters = async (page, url, values) => {
    assert.equal(page.url(), url)
    assert.equal(await page.inputValue('#project-switcher'), 'demo-active')
    for (const [name, value] of Object.entries(values)) {
      assert.equal(await page.inputValue('#filter-' + name), value)
    }
  }

  await table.goto(tableURL)
  const rows = table.locator('tbody tr')
  const row = rows.nth(16).getByRole('link').first()
  await row.scrollIntoViewIfNeeded()
  assert.equal(await rows.count(), 24)
  const tablePane = table.locator('table').locator('..')
  const tableOffset = await offset(tablePane)
  assert.ok(tableOffset[1] > 0)
  await row.click()
  await back(table).waitFor()

  await kanban.setViewportSize({ width: 480, height: 540 })
  await kanban.goto(kanbanURL)
  const board = kanban.locator('[aria-label="Read-only Kanban board"]')
  const toggle = board.locator('[data-status-column="backlog"] button')
  await toggle.click()
  const ready = board.locator('[data-ticket-column="ready"]')
  const review = board.locator('[data-ticket-column="review"]')
  const card = review.locator('article').nth(6).getByRole('link')
  await ready.evaluate(el => { el.scrollTop = 215 })
  await card.evaluate(el => el.scrollIntoView({ block: 'center', inline: 'center' }))
  const positions = () => Promise.all([kanban.locator('main'), board, ready, review].map(offset))
  let before = await positions()
  assert.ok(before[0][1] > 0 && before[1][0] > 0 && before[2][1] > 0 && before[3][1] > 0)
  await card.click()
  await back(kanban).waitFor()

  const checkTable = async () => {
    await row.waitFor()
    await checkFilters(table, tableURL, { status: 'ready', epic: 'EPIC-001', priority: 'high', assignee: 'sam', label: 'web' })
    assert.deepEqual(await offset(tablePane), tableOffset)
    assert.ok(await focused(row))
  }
  const checkKanban = async () => {
    await card.waitFor()
    await checkFilters(kanban, kanbanURL, { status: 'open', closed: '7', epic: '__without_epic__', priority: 'low', assignee: '__unassigned__', label: 'ui' })
    assert.equal(await toggle.getAttribute('aria-expanded'), 'false')
    assert.deepEqual(await positions(), before)
    assert.ok(await focused(card))
  }
  await back(table).click()
  await checkTable()
  await kanban.goBack()
  await checkKanban()
  await table.goForward()
  await back(table).waitFor()
  await table.goBack()
  await checkTable()
  const title = rows.nth(16).getByRole('link', { name: /^Table / })
  await title.click()
  await back(table).click()
  assert.ok(await focused(title))
  await kanban.goForward()
  await back(kanban).click()
  await checkKanban()
  console.log('Table and Kanban restored independently with Back to Tickets, Back and Forward.')

  await table.selectOption('#project-switcher', 'demo-archive')
  await table.getByRole('link', { name: 'Other project' }).waitFor()
  assert.equal(table.url(), base + '/tickets?project=demo-archive')
  await kanban.reload()
  await checkKanban()
  await table.goto(base + '/entities/demo-active:ticket:APP-001')
  await back(table).click()
  await rows.first().waitFor()
  assert.equal(table.url(), base + '/tickets?project=demo-active')
  assert.equal(await table.inputValue('#filter-status'), 'open')
  assert.deepEqual(await offset(tablePane), [0, 0])

  await table.goto(base + '/tickets?priority=high')
  await rows.first().waitFor()
  await table.getByRole('navigation').getByRole('link', { name: /^Tickets/ }).click()
  await table.waitForURL(base + '/tickets')
  const newRow = rows.nth(20).getByRole('link').first()
  await newRow.scrollIntoViewIfNeeded()
  const newOffset = await offset(tablePane)
  assert.ok(newOffset[1] > 0)
  await newRow.click()
  await back(table).click()
  await newRow.waitFor()
  await checkFilters(table, base + '/tickets', { priority: '' })
  assert.deepEqual(await offset(tablePane), newOffset)
  assert.ok(await focused(newRow))
  console.log('The sidebar created a new return point in the same table.')

  const filtered = base + '/tickets?project=demo-active&assignee=alex'
  const live = table.waitForResponse(r => r.url().endsWith('/api/v1/events') && r.ok())
  await table.goto(filtered)
  await live
  await table.getByRole('link', { name: 'Reassign' }).click()
  await table.locator('dd').getByText('alex', { exact: true }).waitFor()
  console.log('Reassign')
  await table.locator('dd').getByText('robin', { exact: true }).waitFor()
  await back(table).click()
  await table.getByText('No tickets match the current filters.').waitFor()
  await checkFilters(table, filtered, { assignee: 'alex' })
  await checkKanban()
  assert.deepEqual(errors, [])
  console.log('Project switch, direct link and empty results after SSE passed.')

  const blockedToggle = board.locator('[data-status-column="blocked"] button')
  await blockedToggle.click()
  await ready.evaluate(el => { el.scrollTop = 1768 })
  before = await positions()
  assert.equal(before[2][1], 1768)
  await kanban.goForward()
  await back(kanban).waitFor()
  await kanban.goBack()
  await checkKanban()
  assert.equal(await blockedToggle.getAttribute('aria-expanded'), 'false')
  console.log('Forward and Back restored the latest board changes.')

  const readyToggle = board.locator('[data-status-column="ready"] button')
  await readyToggle.click()
  await card.click()
  await back(kanban).click()
  await readyToggle.click()
  assert.equal((await offset(ready))[1], 1768)
  console.log('The hidden column kept its position after expansion.')

  await card.evaluate(el => el.scrollIntoView({ block: 'center', inline: 'center' }))
  before = await positions()
  await card.click()
  await kanban.getByRole('link', { name: 'Jump' }).click()
  await kanban.waitForURL(url => url.hash === '#details')
  await back(kanban).click()
  await checkKanban()
  assert.deepEqual(errors, [])
  console.log('Back to Tickets returned to the board after a same-ticket anchor.')
} finally {
  await browser.close()
}
