<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import { ApiError, apiClient } from '../api/client'
import type { DiagnosticPage } from '../api/types'
import { useLinkUpdates } from '../composables/useEventStream'
import { useProjects } from '../composables/useProjects'
import { linkReasons, pathHint, reasonLabel } from '../utils/links'
import { t, codeLabel, formatNumber } from '../i18n'
import { useRequestError } from '../i18n/errors'

const kinds = [
  'markdown_link', 'markdown_image', 'inline_path', 'workspace_path', 'scrolls', 'artifact',
  'short_id', 'fragment', 'mentions', 'depends_on', 'epic_id', 'related_adrs', 'related_docs', 'supersedes',
]
const route = useRoute()
const router = useRouter()
const { projects, selectedProjectId } = useProjects()
const page = shallowRef<DiagnosticPage>()
const loading = ref(false)
const error = useRequestError('error.diagnostics')
const refresh = ref(0)
const project = computed(() => filter('project') || selectedProjectId.value)
const counts = computed(() => [
  ['links.count', page.value?.occurrences ?? 0],
  ['links.sources', page.value?.sources ?? 0],
  ['links.unique', page.value?.unique_targets ?? 0],
  ['links.errors', page.value?.errors ?? 0],
  ['links.warnings', page.value?.warnings ?? 0],
  ['severity.info', page.value?.info ?? 0],
] as const)

const badge = {
  error: 'border-danger-fill/35 bg-danger-fill/10 text-danger',
  warning: 'border-warning-fill/35 bg-warning-fill/10 text-warning',
  info: 'border-info-fill/35 bg-info-fill/10 text-info',
}

function filter(key: string) {
  const value = route.query[key]
  return typeof value === 'string' ? value : ''
}

function changeFilter(key: string, event: Event) {
  const value = (event.target as HTMLSelectElement).value
  void router.replace({ query: { ...route.query, project: project.value, [key]: value || undefined, cursor: undefined } })
}

function firstPage() {
  void router.replace({ query: { ...route.query, cursor: undefined } })
}

function previousPage() {
  if (history.state?.back === history.state?.previousLinksPage && history.state?.back) router.back()
  else firstPage()
}

function nextPage() {
  void router.push({
    query: { ...route.query, project: project.value, cursor: page.value?.next_cursor },
    state: { previousLinksPage: route.fullPath },
  })
}

useLinkUpdates(() => { refresh.value++ })
watch([project, () => route.fullPath, refresh], async ([id, path], prev, onCleanup) => {
  if (route.query.tab !== 'links' || !id) return
  const request = new AbortController()
  onCleanup(() => request.abort())
  if (id !== prev[0] || path !== prev[1]) page.value = undefined
  loading.value = true
  error.value = null
  const cursor = filter('cursor')
  try {
    const result = await apiClient.listBrokenLinks(id, {
      limit: 25, cursor, kind: filter('kind'), severity: filter('severity'), reason: filter('reason'),
    }, request.signal)
    if (!request.signal.aborted) page.value = result
  } catch (err) {
    if (request.signal.aborted) return
    // A write can remove the occurrence that supplied the cursor.
    if (cursor && err instanceof ApiError && err.details?.reason === 'invalid_cursor') firstPage()
    else error.value = err
  } finally {
    if (!request.signal.aborted) loading.value = false
  }
}, { immediate: true })
</script>

<template>
  <section class="flex min-h-0 flex-1 flex-col gap-4" :aria-label="t('links.diagnostics')" :aria-busy="loading">
    <div class="grid gap-3 rounded-xl border border-line bg-panel/60 p-4 text-xs text-muted sm:grid-cols-2 md:grid-cols-4">
      <label>
        {{ t('type.project') }}
        <select :value="project" @change="changeFilter('project', $event)">
          <option v-for="p in projects" :key="p.project_id" :value="p.project_id">{{ p.title || p.project_id }}</option>
        </select>
      </label>
      <label>
        {{ t('links.kind') }}
        <select :value="filter('kind')" @change="changeFilter('kind', $event)">
          <option value="">{{ t('links.allKinds') }}</option>
          <option v-for="kind in kinds" :key="kind" :value="kind">{{ codeLabel('kind', kind) }}</option>
        </select>
      </label>
      <label>
        {{ t('links.severity') }}
        <select :value="filter('severity')" @change="changeFilter('severity', $event)">
          <option value="">{{ t('links.allSeverities') }}</option>
          <option value="error">{{ t('severity.error') }}</option>
          <option value="warning">{{ t('severity.warning') }}</option>
          <option value="info">{{ t('severity.info') }}</option>
        </select>
      </label>
      <label>
        {{ t('links.reason') }}
        <select :value="filter('reason')" @change="changeFilter('reason', $event)">
          <option value="">{{ t('links.allReasons') }}</option>
          <option v-for="reason in linkReasons" :key="reason" :value="reason">{{ t(`reason.${reason}`) }}</option>
        </select>
      </label>
    </div>
    <p v-if="error" role="alert" class="text-sm text-danger">
      {{ error }} <button class="underline" @click="refresh++">{{ t('common.retry') }}</button>
    </p>
    <p v-else-if="!project" class="text-sm text-muted">{{ t('links.select') }}</p>
    <p v-else-if="!page" class="text-sm text-muted">{{ t('links.loading') }}</p>
    <template v-else>
      <dl class="grid grid-cols-2 gap-3 sm:grid-cols-3 xl:grid-cols-6" aria-live="polite">
        <div v-for="[label, count] in counts" :key="label" class="rounded-xl border border-line bg-panel/60 p-4">
          <dt class="text-xs text-muted">{{ t(label) }}</dt>
          <dd :class="['mt-1 text-2xl font-semibold tabular-nums', label === 'links.errors' && count ? 'text-danger' : label === 'links.warnings' && count ? 'text-warning' : 'text-heading']">{{ formatNumber(count) }}</dd>
        </div>
      </dl>
      <p v-if="!page.issues.length" class="rounded-xl border border-success-fill/30 bg-success-fill/5 p-5 text-sm text-success">
        {{ t('links.empty') }}
      </p>
      <ol v-else :key="filter('cursor')" class="min-h-48 flex-1 divide-y divide-line overflow-y-auto rounded-xl border border-line bg-panel/60">
        <li v-for="(issue, i) in page.issues" :key="i" class="grid gap-3 p-4 text-xs lg:grid-cols-[14rem_minmax(0,1fr)_16rem]">
          <div>
            <span :class="['rounded border px-1.5 py-0.5 font-mono uppercase', badge[issue.severity]]">
              {{ codeLabel('severity', issue.severity) }}
            </span>
            <span class="ml-2 font-mono text-secondary">{{ codeLabel('kind', issue.link_kind) }}</span>
            <p class="mt-2 text-sm font-medium text-heading">{{ reasonLabel(issue.reason) }}</p>
          </div>
          <div class="min-w-0 wrap-anywhere">
            <code class="text-sm text-body">{{ issue.raw_text }}</code>
            <p class="mt-1 font-mono text-muted">{{ issue.reason }}</p>
            <p v-if="issue.path_hint" class="mt-1 text-secondary">{{ pathHint(issue.path_hint) }}</p>
            <p v-if="issue.candidates?.length" class="mt-1 text-secondary">{{ t('links.candidates') }} {{ issue.candidates.join(', ') }}</p>
          </div>
          <RouterLink
            :to="{ name: 'entity-detail', params: { uid: issue.source_uid }, query: { line: issue.line, col: issue.col, section: issue.section } }"
            class="font-mono wrap-anywhere text-accent hover:underline"
          >
            {{ issue.source_uid }} ↗
            <span class="mt-1 block text-muted">{{ codeLabel('section', issue.section) }} · {{ t('common.position', { line: issue.line ?? '—', col: issue.col ?? '—' }) }}</span>
          </RouterLink>
        </li>
      </ol>
      <nav v-if="filter('cursor') || page.next_cursor" :aria-label="t('links.pages')" class="flex justify-between text-sm text-accent">
        <button :disabled="!filter('cursor') || loading" class="disabled:text-muted" @click="previousPage">{{ t('common.previous') }}</button>
        <button :disabled="!page.next_cursor || loading" class="disabled:text-muted" @click="nextPage">{{ t('common.next') }}</button>
      </nav>
    </template>
  </section>
</template>

<style scoped>
select {
  display: block;
  width: 100%;
  margin-top: 0.4rem;
  padding: 0.55rem;
  border: 1px solid var(--color-edge);
  border-radius: 0.5rem;
  color: var(--color-body);
  background-color: var(--color-canvas);
}
</style>
