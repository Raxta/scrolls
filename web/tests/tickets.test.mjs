import assert from 'node:assert/strict'
import { after, test } from 'node:test'
import { createServer } from 'vite'

const vite = await createServer({
  server: { middlewareMode: true, watch: null, hmr: false, ws: false },
  optimizeDeps: { noDiscovery: true },
})
after(() => vite.close())

const { matchesTicketStatus, TICKET_STATUSES } = await vite.ssrLoadModule('/src/utils/entity.ts')
const cutoff = Date.parse('2026-12-12T12:00:00Z')

test('open tickets exclude done and canceled, explicit statuses still work', () => {
  for (const status of TICKET_STATUSES) {
    const ticket = { status, updated_at: '2025-01-01' }
    const open = !['done', 'canceled'].includes(status)
    assert.equal(matchesTicketStatus(ticket, 'open', null), open)
    assert.equal(matchesTicketStatus(ticket, 'all', cutoff), open)
    assert.equal(matchesTicketStatus(ticket, status, null), true)
    assert.equal(matchesTicketStatus(ticket, 'done', null), status === 'done')
  }
})

test('closure cutoff is inclusive and uses the transition even after later edits', () => {
  for (const status of ['done', 'canceled']) {
    const ticket = { status, updated_at: '2026-12-24', closed_at: '2026-12-12T11:59:59Z' }
    assert.equal(matchesTicketStatus(ticket, 'all', cutoff), false)
    assert.equal(matchesTicketStatus(ticket, status, null), true)
    assert.equal(matchesTicketStatus({ ...ticket, closed_at: '2026-12-12T13:00:00+01:00' }, status, cutoff), true)
    assert.equal(matchesTicketStatus({ status, updated_at: '2026-12-13' }, 'all', cutoff), true)
    assert.equal(matchesTicketStatus({ status, updated_at: '' }, 'all', cutoff), true)
  }
})
