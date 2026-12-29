import { nextTick, onMounted, ref, shallowRef, watch } from 'vue'
import { onBeforeRouteLeave, useRoute, useRouter } from 'vue-router'
import type { TicketStatus } from '../api/types'
import { useProjectPreferences, type ViewMode } from './usePreferences'
import { useProjects } from './useProjects'

interface TicketPosition {
  path: string
  project: string
  view: ViewMode
  focus: string
  mainTop: number
  top: number
  left: number
  collapsed: TicketStatus[]
  columns: Record<string, number>
}

interface TicketOrigin {
  uid: string
  position: number
  path: string
  latest?: TicketPosition
}

export function useTicketOrigin() {
  const route = useRoute()
  const origin = shallowRef<TicketOrigin>()
  watch(() => route.fullPath, (_, previous) => {
    // A heading link creates another history entry for the same ticket.
    if (origin.value && origin.value.uid === route.params.uid && history.state.back === previous) {
      history.replaceState({ ...history.state, fromTickets: origin.value }, '')
    }
    const source = history.state?.fromTickets
    origin.value = source && source.uid === route.params.uid && source.position < history.state.position
      ? source : undefined
  }, { immediate: true })

  onBeforeRouteLeave(to => {
    const source = origin.value
    if (source?.latest && to.name === 'tickets' && history.state.position === source.position) {
      history.replaceState({ ...history.state, ticketPosition: source.latest }, '')
    }
  })
  return origin
}

export function savedTicketPosition(path: string, project: string) {
  const position: TicketPosition | undefined = history.state?.ticketPosition
  return position?.path === path && position.project === project ? position : undefined
}

// Only an explicit settings change should switch an open board. A column edit can
// also refresh the stored view from another tab.
const boardChange = shallowRef<{ project: string, view: ViewMode | null }>()

export function changeBoardDefault(project: string, view: ViewMode | null) {
  const preferences = useProjectPreferences(project)
  if (view === null) preferences.reset()
  else preferences.update({ view })
  boardChange.value = { project, view }
}

export function onBoardDefaultChange(apply: (view: ViewMode | null) => void) {
  const { selectedProjectId } = useProjects()
  watch(boardChange, change => {
    if (change?.project === selectedProjectId.value) apply(change.view)
  })
}

export function useTicketBoard(view: ViewMode) {
  const route = useRoute()
  const { selectedProjectId } = useProjects()
  const board = ref<HTMLElement>()
  // The sidebar can push another history entry without remounting the table.
  const entry = ref<number>(history.state.position)
  watch(useRouter().currentRoute, () => { entry.value = history.state.position })
  const preferences = useProjectPreferences(selectedProjectId.value)
  const saved = savedTicketPosition(route.fullPath, selectedProjectId.value)
  const collapsed = ref(new Set(saved?.collapsed ?? preferences.settings.value.collapsed))
  const columns = { ...saved?.columns }

  onBoardDefaultChange(view => {
    if (view === null) collapsed.value.clear()
  })

  async function toggleColumn(status: TicketStatus) {
    const column = board.value?.querySelector<HTMLElement>(`[data-ticket-column="${status}"]`)
    if (!column) return
    // A display:none column reports zero and ignores scrollTop assignments.
    const expanding = collapsed.value.has(status)
    if (expanding) {
      collapsed.value.delete(status)
    } else {
      columns[status] = column.scrollTop
      collapsed.value.add(status)
    }
    const statuses = [...collapsed.value]
    preferences.update({ collapsed: statuses })
    // A reload after returning from a ticket must see subsequent changes too.
    const position = savedTicketPosition(route.fullPath, selectedProjectId.value)
    if (position) {
      history.replaceState({ ...history.state, ticketPosition: { ...position, collapsed: statuses } }, '')
    }
    if (expanding) {
      await nextTick()
      column.scrollTop = columns[status] ?? 0
    }
  }

  function ticketRoute(uid: string) {
    const fromTickets = { uid, position: entry.value, path: route.fullPath }
    return { name: 'entity-detail', params: { uid }, state: { fromTickets } }
  }

  onBeforeRouteLeave((to, from) => {
    const root = board.value
    if (!root || to.name !== 'entity-detail') return
    for (const column of root.querySelectorAll<HTMLElement>('[data-ticket-column]')) {
      const status = column.dataset.ticketColumn as TicketStatus
      if (!collapsed.value.has(status)) columns[status] = column.scrollTop
    }
    const ticketPosition: TicketPosition = {
      path: from.fullPath,
      project: selectedProjectId.value,
      view,
      focus: document.activeElement?.getAttribute('data-ticket-focus') ?? String(to.params.uid),
      mainTop: root.closest('main')?.scrollTop ?? 0,
      top: root.scrollTop,
      left: root.scrollLeft,
      collapsed: [...collapsed.value],
      columns,
    }
    const state = history.state
    if (state.position === entry.value) {
      history.replaceState({ ...state, ticketPosition }, '')
    } else if (state.fromTickets?.position === entry.value) {
      // Forward has already activated the ticket. Copy changes back when the board is active again.
      const fromTickets = { ...state.fromTickets, path: from.fullPath, latest: ticketPosition }
      history.replaceState({ ...state, fromTickets }, '')
    }
  })

  // TicketsView mounts the board after all pages of tickets have loaded.
  onMounted(() => {
    const root = board.value
    if (!root || !saved) return
    root.closest('main')?.scrollTo(0, saved.mainTop)
    root.scrollTo(saved.left, saved.top)
    for (const column of root.querySelectorAll<HTMLElement>('[data-ticket-column]')) {
      column.scrollTop = saved.columns[column.dataset.ticketColumn!] ?? 0
    }
    root.querySelector<HTMLElement>(`[data-ticket-focus="${CSS.escape(saved.focus)}"]`)
      ?.focus({ preventScroll: true })
  })

  return { board, collapsed, toggleColumn, ticketRoute }
}
