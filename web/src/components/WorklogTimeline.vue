<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import type { ArtifactMeta, LinkOccurrence } from '../api/types'
import { parseEntityUid, parseWorklogEntries } from '../utils/entity'
import MarkdownViewer from './MarkdownViewer.vue'
import { t, formatTimestamp, formatNumber } from '../i18n'

const props = defineProps<{
  worklogRaw: string
  worklogLine: number
  headingIds?: Map<number, string>
  links?: LinkOccurrence[]
  artifacts: ArtifactMeta[]
}>()

const parsed = computed(() => parseWorklogEntries(props.worklogRaw, props.worklogLine + 1))
const entries = computed(() => {
  const grouped = new Map<number, LinkOccurrence[]>()
  for (const link of props.links ?? []) {
    if (link.section !== 'worklog') continue
    if (!grouped.has(link.worklog_idx)) grouped.set(link.worklog_idx, [])
    grouped.get(link.worklog_idx)!.push(link)
  }
  return parsed.value.entries.map((entry, index) => {
    const links = grouped.get(index) ?? []
    const artifacts = new Set<string>()
    for (const link of links) {
      if (link.target_type === 'artifact' && link.target_uid && !link.reason && !link.broken) {
        artifacts.add(link.target_uid)
      }
    }
    return { ...entry, links, artifacts }
  })
})

const artifactById = computed(() => {
  const map = new Map<string, ArtifactMeta>()
  for (const art of props.artifacts) {
    map.set(art.artifact_id, art)
  }
  return map
})

function artifactLabel(artifactId: string): string {
  const found = artifactById.value.get(artifactId)
  return found ? `${found.filename} (${artifactId})` : artifactId
}
</script>

<template>
  <section :id="headingIds?.get(worklogLine)" class="rounded-xl border border-line bg-panel/60 p-5">
    <div class="flex items-center justify-between gap-3 border-b border-line/80 pb-3">
      <div class="flex items-center gap-2">
        <h3 class="text-sm font-semibold text-heading">{{ t('worklog.title') }}</h3>
        <span
          class="rounded-full border border-edge bg-subtle px-2 py-0.5 font-mono text-[11px] text-secondary"
        >
          {{ formatNumber(parsed.entries.length) }}
        </span>
      </div>
      <span class="font-mono text-[11px] text-muted">{{ t('worklog.description') }}</span>
    </div>

    <div
      v-if="parsed.entries.length === 0 && !parsed.fallbackRaw"
      class="mt-4 rounded-lg border border-dashed border-line bg-canvas/40 px-4 py-6 text-center text-xs text-muted"
    >
      {{ t('worklog.empty') }}
    </div>

    <div v-else class="mt-4 space-y-4">
      <div
        v-if="parsed.fallbackRaw.trim()"
        class="rounded-lg border border-line bg-canvas/50 p-4"
      >
        <MarkdownViewer
          :content="parsed.fallbackRaw"
          :links="links"
          :first-line="worklogLine + 1"
          :heading-ids="headingIds"
          compact
        />
      </div>

      <ol v-if="parsed.entries.length > 0" class="relative space-y-4 border-l border-line pl-5">
        <li
          v-for="(entry, idx) in entries"
          :id="headingIds?.get(entry.headerLine)"
          :key="`${entry.timestamp}-${entry.runId}-${idx}`"
          class="relative"
        >
          <!-- Timeline dot -->
          <span
            class="absolute -left-[25px] top-2.5 flex h-2.5 w-2.5 rounded-full border-2 border-panel bg-accent-fill ring-2 ring-accent-fill/20"
            aria-hidden="true"
          />

          <div class="rounded-lg border border-line/90 bg-canvas/70 p-3.5">
            <!-- Entry header -->
            <div class="flex flex-wrap items-center justify-between gap-2 border-b border-line/70 pb-2">
              <div class="flex flex-wrap items-center gap-2">
                <span
                  class="rounded border border-accent-fill/30 bg-accent-fill/15 px-2 py-0.5 font-mono text-[11px] font-semibold text-accent-strong"
                >
                  {{ entry.actor }}
                </span>
                <RouterLink
                  v-if="entry.runId"
                  :to="{ name: 'audit', query: { run_id: entry.runId } }"
                  class="rounded border border-edge/80 bg-panel px-1.5 py-0.5 font-mono text-[11px] text-secondary transition hover:border-accent-fill/60 hover:bg-accent-fill/15 hover:text-accent-strong"
                  :title="t('audit.openRun', { id: entry.runId })"
                >
                  {{ t('audit.run') }}:{{ entry.runId }}
                </RouterLink>
              </div>
              <time
                :datetime="entry.timestamp"
                :title="entry.timestamp"
                class="font-mono text-[11px] text-muted"
              >
                {{ formatTimestamp(entry.timestamp) }}
              </time>
            </div>

            <!-- Entry body -->
            <div class="mt-2.5">
              <MarkdownViewer
                :content="entry.body"
                :links="entry.links"
                :first-line="entry.headerLine + 1"
                :heading-ids="headingIds"
                compact
              />
            </div>

            <!-- Quick artifact references -->
            <div
              v-if="entry.artifacts.size > 0"
              class="mt-3 flex flex-wrap items-center gap-1.5 border-t border-line/70 pt-2.5"
            >
              <span class="font-mono text-[10px] uppercase tracking-wider text-muted">
                {{ t('worklog.references') }}:
              </span>
              <RouterLink
                v-for="uid in entry.artifacts"
                :key="uid"
                :to="{ name: 'entity-detail', params: { uid } }"
                class="inline-flex max-w-full items-center gap-1 rounded-md border border-success-fill/30 bg-success-fill/10 px-2 py-0.5 font-mono text-[11px] wrap-anywhere text-success transition hover:border-success-fill/60 hover:bg-success-fill/20"
              >
                <span>{{ artifactLabel(parseEntityUid(uid).localId) }}</span>
              </RouterLink>
            </div>
          </div>
        </li>
      </ol>
    </div>
  </section>
</template>
