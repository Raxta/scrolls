<script setup lang="ts">
import { computed } from 'vue'
import { useRoute } from 'vue-router'
import type { LinkOccurrence } from '../api/types'
import { t, codeLabel } from '../i18n'

const props = defineProps<{ links?: LinkOccurrence[] }>()
const route = useRoute()
const source = computed(() => route.query.section === 'frontmatter'
  ? props.links?.find((link) => link.section === 'frontmatter' &&
    String(link.line) === route.query.line && String(link.col) === route.query.col)
  : undefined)
</script>

<template>
  <p
    v-if="source"
    :data-source="`${source.line}-${source.col}`"
    class="rounded-lg border border-warning-fill/40 bg-warning-fill/10 p-3 font-mono text-sm wrap-anywhere text-warning"
  >
    {{ t('section.frontmatter') }} · {{ t('common.position', { line: source.line ?? '—', col: source.col ?? '—' }) }} · {{ codeLabel('kind', source.kind) }} → {{ source.raw }}
  </p>
</template>
