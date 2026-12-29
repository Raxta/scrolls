import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'

const [, , base] = process.argv
const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
try {
  const failures = []
  const pages = []
  for (const [locale, title, needed, stale, replaced, passed, outcomes] of [
    ['en-US', 'Commits and tests', 'Verification needed', 'No report covers', 'Replaced',
      'Passed for the stated scope', ['Skipped', 'Partial run', 'Failed', 'With local changes']],
    ['ru-RU', 'Коммиты и проверки', 'Требуется проверка', 'Нет отчёта', 'Заменён',
      'Успешно в указанном объёме', ['Пропущено', 'Частичный прогон', 'Ошибка', 'С локальными правками']],
  ]) {
    const page = await browser.newPage({ locale, viewport: { width: locale === 'ru-RU' ? 375 : 1440, height: 900 } })
    page.setDefaultTimeout(10000)
    page.on('pageerror', error => failures.push(error.message))
    page.on('request', request => {
      if (request.method() !== 'GET') failures.push(request.method() + ' ' + request.url())
    })
    await page.goto(base + '/entities/demo:ticket:APP-001')
    const panel = page.getByRole('region', { name: title })
    await panel.getByText(needed).waitFor()
    assert.ok((await panel.innerText()).includes(stale))
    assert.equal(await panel.locator('ul li').count(), 3)
    assert.equal(await panel.locator('ul li').filter({ hasText: replaced }).count(), 2)
    await panel.locator('summary').click()
    const history = panel.locator('ol')
    assert.equal(await history.getByRole('listitem').count(), 10)
    for (const outcome of outcomes) assert.ok((await history.innerText()).includes(outcome), outcome)
    assert.ok((await history.innerText()).includes('<script>x</script>'))
    assert.equal(await history.locator('script').count(), 0)
    assert.equal(await history.locator('a[href*="artifact"]').count(), 1)
    assert.ok(await panel.evaluate(el => el.scrollWidth <= el.clientWidth))
    pages.push({ panel, needed, passed })
  }
  console.log('Ready for SSE')
  for (const { panel, needed, passed } of pages) {
    await panel.getByText(needed).waitFor({ state: 'hidden' })
    await panel.getByText(passed, { exact: true }).first().waitFor()
    assert.equal(await panel.locator('ol li').count(), 11)
  }
  assert.deepEqual(failures, [])
  console.log('Verified history after reindex and live update in English and Russian')
} finally {
  await browser.close()
}
