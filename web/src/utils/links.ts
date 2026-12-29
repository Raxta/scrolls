import type { RouteLocationRaw } from 'vue-router'
import type { LinkOccurrence } from '../api/types'
import { t } from '../i18n'

export const linkReasons = [
  'missing_target', 'missing_fragment', 'ambiguous_target', 'alias_conflict',
  'missing_blob', 'hash_mismatch', 'invalid_path', 'unresolved_hint', 'duplicate_dependency',
] as const

export function reasonLabel(code: string): string {
  const reason = linkReasons.find(value => value === code)
  return reason ? t(`reason.${reason}`) : t('links.unknown', { code })
}

export function collectionRoute(uri: string): RouteLocationRaw | undefined {
  const match = /^scrolls:\/\/projects\/([^/]+)\/views\/([\w-]+)$/.exec(uri)
  if (match) return { name: 'collection', params: { project: match[1], viewId: match[2] } }
}

export function linkRoute(link: LinkOccurrence): RouteLocationRaw | undefined {
  if (link.broken || link.reason) return
  if (link.target_type === 'view') return collectionRoute(link.canonical_uri ?? '')
  if (!link.target_uid) return
  return {
    name: 'entity-detail',
    params: { uid: link.target_uid },
    hash: link.fragment ? '#' + link.fragment : '',
  }
}

// The API supplies these diagnostics as text. Preserve unrecognized details verbatim.
export function pathHint(hint: string): string {
  const missing = /^Missing source_path for (.+)\. Verify the original file path\. Use import_batch\.bindings with this uid, source_path and expected_revision (\S+)\. Refresh the revision with get_entity before writing\.$/.exec(hint)
  if (missing) return t('links.missingPath', { uid: missing[1], revision: missing[2] })
  const outside = /^(.+): path leaves the repository root(?: from source_path (".*"))?\.$/.exec(hint)
  if (outside) {
    const [, uid, path] = outside
    return path ? t('links.outsideSource', { uid, path }) : t('links.outsideRoot', { uid })
  }
  return hint
}

export function linkExplanation(link: LinkOccurrence): string {
  if (link.path_hint) return pathHint(link.path_hint)
  if (link.resolved_by === 'workspace') return t('links.workspace')
  const reason = link.reason ?? 'missing_target'
  if (reason === 'missing_fragment' && link.target_type === 'artifact') return t('links.schema')
  const message = reasonLabel(reason)
  return link.candidates?.length ? message + '\n' + t('links.targets') + '\n' + link.candidates.join('\n') : message
}

// The router has already decoded the URL fragment. Only unescape JSON Pointer tokens here.
export function schemaDefinition(json: string, hash: string): string | undefined {
  const match = /^#\/(\$defs|definitions)\/([^/]*)$/.exec(hash)
  if (!match || /~(?![01])/.test(match[2])) return
  const key = match[2].replaceAll('~1', '/').replaceAll('~0', '~')
  try {
    const definitions = JSON.parse(json)?.[match[1]]
    if (definitions && typeof definitions === 'object' && !Array.isArray(definitions) && Object.hasOwn(definitions, key)) {
      return JSON.stringify(definitions[key], null, 2)
    }
  } catch {
    // A stale bookmark or invalid JSON still allows viewing the original file.
  }
}
