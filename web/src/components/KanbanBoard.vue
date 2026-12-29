<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import type { EntitySummary, TicketStatus } from '../api/types'
import { useTicketBoard } from '../composables/useTicketBoard'
import EpicBadge from './EpicBadge.vue'
import {
  isClosedTicket,
  priorityBadgeClass,
  TICKET_STATUSES,
  ticketStatusDotClass,
  type TicketDependencyInfo,
} from '../utils/entity'
import { t, codeLabel, formatNumber } from '../i18n'

const props = withDefaults(
  defineProps<{
    tickets: readonly EntitySummary[]
    dependencyMap: Record<string, TicketDependencyInfo>
    highlightedUids?: ReadonlySet<string>
    activeStatusFilter?: string
  }>(),
  {
    highlightedUids: () => new Set<string>(),
    activeStatusFilter: 'all',
  },
)

const { board, collapsed, toggleColumn, ticketRoute } = useTicketBoard('kanban')

const columns = computed(() => {
  const grouped = new Map<TicketStatus, EntitySummary[]>()
  for (const status of TICKET_STATUSES) {
    grouped.set(status, [])
  }
  for (const ticket of props.tickets) {
    const bucket = grouped.get(ticket.status as TicketStatus)
    if (bucket) {
      bucket.push(ticket)
    }
  }
  return TICKET_STATUSES.map((status) => ({
    status,
    label: codeLabel('status', status),
    items: grouped.get(status) ?? [],
    collapsed: collapsed.value.has(status),
    dimmed: props.activeStatusFilter === 'open'
      ? isClosedTicket(status)
      : props.activeStatusFilter !== 'all' && props.activeStatusFilter !== status,
  }))
})

function getDepInfo(uid: string): TicketDependencyInfo {
  return (
    props.dependencyMap[uid] ?? {
      dependsOn: [],
      unresolvedDeps: [],
      isBlockedByDeps: false,
    }
  )
}

function isHighlighted(uid: string): boolean {
  return props.highlightedUids.has(uid)
}

function evidenceBadgeClass(ticket: EntitySummary): string {
  if (ticket.artifact_count > 0) {
    return 'border-success-fill/30 bg-success-fill/15 text-success'
  }
  if (isClosedTicket(ticket.status)) {
    return 'border-edge bg-subtle/80 text-muted'
  }
  return 'border-warning-fill/35 bg-warning-fill/15 text-warning'
}
</script>

<template>
  <div ref="board" class="min-h-64 flex-1 overflow-x-auto" :aria-label="t('tickets.board')">
    <div class="flex h-full gap-1.5 xl:gap-2">
      <section
        v-for="col in columns"
        :key="col.status"
        :data-status-column="col.status"
        :class="[
          '@container flex flex-col rounded-xl border border-line',
          col.collapsed ? 'w-10 shrink-0' : 'min-w-48 flex-1 md:min-w-24',
          col.dimmed ? 'border-dashed bg-subtle/40 text-muted' : 'bg-panel/55',
        ]"
      >
        <!-- Column Header -->
        <h3 :class="{ 'flex-1': col.collapsed }">
          <button
            type="button"
            :aria-expanded="!col.collapsed"
            :title="t(col.collapsed ? 'common.expandItem' : 'common.collapseItem', { name: col.label })"
            :class="[
              'flex w-full items-center gap-1 rounded-t-xl px-1.5 py-2 text-xs font-semibold tracking-tight wrap-anywhere hover:bg-subtle focus-visible:outline-offset-[-2px]',
              col.collapsed
                ? 'h-full flex-col gap-3'
                : 'min-h-14 flex-wrap justify-center border-b border-line @min-[9rem]:min-h-11 @min-[9rem]:justify-start @min-[9rem]:px-2',
            ]"
            @click="toggleColumn(col.status)"
          >
            <span :class="['flex items-center justify-center', col.collapsed ? 'gap-3 [writing-mode:vertical-rl]' : 'basis-full gap-1 @min-[9rem]:me-auto @min-[9rem]:basis-auto']">
              <span :class="['size-2 shrink-0 rounded-full', ticketStatusDotClass(col.status)]" />
              {{ col.label }}
            </span>
            <span class="rounded-full bg-canvas px-1.5 font-mono text-[11px] text-secondary">
              {{ formatNumber(col.items.length) }}
            </span>
            <svg class="size-3.5 shrink-0 text-muted" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.5" aria-hidden="true">
              <path :d="col.collapsed ? 'M3 8h10M8 3v10' : 'M3 8h10'" />
            </svg>
          </button>
        </h3>

        <!-- Column Cards (strictly read-only, no drag-and-drop) -->
        <div v-show="!col.collapsed" :data-ticket-column="col.status" class="flex-1 space-y-2 overflow-y-auto p-1 wrap-anywhere @min-[10rem]:p-2">
          <div
            v-if="col.items.length === 0"
            class="rounded-lg border border-dashed border-line/90 px-3 py-6 text-center text-[11px] text-muted"
          >
            {{ t('tickets.none') }}
          </div>

          <article
            v-for="ticket in col.items"
            :key="ticket.uid"
            :class="[
              'group relative rounded-lg border bg-canvas/85 p-1.5 transition hover:border-accent-fill/50 hover:bg-panel/90 @min-[10rem]:p-2.5',
              isHighlighted(ticket.uid)
                ? 'border-accent-fill/70 ring-2 ring-accent-fill/35'
                : 'border-line/90',
            ]"
          >
            <!-- Top Row: ID + Priority -->
            <div class="flex flex-wrap items-center justify-between gap-1">
              <RouterLink
                :to="ticketRoute(ticket.uid)"
                :data-ticket-focus="ticket.uid"
                :title="ticket.title"
                :aria-label="`${ticket.local_id} ${ticket.title}`"
                class="font-mono text-[11px] font-semibold text-accent after:absolute after:inset-0 group-hover:text-accent-strong"
              >
                {{ ticket.local_id }}
              </RouterLink>
              <span
                v-if="ticket.priority"
                :class="[
                  'rounded border px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase',
                  priorityBadgeClass(ticket.priority),
                ]"
              >
                {{ codeLabel('priority', ticket.priority) }}
              </span>
            </div>

            <!-- Title -->
            <div class="mt-1.5 line-clamp-3 text-xs font-medium leading-snug text-body group-hover:text-heading @min-[12rem]:line-clamp-2">
              {{ ticket.title }}
            </div>

            <!-- Signals: depends_on blocking & requires_evidence -->
            <div
              v-if="
                ticket.epic_id ||
                getDepInfo(ticket.uid).isBlockedByDeps ||
                ticket.requires_evidence ||
                getDepInfo(ticket.uid).dependsOn.length > 0
              "
              class="mt-2 flex flex-wrap items-center gap-1.5 @max-[8rem]:[&_svg]:hidden"
            >
              <EpicBadge v-if="ticket.epic_id" class="relative max-w-full" :epic-id="ticket.epic_id" :project-id="ticket.project_id" />
              <span
                v-if="getDepInfo(ticket.uid).isBlockedByDeps"
                class="inline-flex items-center gap-1 rounded border border-danger-fill/40 bg-danger-fill/15 px-1.5 py-0.5 font-mono text-[10px] font-medium text-danger"
                :title="t('tickets.blockedBy', { ids: getDepInfo(ticket.uid).unresolvedDeps.join(', ') })"
              >
                <svg class="h-3 w-3 shrink-0" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
                  <path
                    fill-rule="evenodd"
                    d="M10 1a4.5 4.5 0 00-4.5 4.5V9H5a2 2 0 00-2 2v6a2 2 0 002 2h10a2 2 0 002-2v-6a2 2 0 00-2-2h-.5V5.5A4.5 4.5 0 0010 1zm3 8V5.5a3 3 0 10-6 0V9h6z"
                    clip-rule="evenodd"
                  />
                </svg>
                <span>{{ t('tickets.blocked') }} ({{ formatNumber(getDepInfo(ticket.uid).unresolvedDeps.length) }})</span>
              </span>

              <span
                v-else-if="getDepInfo(ticket.uid).dependsOn.length > 0"
                class="inline-flex items-center rounded border border-edge/80 bg-panel px-1.5 py-0.5 font-mono text-[10px] text-muted"
                :title="t('tickets.dependencies', { ids: getDepInfo(ticket.uid).dependsOn.join(', ') })"
              >
                {{ t('tickets.deps') }}: {{ formatNumber(getDepInfo(ticket.uid).dependsOn.length) }}
              </span>

              <span
                v-if="ticket.requires_evidence"
                :class="[
                  'inline-flex items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px] font-medium',
                  evidenceBadgeClass(ticket),
                ]"
                :title="
                  ticket.artifact_count > 0
                    ? t('count.evidence', { count: ticket.artifact_count })
                    : t('artifacts.need')
                "
              >
                <svg class="h-3 w-3 shrink-0" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
                  <path
                    fill-rule="evenodd"
                    d="M9.661 2.237a.531.531 0 01.678 0 11.947 11.947 0 007.078 2.749.5.5 0 01.479.425c.069.52.104 1.05.104 1.59 0 5.162-3.26 9.563-7.834 11.256a.48.48 0 01-.332 0C5.26 16.564 2 12.163 2 7c0-.538.035-1.069.104-1.589a.5.5 0 01.48-.425 11.947 11.947 0 007.077-2.75zm4.196 5.954a.75.75 0 00-1.214-.882l-3.483 4.79-1.88-1.88a.75.75 0 10-1.06 1.061l2.5 2.5a.75.75 0 001.137-.089l4-5.5z"
                    clip-rule="evenodd"
                  />
                </svg>
                <span>{{ t('tickets.evidence') }}</span>
              </span>
            </div>

            <!-- Labels -->
            <div v-if="ticket.tags.length > 0" class="mt-2 flex flex-wrap gap-1">
              <span
                v-for="tag in ticket.tags.slice(0, 4)"
                :key="tag"
                class="rounded border border-line bg-panel px-1.5 py-0.2 font-mono text-[10px] text-muted"
              >
                {{ tag }}
              </span>
              <span
                v-if="ticket.tags.length > 4"
                class="font-mono text-[10px] text-muted"
              >
                +{{ formatNumber(ticket.tags.length - 4) }}
              </span>
            </div>

            <!-- Footer: Assignee + Artifact Counter -->
            <div class="mt-3 flex flex-wrap items-center justify-between gap-1 border-t border-line/70 pt-2 text-[11px]">
              <span
                v-if="ticket.assignee"
                class="inline-flex min-w-0 items-center gap-1 truncate font-mono text-secondary"
                :title="t('tickets.assigned', { name: ticket.assignee })"
              >
                <svg class="h-3 w-3 shrink-0 text-muted" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
                  <path d="M10 8a3 3 0 100-6 3 3 0 000 6zM3.465 14.493a1.23 1.23 0 00.41 1.412A9.957 9.957 0 0010 18c2.31 0 4.438-.784 6.131-2.1.43-.333.604-.903.408-1.41a7.002 7.002 0 00-13.074.003z" />
                </svg>
                <span class="truncate">{{ ticket.assignee }}</span>
              </span>
              <span v-else class="text-muted">{{ t('tickets.unassigned') }}</span>

              <span
                :class="[
                  'inline-flex shrink-0 items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[10px]',
                  ticket.artifact_count > 0
                    ? 'border-accent-fill/30 bg-accent-fill/15 text-accent-strong'
                    : ticket.requires_evidence && !isClosedTicket(ticket.status)
                      ? 'border-warning-fill/30 bg-warning-fill/10 text-warning'
                      : 'border-line bg-panel/70 text-muted',
                ]"
                :title="t('count.attachments', { count: ticket.artifact_count })"
              >
                <svg class="h-3 w-3" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
                  <path
                    fill-rule="evenodd"
                    d="M15.621 4.379a3 3 0 00-4.242 0l-7 7a3 3 0 004.241 4.243h.001l.497-.5a.75.75 0 011.064 1.057l-.498.501-.002.002a4.5 4.5 0 01-6.364-6.364l7-7a4.5 4.5 0 016.368 6.36l-3.455 3.553A2.625 2.625 0 119.52 9.52l3.45-3.451a.75.75 0 111.061 1.06l-3.45 3.451a1.125 1.125 0 001.587 1.595l3.454-3.553a3 3 0 000-4.242z"
                    clip-rule="evenodd"
                  />
                </svg>
                <span>{{ formatNumber(ticket.artifact_count) }}</span>
              </span>
            </div>
          </article>
        </div>
      </section>
    </div>
  </div>
</template>
