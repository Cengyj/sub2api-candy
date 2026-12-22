import { computed, nextTick, onBeforeUnmount, shallowReactive, watch, type Ref } from 'vue'

interface DialogOptions {
  open: () => boolean
  panel: Ref<HTMLElement | null>
  zIndex: () => number
  trapFocus: () => boolean
  escape: () => void
}
type DialogLayer = DialogOptions & { opener: HTMLElement | null, lastFocused: HTMLElement | null }

// Teleport anchors can be mounted in a different order from the dialogs they
// contain. For equal z-indexes the last dialog opened owns the keyboard.
const layers = shallowReactive(new Set<DialogLayer>())
const ordered = computed(() => [...layers].sort((a, b) => a.zIndex() - b.zIndex()))
const top = computed(() => ordered.value[ordered.value.length - 1])
const trapping = computed(() => ordered.value.some(layer => layer.trapFocus()))

function available(element: HTMLElement) {
  if (!element.isConnected || element.closest('[hidden], [inert], [aria-hidden="true"], :disabled')) return false
  if (element.checkVisibility) return element.checkVisibility({ visibilityProperty: true })
  for (let node: HTMLElement | null = element; node; node = node.parentElement) {
    if (node instanceof HTMLDetailsElement && !node.open && !node.querySelector(':scope > summary')?.contains(element)) return false
    const style = getComputedStyle(node)
    if (style.display === 'none' || style.visibility === 'hidden') return false
  }
  return true
}

function tabStops(panel: HTMLElement) {
  const candidates = [...panel.querySelectorAll<HTMLElement>(
    'button, a[href], input:not([type="hidden"]), select, textarea, summary, [tabindex], [contenteditable="true"]'
  )].filter(node => node.tabIndex >= 0 && available(node))
  return candidates.filter(node => {
    if (!(node instanceof HTMLInputElement) || node.type !== 'radio' || !node.name) return true
    const group = candidates.filter((other): other is HTMLInputElement =>
      other instanceof HTMLInputElement && other.type === 'radio' && other.name === node.name && other.form === node.form)
    return node === (group.find(radio => radio.checked) ?? group[0])
  })
}

function focusPanel(panel: HTMLElement) {
  if (!trapping.value) {
    panel.querySelector<HTMLElement>('button, [href], input, select, textarea, [tabindex]:not([tabindex="-1"])')?.focus()
    return
  }
  (tabStops(panel)[0] ?? panel).focus({ preventScroll: true })
}

function onKeydown(event: KeyboardEvent) {
  const layer = top.value
  if (!layer || event.defaultPrevented || event.isComposing || event.keyCode === 229) return
  if (event.key === 'Escape' && !event.repeat) {
    if (trapping.value) event.preventDefault()
    layer.escape()
    return
  }
  const panel = layer.panel.value
  if (!trapping.value || event.key !== 'Tab' || !panel) return
  const nodes = tabStops(panel)
  const active = document.activeElement
  const first = nodes[0]
  const last = nodes[nodes.length - 1]
  if (!nodes.some(node => node === active) || active === (event.shiftKey ? first : last)) {
    event.preventDefault()
    const target = (event.shiftKey ? last : first) ?? panel
    target.focus()
  }
}

function onFocusIn(event: FocusEvent) {
  const layer = top.value
  const panel = layer?.panel.value
  if (!trapping.value || !layer || !panel?.isConnected || !(event.target instanceof HTMLElement)) return
  if (panel.contains(event.target)) layer.lastFocused = event.target
  else focusPanel(panel)
}

function returnTarget() {
  const active = document.activeElement
  if (active instanceof HTMLElement && active !== document.body) return active
  // A backdrop press or disabling the editor's fieldset can blur the input
  // before the confirmation mounts. Check availability once it closes.
  const parent = top.value
  if (!trapping.value || !parent?.lastFocused) return null
  return parent.panel.value?.contains(parent.lastFocused) ? parent.lastFocused : null
}

export function useDialogLayer(options: DialogOptions) {
  const layer: DialogLayer = { ...options, opener: null, lastFocused: null }
  let page = ''
  const isTop = () => top.value === layer
  const covered = computed(() => trapping.value && !isTop())
  const zIndex = computed(() => {
    if (trapping.value) {
      let last = -Infinity
      for (const entry of ordered.value) {
        last = Math.max(entry.zIndex(), last + 1)
        if (entry === layer) return last
      }
    }
    return layer.zIndex()
  })

  function release() {
    const restore = isTop()
    const closed = layer.panel.value
    const wasTrapping = trapping.value
    if (!layers.delete(layer)) return
    if (closed && wasTrapping) {
      // A discarded editor and its confirmation can disappear in one render.
      // Move the confirmation's return focus past the disappearing editor.
      for (const child of layers) {
        if (closed.contains(child.opener)) child.opener = layer.opener
      }
      // The leaving panel can stay in the DOM until its animation completes.
      closed.setAttribute('inert', '')
    }
    if (!layers.size) {
      document.body.classList.remove('modal-open')
      document.removeEventListener('keydown', onKeydown)
      document.removeEventListener('focusin', onFocusIn)
    }
    const target = layer.opener
    const previous = top.value
    layer.opener = null
    layer.lastFocused = null
    if (!restore) return
    void nextTick(() => {
      if (page !== window.location.href || top.value !== previous || layers.has(layer)) return
      if (document.activeElement !== document.body && !closed?.contains(document.activeElement)) return
      const parent = previous?.panel.value
      if (target && (!parent || parent.contains(target)) && available(target)) {
        target.focus({ preventScroll: true })
      } else if (parent?.isConnected) {
        focusPanel(parent)
      }
    })
  }

  watch(layer.open, open => {
    if (!open) return release()
    layer.opener = returnTarget()
    page = window.location.href
    if (!layers.size) {
      document.body.classList.add('modal-open')
      document.addEventListener('keydown', onKeydown)
      document.addEventListener('focusin', onFocusIn)
    }
    layers.add(layer)
    void nextTick(() => {
      const panel = layer.panel.value
      if (isTop() && panel?.isConnected) focusPanel(panel)
    })
  }, { immediate: true })
  onBeforeUnmount(release)
  return { isTop, zIndex, covered }
}
