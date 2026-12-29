<script setup lang="ts">
import { useProjects } from '../composables/useProjects'
import { t } from '../i18n'

const { projects, loading, error, refresh } = useProjects()
const endpoint = location.origin + '/mcp/harness'
</script>

<template>
  <section v-if="!error" class="rounded-xl border border-line bg-panel/50 p-6 text-sm text-muted">
    <p v-if="loading">{{ t('projects.loading') }}</p>
    <p v-else-if="projects.length">{{ t('projects.select') }}</p>
    <div v-else class="mx-auto max-w-lg space-y-3 text-center wrap-anywhere">
      <h2 class="text-lg font-semibold text-heading">{{ t('projects.empty') }}</h2>
      <p>{{ t('projects.connect') }}</p>
      <code class="block rounded-lg bg-canvas p-2 text-body">{{ endpoint }}</code>
      <p>{{ t('projects.help') }}</p>
      <button type="button" class="rounded-lg border border-edge bg-panel px-3 py-2 text-body hover:bg-subtle" @click="refresh">
        {{ t('common.refresh') }}
      </button>
    </div>
  </section>
</template>
