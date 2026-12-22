import { computed, ref, shallowRef, watch } from 'vue'
import { candyMonitorAPI as api, type MonitorPolicy } from '@/api/admin/candyMonitor'
import { useMonitorRequest, type MonitorSession } from './useMonitor'
import { useMonitorPage, type MonitorPane, type MonitorScope } from './useMonitorPage'
import { withoutPolicy } from './monitorScope'

type HistoryPane = Exclude<MonitorPane, 'targets'>
function freshTargets() {
  return { term: '', onlyAttention: false, page: 1, offset: 0, expanded: new Set<number>() }
}
export type TargetPosition = ReturnType<typeof freshTargets>
type Position = { filters: MonitorScope, page: number, scroll: number, expanded: number[] }

// Only positions are cached. Never keep answer bodies or old permissions in
// another scope. Returning to an earlier scope always issues a fresh GET.
export function useMonitorBoard(owner: MonitorSession) {
  // Never combine two paginated lists on the client. Inactive includes
  // saved policies that have never run as well as explicitly paused ones.
  const policies = useMonitorPage(owner, (filters, signal) =>
    api.policies(filters.status === 'paused' ? { ...filters, status: 'inactive' } : filters, signal))
  const runs = useMonitorPage(owner, api.runs)
  const actions = useMonitorPage(owner, api.actions)
  const pane = ref<MonitorPane>('runs')
  const onLeft = ref(true)
  const targets = ref(freshTargets())
  const selectedId = ref<number>()
  const positions = new Map<number, Record<HistoryPane, Position> & { targets: TargetPosition }>()
  const history = computed(() => pane.value === 'actions' ? actions : runs)
  const selectedHere = computed(() => policies.data?.items.find(item => item.id === selectedId.value))
  const remote = shallowRef<MonitorPolicy>()
  const lookup = useMonitorRequest(owner)
  const selected = computed(() => selectedHere.value || (remote.value?.id === selectedId.value ? remote.value : undefined))
  const scopeError = computed(() => selectedHere.value ? '' : lookup.message.value)
  const selectedFailed = computed(() => !!selectedHere.value && !!policies.failure || !!scopeError.value)
  const combinedKey = computed(() => `${pane.value}-${selectedId.value || 0}`)

  async function resolveSelected(background = false) {
    const id = selectedId.value
    if (!id || selectedHere.value || (background && (lookup.busy.value || lookup.failure.value))) return
    await lookup.request(signal => api.policy(id, signal), policy => {
      if (id === selectedId.value && policy.id === id && !selectedHere.value) remote.value = policy
    })
    if (['forbidden', 'compliance', 'missing'].includes(lookup.failure.value)) remote.value = undefined
  }

  watch(selectedHere, (value, previous) => {
    if (value) {
      lookup.clear()
      remote.value = undefined
    } else if (previous && selectedId.value === previous.id && !owner.expired.value) {
      remote.value = undefined
      if (!policies.failure) void resolveSelected()
    }
  }, { flush: 'sync' })

  function remember() {
    const id = selectedId.value ?? 0
    // Keep the all-policies location and evict the least recently used policy.
    positions.delete(id)
    positions.set(id, { runs: runs.state(), actions: actions.state(), targets: targets.value })
    if (positions.size > 32) {
      for (const key of positions.keys()) {
        if (key !== 0) {
          positions.delete(key)
          break
        }
      }
    }
  }

  function setScope(id?: number) {
    if (selectedId.value === id) return false
    remember()
    lookup.clear()
    remote.value = undefined
    selectedId.value = id
    const prior = positions.get(id ?? 0)
    targets.value = prior?.targets || freshTargets()
    for (const [name, list] of [['runs', runs], ['actions', actions]] as const) {
      const saved = prior?.[name]
      // An account drill-down is local to its policy. A policy opened for
      // the first time must not inherit unrelated targets or action filters.
      const filters = saved?.filters ?? {}
      list.reset(id ? { ...withoutPolicy(filters), policy_id: id } : filters, saved?.page, saved?.scroll, saved?.expanded)
    }
    void resolveSelected()
    return true
  }

  function show(next: MonitorPane) {
    if (next === 'targets' && !selectedId.value) return
    if (pane.value !== next && pane.value !== 'targets' && history.value.busy) history.value.clear()
    onLeft.value = false
    pane.value = next
    if (next !== 'targets') void history.value.read()
  }

  function select(id: number, next: MonitorPane = 'targets') {
    setScope(id)
    show(next)
  }

  function attention(id: number) {
    select(id)
    Object.assign(targets.value, { term: '', onlyAttention: true, page: 1, offset: 0 })
  }

  function openActions(id: number) {
    setScope(id)
    actions.reset({ policy_id: id, status: 'unresolved' })
    show('actions')
  }

  function all() {
    setScope()
    for (const list of [runs, actions]) {
      if (list.applied.policy_id || list.applied.policy_name) list.reset(withoutPolicy(list.applied))
    }
    show(pane.value === 'targets' ? 'runs' : pane.value)
  }

  function unresolved() {
    setScope()
    actions.reset({ status: 'unresolved' })
    show('actions')
  }

  function forgetPolicies(ids: number[]) {
    if (selectedId.value && ids.includes(selectedId.value)) {
      setScope()
      if (pane.value === 'targets') pane.value = 'runs'
    }
    for (const id of ids) positions.delete(id)
  }

  function applyHistory(filters: MonitorScope) {
    const next = selectedId.value ? { ...withoutPolicy(filters), policy_id: selectedId.value } : filters
    return history.value.apply(next)
  }

  function forAccount(accountId: number, next: HistoryPane) {
    const list = next === 'runs' ? runs : actions
    const policy_id = selectedId.value
    list.reset({ ...(policy_id ? { policy_id } : {}), account_id: accountId })
    show(next)
  }

  function refresh(background = false, includeHistory = true) {
    return Promise.all([
      policies.read(background),
      !includeHistory || pane.value === 'targets' ? undefined : history.value.read(background),
      selectedHere.value || lookup.busy.value ? undefined : resolveSelected(background)
    ])
  }

  // A refresh issued before a drawer opened can move its source row off
  // the page. Keep the displayed rows pinned but let first reads finish.
  function interruptReads(keepInitial = false) {
    for (const list of [policies, actions, runs]) {
      if (list.busy && (!keepInitial || list.data)) list.clear()
    }
    if (lookup.busy.value && (!keepInitial || remote.value)) lookup.clear()
  }

  function reset(filters: MonitorScope = {}, tab?: string) {
    lookup.clear()
    selectedId.value = undefined
    targets.value = freshTargets()
    remote.value = undefined
    positions.clear()
    pane.value = tab === 'actions' ? 'actions' : 'runs'
    onLeft.value = tab !== 'actions' && tab !== 'runs'
    for (const list of [policies, actions, runs]) list.reset(filters)
  }

  return {
    policies, runs, actions, pane, onLeft, history, selectedId, selected,
    scopeError, selectedFailed, scopeBusy: lookup.busy, combinedKey, targets, attention, openActions,
    select, all, show, unresolved, forgetPolicies, forAccount, resolveSelected, applyHistory, refresh, interruptReads, reset
  }
}

export type MonitorBoard = ReturnType<typeof useMonitorBoard>
