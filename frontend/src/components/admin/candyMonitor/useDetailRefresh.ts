import { computed, ref, watch } from 'vue'
import { useDocumentVisibility, useTimestamp } from '@vueuse/core'
import { useMonitorRequest } from './useMonitor'

// Keep one request owner per drawer. A poll can be interrupted by an explicit
// action, but must never interrupt a preview, confirmation or write.
export function useDetailRefresh<T>(options: {
  id: () => number | undefined
  interval: () => number
  locked: () => boolean
  covered?: () => boolean
  revalidateOnShow?: boolean
  read: (id: number, signal: AbortSignal) => Promise<T>
  apply: (row: T, id: number) => void
}) {
  const flow = useMonitorRequest()
  const background = ref(false)
  const visible = useDocumentVisibility()
  const shown = computed(() => visible.value === 'visible' && !options.covered?.())
  const updatedAt = ref<number>()
  const { timestamp: now, pause, resume } = useTimestamp({ controls: true, interval: 1000, immediate: false })
  const delay = computed(() => options.id() && !flow.message.value && !flow.writing.value &&
    !options.locked() && shown.value ? options.interval() : 0)
  // If a tab sleeps or a read hangs, don't present two missed refreshes as
  // a live result. Keep the last successful historical snapshot on screen.
  const stale = computed(() => updatedAt.value == null ||
    (options.interval() > 0 && now.value - updatedAt.value >= 30000))

  function read(quiet: boolean, onShow = false) {
    const id = options.id()
    if (!id || flow.busy.value || options.locked()) return
    // Finishing recovery ends polling. Membership and cache state can still
    // change outside this drawer, so recheck a known snapshot on returning.
    if (quiet && !delay.value && !(onShow && options.revalidateOnShow && updatedAt.value != null &&
      shown.value && !flow.message.value)) return
    void flow.request(signal => {
      background.value = quiet
      return options.read(id, signal)
    }, row => {
      options.apply(row, id)
      now.value = updatedAt.value = Date.now()
    })
  }

  watch(flow.busy, busy => { if (!busy) background.value = false }, { flush: 'sync' })
  watch(flow.failure, code => { if (code) updatedAt.value = undefined }, { flush: 'sync' })
  watch(options.id, id => {
    updatedAt.value = undefined
    now.value = Date.now()
    if (id) resume()
    else pause()
  }, { immediate: true, flush: 'sync' })
  watch(delay, (ms, _, cleanup) => {
    if (!ms) return
    const timer = setInterval(() => read(true), ms)
    cleanup(() => clearInterval(timer))
  })
  watch([shown, options.locked], ([show, locked], [wasShown]) => {
    if ((!show || locked) && background.value) flow.clear()
    if (show && !wasShown) {
      now.value = Date.now()
      if (!locked) read(true, true)
    }
  }, { flush: 'sync' })

  return {
    ...flow, now, stale, updatedAt,
    // Background GETs leave focused buttons and expanded reports mounted.
    busy: computed(() => flow.busy.value && !background.value),
    refresh: () => read(false)
  }
}
