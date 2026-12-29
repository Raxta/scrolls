<script setup lang="ts">
import { computed, ref } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import type { EpicStatus } from '../api/types'
import EpicProgress from '../components/EpicProgress.vue'
import { useEpics } from '../composables/useEpics'
import ProjectPrompt from '../components/ProjectPrompt.vue'
import { statusBadgeClass } from '../utils/entity'
import { t, codeLabel, formatNumber } from '../i18n'

const { projectId, epics, error, loading, refresh } = useEpics()
const route = useRoute()
const router = useRouter()
const statuses: EpicStatus[] = ['planned', 'active', 'done', 'canceled']
const status = computed(() => statuses.find((value) => value === route.query.status))
const query = ref('')
const matches = computed(() => {
  const text = query.value.trim().toLowerCase()
  return epics.value.filter((epic) =>
    (!status.value || epic.status === status.value) &&
    `${epic.id} ${epic.title}`.toLowerCase().includes(text),
  )
})

function filterBy(value?: EpicStatus) {
  void router.replace({ query: { ...route.query, status: value } })
}
</script>

<template>
  <ProjectPrompt v-if="!projectId" />
  <section v-else class="flex h-full flex-col rounded-xl border border-line bg-panel/60">
    <header class="flex flex-wrap items-center justify-between gap-3 border-b border-line p-4">
      <div class="flex items-baseline gap-2">
        <h2 class="text-lg font-semibold text-heading">{{ t('epics.title') }}</h2>
        <span class="font-mono text-xs text-muted" aria-live="polite">{{ formatNumber(matches.length) }} / {{ formatNumber(epics.length) }}</span>
      </div>
      <input
        v-model="query"
        type="search"
        :aria-label="t('epics.filterLabel')"
        :placeholder="t('epics.filter')"
        class="w-full rounded-lg border border-edge bg-canvas px-3 py-2 text-sm placeholder:text-muted sm:w-72"
      />
      <div class="flex w-full flex-wrap gap-1" role="group" :aria-label="t('epics.status')">
        <button
          v-for="option in [undefined, ...statuses]"
          :key="option ?? 'all'"
          type="button"
          :aria-pressed="option === status"
          class="rounded-md px-3 py-1.5 text-xs font-medium capitalize text-secondary hover:bg-subtle aria-pressed:bg-accent-fill/20 aria-pressed:text-accent-strong aria-pressed:ring-1 aria-pressed:ring-accent-fill/40"
          @click="filterBy(option)"
        >
          {{ option ? codeLabel('status', option) : t('common.all') }}
        </button>
      </div>
    </header>

    <div v-if="error" role="alert" class="p-4 text-sm text-danger">
      {{ error }} <button type="button" class="ml-2 underline" @click="refresh">{{ t('common.retry') }}</button>
    </div>
    <p v-else-if="!matches.length" class="p-8 text-center text-sm text-muted">
      <template v-if="loading">{{ t('epics.loading') }}</template>
      <template v-else-if="!epics.length">{{ t('epics.empty') }}</template>
      <template v-else>{{ t('epics.noMatches') }}</template>
    </p>
    <ul v-else class="min-h-40 flex-1 divide-y divide-line overflow-y-auto">
      <li v-for="epic in matches" :key="epic.uid">
        <RouterLink
          :to="{ name: 'epic-detail', params: { epicId: epic.id }, query: { project: projectId } }"
          class="group grid items-center gap-4 p-4 hover:bg-subtle/45 focus-visible:outline-offset-[-3px] sm:grid-cols-[minmax(0,1fr)_minmax(12rem,30%)] xl:grid-cols-[minmax(0,1fr)_24%_18rem]"
        >
          <div class="min-w-0 wrap-anywhere">
            <div class="flex flex-wrap items-center gap-2">
              <span class="font-mono text-xs font-semibold text-epic">{{ epic.id }}</span>
              <span :class="['rounded border px-1.5 py-0.5 font-mono text-[11px] capitalize', statusBadgeClass(epic.status)]">
                {{ codeLabel('status', epic.status) }}
              </span>
            </div>
            <h3 class="mt-1.5 text-sm font-medium wrap-anywhere text-heading group-hover:text-accent-strong">{{ epic.title }}</h3>
          </div>
          <EpicProgress :epic="epic" />
          <dl class="flex flex-wrap gap-x-5 gap-y-1 text-xs text-muted sm:col-span-2 xl:col-auto xl:justify-end">
            <div class="flex items-center gap-1.5">
              <dt>{{ t('epics.blocked') }}</dt>
              <dd :class="['font-mono font-semibold', epic.blocked ? 'text-danger' : 'text-secondary']">{{ formatNumber(epic.blocked) }}</dd>
            </div>
            <div class="flex items-center gap-1.5">
              <dt>{{ t('epics.dependencies') }}</dt>
              <dd :class="['font-mono font-semibold', epic.unfinished_dependencies ? 'text-warning' : 'text-secondary']">
                {{ formatNumber(epic.unfinished_dependencies) }}
              </dd>
            </div>
            <div v-if="epic.canceled" class="flex items-center gap-1.5">
              <dt>{{ t('epics.canceled') }}</dt><dd class="font-mono text-secondary">{{ formatNumber(epic.canceled) }}</dd>
            </div>
          </dl>
        </RouterLink>
      </li>
    </ul>
  </section>
</template>
