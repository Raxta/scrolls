import path from 'node:path'
import { chromium } from 'playwright-core'

const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
try {
  const page = await browser.newPage({ locale: 'en-US' })
  page.setDefaultTimeout(8000)
  await page.goto(process.argv[2] + '/tickets?project=before&view=kanban')
  const card = page.locator('article').filter({ hasText: 'EX-001' })
  await card.getByText('Check restore', { exact: true }).waitFor()
  await card.getByText('sam', { exact: true }).waitFor()
} finally {
  await browser.close()
}
