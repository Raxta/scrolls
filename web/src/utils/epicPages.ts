import type { EpicContext, EpicContextParams, EpicSection, TicketStatus } from '../api/types'
import { TICKET_STATUSES } from './entity'

const sections: EpicSection[] = ['tickets', 'dependencies', 'docs', 'adrs', 'artifacts']
type FetchPage = (params: EpicContextParams) => Promise<EpicContext>
type TicketGroup = EpicContext['tickets'] & { status: TicketStatus }
export type EpicView = EpicContext & { groups: TicketGroup[] }
export type EpicList = Exclude<EpicSection, 'tickets'> | { status: TicketStatus }

export async function loadEpicView(
  fetchPage: FetchPage,
  previous: EpicView | null,
  more?: EpicList,
): Promise<EpicView> {
  if (previous && typeof more === 'object') {
    const group = previous.groups.find((item) => item.status === more.status)
    if (!group?.next_cursor) return previous
    const next = await appendTickets(fetchPage, group)
    return { ...previous, groups: previous.groups.map((item) => item === group ? next : item) }
  }

  const data = await loadEpicPages(fetchPage, previous, typeof more === 'string' ? more : undefined)
  if (previous && more) return { ...data, groups: previous.groups }

  const statuses = TICKET_STATUSES.filter((status) => data.epic.by_status[status] > 0)
  const groups = await Promise.all(statuses.map(async (status) => {
    const total = data.epic.by_status[status]
    const items = data.tickets.items.filter((item) => item.status === status)
    // Reuse the first page when it contains the entire group or only this status.
    let group: TicketGroup
    if (items.length === total) group = { status, total, items }
    else if (items.length === data.tickets.items.length) group = { ...data.tickets, status, total }
    else group = { status, ...(await fetchPage({ ticket_status: status })).tickets }

    const visible = previous?.groups.find((item) => item.status === status)?.items.length ?? 0
    while (group.next_cursor && group.items.length < visible) {
      group = await appendTickets(fetchPage, group)
    }
    return group
  }))
  return { ...data, groups }
}

async function appendTickets(fetchPage: FetchPage, group: TicketGroup): Promise<TicketGroup> {
  const { tickets } = await fetchPage({ ticket_status: group.status, tickets_cursor: group.next_cursor })
  return { ...tickets, status: group.status, items: [...group.items, ...tickets.items] }
}

export async function loadEpicPages(
  fetchPage: FetchPage,
  previous: EpicContext | null,
  more?: EpicSection,
): Promise<EpicContext> {
  if (!previous) return fetchPage({})

  // On a live update, start with fresh cursors and restore the visible depth of each list.
  let result = more ? previous : await fetchPage({})
  while (true) {
    const pending = more
      ? [more]
      : sections.filter((key) => result[key].items.length < previous[key].items.length)
    const params: EpicContextParams = {}
    for (const key of pending) {
      const cursor = result[key].next_cursor
      if (cursor) params[`${key}_cursor`] = cursor
    }
    if (!Object.keys(params).length) return result

    const next = await fetchPage(params)
    // The API returns page one for every omitted cursor. Keep those lists intact.
    for (const key of pending) {
      if (!params[`${key}_cursor`]) continue
      result = {
        ...result,
        [key]: { ...next[key], items: [...result[key].items, ...next[key].items] },
      }
    }
    if (more) return result
  }
}
