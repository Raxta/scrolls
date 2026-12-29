import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'

const [, , base, uid] = process.argv
const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
try {
  const page = await browser.newPage({ locale: 'en-US', viewport: { width: 1440, height: 900 } })
  page.setDefaultTimeout(8000)
  await page.goto(base + '/entities/' + uid + '?history=1')
  const diff = page.getByRole('table', { name: 'Markdown diff' })
  await diff.waitFor()
  const row = text => diff.getByRole('row').filter({ hasText: text }).locator('td')
  assert.deepEqual(await row('StaleCheck').allTextContents(), ['6', '', '−', 'StaleCheck duplicates PASS 002.'])
  assert.deepEqual(await row('MergedCheck').allTextContents(), ['', '5', '+', 'MergedCheck OK'])
  if (process.env.SCROLLS_REPORT_EVIDENCE) {
    await page.screenshot({ path: path.join(process.env.SCROLLS_REPORT_EVIDENCE, 'diff.png'), animations: 'disabled' })
  }
  await page.getByRole('button', { name: /^Version 1/ }).click()
  await page.locator('.markdown-body').getByText(/StaleCheck/).waitFor()
  await page.getByRole('link', { name: 'Current document' }).click()
  await page.locator('.markdown-body').getByText(/MergedCheck/).waitFor()
  assert.doesNotMatch(await page.locator('.markdown-body').innerText(), /StaleCheck/)
  console.log('Chrome', browser.version(), uid, 'diff, previous version and current document passed.')
} finally {
  await browser.close()
}
