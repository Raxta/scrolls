import { nextTick, watch } from 'vue'
import { useRoute } from 'vue-router'

// The router can finish navigation before the Markdown has arrived.
export function useSourcePosition(uid: () => string | undefined) {
  const route = useRoute()
  watch([uid, () => route.fullPath], async ([current], _, onCleanup) => {
    if (!current) return
    let stale = false
    onCleanup(() => { stale = true })
    await nextTick()
    if (stale) return
    const source = history.state?.source ?? `${route.query.line}-${route.query.col}`
    const occurrence = /^\d+-\d+$/.test(source)
      ? document.querySelector<HTMLElement>(`[data-source="${source}"]`)
      : null
    // A heading and an explicit anchor can share a name. Like the index,
    // use the first matching target in document order.
    const id = CSS.escape(route.hash.slice(1))
    const target = occurrence ?? (id
      ? document.querySelector<HTMLElement>(`main :is([id="${id}"], [data-md-anchor="${id}"])`)
      : null)
    if (!target) return
    target.scrollIntoView({ block: 'center' })
    target.focus({ preventScroll: true })
    if (occurrence) {
      occurrence.classList.add('source-focus')
      onCleanup(() => occurrence.classList.remove('source-focus'))
    }
  }, { immediate: true, flush: 'post' })
}
