import type {
  ApiErrorPayload,
  ArtifactMeta,
  AuditEvent,
  Collection,
  DiagnosticPage,
  DocVersionDetail,
  DocVersionDiff,
  DocVersionList,
  EntitySummary,
  EpicContext,
  EpicContextParams,
  EpicSummary,
  HealthResponse,
  LinkOccurrence,
  ListAuditParams,
  ListAuditResponse,
  ListEntitiesParams,
  ListEntitiesResponse,
  ListProjectsResponse,
  ProjectStats,
  Resource,
  SearchParams,
  SearchResponse,
  SearchResult,
} from './types'

const API_BASE = '/api/v1'

type DocRef = Pick<EntitySummary, 'project_id' | 'uid'>

function historyPath(doc: DocRef): string {
  return `/projects/${encodeURIComponent(doc.project_id)}/doc-versions`
}

export class ApiError extends Error {
  readonly status: number
  readonly code: string
  readonly details?: Record<string, unknown>

  constructor(
    status: number,
    code: string,
    message: string,
    details?: Record<string, unknown>,
  ) {
    super(message)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.details = details
  }
}

function buildQuery(params?: object): string {
  if (!params) {
    return ''
  }
  const search = new URLSearchParams()
  for (const [key, value] of Object.entries(params)) {
    if (value === undefined || value === null || value === '') {
      continue
    }
    search.set(key, String(value))
  }
  const qs = search.toString()
  return qs ? `?${qs}` : ''
}

async function parseErrorResponse(res: Response): Promise<ApiError> {
  const fallbackMessage = res.statusText || `HTTP ${res.status}`
  try {
    const payload = (await res.json()) as Partial<ApiErrorPayload>
    return new ApiError(
      res.status,
      typeof payload.code === 'string' && payload.code ? payload.code : 'HTTP_ERROR',
      typeof payload.message === 'string' && payload.message ? payload.message : fallbackMessage,
      payload.details,
    )
  } catch {
    return new ApiError(res.status, 'HTTP_ERROR', fallbackMessage)
  }
}

async function requestJson<T>(path: string, signal?: AbortSignal, body?: object): Promise<T> {
  const res = await fetch(`${API_BASE}${path}`, {
    method: body ? 'POST' : 'GET',
    body: body ? JSON.stringify(body) : undefined,
    headers: {
      Accept: 'application/json',
      ...(body && { 'Content-Type': 'application/json' }),
    },
    signal,
  })
  if (!res.ok) {
    throw await parseErrorResponse(res)
  }
  return (await res.json()) as T
}

export const apiClient = {
  async listProjects(signal?: AbortSignal): Promise<ProjectStats[]> {
    const data = await requestJson<ListProjectsResponse>('/projects', signal)
    return data.projects ?? []
  },

  async listEpics(projectId: string, signal?: AbortSignal): Promise<EpicSummary[]> {
    const data = await requestJson<{ epics: EpicSummary[] }>(
      `/projects/${encodeURIComponent(projectId)}/epics`,
      signal,
    )
    return data.epics ?? []
  },

  async getEpicContext(
    projectId: string,
    epicId: string,
    params?: EpicContextParams,
    signal?: AbortSignal,
  ): Promise<EpicContext> {
    return requestJson<EpicContext>(
      `/projects/${encodeURIComponent(projectId)}/epics/${encodeURIComponent(epicId)}/context${buildQuery(params)}`,
      signal,
    )
  },

  async listProjectEntities(
    projectId: string,
    params?: ListEntitiesParams,
    signal?: AbortSignal,
  ): Promise<EntitySummary[]> {
    const qs = buildQuery(params)
    const data = await requestJson<ListEntitiesResponse>(
      `/projects/${encodeURIComponent(projectId)}/entities${qs}`,
      signal,
    )
    return data.entities ?? []
  },

  async getEntity(uid: string, signal?: AbortSignal, project?: string): Promise<Resource> {
    // Keep the double slash in scrolls:// inside a single HTTP path segment.
    return requestJson<Resource>(`/entities/${encodeURIComponent(uid)}${buildQuery({ project })}`, signal)
  },

  listDocVersions(doc: DocRef, offset: number, signal?: AbortSignal) {
    const qs = buildQuery({ uid: doc.uid, limit: 1000, offset })
    return requestJson<DocVersionList>(historyPath(doc) + qs, signal)
  },

  getDocVersion(doc: DocRef, versionId: string, signal?: AbortSignal) {
    const qs = buildQuery({ uid: doc.uid })
    return requestJson<DocVersionDetail>(`${historyPath(doc)}/${encodeURIComponent(versionId)}${qs}`, signal)
  },

  diffDocVersions(doc: DocRef, from: string, to: string, offset: number, signal?: AbortSignal) {
    const qs = buildQuery({ uid: doc.uid, from_version_id: from, to_version_id: to, offset })
    return requestJson<DocVersionDiff>(`${historyPath(doc)}/diff${qs}`, signal)
  },

  async resolveLinks(project: string, addresses: string[], signal?: AbortSignal) {
    const data = await requestJson<{ results: LinkOccurrence[] }>('/resolve', signal, {
      project,
      links: addresses.map((raw) => ({ raw, kind: 'workspace_path' })),
    })
    return data.results
  },

  async listCollections(project: string, signal?: AbortSignal) {
    const data = await requestJson<{ views?: Pick<Collection, 'view_id' | 'kind'>[] }>(
      `/projects/${encodeURIComponent(project)}/aliases`, signal,
    )
    return data.views ?? []
  },

  async listBrokenLinks(
    project: string,
    filters: { kind?: string; severity?: string; reason?: string; limit: number; cursor?: string },
    signal?: AbortSignal,
  ): Promise<DiagnosticPage> {
    return requestJson<DiagnosticPage>(
      `/projects/${encodeURIComponent(project)}/broken-links${buildQuery(filters)}`, signal,
    )
  },

  async getArtifact(artifactId: string, signal?: AbortSignal): Promise<ArtifactMeta> {
    return requestJson<ArtifactMeta>(
      `/artifacts/${encodeURIComponent(artifactId)}`,
      signal,
    )
  },

  getArtifactContentUrl(
    artifactId: string,
    options?: { download?: boolean },
  ): string {
    const qs = options?.download ? '?download=1' : ''
    return `${API_BASE}/artifacts/${encodeURIComponent(artifactId)}/content${qs}`
  },

  async getArtifactTextContent(
    artifactId: string,
    signal?: AbortSignal,
  ): Promise<string> {
    const res = await fetch(this.getArtifactContentUrl(artifactId), {
      method: 'GET',
      signal,
    })
    if (!res.ok) {
      throw await parseErrorResponse(res)
    }
    return res.text()
  },

  async search(params: SearchParams, signal?: AbortSignal): Promise<SearchResult[]> {
    const qs = buildQuery(params)
    const data = await requestJson<SearchResponse>(`/search${qs}`, signal)
    return data.results ?? []
  },

  async listAudit(
    params?: ListAuditParams,
    signal?: AbortSignal,
  ): Promise<AuditEvent[]> {
    const qs = buildQuery(params)
    const data = await requestJson<ListAuditResponse>(`/audit${qs}`, signal)
    return data.events ?? []
  },

  async getHealth(signal?: AbortSignal): Promise<HealthResponse> {
    return requestJson<HealthResponse>('/health', signal)
  },

  getEventsUrl(project?: string): string {
    const qs = buildQuery(project ? { project } : undefined)
    return `${API_BASE}/events${qs}`
  },
}
