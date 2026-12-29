<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { useRouter } from 'vue-router'
import { apiClient } from '../api/client'
import type { EntityType, SearchResult } from '../api/types'
import { useLinkUpdates } from '../composables/useEventStream'
import { useProjects } from '../composables/useProjects'
import {
  entityTypeBadgeClass,
  parseHighlightedSnippet,
  statusBadgeClass,
} from '../utils/entity'
import { t, codeLabel, type MessageKey } from '../i18n'
import { useRequestError } from '../i18n/errors'

const props = defineProps<{
  open: boolean
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
}>()

const router = useRouter()
const { selectedProject } = useProjects()

const query = ref('')
const typeFilter = ref<EntityType | ''>('')
const currentProjectOnly = ref(false)
const results = ref<SearchResult[]>([])
const loading = ref(false)
const error = useRequestError('error.search')
const hasSearched = ref(false)
const activeIndex = ref(0)

const dialogRef = ref<HTMLDialogElement>()
const inputRef = ref<HTMLInputElement | null>(null)
const listRef = ref<HTMLUListElement | null>(null)

let debounceTimer: ReturnType<typeof setTimeout> | null = null
let activeController: AbortController | null = null

const TYPE_FILTERS: { value: EntityType | ''; label: MessageKey }[] = [
  { value: '', label: 'common.all' },
  { value: 'ticket', label: 'nav.tickets' },
  { value: 'epic', label: 'nav.epics' },
  { value: 'adr', label: 'nav.adrs' },
  { value: 'doc', label: 'nav.docs' },
]

const trimmedQuery = computed(() => query.value.trim())

function close(): void {
  emit('update:open', false)
}

function openModal(): void {
  emit('update:open', true)
}

function scrollActiveIntoView(): void {
  nextTick(() => {
    const list = listRef.value
    if (!list) {
      return
    }
    const activeEl = list.querySelector<HTMLElement>(`[data-result-index="${activeIndex.value}"]`)
    if (activeEl) {
      activeEl.scrollIntoView({ block: 'nearest' })
    }
  })
}

async function executeSearch(): Promise<void> {
  const q = trimmedQuery.value
  if (!q) {
    if (activeController) {
      activeController.abort()
      activeController = null
    }
    results.value = []
    loading.value = false
    error.value = null
    hasSearched.value = false
    activeIndex.value = 0
    return
  }

  if (activeController) {
    activeController.abort()
  }
  const controller = new AbortController()
  activeController = controller
  loading.value = true
  error.value = null

  try {
    const project =
      currentProjectOnly.value && selectedProject.value
        ? selectedProject.value.project_id
        : undefined
    const found = await apiClient.search(
      {
        q,
        project,
        type: typeFilter.value || undefined,
        limit: 30,
      },
      controller.signal,
    )
    if (controller.signal.aborted) {
      return
    }
    results.value = found
    hasSearched.value = true
    activeIndex.value = 0
  } catch (err) {
    if (err instanceof DOMException && err.name === 'AbortError') {
      return
    }
    error.value = err
    results.value = []
    hasSearched.value = true
  } finally {
    if (activeController === controller) {
      activeController = null
      loading.value = false
    }
  }
}

function scheduleSearch(immediate = false): void {
  if (debounceTimer !== null) {
    clearTimeout(debounceTimer)
    debounceTimer = null
  }
  if (!trimmedQuery.value) {
    void executeSearch()
    return
  }
  if (immediate) {
    void executeSearch()
    return
  }
  debounceTimer = setTimeout(() => {
    debounceTimer = null
    void executeSearch()
  }, 200)
}

useLinkUpdates(() => {
  if (props.open && trimmedQuery.value) void executeSearch()
})

function navigateToResult(item: SearchResult): void {
  close()
  void router.push({
    name: 'entity-detail',
    params: { uid: item.uid },
  })
}

function handleInputKeydown(event: KeyboardEvent): void {
  if (results.value.length === 0) {
    return
  }

  if (event.key === 'ArrowDown') {
    event.preventDefault()
    activeIndex.value = (activeIndex.value + 1) % results.value.length
    scrollActiveIntoView()
  } else if (event.key === 'ArrowUp') {
    event.preventDefault()
    activeIndex.value = (activeIndex.value - 1 + results.value.length) % results.value.length
    scrollActiveIntoView()
  } else if (event.key === 'Enter') {
    event.preventDefault()
    const target = results.value[activeIndex.value]
    if (target) {
      navigateToResult(target)
    }
  }
}

function handleGlobalKeydown(event: KeyboardEvent): void {
  if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === 'k') {
    event.preventDefault()
    if (props.open) {
      close()
    } else {
      openModal()
    }
  }
}

watch(
  () => props.open,
  (isOpen) => {
    if (isOpen) {
      nextTick(() => {
        dialogRef.value?.showModal()
        inputRef.value?.focus()
        inputRef.value?.select()
      })
      if (trimmedQuery.value) {
        scheduleSearch(true)
      }
    } else {
      dialogRef.value?.close()
      if (debounceTimer !== null) {
        clearTimeout(debounceTimer)
        debounceTimer = null
      }
    }
  },
)

watch(query, () => {
  if (props.open) {
    scheduleSearch(false)
  }
})

watch([typeFilter, currentProjectOnly], () => {
  if (props.open && trimmedQuery.value) {
    scheduleSearch(true)
  }
})

onMounted(() => {
  window.addEventListener('keydown', handleGlobalKeydown)
})

onUnmounted(() => {
  window.removeEventListener('keydown', handleGlobalKeydown)
  if (debounceTimer !== null) {
    clearTimeout(debounceTimer)
  }
  if (activeController) {
    activeController.abort()
  }
})
</script>

<template>
  <Teleport to="body">
    <dialog
      v-if="open"
      ref="dialogRef"
      class="fixed inset-0 m-0 h-dvh max-h-none w-full max-w-none bg-transparent px-3 py-[5dvh] text-body backdrop:bg-overlay/60 backdrop:backdrop-blur-xs sm:pt-[10dvh]"
      :aria-label="t('search.heading')"
      @click.self="close"
      @cancel.prevent="close"
    >
      <div
        class="mx-auto flex max-h-full w-full max-w-2xl flex-col overflow-auto rounded-2xl border border-edge/90 bg-panel shadow-2xl shadow-overlay/40"
      >
        <!-- Search Input Row -->
        <div class="flex flex-wrap items-center gap-2 border-b border-line px-4 py-3">
          <svg
            class="h-5 w-5 shrink-0 text-muted"
            viewBox="0 0 20 20"
            fill="currentColor"
            aria-hidden="true"
          >
            <path
              fill-rule="evenodd"
              d="M9 3.5a5.5 5.5 0 100 11 5.5 5.5 0 000-11zM2 9a7 7 0 1112.452 4.391l3.328 3.329a.75.75 0 11-1.06 1.06l-3.329-3.328A7 7 0 012 9z"
              clip-rule="evenodd"
            />
          </svg>

          <input
            ref="inputRef"
            v-model="query"
            type="text"
            :placeholder="t('search.placeholder')"
            :aria-label="t('search.query')"
            autocomplete="off"
            spellcheck="false"
            class="min-w-0 flex-1 basis-24 bg-transparent text-sm text-heading placeholder-muted"
            @keydown="handleInputKeydown"
          />

          <span
            v-if="loading"
            class="h-4 w-4 shrink-0 animate-spin rounded-full border-2 border-accent-fill border-t-transparent"
            :aria-label="t('search.running')"
          />

          <button
            v-if="query"
            type="button"
            class="rounded px-1.5 py-0.5 text-xs text-muted hover:bg-subtle hover:text-body"
            @click="query = ''; inputRef?.focus()"
          >
            {{ t('common.clear') }}
          </button>

          <button
            type="button"
            class="rounded border border-edge bg-canvas px-1.5 py-0.5 font-mono text-[10px] text-muted hover:border-muted hover:text-body"
            @click="close"
          >
            ESC
          </button>
        </div>

        <!-- Filter Bar -->
        <div class="flex flex-wrap items-center justify-between gap-2 border-b border-line/80 bg-canvas/60 px-4 py-2">
          <div class="flex flex-wrap items-center gap-1.5">
            <button
              v-for="tf in TYPE_FILTERS"
              :key="tf.value || 'all'"
              type="button"
              :aria-pressed="typeFilter === tf.value"
              :class="[
                'rounded-md border px-2 py-0.5 text-[11px] font-medium transition',
                typeFilter === tf.value
                  ? 'border-accent-fill/40 bg-accent-fill/20 text-accent-strong'
                  : 'border-line bg-panel/70 text-muted hover:border-edge hover:text-body',
              ]"
              @click="typeFilter = tf.value"
            >
              {{ t(tf.label) }}
            </button>
          </div>

          <button
            v-if="selectedProject"
            type="button"
            :aria-pressed="currentProjectOnly"
            :class="[
              'rounded-md border px-2 py-0.5 font-mono text-[11px] transition',
              currentProjectOnly
                ? 'border-doc-fill/40 bg-doc-fill/15 text-doc'
                : 'border-line bg-panel/70 text-muted hover:border-edge hover:text-body',
            ]"
            @click="currentProjectOnly = !currentProjectOnly"
          >
            {{ currentProjectOnly ? t('search.project', { id: selectedProject.project_id }) : t('projects.all') }}
          </button>
        </div>

        <!-- Results Area -->
        <div class="min-h-24 max-h-[55dvh] overflow-y-auto p-2 wrap-anywhere">
          <div
            v-if="error"
            class="m-2 rounded-lg border border-danger-fill/40 bg-danger-fill/10 p-3 text-xs text-danger"
          >
            {{ error }}
          </div>

          <div
            v-else-if="!trimmedQuery"
            class="px-4 py-10 text-center text-xs text-muted"
          >
            {{ t('search.help') }}
          </div>

          <div
            v-else-if="loading && results.length === 0"
            class="px-4 py-10 text-center text-xs text-muted"
          >
            {{ t('search.loading') }}
          </div>

          <div
            v-else-if="hasSearched && results.length === 0"
            class="px-4 py-10 text-center text-xs text-muted"
          >
            {{ t('search.empty', { query: trimmedQuery }) }}
          </div>

          <ul
            v-else
            ref="listRef"
            class="space-y-1"
            role="listbox"
            :aria-label="t('search.results')"
          >
            <li
              v-for="(item, idx) in results"
              :key="item.uid"
              :data-result-index="idx"
              role="option"
              :aria-selected="idx === activeIndex"
            >
              <button
                type="button"
                :class="[
                  'w-full rounded-xl border px-3.5 py-2.5 text-left transition',
                  idx === activeIndex
                    ? 'border-accent-fill/50 bg-accent-fill/15'
                    : 'border-transparent hover:bg-subtle/70',
                ]"
                @mouseenter="activeIndex = idx"
                @click="navigateToResult(item)"
              >
                <div class="flex flex-wrap items-center gap-2">
                  <span
                    :class="[
                      'rounded border px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase',
                      entityTypeBadgeClass(item.type),
                    ]"
                  >
                    {{ codeLabel('type', item.type) }}
                  </span>

                  <span class="font-mono text-xs font-semibold wrap-anywhere text-body">
                    {{ item.local_id }}
                  </span>

                  <span
                    v-if="item.status"
                    :class="[
                      'rounded-full border px-1.5 py-0.5 font-mono text-[10px] uppercase',
                      statusBadgeClass(item.status),
                    ]"
                  >
                    {{ codeLabel('status', item.status) }}
                  </span>

                  <span class="ml-auto font-mono text-[10px] text-muted">
                    {{ item.project_id }}
                  </span>
                </div>

                <div class="mt-1 truncate text-sm font-medium text-heading">
                  {{ item.title }}
                </div>

                <p v-if="item.matched_alias" class="mt-1 font-mono text-xs wrap-anywhere text-success">
                  {{ t('search.matched') }} {{ item.matched_alias }}
                </p>

                <p
                  v-if="item.snippet"
                  class="mt-1 line-clamp-2 text-xs leading-relaxed text-muted"
                >
                  <template
                    v-for="(seg, sIdx) in parseHighlightedSnippet(item.snippet)"
                    :key="sIdx"
                  >
                    <mark
                      v-if="seg.highlighted"
                      class="rounded bg-selection px-0.5 text-selected"
                    >
                      {{ seg.text }}
                    </mark>
                    <template v-else>{{ seg.text }}</template>
                  </template>
                </p>
              </button>
            </li>
          </ul>
        </div>

        <!-- Footer Keyboard Hints -->
        <div
          class="flex flex-wrap items-center justify-between gap-2 border-t border-line bg-canvas/70 px-4 py-2 text-[11px] text-muted"
        >
          <div class="flex flex-wrap items-center gap-3">
            <span class="inline-flex items-center gap-1">
              <kbd class="rounded border border-edge bg-panel px-1 py-0.5 font-mono text-[10px] text-secondary">↑</kbd>
              <kbd class="rounded border border-edge bg-panel px-1 py-0.5 font-mono text-[10px] text-secondary">↓</kbd>
              <span>{{ t('search.navigate') }}</span>
            </span>
            <span class="inline-flex items-center gap-1">
              <kbd class="rounded border border-edge bg-panel px-1.5 py-0.5 font-mono text-[10px] text-secondary">↵</kbd>
              <span>{{ t('common.open') }}</span>
            </span>
            <span class="inline-flex items-center gap-1">
              <kbd class="rounded border border-edge bg-panel px-1.5 py-0.5 font-mono text-[10px] text-secondary">Esc</kbd>
              <span>{{ t('common.close') }}</span>
            </span>
          </div>
          <span v-if="results.length > 0" class="font-mono text-[10px] text-muted">
            {{ t('count.results', { count: results.length }) }}
          </span>
        </div>
      </div>
    </dialog>
  </Teleport>
</template>
