<script setup lang="ts">
import { computed, nextTick, onMounted, onUnmounted, ref, watch, watchEffect } from 'vue'
import { RouterLink, useRoute, useRouter } from 'vue-router'
import SearchModal from './SearchModal.vue'
import SettingsDialog from './SettingsDialog.vue'
import ValidationBanner from './ValidationBanner.vue'
import { useEventStream, useOnReconnect } from '../composables/useEventStream'
import { useHealth } from '../composables/useHealth'
import { useProjects } from '../composables/useProjects'
import type { AppRouteMeta } from '../router'
import { t, codeLabel, formatNumber } from '../i18n'

const route = useRoute()
const router = useRouter()
const main = ref<HTMLElement>()
const mobileMenuOpen = ref(false)
const openMenuButton = ref<HTMLButtonElement>()
const closeMenuButton = ref<HTMLButtonElement>()
const settingsButton = ref<HTMLButtonElement>()
const retryButton = ref<HTMLButtonElement>()
const settingsOpen = ref(false)
const searchModalOpen = ref(false)

const {
  statusLabel,
  isLive,
  lastEvent,
  eventCount,
  start: startStream,
  reconnect: reconnectStream,
} = useEventStream()

const { validationErrorCount, health, refresh: refreshHealth } = useHealth()
const {
  projects,
  error: projectError,
  loading: projectsLoading,
  refresh: refreshProjects,
  selectedProjectId,
  selectedProject,
  selectProject,
} = useProjects()

onMounted(() => {
  startStream()
  window.addEventListener('resize', syncMenuLayout)
})
onUnmounted(() => window.removeEventListener('resize', syncMenuLayout))
useOnReconnect(refreshProjects)
useOnReconnect(refreshHealth)

// Move focus to the previous control before Vue removes Retry.
watch(isLive, live => {
  if (live && document.activeElement === retryButton.value) settingsButton.value?.focus()
})

// On short screens the main pane can keep a scroll offset across routes.
watch(() => route.path, () => main.value?.scrollTo(0, 0))

// Wait for the initial route so another tab's stored project cannot overwrite this entry.
watch([() => route.fullPath, selectedProjectId], ([, project]) => {
  if (route.name && project) history.replaceState({ ...history.state, project }, '')
}, { immediate: true })

const currentTitle = computed(() => {
  const meta = route.meta as Partial<AppRouteMeta>
  return meta.title ? t(meta.title) : 'Scrolls'
})

watchEffect(() => {
  if (!route.name || route.name === 'entity-detail' || route.name === 'epic-detail') return
  const id = route.params.viewId
  document.title = [id, currentTitle.value, 'Scrolls'].filter(Boolean).join(' — ')
})

const currentSection = computed(() => {
  const meta = route.meta as Partial<AppRouteMeta>
  return meta.section ?? 'dashboard'
})

interface NavItem {
  name: string
  label: string
  section: AppRouteMeta['section']
  badge?: number
  badgeTone?: 'neutral' | 'warning'
}

const navItems = computed<NavItem[]>(() => [
  {
    name: 'dashboard',
    label: t('nav.dashboard'),
    section: 'dashboard',
  },
  {
    name: 'tickets',
    label: t('nav.tickets'),
    section: 'tickets',
    badge: selectedProject.value?.open_tickets,
    badgeTone: 'neutral',
  },
  {
    name: 'epics',
    label: t('nav.epics'),
    section: 'epics',
  },
  {
    name: 'adrs',
    label: t('nav.adrs'),
    section: 'adrs',
    badge: selectedProject.value?.adr_count,
    badgeTone: 'neutral',
  },
  {
    name: 'docs',
    label: t('nav.docs'),
    section: 'docs',
    badge: selectedProject.value?.doc_count,
    badgeTone: 'neutral',
  },
  {
    name: 'collection',
    label: t('nav.collections'),
    section: 'collections',
  },
  {
    name: 'audit',
    label: t('nav.audit'),
    section: 'audit',
    badge: validationErrorCount.value > 0 ? validationErrorCount.value : undefined,
    badgeTone: validationErrorCount.value > 0 ? 'warning' : 'neutral',
  },
])

function onProjectChange(event: Event): void {
  const target = event.target as HTMLSelectElement
  if (route.name === 'tickets') {
    void router.push({ name: 'tickets', query: { project: target.value } })
    return
  }
  selectProject(target.value)
  if (route.name === 'collection') {
    void router.push({ name: 'collection', params: { project: target.value, viewId: '' } })
  } else if (route.name === 'audit' && route.query.tab === 'links') {
    void router.replace({ query: { ...route.query, project: target.value, cursor: undefined } })
  } else if (route.name === 'entity-detail') {
    void router.push({ name: 'dashboard' })
  } else if (route.name === 'epic-detail') {
    void router.push({ name: 'epics' })
  } else if (route.name === 'docs' || route.name === 'adrs') {
    void router.push({ name: route.name, query: { project: target.value } })
  }
}

async function openMobileMenu() {
  mobileMenuOpen.value = true
  await nextTick()
  closeMenuButton.value?.focus()
}

async function closeMobileMenu() {
  if (!mobileMenuOpen.value) return
  mobileMenuOpen.value = false
  await nextTick()
  if (!settingsOpen.value) openMenuButton.value?.focus()
}

function syncMenuLayout(): void {
  if (mobileMenuOpen.value && !openMenuButton.value?.offsetWidth) {
    mobileMenuOpen.value = false
  }
}

function wrapMenuFocus(event: KeyboardEvent): void {
  if (!mobileMenuOpen.value) return
  // Retry appears after Settings only when the stream is disconnected.
  const panel = event.currentTarget as HTMLElement
  const controls = panel.querySelectorAll<HTMLElement>('a[href], button:enabled, select:enabled')
  const first = controls[0]
  const last = controls[controls.length - 1]
  if (event.target === (event.shiftKey ? first : last)) {
    event.preventDefault()
    const target = event.shiftKey ? last : first
    target.focus()
  }
}

function closeSettings() {
  settingsOpen.value = false
  if (openMenuButton.value?.offsetWidth) openMenuButton.value.focus()
  else settingsButton.value?.focus()
}
</script>

<template>
  <div class="flex h-dvh overflow-clip bg-canvas text-body">
    <!-- Mobile backdrop -->
    <div
      v-if="mobileMenuOpen"
      class="fixed inset-0 z-30 bg-overlay/60 backdrop-blur-xs lg:hidden"
      @click="closeMobileMenu"
    />

    <!-- Sidebar -->
    <aside
      @keydown.esc="closeMobileMenu"
      @keydown.tab="wrapMenuFocus"
      :class="[
        'fixed inset-y-0 start-0 z-40 flex w-64 max-w-full shrink-0 flex-col border-e border-line/90 bg-panel/95 wrap-anywhere transition-transform duration-200 lg:static lg:translate-x-0',
        mobileMenuOpen ? 'translate-x-0' : 'max-lg:invisible -translate-x-full rtl:max-lg:translate-x-full',
      ]"
    >
      <!-- Brand -->
      <div class="flex h-14 items-center justify-between border-b border-line/80 px-4">
        <RouterLink
          :to="{ name: 'dashboard' }"
          class="flex items-center gap-2.5 text-heading"
          @click="closeMobileMenu"
        >
          <span
            class="flex h-8 w-8 items-center justify-center rounded-lg bg-accent-fill/20 font-mono text-sm font-bold text-accent ring-1 ring-inset ring-accent-fill/30"
          >
            S
          </span>
          <div class="leading-tight">
            <div class="text-sm font-semibold tracking-tight text-heading">Scrolls</div>
            <div class="font-mono text-[10px] uppercase tracking-wider text-muted">
              {{ t('nav.readOnly') }}
            </div>
          </div>
        </RouterLink>

        <button
          ref="closeMenuButton"
          type="button"
          class="rounded-md p-1.5 text-muted hover:bg-subtle hover:text-body lg:hidden"
          :aria-label="t('nav.close')"
          @click="closeMobileMenu"
        >
          <svg class="h-5 w-5" viewBox="0 0 20 20" fill="currentColor">
            <path
              d="M6.28 5.22a.75.75 0 00-1.06 1.06L8.94 10l-3.72 3.72a.75.75 0 101.06 1.06L10 11.06l3.72 3.72a.75.75 0 101.06-1.06L11.06 10l3.72-3.72a.75.75 0 00-1.06-1.06L10 8.94 6.28 5.22z"
            />
          </svg>
        </button>
      </div>

      <!-- Project Switcher -->
      <div class="border-b border-line/80 p-3">
        <label
          for="project-switcher"
          class="mb-1.5 block font-mono text-[10px] font-medium uppercase tracking-wider text-muted"
        >
          {{ t('type.project') }}
        </label>
        <select
          id="project-switcher"
          :value="selectedProjectId"
          :disabled="projects.length === 0"
          class="w-full rounded-lg border border-edge/80 bg-canvas/90 px-2.5 py-2 text-sm text-body transition focus:border-focus focus:ring-2 focus:ring-accent-fill/20 disabled:opacity-60"
          @change="onProjectChange"
        >
          <option v-if="projects.length === 0" value="">
            {{ projectsLoading ? t('projects.loading') : projectError ? t('projects.unavailable') : t('projects.empty') }}
          </option>
          <option v-for="proj in projects" :key="proj.project_id" :value="proj.project_id">
            {{ proj.title || proj.project_id }} ({{ proj.project_id }})
          </option>
        </select>

        <div
          v-if="selectedProject"
          class="mt-2 flex items-center justify-between px-0.5 text-[11px] text-muted"
        >
          <span class="truncate font-mono">{{ selectedProject.project_id }}</span>
          <span
            class="rounded-full border border-edge bg-subtle/80 px-1.5 py-0.5 font-mono text-[10px] uppercase text-secondary"
          >
            {{ codeLabel('status', selectedProject.status) }}
          </span>
        </div>
      </div>

      <!-- Navigation -->
      <nav class="flex-1 space-y-1 overflow-y-auto p-3" :aria-label="t('nav.primary')">
        <RouterLink
          v-for="item in navItems"
          :key="item.name"
          :to="item.name === 'collection'
            ? (selectedProjectId ? { name: 'collection', params: { project: selectedProjectId, viewId: '' } } : '/')
            : { name: item.name }"
          :class="[
            'group flex items-center justify-between rounded-lg px-3 py-2 text-sm font-medium transition',
            currentSection === item.section
              ? 'bg-accent-fill/15 text-accent-strong ring-1 ring-inset ring-accent-fill/25'
              : 'text-secondary hover:bg-subtle/70 hover:text-heading',
          ]"
          @click="closeMobileMenu"
        >
          <span class="flex items-center gap-2.5">
            <!-- Dashboard -->
            <svg
              v-if="item.section === 'dashboard'"
              class="h-4 w-4 shrink-0 opacity-80"
              viewBox="0 0 20 20"
              fill="currentColor"
              aria-hidden="true"
            >
              <path
                d="M2.5 4.5A2 2 0 014.5 2.5h3a2 2 0 012 2v3a2 2 0 01-2 2h-3a2 2 0 01-2-2v-3zm8 0a2 2 0 012-2h3a2 2 0 012 2v1a2 2 0 01-2 2h-3a2 2 0 01-2-2v-1zm0 5.5a2 2 0 012-2h3a2 2 0 012 2v5.5a2 2 0 01-2 2h-3a2 2 0 01-2-2V10zm-8 2.5a2 2 0 012-2h3a2 2 0 012 2v3a2 2 0 01-2 2h-3a2 2 0 01-2-2v-3z"
              />
            </svg>
            <!-- Tickets -->
            <svg
              v-else-if="item.section === 'tickets'"
              class="h-4 w-4 shrink-0 opacity-80"
              viewBox="0 0 20 20"
              fill="currentColor"
              aria-hidden="true"
            >
              <path
                fill-rule="evenodd"
                d="M4.5 3A1.5 1.5 0 003 4.5v11A1.5 1.5 0 004.5 17h11a1.5 1.5 0 001.5-1.5v-11A1.5 1.5 0 0015.5 3h-11zm2.25 4.25a.75.75 0 000 1.5h6.5a.75.75 0 000-1.5h-6.5zm0 3.5a.75.75 0 000 1.5h4.5a.75.75 0 000-1.5h-4.5z"
                clip-rule="evenodd"
              />
            </svg>
            <svg
              v-else-if="item.section === 'epics'"
              class="h-4 w-4 shrink-0 opacity-80"
              viewBox="0 0 20 20"
              fill="none"
              stroke="currentColor"
              stroke-width="1.6"
              stroke-linejoin="round"
              aria-hidden="true"
            >
              <path d="m10 2 8 4-8 4-8-4 8-4Zm-8 8 8 4 8-4M2 14l8 4 8-4" />
            </svg>
            <!-- ADRs -->
            <svg
              v-else-if="item.section === 'adrs'"
              class="h-4 w-4 shrink-0 opacity-80"
              viewBox="0 0 20 20"
              fill="currentColor"
              aria-hidden="true"
            >
              <path
                d="M10 2a.75.75 0 01.75.75v1.5h3.5a.75.75 0 01.67.415l1.5 3a.75.75 0 010 .67l-1.5 3a.75.75 0 01-.67.415h-3.5v4.5h3.25a.75.75 0 010 1.5h-8a.75.75 0 010-1.5h3.25v-4.5H5.75a.75.75 0 01-.67-.415l-1.5-3a.75.75 0 010-.67l1.5-3a.75.75 0 01.67-.415h3.5v-1.5A.75.75 0 0110 2z"
              />
            </svg>
            <!-- Docs -->
            <svg
              v-else-if="item.section === 'docs'"
              class="h-4 w-4 shrink-0 opacity-80"
              viewBox="0 0 20 20"
              fill="currentColor"
              aria-hidden="true"
            >
              <path
                fill-rule="evenodd"
                d="M4.5 2A1.5 1.5 0 003 3.5v13A1.5 1.5 0 004.5 18h11a1.5 1.5 0 001.5-1.5V7.621a1.5 1.5 0 00-.44-1.06l-4.12-4.122A1.5 1.5 0 0011.378 2H4.5zm2.25 8.5a.75.75 0 000 1.5h6.5a.75.75 0 000-1.5h-6.5zm0 3a.75.75 0 000 1.5h6.5a.75.75 0 000-1.5h-6.5z"
                clip-rule="evenodd"
              />
            </svg>
            <svg v-else-if="item.section === 'collections'" class="h-4 w-4 shrink-0 opacity-80" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
              <path d="M2 2h7v7H2zm9 0h7v7h-7zM2 11h7v7H2zm9 0h7v7h-7z" />
            </svg>
            <!-- Audit & Health -->
            <svg
              v-else
              class="h-4 w-4 shrink-0 opacity-80"
              viewBox="0 0 20 20"
              fill="currentColor"
              aria-hidden="true"
            >
              <path
                fill-rule="evenodd"
                d="M2.5 10a.75.75 0 01.75-.75h2.29l1.52-3.42a.75.75 0 011.39.06l2.37 6.32 1.48-3.45a.75.75 0 01.69-.46h3.76a.75.75 0 010 1.5h-3.27l-2.06 4.8a.75.75 0 01-1.39-.04L7.66 8.21 6.69 10.4a.75.75 0 01-.69.45H3.25A.75.75 0 012.5 10z"
                clip-rule="evenodd"
              />
            </svg>
            <span>{{ item.label }}</span>
          </span>

          <span
            v-if="item.badge !== undefined"
            :class="[
              'rounded-full px-2 py-0.5 font-mono text-[11px] font-semibold',
              item.badgeTone === 'warning'
                ? 'bg-warning-fill/20 text-warning ring-1 ring-inset ring-warning-fill/40'
                : 'bg-subtle text-secondary',
            ]"
          >
            {{ formatNumber(item.badge) }}
          </span>
        </RouterLink>
        <button
          ref="settingsButton"
          type="button"
          aria-haspopup="dialog"
          class="flex w-full items-center gap-2.5 rounded-lg px-3 py-2 text-sm font-medium text-secondary transition hover:bg-subtle/70 hover:text-heading"
          @click="closeMobileMenu(); settingsOpen = true"
        >
          <svg class="size-4 shrink-0 opacity-80" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.6" stroke-linecap="round" aria-hidden="true">
            <path d="M3 6h2m4 0h8M3 14h8m4 0h2" />
            <circle cx="7" cy="6" r="2" />
            <circle cx="13" cy="14" r="2" />
          </svg>
          {{ t('nav.settings') }}
        </button>
      </nav>

      <!-- SSE Connection Status Footer -->
      <div class="shrink-0 border-t border-line/80 p-3">
        <div
          class="flex items-center justify-between rounded-lg border border-line bg-canvas/80 px-3 py-2"
        >
          <div class="flex items-center gap-2">
            <span class="relative flex h-2.5 w-2.5">
              <span
                :class="[
                  'absolute inline-flex h-full w-full animate-ping rounded-full opacity-75',
                  isLive ? 'bg-success-fill' : 'bg-warning-fill',
                ]"
              />
              <span
                :class="[
                  'relative inline-flex h-2.5 w-2.5 rounded-full',
                  isLive ? 'bg-success-fill' : 'bg-warning-fill',
                ]"
              />
            </span>
            <span
              :class="[
                'font-mono text-xs font-semibold',
                isLive ? 'text-success' : 'text-warning',
              ]"
            >
              {{ statusLabel }}
            </span>
          </div>

          <button
            v-if="!isLive"
            ref="retryButton"
            type="button"
            class="rounded px-1.5 py-0.5 font-mono text-[10px] text-secondary hover:bg-subtle hover:text-heading"
            @click="reconnectStream"
          >
            {{ t('common.retry') }}
          </button>
          <span v-else class="font-mono text-[10px] text-muted" :title="lastEvent?.type ?? t('stream.connected')">
            {{ t('count.events', { count: eventCount }) }}
          </span>
        </div>

        <div v-if="health" class="mt-2 flex items-center justify-between px-1 font-mono text-[10px] text-muted">
          <span>{{ t('count.entities', { count: health.total_entities }) }}</span>
          <span>{{ t('count.artifacts', { count: health.total_artifacts }) }}</span>
        </div>
      </div>
    </aside>

    <!-- Main Column -->
    <div :inert="mobileMenuOpen" class="flex min-w-0 flex-1 flex-col">
      <!-- Global Disk Validation Errors Banner -->
      <ValidationBanner />

      <!-- Top Header -->
      <header
        class="flex min-h-14 shrink-0 flex-wrap items-center justify-between gap-2 border-b border-line/80 bg-canvas/90 px-4 py-1 lg:px-6"
      >
        <div class="flex min-w-[min(8rem,100%)] flex-1 items-center gap-3">
          <button
            ref="openMenuButton"
            type="button"
            class="rounded-md p-1.5 text-muted hover:bg-subtle hover:text-body lg:hidden"
            :aria-label="t('nav.open')"
            :aria-expanded="mobileMenuOpen"
            @click="openMobileMenu"
          >
            <svg class="h-5 w-5" viewBox="0 0 20 20" fill="currentColor">
              <path
                fill-rule="evenodd"
                d="M2 4.75A.75.75 0 012.75 4h14.5a.75.75 0 010 1.5H2.75A.75.75 0 012 4.75zm0 5A.75.75 0 012.75 9h14.5a.75.75 0 010 1.5H2.75A.75.75 0 012 9.75zm0 5a.75.75 0 012.75-.75h14.5a.75.75 0 010 1.5H2.75a.75.75 0 01-.75-.75z"
                clip-rule="evenodd"
              />
            </svg>
          </button>

          <div class="min-w-0 sm:flex sm:items-center sm:gap-3">
            <h1 class="truncate text-base font-semibold tracking-tight text-heading">
              {{ currentTitle }}
            </h1>
            <span
              v-if="selectedProject"
              class="block truncate text-xs text-secondary sm:rounded-md sm:border sm:border-line sm:bg-panel sm:px-2 sm:py-0.5"
            >
              {{ selectedProject.title || selectedProject.project_id }} · {{ codeLabel('status', selectedProject.status) }}
            </span>
          </div>
        </div>

        <div class="flex flex-wrap items-center gap-3">
          <button
            type="button"
            class="inline-flex items-center gap-2 rounded-lg border border-line bg-panel/90 px-2.5 py-1.5 text-xs text-muted transition hover:border-edge hover:bg-subtle/80 hover:text-body"
            :aria-label="t('search.open')"
            @click="searchModalOpen = true"
          >
            <svg class="h-3.5 w-3.5 shrink-0" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
              <path
                fill-rule="evenodd"
                d="M9 3.5a5.5 5.5 0 100 11 5.5 5.5 0 000-11zM2 9a7 7 0 1112.452 4.391l3.328 3.329a.75.75 0 11-1.06 1.06l-3.329-3.328A7 7 0 012 9z"
                clip-rule="evenodd"
              />
            </svg>
            <span class="hidden sm:inline">{{ t('search.short') }}</span>
            <kbd
              class="hidden rounded border border-edge bg-canvas px-1.5 py-0.5 font-mono text-[10px] whitespace-nowrap text-muted sm:inline"
            >
              Ctrl K
            </kbd>
          </button>

          <div
            class="flex items-center gap-1.5 rounded-full border border-line bg-panel/90 px-2.5 py-1 font-mono text-xs"
          >
            <span
              :class="[
                'h-2 w-2 rounded-full',
                isLive ? 'bg-success-fill' : 'bg-warning-fill',
              ]"
            />
            <span :class="isLive ? 'text-success' : 'text-warning'">
              {{ statusLabel }}
            </span>
          </div>
        </div>
      </header>

      <!-- Route Content -->
      <main ref="main" class="min-h-0 flex-1 overflow-auto p-4 lg:p-6">
        <div v-if="projectError" role="alert" class="mb-4 rounded-xl border border-danger-fill/40 bg-danger-fill/10 p-4 text-sm wrap-anywhere text-danger">
          {{ projectError }}
          <button type="button" class="ms-2 underline" @click="refreshProjects">{{ t('common.retry') }}</button>
        </div>
        <slot />
      </main>
    </div>

    <!-- Global Ctrl+K / Cmd+K Search Modal -->
    <SearchModal v-model:open="searchModalOpen" />
    <SettingsDialog v-if="settingsOpen" @close="closeSettings" />
  </div>
</template>
