<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import { parseEntityUid } from '../utils/entity'
import { t } from '../i18n'

const props = defineProps<{ owner?: string; sources?: string[] }>()
const via = computed(() => props.sources?.filter((uid) => uid !== props.owner))
</script>

<template>
  <div v-if="owner || via?.length" class="mt-1 flex flex-wrap items-baseline gap-x-1.5 text-xs wrap-anywhere text-muted">
    <template v-if="owner">
      {{ t('common.owner') }}
      <RouterLink :to="{ name: 'entity-detail', params: { uid: owner } }" class="font-mono text-accent hover:underline">
        {{ owner }}
      </RouterLink>
    </template>
    <template v-if="via?.length">
      {{ t('epics.via') }}
      <RouterLink
        v-for="uid in via"
        :key="uid"
        :to="{ name: 'entity-detail', params: { uid } }"
        class="font-mono text-accent hover:underline"
        :title="uid"
      >
        {{ parseEntityUid(uid).localId }}
      </RouterLink>
    </template>
  </div>
</template>
