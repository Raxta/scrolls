<script setup lang="ts">
import { computed } from 'vue'
import { RouterLink } from 'vue-router'
import type { LinkType, ResolvedLink } from '../api/types'
import { entityTypeBadgeClass, parseEntityUid, statusBadgeClass } from '../utils/entity'
import { t, codeLabel, formatNumber } from '../i18n'

const props = defineProps<{
  outgoingLinks: ResolvedLink[]
  incomingLinks: ResolvedLink[]
}>()

function isUnresolvedDependency(link: ResolvedLink, direction: 'outgoing' | 'incoming'): boolean {
  if (direction !== 'outgoing' || link.link_type !== 'depends_on') {
    return false
  }
  return link.broken || (link.status || '').toLowerCase() !== 'done'
}

const unresolvedDepsCount = computed(
  () =>
    props.outgoingLinks.filter((link) => isUnresolvedDependency(link, 'outgoing')).length,
)

const brokenCount = computed(
  () =>
    props.outgoingLinks.filter((l) => l.broken).length +
    props.incomingLinks.filter((l) => l.broken).length,
)

function linkTypeBadgeClass(type: LinkType): string {
  switch (type) {
    case 'depends_on':
      return 'border-warning-fill/30 bg-warning-fill/10 text-warning'
    case 'related_adr':
      return 'border-adr-fill/30 bg-adr-fill/10 text-adr'
    case 'supersedes':
      return 'border-info-fill/30 bg-info-fill/10 text-info'
    case 'mentions':
    default:
      return 'border-edge bg-subtle/80 text-secondary'
  }
}

function displayUid(uid: string): string {
  return parseEntityUid(uid).localId || uid
}
</script>

<template>
  <section class="rounded-xl border border-line bg-panel/60 p-4">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h3 class="font-mono text-xs font-semibold uppercase tracking-wider text-secondary">
        {{ t('links.heading') }}
      </h3>
      <div class="flex items-center gap-1.5">
        <span
          v-if="unresolvedDepsCount > 0"
          class="rounded-full border border-warning-fill/40 bg-warning-fill/15 px-2 py-0.5 font-mono text-[10px] font-semibold text-warning"
          :title="t('links.dependencies')"
        >
          {{ t('links.blocking', { count: unresolvedDepsCount }) }}
        </span>
        <span
          v-if="brokenCount > 0"
          class="rounded-full border border-danger-fill/40 bg-danger-fill/15 px-2 py-0.5 font-mono text-[10px] font-semibold text-danger"
          :title="t('links.brokenTitle')"
        >
          {{ t('links.brokenCount', { count: brokenCount }) }}
        </span>
      </div>
    </div>

    <!-- Outgoing links -->
    <div class="mt-4">
      <div class="mb-2 flex items-center justify-between text-[11px] font-medium text-muted">
        <span>{{ t('links.outgoing') }}</span>
        <span class="font-mono text-muted">{{ formatNumber(outgoingLinks.length) }}</span>
      </div>

      <p v-if="outgoingLinks.length === 0" class="text-xs text-muted">
        {{ t('links.noOutgoing') }}
      </p>

      <ul v-else class="space-y-2">
        <li
          v-for="(link, idx) in outgoingLinks"
          :key="`out-${link.link_type}-${link.target_uid}-${idx}`"
          :class="[
            'rounded-lg border p-2.5 transition',
            link.broken
              ? 'border-danger-fill/45 bg-danger-fill/10'
              : isUnresolvedDependency(link, 'outgoing')
                ? 'border-warning-fill/45 bg-warning-fill/10'
                : 'border-line bg-canvas/60 hover:border-edge',
          ]"
        >
          <div class="flex flex-wrap items-center justify-between gap-1.5">
            <span
              :class="[
                'rounded border px-1.5 py-0.5 font-mono text-[10px]',
                linkTypeBadgeClass(link.link_type),
              ]"
            >
              {{ codeLabel('kind', link.link_type) }}
            </span>

            <div class="flex items-center gap-1">
              <span
                v-if="link.broken"
                class="rounded border border-danger-fill/40 bg-danger-fill/20 px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase text-danger"
              >
                {{ t('links.broken') }}
              </span>
              <span
                v-else-if="isUnresolvedDependency(link, 'outgoing')"
                class="rounded border border-warning-fill/40 bg-warning-fill/20 px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase text-warning"
              >
                {{ t('links.unresolved') }}
              </span>
              <span
                v-if="link.status"
                :class="[
                  'rounded border px-1.5 py-0.5 font-mono text-[10px] uppercase',
                  statusBadgeClass(link.status),
                ]"
              >
                {{ codeLabel('status', link.status) }}
              </span>
            </div>
          </div>

          <div class="mt-1.5">
            <div v-if="link.broken" class="font-mono text-xs text-danger break-all">
              {{ displayUid(link.target_uid) }}
              <span class="block text-[10px] text-danger">{{ link.target_uid }}</span>
            </div>
            <RouterLink
              v-else
              :to="{ name: 'entity-detail', params: { uid: link.target_uid } }"
              class="group block"
            >
              <div class="flex items-center gap-1.5">
                <span
                  v-if="link.type"
                  :class="[
                    'rounded border px-1 py-0.2 font-mono text-[9px] uppercase',
                    entityTypeBadgeClass(link.type),
                  ]"
                >
                  {{ codeLabel('type', link.type) }}
                </span>
                <span
                  class="font-mono text-xs font-semibold wrap-anywhere text-accent group-hover:text-accent-strong group-hover:underline"
                >
                  {{ displayUid(link.target_uid) }}
                </span>
              </div>
              <p v-if="link.title" class="mt-0.5 line-clamp-2 text-xs text-secondary">
                {{ link.title }}
              </p>
            </RouterLink>
          </div>
        </li>
      </ul>
    </div>

    <!-- Incoming links -->
    <div class="mt-5 border-t border-line/80 pt-4">
      <div class="mb-2 flex items-center justify-between text-[11px] font-medium text-muted">
        <span>{{ t('links.incoming') }}</span>
        <span class="font-mono text-muted">{{ formatNumber(incomingLinks.length) }}</span>
      </div>

      <p v-if="incomingLinks.length === 0" class="text-xs text-muted">
        {{ t('links.noIncoming') }}
      </p>

      <ul v-else class="space-y-2">
        <li
          v-for="(link, idx) in incomingLinks"
          :key="`in-${link.link_type}-${link.source_uid}-${idx}`"
          :class="[
            'rounded-lg border p-2.5 transition',
            link.broken
              ? 'border-danger-fill/45 bg-danger-fill/10'
              : 'border-line bg-canvas/60 hover:border-edge',
          ]"
        >
          <div class="flex flex-wrap items-center justify-between gap-1.5">
            <span
              :class="[
                'rounded border px-1.5 py-0.5 font-mono text-[10px]',
                linkTypeBadgeClass(link.link_type),
              ]"
            >
              {{ codeLabel('kind', link.link_type) }}
            </span>

            <div class="flex items-center gap-1">
              <span
                v-if="link.broken"
                class="rounded border border-danger-fill/40 bg-danger-fill/20 px-1.5 py-0.5 font-mono text-[10px] font-semibold uppercase text-danger"
              >
                {{ t('links.broken') }}
              </span>
              <span
                v-if="link.status"
                :class="[
                  'rounded border px-1.5 py-0.5 font-mono text-[10px] uppercase',
                  statusBadgeClass(link.status),
                ]"
              >
                {{ codeLabel('status', link.status) }}
              </span>
            </div>
          </div>

          <div class="mt-1.5">
            <div v-if="link.broken" class="font-mono text-xs text-danger break-all">
              {{ displayUid(link.source_uid) }}
              <span class="block text-[10px] text-danger">{{ link.source_uid }}</span>
            </div>
            <RouterLink
              v-else
              :to="{ name: 'entity-detail', params: { uid: link.source_uid } }"
              class="group block"
            >
              <div class="flex items-center gap-1.5">
                <span
                  v-if="link.type"
                  :class="[
                    'rounded border px-1 py-0.2 font-mono text-[9px] uppercase',
                    entityTypeBadgeClass(link.type),
                  ]"
                >
                  {{ codeLabel('type', link.type) }}
                </span>
                <span
                  class="font-mono text-xs font-semibold wrap-anywhere text-accent group-hover:text-accent-strong group-hover:underline"
                >
                  {{ displayUid(link.source_uid) }}
                </span>
              </div>
              <p v-if="link.title" class="mt-0.5 line-clamp-2 text-xs text-secondary">
                {{ link.title }}
              </p>
            </RouterLink>
          </div>
        </li>
      </ul>
    </div>
  </section>
</template>
