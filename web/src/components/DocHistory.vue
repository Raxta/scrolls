<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { useRoute, useRouter } from 'vue-router'
import { apiClient } from '../api/client'
import type { DocVersion, DocVersionDetail, EntityDetail } from '../api/types'
import { shortHash } from '../utils/entity'
import DocDiff from './DocDiff.vue'
import MarkdownViewer from './MarkdownViewer.vue'
import { t, formatTimestamp, codeLabel, formatNumber } from '../i18n'
import { LocalizedError, useRequestError } from '../i18n/errors'

const props = defineProps<{ entity: EntityDetail }>()
const route = useRoute()
const router = useRouter()
const versions = shallowRef<DocVersion[]>([])
const historyError = useRequestError('history.error')
const historyRetry = ref(0)
const newVersion = ref(false)
const snapshot = shallowRef<DocVersionDetail>()
const snapshotError = useRequestError('history.versionError')
const snapshotRetry = ref(0)
const selected = computed(() => versions.value.find(v => v.version_id === route.query.version))
const from = computed(() => versions.value.find(v => v.version_id === route.query.from))
const to = computed(() => versions.value.find(v => v.version_id === route.query.to))

function compare(first: string, second: string) {
  return { query: { history: '1', from: first, to: second } }
}

function read(version: DocVersion) {
  return { query: { history: '1', version: version.version_id } }
}

function selectSide(side: string, event: Event) {
  if (!from.value || !to.value) return
  const id = (event.target as HTMLSelectElement).value
  void router.push(compare(side === 'From' ? id : from.value.version_id, side === 'To' ? id : to.value.version_id))
}

// The entity view refreshes the live document on SSE. Reload the index without
// replacing the pinned snapshot or fetching a partially read diff again.
watch([() => props.entity, historyRetry], async ([entity], _, onCleanup) => {
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  historyError.value = null
  try {
    const list: DocVersion[] = []
    let offset = 0
    while (true) {
      const page = await apiClient.listDocVersions(entity, offset, controller.signal)
      if (controller.signal.aborted) return
      if (offset && list.at(-1)?.previous_version_id !== page.versions[0]?.version_id) {
        throw new LocalizedError(() => t('history.changed'))
      }
      list.push(...page.versions)
      if (!page.has_more) break
      if (!page.next_offset || page.next_offset <= offset) throw new LocalizedError(() => t('history.missing'))
      offset = page.next_offset
    }
    if (versions.value.length && list[0].version_id !== versions.value[0].version_id) {
      newVersion.value = true
    }
    versions.value = list
  } catch (error) {
    if (!controller.signal.aborted) historyError.value = error
  }
}, { immediate: true })

// Resolve the default only once, so reloading the URL always opens the same IDs.
watch([versions, () => route.query], ([list, query]) => {
  if (query.history !== '1' || !list.length || 'version' in query || 'from' in query || 'to' in query) return
  const current = list[0]
  void router.replace(current.previous_version_id
    ? compare(current.previous_version_id, current.version_id)
    : read(current))
})

watch([() => selected.value?.version_id, snapshotRetry], async ([id], _, onCleanup) => {
  snapshot.value = undefined
  snapshotError.value = null
  if (!id) return
  if (selected.value?.current) newVersion.value = false
  const controller = new AbortController()
  onCleanup(() => controller.abort())
  try {
    const detail = await apiClient.getDocVersion(props.entity, id, controller.signal)
    if (!controller.signal.aborted) snapshot.value = detail
  } catch (error) {
    if (!controller.signal.aborted) snapshotError.value = error
  }
})
</script>

<template>
  <header class="flex flex-wrap items-baseline gap-x-3 gap-y-1">
    <h2 class="text-xl font-semibold tracking-tight text-heading">{{ t('history.heading') }}</h2>
    <span class="font-mono text-xs text-doc">{{ entity.local_id }}</span>
    <p v-if="newVersion" role="status" class="text-sm text-success">
      {{ t('history.available') }}
      <button type="button" class="underline" @click="router.push(read(versions[0]))">{{ t('history.latest') }}</button>
    </p>
  </header>

  <p v-if="historyError" role="alert" class="text-sm text-danger">
    {{ historyError }}
    <button type="button" class="underline" @click="historyRetry++">{{ t('common.retry') }}</button>
  </p>
  <p v-else-if="!versions.length" role="status" class="text-sm text-muted">{{ t('history.loading') }}</p>

  <div v-if="versions.length" class="grid grid-cols-1 gap-4 md:min-h-80 md:flex-1 md:grid-cols-[min(35%,16rem)_minmax(0,1fr)] md:grid-rows-1 xl:grid-cols-[min(35%,18rem)_minmax(0,1fr)]">
    <nav :aria-label="t('history.versions')" class="min-w-0 overflow-auto rounded-xl border border-line bg-panel/60 max-md:max-h-40">
      <ol class="divide-y divide-line">
        <li v-for="(version, i) in versions" :key="version.version_id">
          <button
            type="button"
            class="grid w-full gap-y-1 px-3 py-2 text-left text-xs hover:bg-subtle/70 focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-focus max-md:grid-cols-[1fr_auto] md:px-4 md:py-3"
            :class="{ 'bg-accent-fill/15': version === selected || version === from || version === to }"
            :aria-current="version === selected ? 'true' : undefined"
            @click="router.push(read(version))"
          >
            <span class="col-span-full flex items-center gap-2">
              <span class="font-semibold text-heading">{{ t('history.version') }} {{ formatNumber(versions.length - i) }}</span>
              <span v-if="version.current" class="rounded bg-success-fill/10 px-1.5 py-0.5 text-success">{{ t('history.current') }}</span>
              <span v-if="version === from || version === to" class="ml-auto text-accent-strong">
                {{ version === from && version === to ? t('history.both') : version === from ? t('history.from') : t('history.to') }}
              </span>
            </span>
            <time class="block text-muted" :datetime="version.timestamp" :title="version.timestamp">
              {{ formatTimestamp(version.timestamp) }}
            </time>
            <span class="block text-body">{{ version.actor || t('history.unknownAuthor') }}</span>
            <span class="col-span-full font-mono text-[11px] text-muted">
              {{ version.action }}
              <span v-if="version.operation_id" :title="version.operation_id">· {{ shortHash(version.operation_id, 8) }}</span>
            </span>
          </button>
        </li>
      </ol>
    </nav>

    <section v-if="selected" :key="selected.version_id" :aria-label="t('history.preview')" class="min-w-0 overflow-auto rounded-xl border border-line bg-panel/60">
      <header class="flex flex-wrap items-center justify-between gap-3 border-b border-line p-4">
        <h3 class="text-sm font-semibold" :class="selected.current ? 'text-success' : 'text-warning'">
          {{ selected.current ? t('history.currentVersion') : t('history.oldVersion') }} {{ formatNumber(versions.length - versions.indexOf(selected)) }}
        </h3>
        <RouterLink
          v-if="versions.length > 1"
          :to="selected.previous_version_id
            ? compare(selected.previous_version_id, selected.version_id)
            : compare(selected.version_id, versions[0].version_id)"
          class="rounded-lg border border-accent-fill/35 bg-accent-fill/10 px-3 py-1.5 text-xs font-medium text-accent-strong hover:bg-accent-fill/20"
        >
          {{ selected.previous_version_id ? t('history.previous') : t('history.withCurrent') }}
        </RouterLink>
        <p v-else class="text-xs text-muted">{{ t('history.single') }}</p>
      </header>
      <article class="p-4 sm:p-6">
        <p v-if="snapshotError" role="alert" class="text-sm text-danger">
          {{ snapshotError }}
          <button type="button" class="underline" @click="snapshotRetry++">{{ t('common.retry') }}</button>
        </p>
        <template v-else-if="snapshot">
          <h3 class="text-xl font-semibold text-heading">{{ snapshot.doc.title }}</h3>
          <p class="mb-5 mt-1 text-xs text-muted">
            {{ codeLabel('status', snapshot.doc.status) }} · {{ snapshot.actor || t('history.unknownAuthor') }} · {{ formatTimestamp(snapshot.timestamp) }}
          </p>
          <MarkdownViewer v-if="snapshot.doc.body" :content="snapshot.doc.body" snapshot />
          <p v-else class="text-sm text-muted">{{ t('history.empty') }}</p>
        </template>
        <p v-else role="status" class="text-sm text-muted">{{ t('history.versionLoading') }}</p>
      </article>
    </section>

    <section v-else-if="from && to" :aria-label="t('history.compare')" class="min-w-0 overflow-auto rounded-xl border border-line bg-panel/60">
      <div class="grid grid-cols-[minmax(0,1fr)_auto_minmax(0,1fr)] items-end gap-2 border-b border-line p-3 sm:p-4">
        <label v-for="side in ['From', 'To']" :key="side" class="text-xs font-medium text-secondary" :class="side === 'To' ? 'col-start-3' : ''">
          {{ t(side === 'From' ? 'history.from' : 'history.to') }}
          <select
            class="mt-1 block w-full rounded-lg border border-edge bg-canvas px-2 py-2 text-xs text-body focus:border-focus sm:text-sm"
            :value="side === 'From' ? from.version_id : to.version_id"
            @change="selectSide(side, $event)"
          >
            <option v-for="(v, idx) in versions" :key="v.version_id" :value="v.version_id" :title="formatTimestamp(v.timestamp)">
              {{ t('history.short') }}{{ formatNumber(versions.length - idx) }} · {{ v.actor || t('history.unknownAuthor') }}
            </option>
          </select>
        </label>
        <button
          type="button"
          class="col-start-2 row-start-1 h-9 w-9 rounded-lg border border-edge bg-canvas text-lg text-accent-strong hover:border-accent-fill"
          :aria-label="t('history.swap')"
          :title="t('history.swap')"
          @click="router.push(compare(to.version_id, from.version_id))"
        >⇄</button>
      </div>
      <DocDiff :key="from.version_id + to.version_id" :entity="entity" :from="from.version_id" :to="to.version_id" />
    </section>

    <p v-else-if="'version' in route.query || 'from' in route.query || 'to' in route.query" role="alert" class="text-sm text-danger">
      {{ t('history.unavailable') }}
    </p>
  </div>
</template>
