import MarkdownIt from 'markdown-it'
import type { RouteLocationRaw } from 'vue-router'
import { apiClient } from '../api/client'
import type { LinkOccurrence } from '../api/types'
import { createHeadingSlugger, normalizeLF, parseEntityUid } from './entity'
import hljs from './highlight'
import { linkExplanation, linkRoute } from './links'

const md = new MarkdownIt({
  html: false,
  linkify: true,
  highlight(code: string, lang: string): string {
    if (lang && hljs.getLanguage(lang)) {
      try {
        return hljs.highlight(code, { language: lang, ignoreIllegals: true }).value
      } catch {
        // An unsupported syntax must still render as escaped text.
      }
    }
    return ''
  },
})
const labels = new MarkdownIt({ html: false })
const escape = md.utils.escapeHtml

interface RenderContext {
  marker: string
  snapshot: boolean
  links: LinkOccurrence[]
  href: (route: RouteLocationRaw) => string
  headingIds?: Map<number, string>
  firstLine: number
}

// Goldmark reports one-based Unicode columns. Match the original span before
// Markdown normalizes escapes, paths, link destinations or inline code.
function markLinks(content: string, ctx: RenderContext): string {
  if (!ctx.links.length) return content
  const starts = [0]
  for (const match of content.matchAll(/\n/g)) starts.push(match.index! + 1)
  let result = ''
  let cursor = 0
  let row = -1
  let column = 1
  let start = 0
  for (const [index, link] of ctx.links.entries()) {
    if (!link.line || !link.col || link.section === 'frontmatter' || link.resolved_by === 'external') continue
    const nextRow = link.line - ctx.firstLine
    if (nextRow < 0 || nextRow >= starts.length) continue
    if (nextRow !== row) {
      row = nextRow
      start = starts[row]
      column = 1
    }
    while (column < link.col && start < content.length && content[start] !== '\n') {
      start += content.codePointAt(start)! > 0xffff ? 2 : 1
      column++
    }
    const raw = normalizeLF(link.raw)
    if (column !== link.col || start < cursor || !content.startsWith(raw, start)) continue
    result += content.slice(cursor, start) + ctx.marker + index + '§'
    cursor = start + raw.length
  }
  return result + content.slice(cursor)
}

// Keep raw HTML disabled. Only the anchor identifier reaches the DOM, and
// data attributes avoid collisions with application IDs and heading slugs.
const explicitAnchor = /^<a[ \t]+(?:id|name)[ \t]*=[ \t]*(?:"([\p{L}\p{M}\p{N}_.:-]+)"|'([\p{L}\p{M}\p{N}_.:-]+)')[ \t]*>(?:<\/a>)?/iu
md.inline.ruler.before('text', 'scrolls_anchor', (state, silent) => {
  if (state.src[state.pos] !== '<' || state.linkLevel) return false
  const match = explicitAnchor.exec(state.src.slice(state.pos, state.posMax))
  if (!match) return false
  if (!silent) state.push('scrolls_anchor', '', 0).content = match[1] ?? match[2]
  state.pos += match[0].length
  return true
})
md.renderer.rules.scrolls_anchor = (tokens, idx) =>
  `<span data-md-anchor="${escape(tokens[idx].content)}" tabindex="-1"></span>`

md.inline.ruler.before('text', 'scrolls_link', (state, silent) => {
  const ctx = state.env.scrolls as RenderContext
  if (!state.src.startsWith(ctx.marker, state.pos)) return false
  const from = state.pos + ctx.marker.length
  const end = state.src.indexOf('§', from)
  const index = Number(state.src.slice(from, end))
  if (end < 0 || end >= state.posMax || !ctx.links[index]) return false
  if (!silent) state.push('scrolls_link', '', 0).content = String(index)
  state.pos = end + 1
  return true
})

function renderLabel(link: LinkOccurrence): string {
  const raw = link.raw
  if (raw.startsWith('`')) return '<code>' + escape(raw.replace(/^`+|`+$/g, '')) + '</code>'
  if (link.kind !== 'markdown_link' && link.kind !== 'markdown_image') return escape(raw)
  const tokens = labels.parseInline(raw, {})[0]?.children ?? []
  if (tokens[0]?.type === 'image') {
    const alt = escape(tokens[0].content)
    if (link.target_type === 'artifact' && link.target_uid && !link.reason && !link.broken) {
      const src = apiClient.getArtifactContentUrl(parseEntityUid(link.target_uid).localId)
      return `<img src="${escape(src)}" alt="${alt}" loading="lazy" class="md-artifact-image">`
    }
    return alt || escape(raw)
  }
  if (tokens[0]?.type === 'link_open' && tokens.at(-1)?.type === 'link_close') {
    return labels.renderer.renderInline(tokens.slice(1, -1), labels.options, {}) || escape(raw)
  }
  // A reference-style link may depend on definitions outside this span.
  return escape(raw.match(/^!?\[([^\]]+)\]/)?.[1] ?? raw)
}

md.renderer.rules.scrolls_link = (tokens, idx, _options, env) => {
  const ctx = env?.scrolls as RenderContext
  const link = ctx.links[Number(tokens[idx].content)]
  const label = renderLabel(link)
  const source = `data-source="${link.line}-${link.col}"`
  if (link.resolved_by === 'workspace' || link.severity === 'info') {
    return `<span ${source} title="${escape(linkExplanation(link))}">${label}</span>`
  }
  const target = linkRoute(link)
  if (!target) {
    const title = escape(linkExplanation(link))
    const tone = link.severity === 'warning' ? 'warning' : 'error'
    return `<span ${source} class="md-issue ${tone}" tabindex="0" title="${title}">${label} ⚠<span role="tooltip">${title}</span></span>`
  }
  const cls = link.target_type === 'artifact' ? 'md-artifact-link' : 'md-entity-link md-entity-link--' + link.target_type
  const title = (link.canonical_uri ?? link.target_uid ?? '') + (link.fragment ? '#' + link.fragment : '')
  return `<a ${source} class="${escape(cls)}" href="${escape(ctx.href(target))}" title="${escape(title)}">${label}</a>`
}

md.renderer.rules.link_open = (tokens, idx, options, _env, self) => {
  const token = tokens[idx]
  if (/^https?:\/\//i.test(String(token.attrGet('href') ?? ''))) {
    token.attrSet('target', '_blank')
    token.attrSet('rel', 'noopener noreferrer')
  }
  return self.renderToken(tokens, idx, options)
}

// Snapshots have no link index. Keep labels and formatting without resolving
// document paths or fetching images against the current workspace.
md.core.ruler.push('scrolls_snapshot_links', (state) => {
  const ctx = state.env.scrolls as RenderContext
  if (!ctx.snapshot) return
  for (const block of state.tokens) {
    let local = false
    for (const token of block.children ?? []) {
      if (token.type === 'link_open') local = !/^https?:\/\//i.test(String(token.attrGet('href') ?? ''))
      if (token.type === 'link_open' || token.type === 'link_close') token.hidden = local
      if (token.type === 'image') token.type = 'text'
    }
  }
})

md.core.ruler.after('inline', 'scrolls_heading_ids', (state) => {
  const ctx = state.env.scrolls as RenderContext
  const slug = createHeadingSlugger()
  for (const [i, token] of state.tokens.entries()) {
    if (token.type !== 'heading_open' || !token.map) continue
    const line = token.map[0] + ctx.firstLine
    const original = state.tokens[i + 1].content.replace(
      new RegExp(ctx.marker + '(\\d+)§', 'g'), (_, n) => ctx.links[n].raw,
    )
    token.attrSet('id', ctx.headingIds?.get(line) ?? slug(original))
  }
})

export function renderMarkdown(
  content: string,
  links: LinkOccurrence[],
  href: RenderContext['href'],
  firstLine = 1,
  headingIds?: Map<number, string>,
  snapshot = false,
): string {
  // Use a delimiter absent from the source that cannot start a Markdown reference definition.
  let marker = '@§'
  while (content.includes(marker)) marker += '§'
  const ctx = { marker, links: snapshot ? [] : links, href, firstLine, headingIds, snapshot }
  return md.render(markLinks(normalizeLF(content), ctx), { scrolls: ctx })
}
