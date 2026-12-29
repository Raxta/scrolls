<script setup lang="ts">
import type { EpicSummary } from '../api/types'
import { t, formatPercent } from '../i18n'

defineProps<{ epic: EpicSummary }>()
</script>

<template>
  <div class="min-w-0 text-xs tabular-nums">
    <p v-if="epic.progress === null" class="text-muted">{{ t('epics.noProgress') }}</p>
    <template v-else>
      <div class="flex justify-between gap-3 font-medium">
        <span class="text-body">{{ t('epics.ratio', { done: epic.done, total: epic.total - epic.canceled }) }}</span>
        <span class="text-secondary">{{ formatPercent(epic.progress) }}</span>
      </div>
      <div
        role="progressbar"
        :aria-label="t('epics.progress', { id: epic.id })"
        :aria-valuenow="epic.progress * 100"
        class="mt-1.5 h-1.5 overflow-hidden rounded-full bg-subtle"
      >
        <div
          :class="['h-full rounded-full', epic.progress === 1 ? 'bg-success-fill' : 'bg-accent-fill']"
          :style="{ width: `${epic.progress * 100}%` }"
        />
      </div>
    </template>
  </div>
</template>
