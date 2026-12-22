import { shallowRef, watch } from 'vue'
import { useDocumentVisibility } from '@vueuse/core'

// A short policy can outlive its count several times between two 15 s reads.
// Only wake the visible list at a reported deadline. Never infer a new count
// or dispatch an extra request. Old servers may omit a deadline.
export function useEvidenceExpiry(deadlines: () => (string | undefined)[]) {
  const visible = useDocumentVisibility()
  const now = shallowRef(Date.now())
  watch([deadlines, visible], ([values, state], _, cleanup) => {
    if (state !== 'visible') return
    const times = values.flatMap(value => value ? [Date.parse(value)] : [])
    let timer: ReturnType<typeof setTimeout> | undefined
    function check() {
      now.value = Date.now()
      const next = times.reduce((min, time) => time > now.value && time < min ? time : min, Infinity)
      if (Number.isFinite(next)) timer = setTimeout(check, Math.min(next - now.value, 2_147_483_647))
    }
    check()
    cleanup(() => clearTimeout(timer))
  }, { immediate: true })
  return (until?: string) => !!until && !(Date.parse(until) > now.value)
}
