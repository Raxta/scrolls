<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { useBrowserPreferences, useProjectPreferences } from '../composables/usePreferences'
import { useProjects } from '../composables/useProjects'
import { changeBoardDefault } from '../composables/useTicketBoard'
import { t } from '../i18n'

defineEmits<{ close: [] }>()
const dialog = ref<HTMLDialogElement>()
onMounted(() => dialog.value?.showModal())

const browser = useBrowserPreferences()
const { selectedProject } = useProjects()
const project = computed(() => selectedProject.value?.project_id)
const preferences = computed(() => project.value ? useProjectPreferences(project.value) : undefined)
const theme = computed({
  get: () => browser.settings.value.theme,
  set: theme => browser.update({ theme }),
})
const language = computed({
  get: () => browser.settings.value.language,
  set: language => browser.update({ language }),
})
const view = computed({
  get: () => preferences.value?.settings.value.view,
  set: view => {
    if (project.value && view) changeBoardDefault(project.value, view)
  },
})
</script>

<template>
  <dialog
    ref="dialog"
    aria-labelledby="settings-title"
    class="m-auto w-md max-w-[calc(100%-2rem)] rounded-xl border border-line bg-canvas text-sm wrap-anywhere text-body shadow-xl backdrop:bg-overlay/60 [&_select]:min-w-0"
    @keydown.stop
    @close="$emit('close')"
  >
    <div class="flex flex-wrap items-center justify-between gap-3 border-b border-line bg-panel px-4 py-3 sm:px-5">
      <h2 id="settings-title" class="text-lg font-semibold text-heading">{{ t('nav.settings') }}</h2>
      <button
        type="button"
        :title="t('common.closeEsc')"
        class="rounded-lg border border-edge bg-canvas px-3 py-1.5 text-xs font-medium hover:bg-subtle"
        @click="dialog?.close()"
      >
        {{ t('common.close') }}
      </button>
    </div>

    <section class="space-y-3 border-b border-line p-4 sm:p-5" aria-labelledby="browser-title">
      <h3 id="browser-title" class="font-semibold text-heading">{{ t('settings.browser') }}</h3>
      <div class="grid gap-3 sm:grid-cols-2">
        <label class="grid gap-1.5 text-xs text-secondary">
          {{ t('settings.theme') }}
          <select v-model="theme" class="rounded-lg border border-edge bg-canvas px-2 py-2 text-sm text-body">
            <option value="system">{{ t('settings.system') }}</option>
            <option value="light">{{ t('settings.light') }}</option>
            <option value="dark">{{ t('settings.dark') }}</option>
          </select>
        </label>
        <label class="grid gap-1.5 text-xs text-secondary">
          {{ t('settings.language') }}
          <select v-model="language" class="rounded-lg border border-edge bg-canvas px-2 py-2 text-sm text-body">
            <option value="browser">{{ t('settings.browserLanguage') }}</option>
            <option value="ru">{{ t('settings.russian') }}</option>
            <option value="en">{{ t('settings.english') }}</option>
          </select>
        </label>
      </div>
      <p v-if="!browser.persistent.value" role="alert" class="text-xs text-warning">{{ t('settings.temporary') }}</p>
      <button type="button" class="py-1 text-xs font-medium text-accent hover:underline" @click="browser.reset">
        {{ t('settings.resetBrowser') }}
      </button>
    </section>

    <section v-if="project && preferences" class="space-y-3 p-4 sm:p-5" aria-labelledby="project-title">
      <h3 id="project-title" class="font-semibold wrap-anywhere text-heading">{{ t('settings.project', { project }) }}</h3>
      <label class="grid gap-1.5 text-xs text-secondary">
        {{ t('settings.view') }}
        <select v-model="view" aria-describedby="view-hint" class="rounded-lg border border-edge bg-canvas px-2 py-2 text-sm text-body">
          <option value="table">{{ t('tickets.table') }}</option>
          <option value="kanban">{{ t('tickets.kanban') }}</option>
        </select>
      </label>
      <p id="view-hint" class="text-xs text-muted">{{ t('settings.viewHint') }}</p>
      <p v-if="!preferences.persistent.value" role="alert" class="text-xs text-warning">{{ t('settings.temporary') }}</p>
      <button type="button" class="py-1 text-xs font-medium text-accent hover:underline" @click="changeBoardDefault(project, null)">
        {{ t('settings.resetProject') }}
      </button>
    </section>
    <p v-else class="p-4 text-muted sm:p-5">{{ t('projects.none') }}</p>
  </dialog>
</template>
