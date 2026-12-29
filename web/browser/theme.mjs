import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'
import { contrast } from './contrast.mjs'

const [, , base] = process.argv
const channel = process.env.SCROLLS_BROWSER

const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
try {
  const page = await browser.newPage({ viewport: { width: 1440, height: 900 }, colorScheme: 'light', locale: 'en-US' })
  page.setDefaultTimeout(8000)
  const errors = []
  page.on('pageerror', error => errors.push(error.message))
  const tickets = base + '/tickets?project=demo&view=table&status=all'
  const pane = page.locator('table').locator('..')
  const palette = () => page.evaluate(() => {
    const { backgroundColor, color, colorScheme } = getComputedStyle(document.body)
    return { backgroundColor, color, colorScheme }
  })
  const system = async colorScheme => {
    await page.emulateMedia({ colorScheme })
    await page.waitForFunction(scheme => getComputedStyle(document.body).colorScheme === scheme, colorScheme)
  }

  // Delay the app so the initial palette cannot be fixed by Vue before the assertion.
  async function open(expected) {
    let resume
    const gate = new Promise(resolve => { resume = resolve })
    await page.route('**/assets/*.js', async route => {
      await gate
      await route.continue()
    }, { times: 1 })
    let first
    try {
      await page.goto(tickets, { waitUntil: 'commit' })
      await page.waitForFunction(() => document.body && getComputedStyle(document.body).backgroundColor !== 'rgba(0, 0, 0, 0)')
      assert.equal(await page.locator('#app').innerHTML(), '')
      first = await palette()
      assert.equal(first.colorScheme, expected)
    } finally {
      resume()
    }
    await pane.waitFor()
    assert.deepEqual(await palette(), first)
    return first
  }

  console.log('Chrome', browser.version())
  const light = await open('light')
  const link = page.locator('tbody tr').nth(15).getByRole('link').first()
  await link.focus()
  const scrollTop = () => pane.evaluate(el => el.scrollTop)
  const offset = await scrollTop()
  assert.ok(offset > 0)
  await system('dark')
  const dark = await palette()
  assert.notEqual(dark.backgroundColor, light.backgroundColor)
  assert.notEqual(dark.color, light.color)
  assert.equal(await scrollTop(), offset)
  assert.equal(page.url(), tickets)
  assert.ok(await link.evaluate(el => document.activeElement === el && getComputedStyle(el).outlineStyle === 'solid'))
  assert.deepEqual(await open('dark'), dark)
  console.log('System colors match before and after mount. A live switch preserved the URL, focus and scroll position.')

  for (const saved of [light, dark]) {
    await page.evaluate(theme => localStorage.setItem('scrolls.preferences', JSON.stringify({ version: 1, theme })), saved.colorScheme)
    assert.deepEqual(await open(saved.colorScheme), saved)
    for (const colorScheme of ['light', 'dark']) {
      await page.emulateMedia({ colorScheme })
      await page.evaluate(() => new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve))))
      assert.deepEqual(await palette(), saved)
    }
    await page.emulateMedia({ colorScheme: 'light' })
  }
  await page.evaluate(() => localStorage.setItem('scrolls.preferences', '{"version":2,"theme":"dark"}'))
  assert.deepEqual(await open('light'), light)
  await page.evaluate(() => localStorage.removeItem('scrolls.preferences'))
  console.log('Stored light and dark take priority. An unsupported record falls back to the system.')

  const shots = process.env.SCROLLS_SCREENSHOTS
  async function pair(name, target) {
    await target.waitFor()
    for (const scheme of ['light', 'dark']) {
      await system(scheme)
      await page.evaluate(() => Promise.allSettled(document.getAnimations().filter(a => a instanceof CSSTransition).map(a => a.finished)))
      const { text, selection, weakest, focus } = await page.evaluate(contrast)
      console.log(name, scheme, 'text', text.toFixed(2), 'selection', selection.toFixed(2))
      if (text < 4.5 || selection < 4.5) errors.push({ name, scheme, text, selection, weakest })
      if (name === 'table' || name === 'search') {
        console.log(name, scheme, 'focus', focus.toFixed(2))
        if (focus < 3) errors.push({ name, scheme, focus })
      }
      if (shots) await page.screenshot({ path: path.join(shots, name + '-' + scheme + '.png'), animations: 'disabled' })
    }
  }
  await page.locator('#filter-status').focus()
  await pair('table', pane)
  await page.getByRole('tab', { name: 'Kanban' }).click()
  await pair('kanban', page.locator('article').first())
  await page.locator('article a').first().click()
  await pair('ticket', page.locator('.hljs-keyword').first())
  await page.keyboard.press('Control+k')
  await page.getByRole('dialog').getByRole('textbox').fill('release')
  await pair('search', page.locator('[role="option"] mark').first())
  await page.goto(base + '/')
  await pair('dashboard', page.getByRole('progressbar'))
  await page.goto(base + '/epics/EPIC-001?project=demo')
  await pair('epic', page.getByRole('progressbar'))
  await page.goto(base + '/adrs?project=demo')
  await pair('adr', page.getByText('Release schedule').first())
  await page.goto(base + '/docs?project=demo&doc=docs/guide')
  await pair('markdown', page.locator('.hljs-keyword').first())
  await page.getByRole('link', { name: 'Version history' }).click()
  await pair('diff', page.getByRole('table', { name: 'Markdown diff' }))
  await page.goto(base + '/audit')
  await pair('audit', page.locator('tbody tr').first())
  await page.route('**/api/v1/health', async route => {
    const response = await route.fetch()
    const json = await response.json()
    json.status = 'degraded'
    json.validation_errors = [{ file_path: 'docs/sample.md', error_code: 'INVALID', message: 'Missing title' }]
    await route.fulfill({ response, json })
  })
  await page.goto(base + '/entities/demo:ticket:APP-999')
  await page.getByRole('alert').waitFor()
  await pair('error', page.getByText('Failed to load entity'))
  assert.deepEqual(errors, [])
  console.log('Both palettes rendered across the board, ticket, search, dashboard, epic, ADR, Markdown, diff, audit and error screens.')
} finally {
  await browser.close()
}
