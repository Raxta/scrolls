import assert from 'node:assert/strict'
import path from 'node:path'
import { chromium } from 'playwright-core'

const [, , base, id] = process.argv
const channel = process.env.SCROLLS_BROWSER
const browser = await chromium.launch(path.isAbsolute(channel) ? { executablePath: channel } : { channel })
try {
  const page = await browser.newPage({ locale: 'en-US' })
  page.setDefaultTimeout(8000)
  const failures = []
  const visits = []
  page.on('pageerror', error => failures.push(error.message))
  page.on('response', response => {
    if (response.status() >= 400) failures.push([response.status(), response.url()])
  })
  page.on('framenavigated', frame => {
    if (frame === page.mainFrame()) visits.push(decodeURIComponent(new URL(frame.url()).pathname))
  })
  const link = text => page.locator('a[data-source]').filter({ hasText: text })
  const ticket = '/entities/demo-active:ticket:APP-059'
  const image = '/entities/demo-active:artifact:' + id
  const adr = '/entities/demo-archive:adr:ADR-001'
  const project = page.locator('#project-switcher')
  const heading = name => page.getByRole('heading', { name, exact: true }).waitFor()
  const checkRoute = expected => assert.equal(decodeURIComponent(new URL(page.url()).pathname), expected)

  await page.goto(base + '/epics/EPIC-001?project=demo-active')
  await page.getByText('15 of 17', { exact: true }).first().waitFor()
  const evidence = page.getByRole('heading', { name: 'Evidence & Artifacts' })
  assert.ok(await evidence.evaluate(el => el.getBoundingClientRect().bottom <= innerHeight))
  await page.getByRole('link', { name: /APP-059.*Check export dialog/ }).waitFor()
  await page.getByRole('button', { name: /Load more tickets in Done/ }).click()
  await page.getByRole('link', { name: /APP-057.*Check 57/ }).waitFor()
  await page.getByRole('link', { name: /APP-059.*Check export dialog/ }).click()
  await heading('Check export dialog')
  checkRoute(ticket)
  console.log('E01: Demo A1, 15/17. Opened APP-059.')

  for (const label of ['docs/validation/ext-018/export-dialog.png', '[artifact:' + id + ']']) {
    await link(label).click()
    const img = page.getByRole('dialog').locator('img')
    await img.evaluate(node => node.decode())
    assert.equal(new URL(await img.evaluate(node => node.src)).pathname, '/api/v1/artifacts/' + id + '/content')
    checkRoute(image)
    await page.goBack()
    const source = page.locator('.source-focus')
    await source.waitFor()
    assert.equal(await source.textContent(), label)
    checkRoute(ticket)
  }
  console.log('L01: Both Worklog links opened the same PNG in Lightbox. Back restored each link.')

  await link('Archive decision').click()
  await heading('Archive storage')
  checkRoute(adr)
  assert.equal(await project.inputValue(), 'demo-archive')
  await page.goBack()
  await link('Archive decision').waitFor()
  checkRoute(ticket)
  assert.equal(await project.inputValue(), 'demo-active')
  await link('Screens').click()
  await heading('screens')
  checkRoute('/projects/demo-active/views/screens')
  await page.locator('main img').first().evaluate(node => node.decode())
  await page.goBack()
  await heading('Check export dialog')
  checkRoute(ticket)
  assert.deepEqual(visits.filter((url, i) => url !== visits[i - 1]), [
    '/epics/EPIC-001', ticket, image, ticket, image, ticket, adr, ticket,
    '/projects/demo-active/views/screens', ticket,
  ])
  console.log('U01: Cross-project ADR, gallery and Back passed. No intermediate pages or HTTP errors.')

  await page.goto(base + '/tickets')
  const rows = page.locator('main tbody tr')
  await rows.first().waitFor()
  assert.equal(await rows.count(), 2)
  await page.selectOption('#filter-status', 'all')
  await rows.nth(58).waitFor()
  await rows.last().scrollIntoViewIfNeeded()
  assert.ok(await page.locator('main thead').evaluate(el => el.getBoundingClientRect().top >= 0))
  assert.ok(await page.locator('main').evaluate(el => !el.scrollTop && document.documentElement.scrollHeight === innerHeight))
  await page.getByRole('button', { name: 'Reset filters' }).click()
  await page.getByRole('tab', { name: 'Kanban' }).click()
  const board = page.locator('[aria-label="Read-only Kanban board"]')
  await board.waitFor()
  assert.equal(await board.locator('[data-status-column]').count(), 7)
  assert.ok(await board.evaluate(el => el.scrollWidth === el.clientWidth))
  assert.equal(await page.inputValue('#filter-closed'), '14')
  await page.selectOption('#filter-closed', 'all')
  const done = board.locator('[data-status-column="done"]')
  await done.locator('article').nth(56).waitFor()
  const toggle = done.getByRole('button')
  await toggle.click()
  assert.equal(await toggle.getAttribute('aria-expanded'), 'false')
  assert.equal(await done.locator('article').first().isVisible(), false)
  await toggle.press('Enter')
  await done.locator('article').last().scrollIntoViewIfNeeded()
  assert.ok(await toggle.evaluate(el => el.getBoundingClientRect().top >= 0))
  await page.goto(base + '/adrs?project=demo-archive')
  await page.locator('main article').first().click({ position: { x: 6, y: 6 } })
  await heading('Archive storage')
  checkRoute(adr)
  await page.setViewportSize({ width: 320, height: 640 })
  await page.goto(base + '/epics/EPIC-001?project=demo-active')
  await evidence.scrollIntoViewIfNeeded()
  assert.ok(await page.locator('main').evaluate(el => el.scrollTop > 0))
  await page.getByRole('button', { name: 'Open navigation' }).click()
  await page.getByRole('link', { name: 'Dashboard', exact: true }).click()
  await heading('Live Agent Activity')
  assert.equal(await page.locator('main').evaluate(el => el.scrollTop), 0)
  assert.deepEqual(failures, [])
  console.log('Observer: epic tiles, ticket filters, scrolling, Kanban toggles and ADR row passed.')
} finally {
  await browser.close()
}
