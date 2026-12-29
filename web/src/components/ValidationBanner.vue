<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import { useHealth } from '../composables/useHealth'
import { t } from '../i18n'

const { validationErrors, validationErrorCount } = useHealth()

const firstError = computed(() => validationErrors.value[0] ?? null)

const summaryText = computed(() => t('count.invalid', { count: validationErrorCount.value }))
</script>

<template>
  <div
    v-if="validationErrorCount > 0"
    role="alert"
    aria-live="polite"
    class="max-h-[25dvh] shrink-0 overflow-auto border-b border-warning-fill/40 bg-warning-fill/15 px-4 py-2.5 text-warning backdrop-blur-sm lg:px-6"
  >
    <div class="flex flex-wrap items-center justify-between gap-3">
      <div class="flex min-w-0 items-center gap-3">
        <span
          class="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg border border-warning-fill/40 bg-warning-fill/20 text-warning"
          aria-hidden="true"
        >
          <svg class="h-4 w-4" viewBox="0 0 20 20" fill="currentColor">
            <path
              fill-rule="evenodd"
              d="M8.485 2.495c.673-1.167 2.357-1.167 3.03 0l6.28 10.875c.673 1.167-.17 2.625-1.516 2.625H3.72c-1.347 0-2.189-1.458-1.515-2.625L8.485 2.495zM10 5a.75.75 0 01.75.75v3.5a.75.75 0 01-1.5 0v-3.5A.75.75 0 0110 5zm0 9a1 1 0 100-2 1 1 0 000 2z"
              clip-rule="evenodd"
            />
          </svg>
        </span>
        <div class="min-w-0">
          <p class="text-sm font-semibold text-warning">
            {{ summaryText }}
          </p>
          <p v-if="firstError" class="truncate font-mono text-xs text-warning">
            {{ firstError.file_path }} — {{ firstError.error_code }}: {{ firstError.message }}
          </p>
        </div>
      </div>

      <RouterLink
        :to="{ name: 'audit', query: { tab: 'health' } }"
        class="inline-flex shrink-0 items-center gap-1.5 rounded-lg border border-warning-fill/40 bg-warning-fill/20 px-3 py-1.5 text-xs font-semibold text-warning transition hover:bg-warning-fill/30"
      >
        <span>{{ t('health.open') }}</span>
        <svg class="h-3.5 w-3.5" viewBox="0 0 20 20" fill="currentColor" aria-hidden="true">
          <path
            fill-rule="evenodd"
            d="M3 10a.75.75 0 01.75-.75h10.638L10.23 5.29a.75.75 0 111.04-1.08l5.5 5.25a.75.75 0 010 1.08l-5.5 5.25a.75.75 0 11-1.04-1.08l4.158-3.96H3.75A.75.75 0 013 10z"
            clip-rule="evenodd"
          />
        </svg>
      </RouterLink>
    </div>
  </div>
</template>
