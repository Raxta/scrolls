<script setup lang="ts">
import { RouterLink } from 'vue-router'
import { entityTypeBadgeClass } from '../utils/entity'

defineProps<{ epicId: string; projectId: string; title?: string }>()
</script>

<template>
  <RouterLink
    :to="{ name: 'epic-detail', params: { epicId }, query: { project: projectId } }"
    :title="title"
    :class="[
      'inline-flex shrink-0 items-center gap-1 rounded border px-1.5 py-0.5 font-mono text-[11px] font-medium hover:underline',
      entityTypeBadgeClass('epic'),
    ]"
  >
    <svg class="size-3" viewBox="0 0 20 20" fill="none" stroke="currentColor" stroke-width="1.7" aria-hidden="true">
      <path d="m10 2 8 4-8 4-8-4 8-4Zm-8 8 8 4 8-4M2 14l8 4 8-4" />
    </svg>
    {{ epicId }}
  </RouterLink>
</template>
