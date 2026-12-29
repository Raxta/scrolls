import MarkdownIt from 'markdown-it'
import type {
  ADRStatus,
  GalleryArtifact,
  EntitySummary,
  TicketPriority,
  TicketStatus,
} from '../api/types'

export const ADR_STATUSES: readonly ADRStatus[] = [
  'proposed',
  'accepted',
  'rejected',
  'superseded',
] as const

export interface AdrChainLinks {
  supersedes: string[]
  supersededBy: string[]
}

export function buildAdrChainMap(allAdrs: readonly EntitySummary[]): {
  linksByUid: Record<string, AdrChainLinks>
  adrByLocalId: Record<string, EntitySummary>
} {
  const adrByLocalId: Record<string, EntitySummary> = {}
  const supersedesMap = new Map<string, Set<string>>()
  const supersededByMap = new Map<string, Set<string>>()

  for (const adr of allAdrs) {
    adrByLocalId[adr.local_id] = adr
    supersedesMap.set(adr.local_id, new Set())
    supersededByMap.set(adr.local_id, new Set())
  }

  for (const adr of allAdrs) {
    const fm = parseFrontmatter(adr.frontmatter_json)
    const rawSupersedes = typeof fm.supersedes === 'string' ? fm.supersedes.trim() : ''
    const rawSupersededBy = typeof fm.superseded_by === 'string' ? fm.superseded_by.trim() : ''

    if (rawSupersedes) {
      supersedesMap.get(adr.local_id)?.add(rawSupersedes)
      supersededByMap.get(rawSupersedes)?.add(adr.local_id)
    }
    if (rawSupersededBy) {
      supersededByMap.get(adr.local_id)?.add(rawSupersededBy)
      supersedesMap.get(rawSupersededBy)?.add(adr.local_id)
    }
  }

  const linksByUid: Record<string, AdrChainLinks> = {}
  for (const adr of allAdrs) {
    linksByUid[adr.uid] = {
      supersedes: Array.from(supersedesMap.get(adr.local_id) ?? []).sort(compareAdrLocalId),
      supersededBy: Array.from(supersededByMap.get(adr.local_id) ?? []).sort(compareAdrLocalId),
    }
  }

  return { linksByUid, adrByLocalId }
}

export function compareAdrLocalId(a: string, b: string): number {
  const ma = a.match(/^ADR-(\d+)$/i)
  const mb = b.match(/^ADR-(\d+)$/i)
  if (ma && mb) {
    return Number(ma[1]) - Number(mb[1])
  }
  return a.localeCompare(b)
}

export interface MarkdownHeading {
  line: number
  level: number
  text: string
  id: string
}

export function stripInlineMarkdown(text: string): string {
  return text
    .replace(/!\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/\[([^\]]+)\]\([^)]*\)/g, '$1')
    .replace(/`([^`]+)`/g, '$1')
    .replace(/(\*\*|__)(.*?)\1/g, '$2')
    .replace(/(\*|_)(.*?)\1/g, '$2')
    .replace(/~~(.*?)~~/g, '$1')
    .trim()
}

export function slugifyHeading(text: string): string {
  const cleaned = stripInlineMarkdown(text)
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\s-]/gu, '')
    .trim()
    .replace(/\s+/g, '-')
    .replace(/-+/g, '-')
  return cleaned || 'section'
}

export function createHeadingSlugger(): (text: string) => string {
  const counts = new Map<string, number>()
  return (text: string): string => {
    const base = slugifyHeading(text)
    let slug = base
    while (counts.has(slug)) {
      const count = counts.get(base) ?? 1
      slug = `${base}-${count}`
      counts.set(base, count + 1)
    }
    counts.set(slug, 1)
    return slug
  }
}

const headingParser = new MarkdownIt({ html: false })

export function extractMarkdownHeadings(
  mdBody: string,
  options?: { minLevel?: number; maxLevel?: number },
): MarkdownHeading[] {
  const minLevel = options?.minLevel ?? 2
  const maxLevel = options?.maxLevel ?? 3
  const norm = normalizeLF(mdBody || '')
  if (!norm) {
    return []
  }

  const tokens = headingParser.parse(norm, {})
  const nextSlug = createHeadingSlugger()
  const headings: MarkdownHeading[] = []

  for (const [i, token] of tokens.entries()) {
    if (token.type !== 'heading_open') {
      continue
    }
    const level = Number(token.tag.slice(1))
    const raw = tokens[i + 1]?.content ?? ''
    const id = nextSlug(raw)
    const text = stripInlineMarkdown(raw)
    if (level >= minLevel && level <= maxLevel && text) {
      headings.push({ level, text, id, line: (token.map?.[0] ?? 0) + 1 })
    }
  }

  return headings
}

export interface SnippetSegment {
  text: string
  highlighted: boolean
}

export function parseHighlightedSnippet(snippet?: string | null): SnippetSegment[] {
  if (!snippet) {
    return []
  }
  const segments: SnippetSegment[] = []
  const re = /<mark>([\s\S]*?)<\/mark>/gi
  let lastIndex = 0
  for (const match of snippet.matchAll(re)) {
    const idx = match.index ?? 0
    if (idx > lastIndex) {
      segments.push({ text: snippet.slice(lastIndex, idx), highlighted: false })
    }
    if (match[1]) {
      segments.push({ text: match[1], highlighted: true })
    }
    lastIndex = idx + match[0].length
  }
  if (lastIndex < snippet.length) {
    segments.push({ text: snippet.slice(lastIndex), highlighted: false })
  }
  return segments
}

export const TICKET_STATUSES: readonly TicketStatus[] = [
  'backlog',
  'ready',
  'in_progress',
  'blocked',
  'review',
  'done',
  'canceled',
] as const

export const TICKET_PRIORITIES: readonly TicketPriority[] = [
  'critical',
  'high',
  'medium',
  'low',
] as const

export interface TicketDependencyInfo {
  dependsOn: string[]
  unresolvedDeps: string[]
  isBlockedByDeps: boolean
}

export function parseFrontmatter(frontmatterJson?: string | null): Record<string, unknown> {
  if (!frontmatterJson) {
    return {}
  }
  try {
    const parsed = JSON.parse(frontmatterJson)
    return parsed && typeof parsed === 'object' ? (parsed as Record<string, unknown>) : {}
  } catch {
    return {}
  }
}

export function extractDependsOn(frontmatterJson?: string | null): string[] {
  const fm = parseFrontmatter(frontmatterJson)
  const raw = fm.depends_on
  if (!Array.isArray(raw)) {
    return []
  }
  const seen = new Set<string>()
  const deps: string[] = []
  for (const item of raw) {
    if (typeof item === 'string') {
      const trimmed = item.trim()
      if (trimmed && !seen.has(trimmed)) {
        seen.add(trimmed)
        deps.push(trimmed)
      }
    }
  }
  return deps
}

export function buildTicketDependencyMap(
  allProjectTickets: readonly EntitySummary[],
): Record<string, TicketDependencyInfo> {
  const statusByLocalId = new Map<string, string>()
  for (const ticket of allProjectTickets) {
    statusByLocalId.set(ticket.local_id, ticket.status)
  }

  const map: Record<string, TicketDependencyInfo> = {}
  for (const ticket of allProjectTickets) {
    const dependsOn = extractDependsOn(ticket.frontmatter_json)
    const unresolvedDeps = dependsOn.filter((depId) => {
      const depStatus = statusByLocalId.get(depId)
      return depStatus !== 'done'
    })
    map[ticket.uid] = {
      dependsOn,
      unresolvedDeps,
      isBlockedByDeps: !isClosedTicket(ticket.status) && unresolvedDeps.length > 0,
    }
  }
  return map
}

export function isClosedTicket(status: string): boolean {
  return status === 'done' || status === 'canceled'
}

export function matchesTicketStatus(
  ticket: EntitySummary,
  status: string,
  closedSince: number | null,
): boolean {
  if (status === 'open') return !isClosedTicket(ticket.status)
  if (status !== 'all' && ticket.status !== status) return false
  if (closedSince === null || !isClosedTicket(ticket.status)) return true

  // Imports and older servers can lack a recorded status transition.
  const closedAt = Date.parse(ticket.closed_at ?? ticket.updated_at)
  return !Number.isFinite(closedAt) || closedAt >= closedSince
}

export function ticketStatusDotClass(status?: string): string {
  switch ((status || '').toLowerCase()) {
    case 'done':
      return 'bg-success-fill'
    case 'in_progress':
      return 'bg-accent-fill'
    case 'review':
      return 'bg-review-fill'
    case 'ready':
      return 'bg-info-fill'
    case 'blocked':
      return 'bg-danger-fill'
    case 'canceled':
      return 'bg-canceled'
    case 'backlog':
    default:
      return 'bg-backlog'
  }
}

export interface ParsedWorklogEntry {
  headerLine: number
  timestamp: string
  actor: string
  runId: string
  body: string
}

export interface SplitTicketBodyResult {
  worklogLine: number
  description: string
  worklogRaw: string
  hasWorklog: boolean
}

export interface ParsedWorklogResult {
  entries: ParsedWorklogEntry[]
  fallbackRaw: string
}

const WORKLOG_ENTRY_HEADER_RE =
  /^###\s+(\S+)\s*\|\s*actor:\s*([^|]+?)\s*\|\s*run:\s*(.+?)\s*$/

class FenceTracker {
  private activeChar = ''
  private activeLen = 0

  processLine(line: string): boolean {
    const trimmed = line.replace(/^[ ]{0,3}/, '')
    if (!this.activeChar) {
      const m = trimmed.match(/^(`{3,}|~{3,})/)
      if (m) {
        this.activeChar = m[1][0]
        this.activeLen = m[1].length
        return true
      }
      return false
    }

    const closeRe = new RegExp(`^${this.activeChar}{${this.activeLen},}[ \\t]*$`)
    if (closeRe.test(trimmed)) {
      this.activeChar = ''
      this.activeLen = 0
    }
    return true
  }
}

function parseATXHeading(line: string): { level: number; text: string } | null {
  const m = line.match(/^[ ]{0,3}(#{1,6})(?:[ \t]+|$)(.*)$/)
  if (!m) {
    return null
  }
  const level = m[1].length
  const text = m[2].replace(/[ \t]+#+[ \t]*$/, '').trim()
  return { level, text }
}

export function normalizeLF(text: string): string {
  return text.replace(/\r\n/g, '\n').replace(/\r/g, '\n')
}

export function splitTicketBody(mdBody: string): SplitTicketBodyResult {
  const norm = normalizeLF(mdBody || '')
  if (!norm) {
    return { description: '', worklogRaw: '', hasWorklog: false, worklogLine: 0 }
  }

  const lines = norm.split('\n')
  const ft = new FenceTracker()
  let worklogIdx = -1

  for (let i = 0; i < lines.length; i++) {
    const line = lines[i]
    if (ft.processLine(line)) {
      continue
    }
    const heading = parseATXHeading(line)
    if (heading && heading.level === 2 && heading.text.toLowerCase() === 'worklog') {
      worklogIdx = i
      break
    }
  }

  if (worklogIdx === -1) {
    return {
      description: norm,
      worklogLine: 0,
      worklogRaw: '',
      hasWorklog: false,
    }
  }

  return {
    description: lines.slice(0, worklogIdx).join('\n'),
    worklogRaw: lines.slice(worklogIdx + 1).join('\n'),
    worklogLine: worklogIdx + 1,
    hasWorklog: true,
  }
}

export function parseWorklogEntries(worklogRaw: string, firstLine = 1): ParsedWorklogResult {
  const norm = normalizeLF(worklogRaw || '').trim()
  if (!norm) {
    return { entries: [], fallbackRaw: '' }
  }

  const lines = normalizeLF(worklogRaw).split('\n')
  const entries: ParsedWorklogEntry[] = []
  const preambleLines: string[] = []
  let current: Omit<ParsedWorklogEntry, 'body'> | null = null
  let bodyLines: string[] = []
  const ft = new FenceTracker()

  const flush = () => {
    if (!current) {
      return
    }
    const body = bodyLines.join('\n')
    entries.push({
      ...current,
      body,
    })
    current = null
    bodyLines = []
  }

  for (const [index, line] of lines.entries()) {
    const inFence = ft.processLine(line)
    if (!inFence) {
      const m = line.trim().match(WORKLOG_ENTRY_HEADER_RE)
      if (m) {
        flush()
        current = {
          headerLine: firstLine + index,
          timestamp: m[1].trim(),
          actor: m[2].trim(),
          runId: m[3].trim(),
        }
        continue
      }
    }

    if (current) {
      bodyLines.push(line)
    } else {
      preambleLines.push(line)
    }
  }
  flush()

  const fallbackRaw = preambleLines.join('\n')
  return { entries, fallbackRaw }
}

export function shortHash(hash?: string | null, length = 12): string {
  if (!hash) {
    return '—'
  }
  return hash.length > length ? hash.slice(0, length) : hash
}

const IMAGE_MIME_TYPES = new Set([
  'image/png',
  'image/jpeg',
  'image/webp',
  'image/gif',
])

const IMAGE_EXTENSIONS = new Set(['.png', '.jpg', '.jpeg', '.webp', '.gif'])

const TEXT_EXTENSIONS_TO_LANG: Record<string, string> = {
  '.py': 'python',
  '.sh': 'bash',
  '.bash': 'bash',
  '.zsh': 'bash',
  '.ps1': 'powershell',
  '.go': 'go',
  '.ts': 'typescript',
  '.tsx': 'typescript',
  '.js': 'javascript',
  '.jsx': 'javascript',
  '.mjs': 'javascript',
  '.cjs': 'javascript',
  '.json': 'json',
  '.yaml': 'yaml',
  '.yml': 'yaml',
  '.toml': 'ini',
  '.ini': 'ini',
  '.sql': 'sql',
  '.md': 'markdown',
  '.xml': 'xml',
  '.html': 'xml',
  '.css': 'css',
  '.diff': 'diff',
  '.patch': 'diff',
  '.log': 'plaintext',
  '.txt': 'plaintext',
  '.csv': 'plaintext',
}

export function getFileExtension(filename: string): string {
  const idx = filename.lastIndexOf('.')
  if (idx <= 0 || idx === filename.length - 1) {
    return ''
  }
  return filename.slice(idx).toLowerCase()
}

export function isImageArtifact(art: GalleryArtifact): boolean {
  const mime = (art.mime_type || '').split(';')[0].trim().toLowerCase()
  const ext = getFileExtension(art.filename)
  if (IMAGE_MIME_TYPES.has(mime)) {
    return true
  }
  return art.kind === 'screenshot' && IMAGE_EXTENSIONS.has(ext)
}

export function isTextPreviewableArtifact(art: GalleryArtifact): boolean {
  if (isImageArtifact(art)) {
    return false
  }
  const ext = getFileExtension(art.filename)
  if (ext in TEXT_EXTENSIONS_TO_LANG) {
    return true
  }
  const mime = (art.mime_type || '').split(';')[0].trim().toLowerCase()
  if (mime.startsWith('text/') || mime === 'application/json') {
    return true
  }
  return art.kind === 'script' || art.kind === 'log' || art.kind === 'report'
}

export function detectHighlightLanguage(filename: string, mimeType?: string): string {
  const ext = getFileExtension(filename)
  if (ext in TEXT_EXTENSIONS_TO_LANG) {
    return TEXT_EXTENSIONS_TO_LANG[ext]
  }
  const mime = (mimeType || '').split(';')[0].trim().toLowerCase()
  if (mime === 'application/json') {
    return 'json'
  }
  return 'plaintext'
}

export function statusBadgeClass(status?: string): string {
  switch ((status || '').toLowerCase()) {
    case 'done':
    case 'accepted':
    case 'active':
      return 'border-success-fill/30 bg-success-fill/15 text-success'
    case 'in_progress':
    case 'review':
    case 'proposed':
      return 'border-accent-fill/30 bg-accent-fill/15 text-accent'
    case 'ready':
    case 'planned':
      return 'border-info-fill/30 bg-info-fill/15 text-info'
    case 'blocked':
    case 'rejected':
      return 'border-danger-fill/30 bg-danger-fill/15 text-danger'
    case 'paused':
    case 'superseded':
    case 'deprecated':
    case 'draft':
      return 'border-warning-fill/30 bg-warning-fill/15 text-warning'
    case 'backlog':
    case 'canceled':
    case 'archived':
    default:
      return 'border-edge bg-subtle/80 text-secondary'
  }
}

export function priorityBadgeClass(priority?: string): string {
  switch ((priority || '').toLowerCase()) {
    case 'critical':
      return 'border-danger-fill/40 bg-danger-fill/20 text-danger'
    case 'high':
      return 'border-warning-fill/40 bg-warning-fill/15 text-warning'
    case 'medium':
      return 'border-info-fill/30 bg-info-fill/15 text-info'
    case 'low':
    default:
      return 'border-edge bg-subtle/80 text-secondary'
  }
}

export function entityTypeBadgeClass(type?: string): string {
  switch ((type || '').toLowerCase()) {
    case 'ticket':
      return 'border-accent-fill/30 bg-accent-fill/15 text-accent'
    case 'epic':
      return 'border-epic-fill/30 bg-epic-fill/10 text-epic'
    case 'adr':
      return 'border-adr-fill/30 bg-adr-fill/15 text-adr'
    case 'doc':
      return 'border-doc-fill/30 bg-doc-fill/15 text-doc'
    case 'project':
      return 'border-warning-fill/30 bg-warning-fill/15 text-warning'
    default:
      return 'border-edge bg-subtle text-secondary'
  }
}

export function parseEntityUid(uid: string): {
  project: string
  type: string
  localId: string
} {
  const parts = uid.split(':')
  if (parts.length < 3) {
    return { project: '', type: '', localId: uid }
  }
  return {
    project: parts[0],
    type: parts[1],
    localId: parts.slice(2).join(':'),
  }
}
