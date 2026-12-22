import { computed, ref, shallowRef, watch, type Ref } from 'vue'
import { useDocumentVisibility, useTimestamp } from '@vueuse/core'
import { candyAdminID } from '@/api/admin/candyEvaluationSession'
import { candyMonitorAPI } from '@/api/admin/candyMonitor'
import type { MonitorTrend } from '@/api/admin/candyTrend'
import { useMonitorSession } from '../candyMonitor/useMonitor'

type Failure = 'load' | 'missing' | 'forbidden' | 'compliance' | 'rateLimited'

export interface TrendState {
  item?: MonitorTrend
  enabled?: boolean
  asOf?: string
  loading?: boolean
  error?: Failure
}

interface TrendOptions {
  accounts: Ref<{ id: number; membership_version?: number; schedulable: boolean }[]>
  loading: Ref<boolean>
  manualOpen: () => boolean
  pollingPaused: () => boolean
  syncAccounts: () => Promise<'applied' | 'deferred' | 'error'>
  visible: () => boolean
  scope: () => string
  admin: () => number | undefined
}

const batchSize = 100
const closeDelays = [300, 900, 2100]
const activeInterval = 15_000
const idleInterval = 45_000

export function useCandyTrend(options: TrendOptions) {
  const { current, expired } = useMonitorSession()
  const owner = options.admin()
  if (!owner) expired.value = true
  const visibility = useDocumentVisibility()
  const trends = shallowRef(new Map<number, TrendState>())
  const controls = new Map<number, string>()
  const changedDuringRead = new Set<number>()
  const pendingControls = shallowRef(new Map<number, number>())
  const syncingControls = ref(false)
  let controlRevision = 0
  let syncRetryAt = 0
  const revision = ref(0)
  const ready = ref(!options.loading.value)
  const now = useTimestamp({ interval: activeInterval })
  let lastRead = 0
  let retryAt = 0
  let pending: AbortController | undefined
  let closing: { id: number; attempt: number; settled?: Promise<void> } | undefined
  let waitingForClose: typeof closing
  let backgroundRevision = -1
  let stopRecheck: (() => void) | undefined

  function sameSession() {
    if (!current() || !owner || options.admin() !== owner || candyAdminID() !== owner) expired.value = true
    return !expired.value
  }

  function clear() {
    pending?.abort()
    pending = undefined
    waitingForClose = undefined
    trends.value = new Map()
    controls.clear()
    changedDuringRead.clear()
    pendingControls.value = new Map()
    syncRetryAt = 0
  }

  watch(options.admin, sameSession, { flush: 'sync' })
  watch(options.manualOpen, open => {
    if (open) {
      stopRecheck?.()
      stopRecheck = undefined
      waitingForClose = undefined
    }
  }, { flush: 'sync' })
  // Hiding the column stops its reads and retries. Never re-enable a switch
  // with a known conflict until an authoritative account list has arrived.
  function confirmHiddenList() {
    if (!options.visible()) {
      controls.clear()
      pendingControls.value = new Map()
      syncRetryAt = 0
    }
  }
  watch(options.accounts, () => {
    if (options.loading.value) confirmHiddenList()
  }, { flush: 'sync' })
  watch(expired, clear, { flush: 'sync' })
  // A filter can change before the debounced table fetch begins. Do not query
  // the old page during that interval, even if its IDs would still be visible.
  watch(options.scope, () => {
    ready.value = false
    clear()
  }, { flush: 'sync' })
  watch(options.loading, loading => {
    ready.value = !loading
    if (loading) pending?.abort()
    else refresh()
  }, { flush: 'sync' })

  const pageIDs = computed(() => [...new Set(options.accounts.value.map(row => row.id))])
  watch(pageIDs, ids => {
    const page = new Set(ids)
    for (const id of controls.keys()) if (!page.has(id)) controls.delete(id)
    if ([...pendingControls.value.keys()].some(id => !page.has(id))) {
      pendingControls.value = new Map([...pendingControls.value].filter(([id]) => page.has(id)))
    }
  })
  const query = computed(() => {
    if (!ready.value || expired.value || visibility.value !== 'visible' || !options.visible()) return ''
    return pageIDs.value.join(',')
  })

  // A successful local edit is newer than the cached control version, even
  // if a second administrator restores that same version before the next poll.
  function invalidateControls(ids: number[]) {
    for (const id of ids) {
      controls.delete(id)
      if (pending && !pending.signal.aborted) changedDuringRead.add(id)
    }
  }

  // A trend response can only invalidate the account row. Fetch its actual scheduling
  // flag, groups and membership version together from the ordinary lite list.
  function observeControls(ids: number[], rows: Map<number, TrendState>) {
    const displayed = new Map(options.accounts.value.map(account => [
      account.id, `${account.membership_version ?? 0}:${account.schedulable ? 1 : 0}`
    ]))
    let changes: Map<number, number> | undefined
    for (const id of ids) {
      const row = rows.get(id)
      if (!row?.item || row.error || changedDuringRead.has(id)) continue
      const key = row.item.control_version
      const previous = controls.get(id) ?? displayed.get(id)
      controls.set(id, key)
      if (previous === key) continue
      changes ??= new Map(pendingControls.value)
      changes.set(id, ++controlRevision)
    }
    if (changes) pendingControls.value = changes
  }

  const canSyncControls = computed(() => pendingControls.value.size > 0 && ready.value &&
    options.visible() && !syncingControls.value && !expired.value && visibility.value === 'visible' && !options.pollingPaused())
  watch([canSyncControls, now], async ([available]) => {
    if (!available || document.hidden || Date.now() < syncRetryAt || !sameSession()) return
    const batch = pendingControls.value
    syncingControls.value = true
    try {
      const result = await options.syncAccounts()
      if (result === 'applied') {
        // Keep changes received after the list request began, even on the same row.
        const remaining = new Map(pendingControls.value)
        for (const [id, version] of batch) if (remaining.get(id) === version) remaining.delete(id)
        pendingControls.value = remaining
      } else if (result === 'error') {
        syncRetryAt = Date.now() + activeInterval
      }
    } finally {
      syncingControls.value = false
    }
  })

  function refresh(background = false) {
    if (background) {
      if (closing || (stopRecheck && !waitingForClose) || (pending && !pending.signal.aborted)) return
      // Independent status polling and the account ETag refresh can coincide.
      if (Date.now() - lastRead < 1000 || Date.now() < retryAt) return
      if ([...trends.value.values()].some(row => row.error === 'forbidden' || row.error === 'compliance')) return
    }
    // A detached cancellation may finish much later. Continue refreshing the
    // other accounts and transfer the follow-up to the newest page request.
    closing = background ? waitingForClose : undefined
    revision.value++
    if (background) backgroundRevision = revision.value
  }

  function refreshAfterClose(id: number, settled?: Promise<void>, attempt = 0) {
    closing = { id, settled, attempt }
    revision.value++
  }

  // Keep the visible column current even when the account list itself does
  // not refresh. Reuse the page batch and skip ticks during other activity.
  watch(now, at => {
    if (!query.value || document.hidden || options.pollingPaused()) return
    const active = [...trends.value.values()].some(row => row.enabled) || waitingForClose !== undefined
    if (at - lastRead >= (active ? activeInterval : idleInterval)) refresh(true)
  })

  watch([query, revision], async ([key, version], _, onCleanup) => {
    const check = closing
    closing = undefined
    if (!key || !sameSession()) {
      if (!options.loading.value) trends.value = new Map()
      return
    }
    const page = key.split(',').map(Number)
    const retry = check && check.attempt > 0
    if (retry && (!page.includes(check.id) || !options.visible() || options.manualOpen())) return
    const ids = retry ? [check.id] : page
    const controller = new AbortController()
    pending = controller
    changedDuringRead.clear()
    lastRead = Date.now()
    let timer: ReturnType<typeof setTimeout> | undefined
    const stop = () => {
      clearTimeout(timer)
      controller.abort()
    }
    if (retry) stopRecheck = stop
    onCleanup(() => {
      stop()
      waitingForClose = undefined
      stopRecheck = undefined
    })
    const stale = () => controller.signal.aborted || version !== revision.value || key !== query.value || !sameSession()
    // Background refreshes keep the same page stable while reading. Explicit
    // reloads and scope changes clear old results immediately.
    const background = backgroundRevision === version && !retry
    backgroundRevision = -1
    const next = retry || background ? new Map(trends.value) : new Map<number, TrendState>()
    if (!retry && !background) {
      for (const id of ids) next.set(id, { asOf: trends.value.get(id)?.asOf, loading: true })
      trends.value = next
    }

    // Keep the full-page lookup bounded and independent of row virtualization.
    // One failing batch must not prevent the main account table from rendering.
    for (let start = 0; start < ids.length; start += batchSize) {
      if (stale()) return
      if (Date.now() < retryAt) {
        for (const id of ids.slice(start)) next.set(id, { asOf: next.get(id)?.asOf, error: 'rateLimited' })
        break
      }
      const batch = ids.slice(start, start + batchSize)
      try {
        const data = await candyMonitorAPI.trends(batch, controller.signal)
        if (stale()) return
        const receivedAt = Date.parse(data.as_of)
        if (!Number.isFinite(receivedAt)) throw new Error()
        const items = new Map(data.items.map(item => [item.account_id, item]))
        for (const id of batch) {
          const previous = next.get(id)
          const item = items.get(id)
          if (!item) next.set(id, { error: 'missing' })
          else if (previous?.asOf && receivedAt < Date.parse(previous.asOf)) {
            next.set(id, { asOf: previous.asOf, error: 'load' })
          } else {
            next.set(id, { item, enabled: data.enabled, asOf: data.as_of })
          }
        }
      } catch (error) {
        if (stale()) return
        const { status, retry_after_seconds } = (error ?? {}) as { status?: number; retry_after_seconds?: number }
        if (status === 401 || status === 403 || status === 423) {
          const failure = status === 423 ? 'compliance' : 'forbidden'
          for (const id of page) next.set(id, { error: failure })
          break
        }
        if (status === 429) {
          retryAt = Date.now() + 1000 * Math.max(1, retry_after_seconds || 30)
        }
        for (const id of batch) {
          if (status === 404) next.set(id, { error: 'missing' })
          else next.set(id, { asOf: next.get(id)?.asOf, error: status === 429 ? 'rateLimited' : 'load' })
        }
      }
      if (start + batchSize < ids.length) trends.value = new Map(next)
    }
    if (!stale()) {
      trends.value = new Map(next)
      pending = undefined
      stopRecheck = undefined
      observeControls(ids, next)

      // The close event can reach the list before the detached cancellation
      // commits. Recheck just that row and only after its previous read ends.
      if (!check || check.attempt >= closeDelays.length || !options.visible() || options.manualOpen()) return
      const row = next.get(check.id)
      if (!row || row.error || (!check.settled && !row.item?.manual_busy)) return
      stopRecheck = stop
      // A close during creation may initially read the previous report, or
      // none. Start the bounded follow-up only after our cancellation settles.
      if (check.settled) {
        waitingForClose = check
        await check.settled
        if (stale() || options.manualOpen()) return
        waitingForClose = undefined
      }
      timer = setTimeout(() => {
        if (!stale()) refreshAfterClose(check.id, undefined, check.attempt + 1)
      }, closeDelays[check.attempt])
    }
  }, { immediate: true })

  return { trends, pendingControls, invalidateControls, confirmHiddenList, refresh, refreshAfterClose, sameSession, expired }
}
