import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'

const [, , base, uid, uri, expected, title] = process.argv
const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
try {
  const page = await browser.newPage({ locale: 'en-US' })
  page.setDefaultTimeout(8000)
  for (const address of [uid, uri]) {
    await page.goto(base + '/entities/' + encodeURIComponent(address))
    await page.waitForURL(url => decodeURIComponent(url.pathname) === '/entities/' + expected)
    await page.getByRole('heading', { name: title, exact: true }).waitFor()
    assert.ok((await page.title()).includes(title))
    console.log('Bookmark', address, 'opens', expected, title)
  }
} finally {
  await browser.close()
}
