import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'

const [, , base, project, uid, revision] = process.argv
const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
try {
  const page = await browser.newPage({ locale: 'en-US' })
  page.setDefaultTimeout(8000)
  await page.goto(base + '/audit?tab=links&project=' + project)
  const hint = page.getByText('Missing source_path', { exact: false })
  await hint.waitFor()
  const text = await hint.innerText()
  for (const part of [uid, revision, 'import_batch.bindings', 'expected_revision']) {
    assert.ok(text.includes(part), text)
  }
  await page.goto(base + '/entities/' + uid)
  const problem = page.locator('.md-issue.error').first()
  await problem.waitFor()
  assert.equal(await problem.getAttribute('title'), text)
  console.log('The diagnostics page and Worklog show the same source path hint for', uid)
} finally {
  await browser.close()
}
