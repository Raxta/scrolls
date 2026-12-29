<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import { formatNumber, formatTimestamp, t } from '../i18n'

type Outcome = 'passed' | 'failed' | 'partial' | 'skipped'
interface VerificationRun {
  tested_commit: string
  covered_commits: string[]
  outcome: Outcome
  worktree: 'clean' | 'dirty'
  scope: string
  actor: string
  recorded_at: string
  run_id: string
  artifact_id?: string
}

interface TicketGit {
  verification?: {
    state: Outcome | 'no_record' | 'stale' | 'dirty'
    needs_verification: boolean
    current_run?: number
    commits: { commit_id: string, active: boolean, last_run?: number }[]
  }
  verifications?: VerificationRun[]
}

const props = defineProps<{ project: string, frontmatter: TicketGit }>()
const summary = computed(() => props.frontmatter.verification)
const runs = computed(() => props.frontmatter.verifications ?? [])
const current = computed(() => summary.value?.current_run == null ? undefined : runs.value[summary.value.current_run])

function result(run?: VerificationRun) {
  if (!run) return t('verification.no_record')
  const outcome = t(`verification.${run.outcome}`)
  return run.worktree === 'dirty' ? outcome + ' · ' + t('verification.dirty') : outcome
}
</script>

<template>
  <section
    v-if="summary"
    :aria-label="t('verification.title')"
    class="rounded-xl border border-line bg-panel/60 p-5 text-xs text-secondary wrap-anywhere"
  >
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h3 class="text-sm font-semibold text-heading">{{ t('verification.title') }}</h3>
      <span :class="summary.needs_verification ? 'text-warning' : 'text-success'">
        {{ summary.needs_verification ? t('verification.needed') : t('verification.passed') }}
      </span>
    </div>
    <p v-if="current" class="mt-2">
      <strong v-if="summary.needs_verification">{{ result(current) }} · </strong>
      <code>{{ current.scope }}</code>
      <span class="block font-mono text-muted">{{ current.tested_commit }}</span>
    </p>
    <p v-else class="mt-2 text-muted">{{ t(`verification.${summary.state}`) }}</p>
    <ul class="mt-3 divide-y divide-line border-y border-line">
      <li
        v-for="link in summary.commits" :key="link.commit_id"
        class="flex flex-wrap justify-between gap-2 py-2"
      >
        <code :class="{ 'text-muted line-through': !link.active }">{{ link.commit_id }}</code>
        <span>
          <span v-if="!link.active">{{ t('verification.replaced') }} · </span>
          {{ result(link.last_run == null ? undefined : runs[link.last_run]) }}
        </span>
      </li>
    </ul>
    <details v-if="runs.length" class="mt-3">
      <summary class="cursor-pointer text-heading">{{ t('verification.history') }} · {{ formatNumber(runs.length) }}</summary>
      <ol class="mt-2 space-y-2">
        <li v-for="(run, index) in runs" :key="index" class="space-y-1 rounded-lg bg-canvas/70 p-3">
          <div class="flex flex-wrap justify-between gap-2">
            <strong>{{ result(run) }}</strong>
            <span v-if="summary.current_run === index" class="text-accent-strong">{{ t('verification.current') }}</span>
          </div>
          <div class="text-muted">
            <time :datetime="run.recorded_at">{{ formatTimestamp(run.recorded_at) }}</time>
            · {{ run.actor }} ·
            <RouterLink :to="{ name: 'audit', query: { run_id: run.run_id } }" class="underline">{{ run.run_id }}</RouterLink>
          </div>
          <code class="block whitespace-pre-wrap">{{ run.scope }}</code>
          <div>{{ t('verification.tested') }} · <code>{{ run.tested_commit }}</code></div>
          <div>{{ t('verification.covered') }} · <code>{{ run.covered_commits.join(', ') }}</code></div>
          <RouterLink
            v-if="run.artifact_id"
            :to="{ name: 'entity-detail', params: { uid: `${project}:artifact:${run.artifact_id}` } }"
            class="inline-block text-accent-strong underline"
          >{{ t('verification.evidence') }} · {{ run.artifact_id }}</RouterLink>
        </li>
      </ol>
    </details>
  </section>
</template>
