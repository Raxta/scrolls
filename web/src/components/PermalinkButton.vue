<script setup lang="ts">
import { ref, watch } from 'vue'
import { useRoute, useRouter, type RouteLocationRaw } from 'vue-router'
import { t } from '../i18n'

const props = defineProps<{ to?: RouteLocationRaw }>()
const router = useRouter()
const route = useRoute()
const copied = ref(false)

watch([() => props.to, () => route.fullPath], () => { copied.value = false })

async function copyLink() {
  const path = props.to ? router.resolve(props.to).href : route.fullPath
  const url = new URL(path, window.location.origin).href
  try {
    await navigator.clipboard.writeText(url)
    copied.value = true
  } catch {
    window.prompt(t('common.permalink'), url)
  }
}
</script>

<template>
  <button
    type="button"
    class="rounded-lg border border-edge bg-panel px-3 py-1.5 font-mono text-xs text-body hover:border-accent-fill hover:text-heading"
    @click="copyLink"
  >
    {{ t(copied ? 'common.copied' : 'common.copyLink') }}
  </button>
</template>
