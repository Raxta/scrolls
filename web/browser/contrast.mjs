export function contrast() {
  // A canvas resolves OKLCH colors and composites translucent badges over their panels.
  const ctx = document.createElement('canvas').getContext('2d', { willReadFrequently: true })
  function paint(color) {
    ctx.fillStyle = color
    ctx.fillRect(0, 0, 1, 1)
  }
  function luminance() {
    const [r, g, b] = Array.from(ctx.getImageData(0, 0, 1, 1).data, v => {
      const c = v / 255
      return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
    })
    return 0.2126 * r + 0.7152 * g + 0.0722 * b
  }
  function ratio(color) {
    const a = luminance()
    paint(color)
    const b = luminance()
    return (Math.max(a, b) + 0.05) / (Math.min(a, b) + 0.05)
  }
  const selected = getComputedStyle(document.body, '::selection')
  paint(selected.backgroundColor)
  const selection = ratio(selected.color)
  function background(el) {
    const colors = []
    for (let parent = el; parent; parent = parent.parentElement) colors.push(getComputedStyle(parent).backgroundColor)
    colors.reverse().forEach(paint)
  }
  const active = document.activeElement
  background(active.parentElement)
  const outline = getComputedStyle(active)
  const focus = outline.outlineStyle === 'none' ? 0 : ratio(outline.outlineColor)
  let text = Infinity
  let weakest
  for (const el of document.querySelectorAll('body *')) {
    if (!el.getClientRects().length || el.closest(':disabled, svg')) continue
    if (![...el.childNodes].some(node => node.nodeType === Node.TEXT_NODE && node.data.trim())) continue
    background(el)
    const value = ratio(getComputedStyle(el).color)
    if (value < text) {
      text = value
      weakest = el.className
    }
  }
  return { selection, focus, text, weakest }
}
