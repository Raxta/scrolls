import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'

const [, , base] = process.argv
const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
try {
  const page = await browser.newPage({ locale: 'ru-RU' })
  page.setDefaultTimeout(8000)
  const failures = []
  page.on('pageerror', error => failures.push(error.message))
  const requests = []
  page.on('request', request => {
    const url = new URL(request.url())
    if (url.pathname.endsWith('/context')) requests.push(url.searchParams.get('ticket_status'))
  })
  const heading = name => page.getByRole('heading', { name, exact: true })
  async function open(id, total) {
    requests.length = 0
    await page.goto(base + '/epics/EPIC-00' + id + '?project=demo-active')
    await heading('Тикеты (' + total + ')').waitFor()
  }
  async function check(name, first, count) {
    const group = heading(name).locator('..')
    const links = group.getByRole('link')
    await links.nth(count - 1).waitFor()
    const ids = await links.locator('span').allTextContents()
    assert.deepEqual(ids, Array.from({ length: count }, (_, i) => 'APP-' + String(first + i).padStart(3, '0')))
    return group.getByRole('button')
  }

  await open(1, 25)
  await check('В очереди (2)', 23, 2)
  await check('Заблокировано (1)', 25, 1)
  assert.equal(await page.getByRole('button', { name: /Загрузить ещё тикеты/ }).count(), 1)
  const done = await check('Выполнено (22)', 1, 10)
  await done.click()
  await check('Выполнено (22)', 1, 20)
  await done.click()
  await check('Выполнено (22)', 1, 22)
  assert.equal(await done.count(), 0)
  await heading('Тикеты (25)').waitFor()

  await open(2, 23)
  const backlog = await check('В очереди (11)', 26, 10)
  const second = await check('Выполнено (12)', 37, 10)
  requests.length = 0
  await second.click()
  await check('Выполнено (12)', 37, 12)
  await check('В очереди (11)', 26, 10)
  assert.deepEqual(requests, ['done'])
  await backlog.click()
  await check('В очереди (11)', 26, 11)
  await check('Выполнено (12)', 37, 12)
  assert.deepEqual(requests, ['done', 'backlog'])
  await heading('Тикеты (23)').waitFor()

  await open(3, 10)
  await check('Выполнено (9)', 49, 9)
  await check('Заблокировано (1)', 58, 1)
  assert.equal(await page.getByRole('button', { name: /Загрузить ещё тикеты/ }).count(), 0)
  assert.deepEqual(requests, [null])
  assert.deepEqual(failures, [])
  console.log('Epic tickets: late groups, independent pagination, order and totals passed for 25, 23 and 10 tickets.')
} finally {
  await browser.close()
}
