import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'

const [, , base] = process.argv
const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
try {
  const open = async route => {
    const page = await browser.newPage({ locale: 'en-US' })
    page.setDefaultTimeout(8000)
    const live = page.waitForResponse(response => response.url().endsWith('/api/v1/events') && response.ok())
    await page.goto(base + route)
    await live
    return page
  }
  const table = await open('/tickets?project=demo')
  const board = await open('/tickets?project=demo&view=kanban')
  const detail = await open('/entities/demo:ticket:APP-001')
  const row = table.locator('tbody tr').filter({ hasText: 'APP-001' })
  const card = board.locator('article').filter({ hasText: 'APP-001' })
  const filter = board.locator('#filter-assignee')
  const verify = async (value, label = value) => {
    await row.getByText(label, { exact: true }).waitFor()
    await detail.locator('dd').getByText(label, { exact: true }).waitFor()
    await filter.selectOption(value)
    await board.waitForURL(url => url.searchParams.get('assignee') === value)
    await card.getByText(label, { exact: true }).waitFor()
    assert.equal(await filter.inputValue(), value)
    console.log('Table, detail, filter and board agree:', label)
  }
  console.log('Chromium', browser.version())
  await verify('sam')
  console.log('Replace')
  await card.waitFor({ state: 'detached' })
  await verify('robin')
  console.log('Clear')
  await card.waitFor({ state: 'detached' })
  await verify('__unassigned__', 'Unassigned')
} finally {
  await browser.close()
}
