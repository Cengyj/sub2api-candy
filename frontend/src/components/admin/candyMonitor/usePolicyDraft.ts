import { computed, getCurrentInstance, onBeforeUnmount, ref, watch, watchEffect } from 'vue'
import type { Router } from 'vue-router'

interface DraftOptions {
  active: () => boolean
  writing: () => boolean
  snapshot: () => string
  close: () => void
}

// Guard all exit paths with one prompt. A route guard is registered before
// query watchers so a new account deep link cannot silently replace a draft.
export function usePolicyDraft({ active, writing, snapshot, close }: DraftOptions) {
  const original = ref(snapshot())
  const dirty = computed(() => active() && original.value !== snapshot())
  const confirming = ref(false)
  let leave: ((allowed: boolean) => void) | undefined

  function resolve(allowed: boolean) {
    const finish = leave
    leave = undefined
    confirming.value = false
    finish?.(allowed)
  }

  function start() {
    resolve(false)
    original.value = snapshot()
  }

  function requestClose() {
    if (!active() || writing() || confirming.value) return
    if (!dirty.value) return close()
    leave = allowed => { if (allowed && active() && !writing()) close() }
    confirming.value = true
  }

  function discard() {
    if (confirming.value && active() && !writing()) resolve(true)
  }

  // Standalone mounts (including embedded settings) might not have a router.
  const router: Router | undefined = getCurrentInstance()?.appContext.config.globalProperties.$router
  const unregister = router?.beforeEach((to, from) => {
    if (!active() || to.fullPath === from.fullPath) return true
    if (writing() || confirming.value) return false
    if (!dirty.value) return true
    return new Promise<boolean>(finish => {
      leave = finish
      confirming.value = true
    })
  })
  function warn(event: BeforeUnloadEvent) {
    if (!active() || (!dirty.value && !writing())) return
    event.preventDefault()
    event.returnValue = true
  }
  watchEffect(cleanup => {
    if (!active() || (!dirty.value && !writing())) return
    window.addEventListener('beforeunload', warn)
    cleanup(() => window.removeEventListener('beforeunload', warn))
  }, { flush: 'sync' })
  watch(active, open => { if (!open) resolve(false) }, { flush: 'sync' })
  onBeforeUnmount(() => {
    unregister?.()
    resolve(false)
  })
  return { dirty, confirming, start, requestClose, discard, keep: () => resolve(false) }
}
