<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink, useRouter } from 'vue-router'
import hljs from '../utils/highlight'
import { schemaDefinition } from '../utils/links'
import { apiClient } from '../api/client'
import type { GalleryArtifact } from '../api/types'
import { useProjects } from '../composables/useProjects'
import EpicSources from './EpicSources.vue'
import PermalinkButton from './PermalinkButton.vue'
import {
  detectHighlightLanguage,
  isImageArtifact,
  isTextPreviewableArtifact,
  shortHash,
} from '../utils/entity'
import { t, formatBytes, formatTimestamp, codeLabel, formatNumber } from '../i18n'
import { useRequestError } from '../i18n/errors'

const MAX_HIGHLIGHT_BYTES = 250_000

const props = withDefaults(
  defineProps<{
    artifacts: GalleryArtifact[]
    total?: number
    requiresEvidence?: boolean
    direct?: boolean
  }>(),
  {
    requiresEvidence: false,
  },
)

const router = useRouter()
const { projects } = useProjects()

const imageArtifacts = computed(() => props.artifacts.filter((a) => isImageArtifact(a)))
const textArtifacts = computed(() => props.artifacts.filter((a) => isTextPreviewableArtifact(a)))
const otherArtifacts = computed(() =>
  props.artifacts.filter((a) => !isImageArtifact(a) && !isTextPreviewableArtifact(a)),
)

// Lightbox state
const lightboxArtifactId = ref<string | null>(null)
const lightboxIndex = computed(() => {
  if (!lightboxArtifactId.value) {
    return -1
  }
  return imageArtifacts.value.findIndex((a) => a.artifact_id === lightboxArtifactId.value)
})
const lightboxArtifact = computed(() =>
  lightboxIndex.value >= 0 ? imageArtifacts.value[lightboxIndex.value] : null,
)

const owner = computed(() => lightboxArtifact.value?.owner_uid)
const imageProject = computed(() => projects.value.find((project) => project.project_id === owner.value?.split(':')[0]))
const imageRoute = computed(() => {
  const image = lightboxArtifact.value
  if (!image || !owner.value) return
  const uid = `${owner.value.split(':')[0]}:artifact:${image.artifact_id}`
  return { name: 'entity-detail', params: { uid } }
})

// Inline code/log preview state
const activeTextArtifactId = ref<string | null>(null)
const activeTextArtifact = computed(
  () => textArtifacts.value.find((a) => a.artifact_id === activeTextArtifactId.value) ?? null,
)
const textContentCache = ref<Record<string, string>>({})
const textLoading = ref(false)
const textError = useRequestError('error.artifact')
let textAbortController: AbortController | null = null

// Copy feedback state
const copiedKey = ref<string | null>(null)
let copiedTimer: ReturnType<typeof setTimeout> | null = null

async function copyText(value: string, key: string): Promise<void> {
  try {
    await navigator.clipboard.writeText(value)
    copiedKey.value = key
    if (copiedTimer !== null) {
      clearTimeout(copiedTimer)
    }
    copiedTimer = setTimeout(() => {
      if (copiedKey.value === key) {
        copiedKey.value = null
      }
    }, 1800)
  } catch {
    // ignore clipboard failures in restricted contexts
  }
}

function escapeHtml(raw: string): string {
  return raw
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;')
    .replace(/'/g, '&#39;')
}

const originalText = computed(() => textContentCache.value[activeTextArtifactId.value ?? ''] ?? '')
const definition = computed(() => props.direct && originalText.value
  ? schemaDefinition(originalText.value, router.currentRoute.value.hash)
  : undefined)
const activeTextRaw = computed(() => definition.value ?? originalText.value)

const activeTextLineCount = computed(() => {
  if (!activeTextRaw.value) {
    return 0
  }
  return activeTextRaw.value.split('\n').length
})

const activeTextLanguage = computed(() => {
  if (!activeTextArtifact.value) {
    return 'plaintext'
  }
  return detectHighlightLanguage(
    activeTextArtifact.value.filename,
    activeTextArtifact.value.mime_type,
  )
})

const activeTextHighlightedHtml = computed(() => {
  const raw = activeTextRaw.value
  if (!raw) {
    return ''
  }
  const lang = activeTextLanguage.value
  if (
    lang !== 'plaintext' &&
    raw.length <= MAX_HIGHLIGHT_BYTES &&
    hljs.getLanguage(lang)
  ) {
    try {
      return hljs.highlight(raw, { language: lang, ignoreIllegals: true }).value
    } catch {
      return escapeHtml(raw)
    }
  }
  return escapeHtml(raw)
})

async function loadTextArtifact(art: GalleryArtifact): Promise<void> {
  activeTextArtifactId.value = art.artifact_id
  textError.value = null

  if (art.artifact_id in textContentCache.value) {
    textLoading.value = false
    return
  }

  if (textAbortController) {
    textAbortController.abort()
  }
  const controller = new AbortController()
  textAbortController = controller
  textLoading.value = true

  try {
    const content = await apiClient.getArtifactTextContent(art.artifact_id, controller.signal)
    if (controller.signal.aborted) {
      return
    }
    textContentCache.value = {
      ...textContentCache.value,
      [art.artifact_id]: content,
    }
  } catch (err) {
    if (controller.signal.aborted) {
      return
    }
    textError.value = err
  } finally {
    if (textAbortController === controller) {
      textLoading.value = false
      textAbortController = null
    }
  }
}

function toggleTextArtifact(art: GalleryArtifact): void {
  if (activeTextArtifactId.value === art.artifact_id) {
    activeTextArtifactId.value = null
    textError.value = null
    return
  }
  void loadTextArtifact(art)
}

function openLightbox(art: GalleryArtifact): void {
  lightboxArtifactId.value = art.artifact_id
}

function closeLightbox(): void {
  lightboxArtifactId.value = null
  if (props.direct && history.state?.back) router.back()
}

function navigateLightbox(delta: number): void {
  const list = imageArtifacts.value
  if (list.length <= 1 || lightboxIndex.value < 0) {
    return
  }
  const nextIdx = (lightboxIndex.value + delta + list.length) % list.length
  lightboxArtifactId.value = list[nextIdx].artifact_id
}

function onKeydown(event: KeyboardEvent): void {
  if (!lightboxArtifact.value) {
    return
  }
  if (event.key === 'Escape') {
    event.preventDefault()
    closeLightbox()
  } else if (event.key === 'ArrowLeft') {
    event.preventDefault()
    navigateLightbox(-1)
  } else if (event.key === 'ArrowRight') {
    event.preventDefault()
    navigateLightbox(1)
  }
}

// Keep active selections valid when artifact list changes (e.g. via SSE).
watch(
  () => props.artifacts,
  (list) => {
    const ids = new Set(list.map((a) => a.artifact_id))
    if (lightboxArtifactId.value && !ids.has(lightboxArtifactId.value)) {
      lightboxArtifactId.value = null
    }
    if (activeTextArtifactId.value && !ids.has(activeTextArtifactId.value)) {
      activeTextArtifactId.value = null
    }
  },
)

onMounted(() => {
  window.addEventListener('keydown', onKeydown)
  const file = props.artifacts[0]
  if (!props.direct || !file) return
  if (isImageArtifact(file)) openLightbox(file)
  else if (isTextPreviewableArtifact(file)) void loadTextArtifact(file)
})

onUnmounted(() => {
  window.removeEventListener('keydown', onKeydown)
  if (textAbortController) {
    textAbortController.abort()
  }
  if (copiedTimer !== null) {
    clearTimeout(copiedTimer)
  }
})
</script>

<template>
  <section class="@container rounded-xl border border-line bg-panel/60 p-4 wrap-anywhere">
    <!-- Header -->
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-line/80 pb-3">
      <div class="flex items-center gap-2">
        <h3 class="text-sm font-semibold text-heading">{{ t('artifacts.heading') }}</h3>
        <span
          class="rounded-full border border-edge bg-subtle px-2 py-0.5 font-mono text-[11px] text-secondary"
        >
          {{ formatNumber(total ?? artifacts.length) }}
        </span>
      </div>

      <span
        v-if="requiresEvidence && artifacts.length === 0"
        class="rounded-full border border-warning-fill/40 bg-warning-fill/15 px-2.5 py-0.5 font-mono text-[11px] text-warning"
      >
        {{ t('artifacts.required') }}
      </span>
      <span
        v-else-if="requiresEvidence && artifacts.length > 0"
        class="rounded-full border border-success-fill/35 bg-success-fill/15 px-2.5 py-0.5 font-mono text-[11px] text-success"
      >
        {{ t('artifacts.attached') }}
      </span>
    </div>

    <!-- Empty state -->
    <div
      v-if="artifacts.length === 0"
      class="mt-4 rounded-lg border border-dashed border-line bg-canvas/40 px-4 py-6 text-center text-xs text-muted"
    >
      {{ t('artifacts.empty') }}
      <span v-if="requiresEvidence" class="mt-1 block text-warning">
        {{ t('artifacts.review') }}
      </span>
    </div>

    <div v-else class="mt-4 space-y-6">
      <!-- Screenshots / Images grid -->
      <div v-if="imageArtifacts.length > 0">
        <div class="mb-2.5 flex items-center justify-between">
          <h4 class="font-mono text-[11px] font-semibold uppercase tracking-wider text-muted">
            {{ t('artifacts.images') }} ({{ formatNumber(imageArtifacts.length) }})
          </h4>
        </div>

        <div class="grid grid-cols-1 gap-3 @min-[28rem]:grid-cols-2 @min-[44rem]:grid-cols-3">
          <article
            v-for="art in imageArtifacts"
            :key="art.artifact_id"
            class="group flex flex-col overflow-hidden rounded-lg border border-line bg-canvas/80 transition hover:border-accent-fill/50"
          >
            <button
              type="button"
              class="relative aspect-video w-full overflow-hidden bg-panel text-left focus:ring-2 focus:ring-accent-fill/60"
              :aria-label="t('artifacts.open', { name: art.filename })"
              @click="openLightbox(art)"
            >
              <img
                :src="apiClient.getArtifactContentUrl(art.artifact_id)"
                :alt="art.caption || art.filename"
                loading="lazy"
                class="h-full w-full object-cover transition duration-200 group-hover:scale-[1.02]"
              />
              <span
                class="absolute right-2 top-2 rounded bg-canvas/80 px-1.5 py-0.5 font-mono text-[10px] text-body opacity-0 backdrop-blur-xs transition group-hover:opacity-100"
              >
                {{ t('artifacts.lightbox') }}
              </span>
            </button>

            <div class="flex flex-1 flex-col justify-between gap-2 p-3">
              <div>
                <div class="flex items-start justify-between gap-2">
                  <p class="truncate font-mono text-xs font-medium text-body" :title="art.filename">
                    {{ art.filename }}
                  </p>
                  <span class="shrink-0 font-mono text-[10px] text-muted">
                    {{ formatBytes(art.size_bytes) }}
                  </span>
                </div>
                <p v-if="art.caption" class="mt-1 line-clamp-2 text-xs text-muted">
                  {{ art.caption }}
                </p>
                <EpicSources :owner="art.owner_uid" :sources="art.source_uids" />
              </div>

              <div class="flex flex-wrap items-center justify-between gap-2 border-t border-line/80 pt-2">
                <div class="flex min-w-0 items-center gap-2">
                  <button
                    type="button"
                    class="truncate font-mono text-[10px] text-muted hover:text-accent"
                    :title="t('artifacts.copyHash', { hash: art.sha256 })"
                    @click="copyText(art.sha256, `sha-${art.artifact_id}`)"
                  >
                    {{ copiedKey === `sha-${art.artifact_id}` ? t('artifacts.copiedHash') : `sha256:${shortHash(art.sha256, 10)}` }}
                  </button>
                  <RouterLink
                    v-if="art.run_id"
                    :to="{ name: 'audit', query: { run_id: art.run_id } }"
                    class="truncate rounded border border-line bg-panel px-1.5 py-0.2 font-mono text-[10px] text-muted transition hover:border-accent-fill/60 hover:text-accent-strong"
                    :title="t('audit.openRun', { id: art.run_id })"
                  >
                    {{ t('audit.run') }}:{{ art.run_id }}
                  </RouterLink>
                </div>
                <a
                  :href="apiClient.getArtifactContentUrl(art.artifact_id, { download: true })"
                  :download="art.filename"
                  class="shrink-0 rounded border border-edge bg-panel px-2 py-0.5 font-mono text-[10px] text-secondary transition hover:border-muted hover:text-heading"
                >
                  {{ t('artifacts.download') }}
                </a>
              </div>
            </div>
          </article>
        </div>
      </div>

      <!-- Scripts, Logs & Text Artifacts -->
      <div v-if="textArtifacts.length > 0">
        <div class="mb-2.5 flex items-center justify-between">
          <h4 class="font-mono text-[11px] font-semibold uppercase tracking-wider text-muted">
            {{ t('artifacts.reports') }} ({{ formatNumber(textArtifacts.length) }})
          </h4>
        </div>

        <ul class="space-y-2">
          <li
            v-for="art in textArtifacts"
            :key="art.artifact_id"
            :class="[
              'rounded-lg border p-3 transition',
              activeTextArtifactId === art.artifact_id
                ? 'border-accent-fill/50 bg-accent-fill/10'
                : 'border-line bg-canvas/70 hover:border-edge',
            ]"
          >
            <div class="flex flex-wrap items-center justify-between gap-2">
              <div class="min-w-0 basis-full wrap-anywhere @min-[28rem]:flex-1">
                <div class="flex flex-wrap items-center gap-2">
                  <span class="font-mono text-xs font-semibold text-body">
                    {{ art.filename }}
                  </span>
                  <span
                    v-if="art.kind"
                    class="rounded border border-edge bg-subtle/80 px-1.5 py-0.5 font-mono text-[10px] uppercase text-secondary"
                  >
                    {{ codeLabel('kind', art.kind) }}
                  </span>
                  <span class="font-mono text-[11px] text-muted">
                    {{ formatBytes(art.size_bytes) }}
                  </span>
                </div>
                <p v-if="art.caption" class="mt-1 text-xs text-muted">
                  {{ art.caption }}
                </p>
                <EpicSources :owner="art.owner_uid" :sources="art.source_uids" />
                <div class="mt-1 flex flex-wrap items-center gap-x-3 gap-y-1 font-mono text-[10px] text-muted">
                  <span>{{ art.artifact_id }}</span>
                  <button
                    type="button"
                    class="hover:text-accent"
                    :title="t('artifacts.copyHash', { hash: art.sha256 })"
                    @click="copyText(art.sha256, `sha-${art.artifact_id}`)"
                  >
                    {{ copiedKey === `sha-${art.artifact_id}` ? t('artifacts.copiedHash') : `sha256:${shortHash(art.sha256, 12)}` }}
                  </button>
                  <span v-if="art.actor">{{ t('artifacts.by') }} {{ art.actor }}</span>
                  <RouterLink
                    v-if="art.run_id"
                    :to="{ name: 'audit', query: { run_id: art.run_id } }"
                    class="rounded border border-line bg-panel px-1.5 py-0.2 text-muted transition hover:border-accent-fill/60 hover:text-accent-strong"
                    :title="t('audit.openRun', { id: art.run_id })"
                  >
                    {{ t('audit.run') }}:{{ art.run_id }}
                  </RouterLink>
                  <span v-if="art.created_at">{{ formatTimestamp(art.created_at) }}</span>
                </div>
              </div>

              <div class="flex shrink-0 items-center gap-2">
                <button
                  type="button"
                  :class="[
                    'rounded-md border px-2.5 py-1 font-mono text-xs font-medium transition',
                    activeTextArtifactId === art.artifact_id
                      ? 'border-accent-fill/60 bg-accent-fill/20 text-accent-strong'
                      : 'border-edge bg-panel text-body hover:border-accent-fill/50 hover:text-heading',
                  ]"
                  @click="toggleTextArtifact(art)"
                >
                  {{ activeTextArtifactId === art.artifact_id ? t('artifacts.hide') : t('artifacts.preview') }}
                </button>
                <a
                  :href="apiClient.getArtifactContentUrl(art.artifact_id, { download: true })"
                  :download="art.filename"
                  class="rounded-md border border-edge bg-panel px-2.5 py-1 font-mono text-xs text-secondary transition hover:border-muted hover:text-heading"
                >
                  {{ t('artifacts.download') }}
                </a>
              </div>
            </div>
          </li>
        </ul>

        <!-- Embedded Code / Log Viewer Block -->
        <div
          v-if="activeTextArtifact"
          class="mt-3 overflow-hidden rounded-xl border border-accent-fill/35 bg-canvas"
        >
          <div class="flex flex-wrap items-center justify-between gap-2 border-b border-line bg-panel/90 px-4 py-2.5">
            <div class="min-w-0">
              <div class="flex flex-wrap items-center gap-2">
                <span class="truncate font-mono text-xs font-semibold text-heading">
                  {{ activeTextArtifact.filename }}
                </span>
                <template v-if="definition !== undefined">
                  <code class="break-all text-xs text-info">{{ $route.hash }}</code>
                  <RouterLink :to="{ path: $route.path, query: $route.query }" class="text-xs text-accent underline">{{ t('artifacts.schema') }}</RouterLink>
                </template>
                <span class="rounded border border-edge bg-subtle px-1.5 py-0.5 font-mono text-[10px] text-secondary">
                  {{ activeTextLanguage }}
                </span>
                <span class="font-mono text-[10px] text-muted">
                  {{ formatBytes(activeTextArtifact.size_bytes) }}
                </span>
                <span v-if="!textLoading && !textError" class="font-mono text-[10px] text-muted">
                  {{ t('count.lines', { count: activeTextLineCount }) }}
                </span>
              </div>
              <div class="mt-1 flex flex-wrap items-center gap-2 font-mono text-[10px] text-muted">
                <span class="break-all">SHA-256: {{ activeTextArtifact.sha256 }}</span>
                <button
                  type="button"
                  class="rounded border border-edge bg-subtle/80 px-1.5 py-0.5 text-[10px] text-secondary hover:border-accent-fill/50 hover:text-heading"
                  @click="copyText(activeTextArtifact.sha256, `viewer-sha-${activeTextArtifact.artifact_id}`)"
                >
                  {{ copiedKey === `viewer-sha-${activeTextArtifact.artifact_id}` ? t('common.copied') : t('artifacts.copySha') }}
                </button>
              </div>
            </div>

            <div class="flex items-center gap-2">
              <button
                v-if="!textLoading && !textError && activeTextRaw"
                type="button"
                class="rounded border border-edge bg-subtle px-2 py-1 font-mono text-[11px] text-body hover:border-muted hover:text-heading"
                @click="copyText(activeTextRaw, `content-${activeTextArtifact.artifact_id}`)"
              >
                {{ copiedKey === `content-${activeTextArtifact.artifact_id}` ? t('common.copied') : t('artifacts.copyText') }}
              </button>
              <a
                :href="apiClient.getArtifactContentUrl(activeTextArtifact.artifact_id, { download: true })"
                :download="activeTextArtifact.filename"
                class="rounded border border-accent-fill/40 bg-accent-fill/15 px-2 py-1 font-mono text-[11px] text-accent-strong hover:bg-accent-fill/25"
              >
                {{ t('artifacts.download') }}
              </a>
              <button
                type="button"
                class="rounded border border-edge bg-subtle px-2 py-1 font-mono text-[11px] text-muted hover:text-heading"
                @click="activeTextArtifactId = null"
              >
                {{ t('common.close') }}
              </button>
            </div>
          </div>

          <div v-if="textLoading" class="p-6 text-center font-mono text-xs text-muted">
            {{ t('common.loading') }} {{ activeTextArtifact.filename }}...
          </div>

          <div v-else-if="textError" class="p-4 font-mono text-xs text-danger">
            {{ textError }}
          </div>

          <!-- eslint-disable-next-line vue/no-v-html -->
          <pre
            v-else
            class="hljs max-h-[32rem] overflow-auto p-4 font-mono text-xs leading-relaxed"
          ><code v-html="activeTextHighlightedHtml" /></pre>
        </div>
      </div>

      <!-- Other / Archive Artifacts -->
      <div v-if="otherArtifacts.length > 0">
        <div class="mb-2.5 flex items-center justify-between">
          <h4 class="font-mono text-[11px] font-semibold uppercase tracking-wider text-muted">
            {{ t('artifacts.other') }} ({{ formatNumber(otherArtifacts.length) }})
          </h4>
        </div>

        <ul class="space-y-2">
          <li
            v-for="art in otherArtifacts"
            :key="art.artifact_id"
            class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-line bg-canvas/70 p-3"
          >
            <div class="min-w-0 basis-full wrap-anywhere @min-[28rem]:flex-1">
              <div class="flex flex-wrap items-center gap-2">
                <span class="font-mono text-xs font-semibold text-body">
                  {{ art.filename }}
                </span>
                <span v-if="art.kind" class="rounded border border-edge bg-subtle px-1.5 py-0.5 font-mono text-[10px] uppercase text-secondary">
                  {{ codeLabel('kind', art.kind) }}
                </span>
                <span class="font-mono text-[11px] text-muted">
                  {{ formatBytes(art.size_bytes) }}
                </span>
              </div>
              <p v-if="art.caption" class="mt-1 text-xs text-muted">{{ art.caption }}</p>
              <EpicSources :owner="art.owner_uid" :sources="art.source_uids" />
              <div class="mt-1 flex flex-wrap items-center gap-x-3 font-mono text-[10px] text-muted">
                <span>{{ art.mime_type }}</span>
                <button
                  type="button"
                  class="hover:text-accent"
                  :title="t('artifacts.copyHash', { hash: art.sha256 })"
                  @click="copyText(art.sha256, `sha-${art.artifact_id}`)"
                >
                  {{ copiedKey === `sha-${art.artifact_id}` ? t('artifacts.copiedHash') : `sha256:${shortHash(art.sha256, 12)}` }}
                </button>
                <RouterLink
                  v-if="art.run_id"
                  :to="{ name: 'audit', query: { run_id: art.run_id } }"
                  class="rounded border border-line bg-panel px-1.5 py-0.2 text-muted transition hover:border-accent-fill/60 hover:text-accent-strong"
                  :title="t('audit.openRun', { id: art.run_id })"
                >
                  {{ t('audit.run') }}:{{ art.run_id }}
                </RouterLink>
              </div>
            </div>

            <a
              :href="apiClient.getArtifactContentUrl(art.artifact_id, { download: true })"
              :download="art.filename"
              class="rounded-md border border-edge bg-panel px-2.5 py-1 font-mono text-xs text-body transition hover:border-muted hover:text-heading"
            >
              {{ t('artifacts.download') }}
            </a>
          </li>
        </ul>
      </div>
    </div>

    <slot />

    <!-- Fullscreen Lightbox Modal -->
    <Teleport to="body">
      <div
        v-if="lightboxArtifact"
        class="fixed inset-0 z-50 flex flex-col bg-canvas/92 backdrop-blur-sm"
        role="dialog"
        aria-modal="true"
        :aria-label="lightboxArtifact.filename"
        @click.self="closeLightbox"
      >
        <!-- Top bar -->
        <div class="flex flex-wrap items-center justify-between gap-3 border-b border-line/80 bg-canvas/90 px-4 py-3">
          <div class="min-w-0">
            <div class="flex items-center gap-2">
              <span class="truncate font-mono text-sm font-semibold text-heading">
                {{ lightboxArtifact.filename }}
              </span>
              <span v-if="imageProject" class="truncate text-xs text-accent-strong">
                {{ imageProject.title }} · {{ codeLabel('status', imageProject.status) }}
              </span>
              <span
                v-if="imageArtifacts.length > 1"
                class="rounded bg-subtle px-2 py-0.5 font-mono text-xs text-secondary"
              >
                {{ formatNumber(lightboxIndex + 1) }} / {{ formatNumber(imageArtifacts.length) }}
              </span>
            </div>
            <p v-if="lightboxArtifact.caption" class="mt-0.5 truncate text-xs text-muted">
              {{ lightboxArtifact.caption }}
            </p>
          </div>

          <div class="flex flex-wrap items-center gap-2">
            <RouterLink
              v-if="owner"
              :to="{ name: 'entity-detail', params: { uid: owner } }"
              @click="lightboxArtifactId = null"
              class="rounded-lg border border-accent-fill/40 bg-accent-fill/15 px-3 py-1.5 font-mono text-xs wrap-anywhere text-accent-strong hover:bg-accent-fill/25"
            >
              {{ t('artifacts.owner') }} {{ owner }}
            </RouterLink>
            <PermalinkButton v-if="imageRoute" :to="imageRoute" />
            <a
              :href="apiClient.getArtifactContentUrl(lightboxArtifact.artifact_id, { download: true })"
              :download="lightboxArtifact.filename"
              class="rounded-lg border border-edge bg-panel px-3 py-1.5 font-mono text-xs text-body hover:border-muted hover:text-heading"
            >
              {{ t('artifacts.download') }}
            </a>
            <button
              type="button"
              class="rounded-lg border border-edge bg-panel px-3 py-1.5 font-mono text-xs text-body hover:border-muted hover:text-heading"
              @click="closeLightbox"
            >
              {{ t('common.closeEsc') }}
            </button>
          </div>
        </div>

        <!-- Center image + nav arrows -->
        <div
          class="relative flex flex-1 items-center justify-center overflow-auto p-4"
          @click.self="closeLightbox"
        >
          <button
            v-if="imageArtifacts.length > 1"
            type="button"
            class="absolute left-4 z-10 rounded-full border border-edge bg-panel/90 p-2.5 text-body shadow-lg hover:border-accent-fill/60 hover:text-heading"
            :aria-label="t('artifacts.previous')"
            @click="navigateLightbox(-1)"
          >
            <svg class="h-5 w-5" viewBox="0 0 20 20" fill="currentColor">
              <path
                fill-rule="evenodd"
                d="M12.79 5.23a.75.75 0 01-.02 1.06L8.832 10l3.938 3.71a.75.75 0 11-1.04 1.08l-4.5-4.25a.75.75 0 010-1.08l4.5-4.25a.75.75 0 011.06.02z"
                clip-rule="evenodd"
              />
            </svg>
          </button>

          <img
            :src="apiClient.getArtifactContentUrl(lightboxArtifact.artifact_id)"
            :alt="lightboxArtifact.caption || lightboxArtifact.filename"
            class="max-h-[75vh] max-w-[88vw] rounded-lg border border-line object-contain shadow-2xl"
          />

          <button
            v-if="imageArtifacts.length > 1"
            type="button"
            class="absolute right-4 z-10 rounded-full border border-edge bg-panel/90 p-2.5 text-body shadow-lg hover:border-accent-fill/60 hover:text-heading"
            :aria-label="t('artifacts.next')"
            @click="navigateLightbox(1)"
          >
            <svg class="h-5 w-5" viewBox="0 0 20 20" fill="currentColor">
              <path
                fill-rule="evenodd"
                d="M7.21 14.77a.75.75 0 01.02-1.06L11.168 10 7.23 6.29a.75.75 0 111.04-1.08l4.5 4.25a.75.75 0 010 1.08l-4.5 4.25a.75.75 0 01-1.06-.02z"
                clip-rule="evenodd"
              />
            </svg>
          </button>
        </div>

        <!-- Bottom metadata bar -->
        <div class="flex flex-wrap items-center justify-between gap-2 border-t border-line/80 bg-canvas/90 px-4 py-2.5 font-mono text-[11px] text-muted">
          <div class="flex flex-wrap items-center gap-x-4 gap-y-1">
            <span class="wrap-anywhere">{{ lightboxArtifact.artifact_id }}</span>
            <span>{{ lightboxArtifact.mime_type }}</span>
            <span>{{ formatBytes(lightboxArtifact.size_bytes) }}</span>
            <span v-if="lightboxArtifact.actor">{{ t('artifacts.by') }} {{ lightboxArtifact.actor }}</span>
            <RouterLink
              v-if="lightboxArtifact.run_id"
              :to="{ name: 'audit', query: { run_id: lightboxArtifact.run_id } }"
              class="rounded border border-edge bg-panel px-1.5 py-0.5 text-secondary transition hover:border-accent-fill/60 hover:text-accent-strong"
              :title="t('audit.openRun', { id: lightboxArtifact.run_id })"
              @click="lightboxArtifactId = null"
            >
              {{ t('audit.run') }}:{{ lightboxArtifact.run_id }}
            </RouterLink>
            <span v-if="lightboxArtifact.created_at">{{ formatTimestamp(lightboxArtifact.created_at) }}</span>
          </div>
          <button
            type="button"
            class="rounded border border-edge bg-panel px-2 py-0.5 text-[11px] text-secondary hover:border-accent-fill/50 hover:text-heading"
            :title="lightboxArtifact.sha256"
            @click="copyText(lightboxArtifact.sha256, `lb-sha-${lightboxArtifact.artifact_id}`)"
          >
            {{
              copiedKey === `lb-sha-${lightboxArtifact.artifact_id}`
                ? t('artifacts.copiedHash')
                : `SHA-256: ${shortHash(lightboxArtifact.sha256, 16)}...`
            }}
          </button>
        </div>
      </div>
    </Teleport>
  </section>
</template>
