<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import type { EntitySummary } from '../api/types'
import { statusBadgeClass } from '../utils/entity'
import { t, codeLabel, formatNumber } from '../i18n'

const props = defineProps<{
  docs: EntitySummary[]
  selectedUid: string
}>()

const emit = defineEmits<{
  select: [doc: EntitySummary]
}>()

interface TreeNode {
  path: string
  name: string
  children: TreeNode[]
  doc?: EntitySummary
}

interface FlatTreeItem {
  key: string
  node: TreeNode
  depth: number
  isFolder: boolean
  isExpanded: boolean
  docCount: number
}

const filterQuery = ref('')
const collapsedPaths = ref<Set<string>>(new Set())

function getDocSegments(localId: string): string[] {
  const normalized = localId.replace(/^\/+|\/+$/g, '')
  const withoutPrefix = normalized.startsWith('docs/')
    ? normalized.slice('docs/'.length)
    : normalized
  const parts = withoutPrefix.split('/').filter(Boolean)
  return parts.length > 0 ? parts : [normalized || 'untitled']
}

function countDocs(node: TreeNode): number {
  let total = node.doc ? 1 : 0
  for (const child of node.children) {
    total += countDocs(child)
  }
  return total
}

function sortTreeNodes(nodes: TreeNode[]): void {
  nodes.sort((a, b) => {
    const aIsFolder = a.children.length > 0
    const bIsFolder = b.children.length > 0
    if (aIsFolder !== bIsFolder) {
      return aIsFolder ? -1 : 1
    }
    return a.name.localeCompare(b.name)
  })
  for (const node of nodes) {
    if (node.children.length > 0) {
      sortTreeNodes(node.children)
    }
  }
}

const filteredDocs = computed<EntitySummary[]>(() => {
  const q = filterQuery.value.trim().toLowerCase()
  if (!q) {
    return props.docs
  }
  return props.docs.filter((doc) => {
    const hay = `${doc.local_id} ${doc.title} ${doc.tags.join(' ')}`.toLowerCase()
    return hay.includes(q)
  })
})

const treeRoots = computed<TreeNode[]>(() => {
  const roots: TreeNode[] = []
  const nodeByPath = new Map<string, TreeNode>()

  for (const doc of filteredDocs.value) {
    const segments = getDocSegments(doc.local_id)
    let parentChildren = roots
    let accPath = ''

    for (let i = 0; i < segments.length; i++) {
      const seg = segments[i]
      accPath = accPath ? `${accPath}/${seg}` : seg
      let node = nodeByPath.get(accPath)
      if (!node) {
        node = {
          path: accPath,
          name: seg,
          children: [],
        }
        nodeByPath.set(accPath, node)
        parentChildren.push(node)
      }
      if (i === segments.length - 1) {
        node.doc = doc
      }
      parentChildren = node.children
    }
  }

  sortTreeNodes(roots)
  return roots
})

const visibleItems = computed<FlatTreeItem[]>(() => {
  const items: FlatTreeItem[] = []
  const isFiltering = filterQuery.value.trim().length > 0

  function walk(nodes: TreeNode[], depth: number): void {
    for (const node of nodes) {
      const isFolder = node.children.length > 0
      const isExpanded = isFolder && (isFiltering || !collapsedPaths.value.has(node.path))
      items.push({
        key: `${isFolder ? 'dir' : 'doc'}:${node.path}`,
        node,
        depth,
        isFolder,
        isExpanded,
        docCount: countDocs(node),
      })
      if (isFolder && isExpanded) {
        walk(node.children, depth + 1)
      }
    }
  }

  walk(treeRoots.value, 0)
  return items
})

function toggleFolder(path: string): void {
  const next = new Set(collapsedPaths.value)
  if (next.has(path)) {
    next.delete(path)
  } else {
    next.add(path)
  }
  collapsedPaths.value = next
}

function handleNodeClick(item: FlatTreeItem): void {
  if (item.isFolder && !item.node.doc) {
    toggleFolder(item.node.path)
    return
  }
  if (item.node.doc) {
    emit('select', item.node.doc)
  }
}

// Auto-expand ancestor folders when the selected document changes.
watch(
  () => props.selectedUid,
  (uid) => {
    if (!uid) {
      return
    }
    const active = props.docs.find((d) => d.uid === uid)
    if (!active) {
      return
    }
    const segments = getDocSegments(active.local_id)
    if (segments.length <= 1) {
      return
    }
    let changed = false
    const next = new Set(collapsedPaths.value)
    let accPath = ''
    for (let i = 0; i < segments.length - 1; i++) {
      accPath = accPath ? `${accPath}/${segments[i]}` : segments[i]
      if (next.delete(accPath)) {
        changed = true
      }
    }
    if (changed) {
      collapsedPaths.value = next
    }
  },
  { immediate: true },
)
</script>

<template>
  <aside class="flex flex-col rounded-xl border border-line bg-panel/60">
    <!-- Tree Header & Filter -->
    <div class="border-b border-line/80 p-3">
      <div class="mb-2 flex items-center justify-between">
        <span class="font-mono text-[11px] font-semibold uppercase tracking-wider text-secondary">
          docs/
        </span>
        <span class="rounded-full bg-subtle px-2 py-0.5 font-mono text-[10px] text-muted">
          {{ formatNumber(filteredDocs.length) }}
        </span>
      </div>
      <input
        v-model="filterQuery"
        type="search"
        :placeholder="t('docs.filter')"
        :aria-label="t('docs.filterLabel')"
        class="w-full rounded-lg border border-edge/80 bg-canvas px-2.5 py-1.5 text-xs text-body placeholder-muted transition focus:border-focus"
      />
    </div>

    <!-- Tree Nodes -->
    <nav class="overflow-y-auto p-2" :aria-label="t('docs.tree')">
      <p v-if="visibleItems.length === 0" class="px-2 py-4 text-center text-xs text-muted">
        {{ docs.length === 0 ? t('docs.none') : t('docs.noMatches') }}
      </p>

      <ul v-else class="space-y-0.5">
        <li v-for="item in visibleItems" :key="item.key">
          <div
            :style="{ paddingLeft: `${item.depth * 14 + 6}px` }"
            :class="[
              'group flex items-center gap-1.5 rounded-lg py-1.5 pr-2 text-xs transition',
              item.node.doc && item.node.doc.uid === selectedUid
                ? 'bg-accent-fill/15 text-accent-strong ring-1 ring-inset ring-accent-fill/30'
                : 'text-secondary hover:bg-subtle/70 hover:text-heading',
            ]"
          >
            <!-- Folder Chevron -->
            <button
              v-if="item.isFolder"
              type="button"
              class="flex h-4 w-4 shrink-0 items-center justify-center rounded text-muted hover:bg-edge/70 hover:text-body"
              :aria-expanded="item.isExpanded"
              :aria-label="t(item.isExpanded ? 'common.collapseItem' : 'common.expandItem', { name: item.node.name })"
              @click.stop="toggleFolder(item.node.path)"
            >
              <svg
                :class="['h-3 w-3 transition-transform', item.isExpanded ? 'rotate-90' : '']"
                viewBox="0 0 20 20"
                fill="currentColor"
                aria-hidden="true"
              >
                <path
                  fill-rule="evenodd"
                  d="M7.21 14.77a.75.75 0 01.02-1.06L11.168 10 7.23 6.29a.75.75 0 111.04-1.08l4.5 4.25a.75.75 0 010 1.08l-4.5 4.25a.75.75 0 01-1.06-.02z"
                  clip-rule="evenodd"
                />
              </svg>
            </button>
            <span v-else class="w-4 shrink-0" />

            <!-- Folder / File Icon + Label -->
            <button
              type="button"
              class="flex min-w-0 flex-1 items-center gap-1.5 text-left"
              @click="handleNodeClick(item)"
            >
              <!-- Folder Icon -->
              <svg
                v-if="item.isFolder"
                class="h-3.5 w-3.5 shrink-0 text-warning"
                viewBox="0 0 20 20"
                fill="currentColor"
                aria-hidden="true"
              >
                <path
                  d="M3.75 3A1.75 1.75 0 002 4.75v3.26a3.235 3.235 0 011.75-.51h12.5c.644 0 1.245.188 1.75.51V6.75A1.75 1.75 0 0016.25 5h-4.836a.25.25 0 01-.177-.073L9.823 3.513A1.75 1.75 0 008.586 3H3.75zM3.75 9A1.75 1.75 0 002 10.75v4.5c0 .966.784 1.75 1.75 1.75h12.5A1.75 1.75 0 0018 15.25v-4.5A1.75 1.75 0 0016.25 9H3.75z"
                />
              </svg>
              <!-- Doc Icon -->
              <svg
                v-else
                class="h-3.5 w-3.5 shrink-0 text-doc"
                viewBox="0 0 20 20"
                fill="currentColor"
                aria-hidden="true"
              >
                <path
                  fill-rule="evenodd"
                  d="M4.5 2A1.5 1.5 0 003 3.5v13A1.5 1.5 0 004.5 18h11a1.5 1.5 0 001.5-1.5V7.621a1.5 1.5 0 00-.44-1.06l-4.12-4.122A1.5 1.5 0 0011.378 2H4.5zm2.25 8.5a.75.75 0 000 1.5h6.5a.75.75 0 000-1.5h-6.5zm0 3a.75.75 0 000 1.5h6.5a.75.75 0 000-1.5h-6.5z"
                  clip-rule="evenodd"
                />
              </svg>

              <span
                :class="[
                  'truncate',
                  item.isFolder ? 'font-mono font-medium text-body' : 'font-medium',
                ]"
                :title="item.node.doc ? `${item.node.doc.title} (${item.node.doc.local_id})` : item.node.path"
              >
                {{ item.node.doc ? item.node.doc.title || item.node.name : item.node.name }}
              </span>
            </button>

            <!-- Folder count or non-active doc status dot -->
            <span
              v-if="item.isFolder"
              class="shrink-0 font-mono text-[10px] text-muted"
            >
              {{ formatNumber(item.docCount) }}
            </span>
            <span
              v-else-if="item.node.doc && item.node.doc.status !== 'active'"
              :class="[
                'shrink-0 rounded border px-1 py-0.5 font-mono text-[9px] uppercase',
                statusBadgeClass(item.node.doc.status),
              ]"
            >
              {{ codeLabel('status', item.node.doc.status) }}
            </span>
          </div>
        </li>
      </ul>
    </nav>
  </aside>
</template>
