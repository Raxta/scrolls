<script setup lang="ts">
import { computed } from 'vue'
import { useRouter } from 'vue-router'
import type { LinkOccurrence } from '../api/types'
import { renderMarkdown } from '../utils/markdown'

const props = defineProps<{
  content: string
  links?: LinkOccurrence[]
  firstLine?: number
  headingIds?: Map<number, string>
  compact?: boolean
  snapshot?: boolean
}>()

const router = useRouter()
const renderedHtml = computed(() => renderMarkdown(
  props.content, props.links ?? [], (target) => router.resolve(target).href, props.firstLine, props.headingIds, props.snapshot,
))

function handleContentClick(event: MouseEvent) {
  if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey || event.button !== 0) return
  const anchor = (event.target as HTMLElement).closest<HTMLAnchorElement>('a[data-source]')
  if (!anchor) return
  event.preventDefault()
  // Restore the exact occurrence after Back, even if images shifted the page.
  history.replaceState({ ...history.state, source: anchor.dataset.source }, '')
  void router.push(anchor.getAttribute('href')!)
}
</script>

<template>
  <div
    :class="['markdown-body', { 'markdown-body--compact': compact }]"
    @click="handleContentClick"
    v-html="renderedHtml"
  />
</template>
