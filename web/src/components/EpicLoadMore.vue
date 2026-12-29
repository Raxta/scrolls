<script setup lang="ts">
import type { EpicPage } from '../api/types'
import { formatNumber } from '../i18n'

defineProps<{ page: EpicPage<unknown>; label: string; loading: boolean }>()
defineEmits<{ more: [] }>()
</script>

<template>
  <button
    v-if="page.next_cursor"
    type="button"
    :disabled="loading"
    class="mt-3 w-full rounded-lg border border-edge bg-canvas/60 px-3 py-2 text-xs font-medium text-accent-strong hover:bg-subtle disabled:opacity-60"
    @click="$emit('more')"
  >
    {{ label }} ({{ formatNumber(page.items.length) }} / {{ formatNumber(page.total) }})
  </button>
</template>
