<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { apiClient } from '../api/client'
import type { ArtifactResource, Collection, EntityDetail, GalleryArtifact } from '../api/types'
import ArtifactGallery from '../components/ArtifactGallery.vue'
import EpicSources from '../components/EpicSources.vue'
import PermalinkButton from '../components/PermalinkButton.vue'
import { useLinkUpdates } from '../composables/useEventStream'
import { parseEntityUid, statusBadgeClass } from '../utils/entity'
import { t, codeLabel, formatNumber } from '../i18n'
import { LocalizedError, useRequestError } from '../i18n/errors'

const props = defineProps<{ project: string; viewId?: string }>()
const route = useRoute()
const pageSize = 12
const page = computed(() => Math.max(1, Number.parseInt(String(route.query.page), 10) || 1))
const view = shallowRef<Collection>()
const registry = shallowRef<Pick<Collection, 'view_id' | 'kind'>[]>([])
const members = shallowRef<(EntityDetail | ArtifactResource)[]>([])
const loading = ref(false)
const error = useRequestError('error.collection')
const refresh = ref(0)
const pages = computed(() => Math.max(1, Math.ceil((view.value?.uids.length ?? 0) / pageSize)))
const entities = computed(() => members.value.filter((item) => item.type !== 'artifact'))

function sources(item: EntityDetail | ArtifactResource) {
  return [...new Set(item.incoming_links.filter((link) =>
    !link.broken && parseEntityUid(link.source_uid).type === 'ticket',
  ).map((link) => link.source_uid))]
}

const artifacts = computed(() => {
  const files = new Map<string, GalleryArtifact>()
  for (const item of members.value) {
    if (item.type === 'artifact') {
      files.set(item.artifact_id, { ...item, source_uids: sources(item) })
    } else if (item.type === 'ticket') {
      for (const art of item.artifacts) {
        if (!files.has(art.artifact_id)) files.set(art.artifact_id, { ...art, owner_uid: item.uid })
      }
    }
  }
  return Array.from(files.values())
})

useLinkUpdates(() => { refresh.value++ })
watch([() => props.project, () => props.viewId, page, refresh], async ([project, id, number], prev, onCleanup) => {
  const request = new AbortController()
  const { signal } = request
  onCleanup(() => request.abort())
  if (project !== prev[0] || id !== prev[1] || number !== prev[2]) {
    view.value = undefined
    registry.value = []
    members.value = []
  }
  error.value = null
  loading.value = true
  try {
    if (!id) {
      const list = await apiClient.listCollections(project, signal)
      if (!signal.aborted) registry.value = list
      return
    }
    const result = await apiClient.getEntity(`scrolls://projects/${project}/views/${id}`, signal)
    if (result.type !== 'view') throw new LocalizedError(() => t('error.expectedCollection'))
    // Fetch metadata only for the visible page, in the order specified by the view.
    const start = (number - 1) * pageSize
    const items = await Promise.all(result.view.uids.slice(start, start + pageSize).map(async (uid) => {
      const item = await apiClient.getEntity(uid, signal)
      if (item.type === 'view') throw new LocalizedError(() => t('error.nestedCollection'))
      return item
    }))
    if (signal.aborted) return
    view.value = result.view
    members.value = items
  } catch (err) {
    if (!signal.aborted) error.value = err
  } finally {
    if (!signal.aborted) loading.value = false
  }
}, { immediate: true })
</script>

<template>
  <section class="flex h-full flex-col gap-4 wrap-anywhere">
    <div class="flex flex-wrap items-center justify-between gap-3">
      <RouterLink v-if="viewId" :to="{ name: 'collection', params: { project, viewId: '' } }" class="text-sm text-accent hover:underline">
        {{ t('collections.all') }}
      </RouterLink>
      <h2 v-else class="text-lg font-semibold text-heading">{{ t('collections.heading') }}</h2>
      <PermalinkButton />
    </div>
    <p v-if="error" role="alert" class="rounded-lg border border-danger-fill/40 p-4 text-sm text-danger">
      {{ error }} <button class="ml-2 underline" @click="refresh++">{{ t('common.retry') }}</button>
    </p>
    <p v-else-if="loading && !view && !registry.length" class="text-sm text-muted">{{ t('collections.loading') }}</p>
    <div v-else-if="!viewId" class="grid min-h-40 flex-1 content-start gap-3 overflow-y-auto sm:grid-cols-2 lg:grid-cols-3">
      <RouterLink
        v-for="item in registry" :key="item.view_id"
        :to="{ name: 'collection', params: { project, viewId: item.view_id } }"
        class="rounded-xl border border-line bg-panel/60 p-5 hover:border-accent-fill"
      >
        <span class="font-mono text-xs uppercase text-muted">{{ item.kind }}</span>
        <h3 class="mt-2 font-semibold wrap-anywhere text-accent-strong">{{ item.view_id }}</h3>
      </RouterLink>
      <p v-if="!registry.length" class="text-sm text-muted">{{ t('collections.empty') }}</p>
    </div>
    <template v-else-if="view">
      <header class="flex flex-wrap items-center justify-between gap-4 rounded-xl border border-line bg-panel/60 p-5">
        <div class="min-w-0">
          <div class="font-mono text-xs uppercase text-accent">{{ view.kind }} · {{ t('count.items', { count: view.uids.length }) }}</div>
          <h2 class="mt-1 text-xl font-semibold wrap-anywhere text-heading">{{ view.view_id }}</h2>
          <p class="mt-1 font-mono text-xs wrap-anywhere text-muted">{{ view.canonical_uri }}</p>
        </div>
        <nav v-if="pages > 1 || page > 1" :aria-label="t('collections.pages')" class="flex gap-3 text-sm text-accent">
          <RouterLink v-if="page > 1" :to="{ query: { page: Math.min(pages, page - 1) } }">{{ t('common.previous') }}</RouterLink>
          <span class="text-muted">{{ formatNumber(page) }} / {{ formatNumber(pages) }}</span>
          <RouterLink v-if="page < pages" :to="{ query: { page: page + 1 } }">{{ t('common.next') }}</RouterLink>
        </nav>
      </header>
      <ul v-if="entities.length" class="min-h-40 flex-1 divide-y divide-line overflow-y-auto rounded-xl border border-line bg-panel/60">
        <li v-for="item in entities" :key="item.uid" class="px-5 py-4">
          <RouterLink :to="{ name: 'entity-detail', params: { uid: item.uid } }" class="flex flex-wrap items-center gap-3 text-sm hover:text-accent-strong">
            <span class="font-mono text-accent">{{ item.local_id }}</span>
            <span class="flex-1 font-medium wrap-anywhere">{{ item.title }}</span>
            <span :class="['rounded border px-2 py-1 font-mono text-xs', statusBadgeClass(item.status)]">{{ codeLabel('status', item.status) }}</span>
          </RouterLink>
          <EpicSources :sources="sources(item)" />
        </li>
      </ul>
      <ArtifactGallery v-if="artifacts.length" class="min-h-40 flex-1 overflow-auto" :artifacts="artifacts" />
      <p v-if="!members.length" class="text-sm text-muted">{{ t('collections.emptyPage') }}</p>
    </template>
  </section>
</template>
