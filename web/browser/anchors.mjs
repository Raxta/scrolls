import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'

const [, , base, artifact] = process.argv
const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
try {
  const page = await browser.newPage({ locale: 'en-US', viewport: { width: 960, height: 480 } })
  page.setDefaultTimeout(8000)
  const failures = []
  page.on('pageerror', error => failures.push(error.message))
  const link = text => page.getByRole('link', { name: text, exact: true })
  async function follow(text, hash, target) {
    await link(text).click()
    await page.waitForURL(url => decodeURIComponent(url.hash) === '#' + hash)
    await target.waitFor({ state: 'attached' })
    await page.waitForFunction(el => {
      const box = el.getBoundingClientRect()
      return box.top >= 0 && box.bottom <= innerHeight
    }, await target.elementHandle())
    console.log(text, decodeURIComponent(new URL(page.url()).pathname), hash)
  }

  await page.goto(base + '/entities/demo:doc:docs/check-l03')
  for (const label of ['A01', 'A02']) {
    const id = 'test-' + label.toLowerCase()
    const target = page.locator(`[data-md-anchor="${id}"]`)
    await follow(label, id, target)
    assert.equal(await target.evaluate(el => document.activeElement === el), true)
  }
  assert.equal(await page.locator('.md-issue.error').count(), 1)
  assert.equal(await page.locator('.markdown-body script, .markdown-body [onclick], [data-md-anchor="test-a03"], [data-md-anchor="unsafe"]').count(), 0)
  assert.equal(await page.evaluate(() => window.unsafe), undefined)
  console.log('L03: one missing target, inert code and HTML')

  await page.goto(base + '/entities/demo:doc:docs/collisions')
  for (const [label, id] of [['Heading first', 'раздел'], ['Anchor first', 'other']]) {
    const targets = page.locator(`.markdown-body :is([id="${id}"], [data-md-anchor="${id}"])`)
    await follow(label, id, targets.first())
    assert.equal(await targets.count(), 2)
    assert.equal(await targets.first().evaluate(el => el.tagName), id === 'раздел' ? 'H2' : 'SPAN')
    assert.ok(await targets.last().evaluate(el => el.getBoundingClientRect().top > innerHeight))
  }

  for (const uid of ['doc:docs/check-l04', 'adr:ADR-001', 'epic:EPIC-001', 'ticket:TST-001']) {
    await page.goto(base + '/entities/demo:' + uid)
    for (const [label, slug] of [['Повтор', 'проверка-1'], ['Кодировка', 'проверка'], ['Код', 'раздел-getentity']]) {
      await follow(label, slug, page.locator(`.markdown-body [id="${slug}"]`))
    }
  }
  for (const label of ['Chat', 'General']) {
    await link(label).click()
    await page.waitForURL(url => decodeURIComponent(url.pathname) === '/entities/' + artifact && url.hash === '#' + label.toLowerCase())
    const preview = page.locator('pre.hljs code')
    await preview.waitFor()
    assert.match(await preview.textContent(), /<script>window.unsafe = true<\/script>/)
    assert.equal(await preview.locator('script').count(), 0)
    assert.equal(await page.evaluate(() => window.unsafe), undefined)
    console.log('L06: safe text preview', artifact, new URL(page.url()).hash)
    await page.goBack()
    await link(label).waitFor()
  }
  assert.deepEqual(failures, [])
} finally {
  await browser.close()
}
