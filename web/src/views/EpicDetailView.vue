<script setup lang="ts">
import { computed, onUnmounted, ref, shallowRef, watch, watchEffect } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { apiClient } from '../api/client'
import type { EntityDetail } from '../api/types'
import ArtifactGallery from '../components/ArtifactGallery.vue'
import EpicLoadMore from '../components/EpicLoadMore.vue'
import EpicProgress from '../components/EpicProgress.vue'
import EpicSources from '../components/EpicSources.vue'
import FrontmatterSource from '../components/FrontmatterSource.vue'
import MarkdownViewer from '../components/MarkdownViewer.vue'
import PermalinkButton from '../components/PermalinkButton.vue'
import { useLinkUpdates } from '../composables/useEventStream'
import { useSourcePosition } from '../composables/useSourcePosition'
import { useProjects } from '../composables/useProjects'
import { loadEpicView, type EpicList, type EpicView } from '../utils/epicPages'
import {
  parseEntityUid,
  statusBadgeClass,
  ticketStatusDotClass,
} from '../utils/entity'
import { t, codeLabel, formatNumber } from '../i18n'
import { LocalizedError, errorMessage } from '../i18n/errors'

const props = defineProps<{ epicId: string }>()
const route = useRoute()
const { selectedProject, loading: projectsLoading } = useProjects()
const projectId = computed(() =>
  typeof route.query.project === 'string' && route.query.project
    ? route.query.project
    : selectedProject.value?.project_id ?? '',
)
const context = shallowRef<EpicView | null>(null)
watchEffect(() => {
  const epic = context.value?.epic
  document.title = [epic?.id, epic?.title, t('type.epic'), 'Scrolls'].filter(Boolean).join(' — ')
})

const loading = ref(false)
const error = ref<{ reason: unknown; section?: EpicList } | null>(null)
const detail = shallowRef<EntityDetail>()
useSourcePosition(() => detail.value?.uid)
let controller: AbortController | undefined
let refreshPending = false

const related = [
  { key: 'dependencies', title: 'epics.dependenciesTitle' },
  { key: 'docs', title: 'epics.docs' },
  { key: 'adrs', title: 'nav.adrs' },
] as const

const artifacts = computed(() => context.value?.artifacts.items.map((item) => ({
  ...item,
  artifact_id: parseEntityUid(item.uid).localId,
})) ?? [])

async function load(more?: EpicList) {
  controller?.abort()
  refreshPending = false
  error.value = null
  const project = projectId.value
  const id = props.epicId
  if (!project) return
  const request = new AbortController()
  controller = request
  loading.value = true
  try {
    const [data, entity] = await Promise.all([
      loadEpicView(
        (params) => apiClient.getEpicContext(project, id, { limit: 10, ...params }, request.signal),
        context.value,
        more,
      ),
      more ? detail.value : apiClient.getEntity(`${project}:epic:${id}`, request.signal),
    ])
    if (request.signal.aborted) return
    if (entity?.type !== 'epic') throw new LocalizedError(() => t('error.expectedEpic'))
    detail.value = entity
    context.value = data
  } catch (err) {
    if (!request.signal.aborted) {
      error.value = {
        reason: err,
        section: more,
      }
    }
  } finally {
    if (controller === request) {
      loading.value = false
      if (refreshPending) void load()
    }
  }
}

watch([projectId, () => props.epicId], () => {
  context.value = null
  detail.value = undefined
  void load()
}, { immediate: true })
useLinkUpdates(() => {
  // Finish a cursor request before refreshing so the user's new page stays visible.
  if (loading.value) refreshPending = true
  else void load()
})
onUnmounted(() => {
  refreshPending = false
  controller?.abort()
})
</script>

<template>
  <section class="flex h-full flex-col gap-4">
    <div class="flex flex-wrap items-center justify-between gap-2 text-xs text-accent">
      <RouterLink :to="{ name: 'epics' }" class="hover:underline">{{ t('epics.all') }}</RouterLink>
      <PermalinkButton v-if="context" />
      <RouterLink
        v-if="context"
        :to="{ name: 'tickets', query: { view: 'kanban', epic_id: epicId } }"
        class="rounded-lg border border-accent-fill/30 bg-accent-fill/15 px-3 py-2 text-accent-strong hover:bg-accent-fill/25"
      >
        {{ t('epics.viewBoard') }}
      </RouterLink>
    </div>
    <div v-if="error" role="alert" class="rounded-lg border border-danger-fill/40 bg-danger-fill/10 p-4 text-sm text-danger">
      {{ errorMessage('error.epic', error.reason) }} <button type="button" class="ml-2 underline" @click="load(error?.section)">{{ t('common.retry') }}</button>
    </div>
    <p v-else-if="!context" class="py-6 text-sm text-muted">
      {{ loading || projectsLoading ? t('epics.loadingOne') : t('epics.selectOne') }}
    </p>

    <template v-if="context">
      <FrontmatterSource :links="detail?.link_occurrences" />
      <header class="rounded-xl border border-line bg-panel/60 p-4">
        <div class="grid items-center gap-4 sm:grid-cols-[minmax(0,1fr)_30%]">
          <div>
            <div class="flex flex-wrap items-center gap-2">
              <span class="font-mono text-sm font-semibold text-epic">{{ context.epic.id }}</span>
              <span :class="['rounded border px-2 py-0.5 font-mono text-xs capitalize', statusBadgeClass(context.epic.status)]">
                {{ codeLabel('status', context.epic.status) }}
              </span>
            </div>
            <h2 class="mt-2 text-xl font-semibold tracking-tight wrap-anywhere text-heading">{{ context.epic.title }}</h2>
          </div>
          <EpicProgress :epic="context.epic" />
        </div>
        <div class="mt-4 flex flex-wrap gap-x-5 gap-y-2 border-t border-line pt-3 text-xs text-secondary tabular-nums">
          <span>{{ t('epics.open') }} <strong>{{ formatNumber(context.epic.open) }}</strong></span>
          <span>{{ t('epics.blocked') }} <strong :class="{ 'text-danger': context.epic.blocked }">{{ formatNumber(context.epic.blocked) }}</strong></span>
          <span>{{ t('epics.canceled') }} <strong>{{ formatNumber(context.epic.canceled) }}</strong></span>
          <span>{{ t('epics.dependencies') }} <strong>{{ formatNumber(context.epic.unfinished_dependencies) }}</strong></span>
        </div>
      </header>

      <div class="grid grid-cols-1 gap-4 max-md:auto-rows-[max(14rem,36dvh)] sm:grid-cols-2 md:min-h-96 md:flex-1 md:grid-cols-3 md:grid-rows-2">
        <section class="overflow-auto rounded-xl border border-line bg-panel/60 p-4">
          <h3 class="mb-3 text-sm font-semibold text-heading">{{ t('epics.overview') }}</h3>
          <MarkdownViewer
            v-if="detail?.body_md"
            :content="detail.body_md"
            :links="detail.link_occurrences"
            compact
          />
          <p v-else class="text-sm text-muted">{{ t('epics.emptyDescription') }}</p>
        </section>

        <section class="overflow-auto rounded-xl border border-line bg-panel/60 p-4">
          <h3 class="text-sm font-semibold text-heading">{{ t('nav.tickets') }} ({{ formatNumber(context.tickets.total) }})</h3>
          <p v-if="!context.tickets.total" class="mt-3 text-sm text-muted">{{ t('epics.emptyTickets') }}</p>
          <section v-for="group in context.groups" :key="group.status" class="mt-4">
            <h4 class="flex items-center gap-2 border-b border-line pb-2 text-xs font-semibold text-secondary">
              <span :class="['size-2 rounded-full', ticketStatusDotClass(group.status)]" />
              {{ codeLabel('status', group.status) }} ({{ formatNumber(group.total) }})
            </h4>
            <RouterLink
              v-for="ticket in group.items"
              :key="ticket.uid"
              :to="{ name: 'entity-detail', params: { uid: ticket.uid } }"
              class="flex flex-wrap items-baseline gap-x-3 gap-y-1 py-2 text-sm wrap-anywhere text-body hover:text-accent-strong"
            >
              <span class="shrink-0 font-mono text-xs text-accent">{{ parseEntityUid(ticket.uid).localId }}</span>
              {{ ticket.title }}
            </RouterLink>
            <EpicLoadMore
              :page="group"
              :label="t('more.tickets', { status: codeLabel('status', group.status) })"
              :loading="loading"
              @more="load({ status: group.status })"
            />
          </section>
        </section>

        <section v-for="{ key, title } in related" :key="key" class="overflow-auto rounded-xl border border-line bg-panel/60 p-4">
          <h3 class="text-sm font-semibold text-heading">{{ t(title) }} ({{ formatNumber(context[key].total) }})</h3>
          <ul class="divide-y divide-line">
            <li v-for="item in context[key].items" :key="item.uid" class="py-3 last:pb-0">
              <div class="flex flex-wrap items-center justify-between gap-2">
                <RouterLink
                  :to="{ name: 'entity-detail', params: { uid: item.uid } }"
                  class="font-mono text-xs wrap-anywhere text-accent hover:underline"
                >
                  {{ parseEntityUid(item.uid).localId }}
                </RouterLink>
                <span :class="['rounded border px-1.5 py-0.5 font-mono text-[11px] capitalize', statusBadgeClass(item.status)]">
                  {{ codeLabel('status', item.status) }}
                </span>
              </div>
              <p class="mt-1 text-sm wrap-anywhere text-body">{{ item.title }}</p>
              <EpicSources :sources="item.source_uids" />
            </li>
          </ul>
          <EpicLoadMore :page="context[key]" :label="t(`more.${key}`)" :loading="loading" @more="load(key)" />
        </section>

        <ArtifactGallery class="overflow-auto" :artifacts="artifacts" :total="context.artifacts.total">
          <EpicLoadMore :page="context.artifacts" :label="t('more.artifacts')" :loading="loading" @more="load('artifacts')" />
        </ArtifactGallery>
      </div>
    </template>
  </section>
</template>
