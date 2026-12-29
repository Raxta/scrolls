<script setup lang="ts">
import { onUnmounted, ref } from 'vue'
import { apiClient } from '../api/client'
import type { DocVersionDiff, EntityDetail } from '../api/types'
import { t, formatNumber } from '../i18n'
import { useRequestError } from '../i18n/errors'

const props = defineProps<{ entity: EntityDetail; from: string; to: string }>()
const diff = ref<DocVersionDiff>()
const error = useRequestError('diff.error')
const loading = ref(false)
const controller = new AbortController()

async function load() {
  if (loading.value) return
  loading.value = true
  error.value = null
  try {
    const page = await apiClient.diffDocVersions(
      props.entity, props.from, props.to, diff.value?.next_offset ?? 0, controller.signal,
    )
    if (controller.signal.aborted) return
    const previous = diff.value
    if (previous) {
      // The server can split a single hunk across pages.
      const last = previous.hunks.at(-1)
      if (last && last.index === page.hunks[0]?.index) {
        last.lines.push(...page.hunks.shift()!.lines)
      }
      page.hunks = previous.hunks.concat(page.hunks)
    }
    diff.value = page
  } catch (err) {
    if (!controller.signal.aborted) error.value = err
  } finally {
    loading.value = false
  }
}

function metadataValue(value: unknown) {
  return typeof value === 'string' && value ? value : JSON.stringify(value)
}

void load()
onUnmounted(() => controller.abort())
</script>

<template>
  <template v-if="diff">
    <div class="space-y-4 p-3 sm:p-4">
      <div v-if="diff.metadata.length">
        <h3 class="mb-2 text-sm font-semibold text-heading">{{ t('diff.metadata') }}</h3>
        <dl class="@container divide-y divide-line rounded-lg border border-line bg-canvas/60 px-3 font-mono text-xs">
          <div v-for="change in diff.metadata" :key="change.field" class="grid gap-1 py-2 @xl:grid-cols-[8rem_1fr_1fr]">
            <dt class="text-secondary">{{ change.field }}</dt>
            <dd class="text-danger">− {{ metadataValue(change.before) }}</dd>
            <dd class="text-success">+ {{ metadataValue(change.after) }}</dd>
          </div>
        </dl>
      </div>
      <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
        <h3 class="text-sm font-semibold text-heading">{{ t('diff.markdown') }}</h3>
        <span class="font-mono text-xs text-success">+{{ formatNumber(diff.added) }} {{ t('diff.added') }}</span>
        <span class="font-mono text-xs text-danger">−{{ formatNumber(diff.removed) }} {{ t('diff.removed') }}</span>
        <span v-if="diff.has_more" role="status" class="text-xs text-warning">
          {{ t('diff.partial', { loaded: diff.next_offset ?? 0, total: diff.total }) }}
        </span>
      </div>
      <p v-if="!diff.total" role="status" class="text-sm text-secondary">
        {{ from === to ? t('diff.same') : t('diff.unchanged') }}
      </p>
    </div>

    <table v-if="diff.total" :aria-label="t('diff.table')" class="w-full table-fixed bg-canvas/60 text-left font-mono text-xs leading-5">
      <thead class="bg-subtle/60 text-muted">
        <tr>
          <th scope="col" class="w-11 py-1 text-right font-normal">{{ t('diff.old') }}</th>
          <th scope="col" class="w-11 py-1 text-right font-normal">{{ t('diff.new') }}</th>
          <th scope="col" class="w-7"><span class="sr-only">{{ t('diff.change') }}</span></th>
          <th scope="col" class="font-normal">{{ t('diff.text') }}</th>
        </tr>
      </thead>
      <tbody v-for="hunk in diff.hunks" :key="hunk.index" class="border-t border-edge">
        <tr
          v-for="(line, idx) in hunk.lines"
          :key="idx"
          class="align-top"
          :class="{
            'bg-success-fill/10 text-success': line.kind === 'add',
            'bg-danger-fill/10 text-danger': line.kind === 'remove',
            'text-secondary': line.kind === 'context',
          }"
        >
          <td class="text-right text-muted select-none">{{ line.old_line }}</td>
          <td class="text-right text-muted select-none">{{ line.new_line }}</td>
          <td class="text-center font-semibold">{{ line.kind === 'add' ? '+' : line.kind === 'remove' ? '−' : '' }}</td>
          <td class="whitespace-pre-wrap wrap-anywhere pr-3">{{ line.text }}</td>
        </tr>
      </tbody>
    </table>
  </template>

  <div v-if="loading || error || diff?.has_more" class="flex flex-wrap items-center gap-3 p-4 text-sm">
    <p v-if="loading" role="status" class="text-muted">{{ t('diff.loading') }}</p>
    <p v-if="error" role="alert" class="text-danger">{{ error }}</p>
    <button
      v-if="error || diff?.has_more"
      type="button"
      :disabled="loading"
      class="rounded-lg border border-edge bg-panel px-3 py-2 text-xs font-medium text-accent-strong hover:border-accent-fill"
      @click="load"
    >
      {{ error ? t('common.retry') : t('diff.more') }}
    </button>
  </div>
</template>
