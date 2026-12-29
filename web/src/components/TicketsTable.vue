<script setup lang="ts">
import { RouterLink, useRouter } from 'vue-router'
import type { EntitySummary } from '../api/types'
import { useTicketBoard } from '../composables/useTicketBoard'
import EpicBadge from './EpicBadge.vue'
import {
  isClosedTicket,
  priorityBadgeClass,
  statusBadgeClass,
  type TicketDependencyInfo,
} from '../utils/entity'
import { t, formatTimestamp, codeLabel, formatNumber } from '../i18n'

const props = withDefaults(
  defineProps<{
    tickets: readonly EntitySummary[]
    dependencyMap: Record<string, TicketDependencyInfo>
    highlightedUids?: ReadonlySet<string>
  }>(),
  {
    highlightedUids: () => new Set<string>(),
  },
)

const router = useRouter()
const { board, ticketRoute } = useTicketBoard('table')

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

function openTicket(uid: string, event: MouseEvent): void {
  const target = event.target as HTMLElement | null
  if (target?.closest('a, button')) {
    return
  }
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) {
    return
  }
  void router.push(ticketRoute(uid))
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
  <div ref="board" class="min-h-48 flex-1 scroll-pt-11 overflow-auto rounded-xl border border-line bg-panel/60">
    <div v-if="tickets.length === 0" class="p-8 text-center text-sm text-muted">
      {{ t('tickets.noMatches') }}
    </div>

    <template v-else>
      <table class="min-w-full divide-y divide-line/90 text-left text-xs">
        <thead class="sticky top-0 z-10 bg-canvas font-mono text-[11px] uppercase tracking-wider text-muted">
          <tr>
            <th scope="col" class="whitespace-nowrap px-4 py-3">ID</th>
            <th scope="col" class="px-4 py-3">{{ t('tickets.title') }}</th>
            <th scope="col" class="whitespace-nowrap px-4 py-3">{{ t('common.status') }}</th>
            <th scope="col" class="whitespace-nowrap px-4 py-3">{{ t('tickets.priority') }}</th>
            <th scope="col" class="whitespace-nowrap px-4 py-3">{{ t('tickets.assignee') }}</th>
            <th scope="col" class="whitespace-nowrap px-4 py-3 text-right">{{ t('common.artifacts') }}</th>
            <th scope="col" class="whitespace-nowrap px-4 py-3 text-right">{{ t('common.updated') }}</th>
          </tr>
        </thead>

        <tbody class="divide-y divide-line/70">
          <tr
            v-for="ticket in tickets"
            :key="ticket.uid"
            :class="[
              'cursor-pointer transition-colors hover:bg-subtle/45',
              isHighlighted(ticket.uid) ? 'bg-accent-fill/15' : '',
            ]"
            @click="openTicket(ticket.uid, $event)"
          >
            <!-- ID -->
            <td class="whitespace-nowrap px-4 py-3 align-top">
              <div class="flex flex-col items-start gap-1">
                <RouterLink
                  :to="ticketRoute(ticket.uid)"
                  :data-ticket-focus="ticket.uid"
                  class="font-mono text-xs font-semibold text-accent hover:text-accent-strong hover:underline"
                >
                  {{ ticket.local_id }}
                </RouterLink>
                <span
                  v-if="ticket.external_id"
                  class="rounded border border-epic-fill/30 bg-epic-fill/10 px-1.5 py-0.5 font-mono text-[10px] text-epic"
                  :title="ticket.external_source ? `${ticket.external_source}:${ticket.external_id}` : ticket.external_id"
                >
                  {{ ticket.external_id }}
                </span>
              </div>
            </td>

            <!-- Title, Labels, Dependency Blocking & Evidence -->
            <td class="min-w-[260px] px-4 py-3 align-top">
              <div class="flex flex-col gap-1.5">
                <RouterLink
                  :to="ticketRoute(ticket.uid)"
                  :data-ticket-focus="`title:${ticket.uid}`"
                  class="text-sm font-medium leading-snug text-body hover:text-heading"
                >
                  {{ ticket.title }}
                </RouterLink>

                <div
                  v-if="
                    ticket.epic_id ||
                    getDepInfo(ticket.uid).isBlockedByDeps ||
                    ticket.requires_evidence ||
                    ticket.tags.length > 0 ||
                    getDepInfo(ticket.uid).dependsOn.length > 0
                  "
                  class="flex flex-wrap items-center gap-1.5"
                >
                  <EpicBadge v-if="ticket.epic_id" :epic-id="ticket.epic_id" :project-id="ticket.project_id" />
                  <!-- Blocked by depends_on -->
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

                  <!-- All depends_on satisfied -->
                  <span
                    v-else-if="getDepInfo(ticket.uid).dependsOn.length > 0"
                    class="inline-flex items-center gap-1 rounded border border-edge/80 bg-canvas/70 px-1.5 py-0.5 font-mono text-[10px] text-muted"
                    :title="t('tickets.dependencies', { ids: getDepInfo(ticket.uid).dependsOn.join(', ') })"
                  >
                    {{ t('tickets.deps') }}: {{ formatNumber(getDepInfo(ticket.uid).dependsOn.length) }}
                  </span>

                  <!-- requires_evidence badge -->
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

                  <!-- Labels / Tags -->
                  <span
                    v-for="tag in ticket.tags"
                    :key="tag"
                    class="rounded border border-edge/80 bg-subtle/70 px-1.5 py-0.5 font-mono text-[10px] text-secondary"
                  >
                    {{ tag }}
                  </span>
                </div>
              </div>
            </td>

            <!-- Status -->
            <td class="whitespace-nowrap px-4 py-3 align-top">
              <span
                :class="[
                  'inline-flex rounded-full border px-2 py-0.5 font-mono text-[11px] font-medium',
                  statusBadgeClass(ticket.status),
                ]"
              >
                {{ codeLabel('status', ticket.status) }}
              </span>
            </td>

            <!-- Priority -->
            <td class="whitespace-nowrap px-4 py-3 align-top">
              <span
                v-if="ticket.priority"
                :class="[
                  'inline-flex rounded border px-2 py-0.5 font-mono text-[10px] font-semibold uppercase',
                  priorityBadgeClass(ticket.priority),
                ]"
              >
                {{ codeLabel('priority', ticket.priority) }}
              </span>
              <span v-else class="font-mono text-muted">—</span>
            </td>

            <!-- Assignee -->
            <td class="whitespace-nowrap px-4 py-3 align-top">
              <span
                v-if="ticket.assignee"
                class="inline-flex items-center gap-1 rounded-md border border-edge/80 bg-canvas/70 px-2 py-0.5 font-mono text-[11px] text-body"
              >
                <svg class="h-3 w-3 text-muted" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
                  <path d="M10 8a3 3 0 100-6 3 3 0 000 6zM3.465 14.493a1.23 1.23 0 00.41 1.412A9.957 9.957 0 0010 18c2.31 0 4.438-.784 6.131-2.1.43-.333.604-.903.408-1.41a7.002 7.002 0 00-13.074.003z" />
                </svg>
                {{ ticket.assignee }}
              </span>
              <span v-else class="text-muted">{{ t('tickets.unassigned') }}</span>
            </td>

            <!-- Artifacts counter -->
            <td class="whitespace-nowrap px-4 py-3 text-right align-top">
              <span
                :class="[
                  'inline-flex items-center gap-1 rounded-md border px-2 py-0.5 font-mono text-[11px]',
                  ticket.artifact_count > 0
                    ? 'border-accent-fill/30 bg-accent-fill/15 text-accent-strong'
                    : ticket.requires_evidence && !isClosedTicket(ticket.status)
                      ? 'border-warning-fill/30 bg-warning-fill/10 text-warning'
                      : 'border-line bg-canvas/60 text-muted',
                ]"
                :title="t('count.attachments', { count: ticket.artifact_count })"
              >
                <svg class="h-3.5 w-3.5" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
                  <path
                    fill-rule="evenodd"
                    d="M15.621 4.379a3 3 0 00-4.242 0l-7 7a3 3 0 004.241 4.243h.001l.497-.5a.75.75 0 011.064 1.057l-.498.501-.002.002a4.5 4.5 0 01-6.364-6.364l7-7a4.5 4.5 0 016.368 6.36l-3.455 3.553A2.625 2.625 0 119.52 9.52l3.45-3.451a.75.75 0 111.061 1.06l-3.45 3.451a1.125 1.125 0 001.587 1.595l3.454-3.553a3 3 0 000-4.242z"
                    clip-rule="evenodd"
                  />
                </svg>
                <span>{{ formatNumber(ticket.artifact_count) }}</span>
              </span>
            </td>

            <!-- Updated -->
            <td class="whitespace-nowrap px-4 py-3 text-right align-top font-mono text-[11px] text-muted">
              {{ formatTimestamp(ticket.updated_at) }}
            </td>
          </tr>
        </tbody>
      </table>
    </template>
  </div>
</template>
