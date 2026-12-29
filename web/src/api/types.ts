export type Role = 'harness' | 'agent' | 'system'

export type EntityType = 'project' | 'ticket' | 'epic' | 'adr' | 'doc'

export type ProjectStatus = 'active' | 'paused' | 'archived'

export type TicketStatus =
  | 'backlog'
  | 'ready'
  | 'in_progress'
  | 'blocked'
  | 'review'
  | 'done'
  | 'canceled'

export type TicketPriority = 'low' | 'medium' | 'high' | 'critical'

export type EpicStatus = 'planned' | 'active' | 'done' | 'canceled'

export type ADRStatus = 'proposed' | 'accepted' | 'rejected' | 'superseded'

export type DocStatus = 'draft' | 'active' | 'deprecated'

export interface DocVersion {
  version_id: string
  previous_version_id?: string
  current: boolean
  timestamp: string
  actor?: string
  action: string
  operation_id?: string
}

export interface DocVersionDetail extends DocVersion {
  doc: { title: string; status: DocStatus; body: string }
}

interface DocPage {
  total: number
  has_more: boolean
  next_offset?: number
}

export interface DocVersionList extends DocPage {
  versions: DocVersion[]
}

export interface DocVersionDiff extends DocPage {
  added: number
  removed: number
  metadata: { field: string; before: unknown; after: unknown }[]
  hunks: {
    index: number
    lines: { kind: 'add' | 'remove' | 'context'; old_line?: number; new_line?: number; text: string }[]
  }[]
}

export type ArtifactKind =
  | 'screenshot'
  | 'script'
  | 'log'
  | 'report'
  | 'archive'
  | 'other'

export type LinkType = 'depends_on' | 'related_adr' | 'related_doc' | 'belongs_to_epic' | 'supersedes' | 'mentions'

export type SSEEventType =
  | 'entity.created'
  | 'entity.updated'
  | 'artifact.added'
  | 'reindex.completed'
  | 'validation.error'

export const SSE_EVENT_TYPES: readonly SSEEventType[] = [
  'entity.created',
  'entity.updated',
  'artifact.added',
  'reindex.completed',
  'validation.error',
] as const

export interface SSEEvent {
  id?: number
  type: SSEEventType
  timestamp: string
  project?: string
  entity_uid?: string
  actor?: string
  run_id?: string
  payload?: Record<string, unknown>
}

export interface ApiErrorPayload {
  code: string
  message: string
  details?: Record<string, unknown>
}

export interface ResolvedLink {
  source_uid: string
  target_uid: string
  link_type: LinkType
  title?: string
  status?: string
  type?: EntityType
  broken: boolean
}

export type LinkSeverity = 'error' | 'warning' | 'info'

export interface LinkOccurrence {
  path_hint?: string
  raw: string
  kind: string
  section?: 'body' | 'worklog' | 'frontmatter'
  line?: number
  col?: number
  worklog_idx: number
  target_uid?: string
  target_type?: EntityType | 'artifact' | 'view' | 'workspace'
  canonical_uri?: string
  fragment?: string
  resolved_by?: string
  broken: boolean
  reason?: string
  severity?: LinkSeverity
  candidates: string[]
}

export interface LinkIssue {
  path_hint?: string
  source_uid: string
  link_kind: string
  section: LinkOccurrence['section']
  line?: number
  col?: number
  raw_text: string
  severity: LinkSeverity
  reason: string
  candidates?: string[]
}

export interface DiagnosticPage {
  occurrences: number
  sources: number
  unique_targets: number
  errors: number
  warnings: number
  info: number
  issues: LinkIssue[]
  next_cursor?: string
}

export interface Collection {
  canonical_uri: string
  view_id: string
  kind: string
  uids: string[]
}

export interface CollectionResource {
  type: 'view'
  project_id: string
  view: Collection
}

export interface ArtifactMeta {
  artifact_id: string
  entity_uid?: string
  ticket_uid: string
  project_id: string
  ticket_id: string
  filename: string
  rel_source: string
  kind: ArtifactKind
  mime_type: string
  size_bytes: number
  sha256: string
  blob_path: string
  caption: string
  actor: string
  run_id: string
  created_at: string
}

export interface EpicSummary {
  uid: string
  uri: string
  id: string
  title: string
  status: EpicStatus
  revision: string
  total: number
  by_status: Record<TicketStatus, number>
  open: number
  blocked: number
  done: number
  canceled: number
  progress: number | null
  unfinished_dependencies: number
}

export interface EpicPage<T> {
  total: number
  items: T[]
  next_cursor?: string
}

export interface EpicItem {
  uid: string
  title: string
  status: string
  revision: string
  source_uids?: string[]
}

export interface EpicArtifact extends Pick<ArtifactMeta, 'filename' | 'caption' | 'mime_type' | 'size_bytes' | 'sha256'> {
  uid: string
  owner_uid: string
  source_uids: string[]
}

export type GalleryArtifact = Pick<ArtifactMeta, 'artifact_id' | 'filename' | 'caption' | 'mime_type' | 'size_bytes' | 'sha256'>
  & Partial<Pick<ArtifactMeta, 'actor' | 'created_at' | 'run_id' | 'kind'>>
  & Partial<Pick<EpicArtifact, 'owner_uid' | 'source_uids'>>

export interface ArtifactResource extends GalleryArtifact {
  type: 'artifact'
  project_id: string
  uid: string
  owner_uid: string
  rel_source: string
  incoming_links: ResolvedLink[]
}

export type Resource = EntityDetail | ArtifactResource | CollectionResource

export interface EpicContext {
  epic: EpicSummary
  body: string
  goal: string
  completion_criteria: string
  tickets: EpicPage<EpicItem>
  dependencies: EpicPage<EpicItem>
  docs: EpicPage<EpicItem>
  adrs: EpicPage<EpicItem>
  artifacts: EpicPage<EpicArtifact>
}

export type EpicSection = 'tickets' | 'dependencies' | 'docs' | 'adrs' | 'artifacts'
export type EpicContextParams = { limit?: number; ticket_status?: TicketStatus } & Partial<Record<`${EpicSection}_cursor`, string>>

export interface EntitySummary {
  uid: string
  project_id: string
  type: EntityType
  local_id: string
  title: string
  status: string
  priority?: string
  assignee?: string
  epic_id?: string
  requires_evidence: boolean
  external_source?: string
  external_id?: string
  file_path: string
  revision: string
  frontmatter_json: string
  tags: string[]
  artifact_count: number
  created_at: string
  updated_at: string
  closed_at?: string
}

export interface EntityDetail {
  link_occurrences?: LinkOccurrence[]
  epic?: EpicSummary
  uid: string
  project_id: string
  type: EntityType
  local_id: string
  title: string
  status: string
  priority?: string
  assignee?: string
  requires_evidence: boolean
  external_source?: string
  external_id?: string
  file_path: string
  revision: string
  mtime_ns: number
  frontmatter_json: string
  body_md: string
  tags: string[]
  outgoing_links: ResolvedLink[]
  incoming_links: ResolvedLink[]
  artifacts: ArtifactMeta[]
  created_at: string
  updated_at: string
}

export interface ProjectStats {
  uid: string
  project_id: string
  title: string
  status: string
  revision: string
  frontmatter_json: string
  ticket_counts: Record<string, number>
  total_tickets: number
  open_tickets: number
  adr_count: number
  doc_count: number
  artifact_count: number
  created_at: string
  updated_at: string
}

export interface SearchResult {
  matched_alias?: string
  uid: string
  project_id: string
  type: EntityType | 'artifact'
  local_id: string
  title: string
  status: string
  priority?: string
  assignee?: string
  external_source?: string
  external_id?: string
  revision: string
  snippet: string
  rank: number
  updated_at: string
}

export interface AuditEvent {
  id: number
  timestamp: string
  actor: string
  role: Role
  run_id: string
  action: string
  entity_uid: string
  prev_rev?: string
  new_rev?: string
  details?: Record<string, unknown>
}

export interface ValidationErrorRecord {
  file_path: string
  error_code: string
  message: string
  detected_at: string
}

export interface HealthResponse {
  status: 'ok' | 'degraded' | string
  total_entities: number
  entities_by_type: Partial<Record<EntityType, number>>
  total_projects: number
  total_artifacts: number
  total_audit_events: number
  validation_errors: ValidationErrorRecord[]
}

export interface ListEntitiesParams {
  type?: EntityType
  epic_id?: string
  without_epic?: boolean
  status?: string
  priority?: string
  assignee?: string
  tag?: string
  external_source?: string
  external_id?: string
  limit?: number
  offset?: number
}

export interface SearchParams {
  q: string
  epic_id?: string
  without_epic?: boolean
  project?: string
  type?: EntityType
  status?: string
  tag?: string
  limit?: number
  offset?: number
}

export interface ListAuditParams {
  actor?: string
  run_id?: string
  project?: string
  entity_uid?: string
  action?: string
  after_id?: number
  limit?: number
  offset?: number
  order?: 'asc' | 'desc'
}

export interface ListProjectsResponse {
  projects: ProjectStats[]
}

export interface ListEntitiesResponse {
  entities: EntitySummary[]
}

export interface SearchResponse {
  results: SearchResult[]
}

export interface ListAuditResponse {
  events: AuditEvent[]
}
