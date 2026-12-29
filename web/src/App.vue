<script setup lang="ts">
import { onMounted, onUnmounted, watchEffect } from 'vue'
import { RouterView } from 'vue-router'
import AppShell from './components/AppShell.vue'
import { useBrowserPreferences } from './composables/usePreferences'
import { locale, refreshBrowserLocale } from './i18n'

watchEffect(() => { document.documentElement.lang = locale.value })
onMounted(() => window.addEventListener('languagechange', refreshBrowserLocale))
onUnmounted(() => window.removeEventListener('languagechange', refreshBrowserLocale))

const { settings } = useBrowserPreferences()
const systemTheme = matchMedia('(prefers-color-scheme: dark)')

watchEffect((onCleanup) => {
  const { theme } = settings.value
  const root = document.documentElement
  if (theme !== 'system') {
    root.dataset.theme = theme
    return
  }
  function followSystem() {
    root.dataset.theme = systemTheme.matches ? 'dark' : 'light'
  }
  followSystem()
  systemTheme.addEventListener('change', followSystem)
  onCleanup(() => systemTheme.removeEventListener('change', followSystem))
})
</script>

<template>
  <AppShell>
    <RouterView />
  </AppShell>
</template>
