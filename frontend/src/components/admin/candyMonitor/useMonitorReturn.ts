import { nextTick, onScopeDispose, watch, type Ref } from 'vue'
import type { MonitorAction, MonitorPolicy, MonitorRun } from '@/api/admin/candyMonitor'
import type { MonitorBoard } from './useMonitorBoard'
import { otherGroupIDs } from './usePolicySignals'

// Pin the visible lists while a detail drawer is open. Only an accepted,
// changed snapshot invalidates the matching list or policy projection.
export function useMonitorReturn(
  board: MonitorBoard,
  paused: Ref<boolean>,
  refreshing: Ref<boolean>,
  visible: Ref<DocumentVisibilityState>,
  current: () => boolean,
  refreshSite: () => void
) {
  const changed = new Set<'policies' | 'actions' | 'runs'>()
  const generations = new Map<'policies' | 'actions' | 'runs', number>()
  let flushing = false
  let waitingForReads = false
  let flushEpoch = 0
  let origin: HTMLElement | null = null
  let region: HTMLElement | null = null

  function mark(key: 'policies' | 'actions' | 'runs') {
    // Switching to a hidden history pane always performs a fresh read.
    if (key !== 'policies' && key !== board.pane.value) return
    changed.add(key)
    generations.set(key, (generations.get(key) || 0) + 1)
  }

  // Linked actions and their evidence can reveal a deletion before the
  // underlying history page refreshes. Retire all links to that policy.
  function observedDeletion(row: MonitorRun | MonitorAction, policy?: MonitorPolicy) {
    if (!row.policy_deleted) return
    if (policy) mark('policies')
    const pane = board.pane.value
    if (pane !== 'targets' && board[pane].data?.items.some(item => item.policy_id === row.policy_id && !item.policy_deleted)) {
      mark(pane)
    }
  }

  function observedAction(row: MonitorAction, previous?: MonitorAction) {
    const source = board.actions.data?.items.find(a => a.id === row.id)
    const policy = board.selected.value?.id === row.policy_id ? board.selected.value :
      board.policies.data?.items.find(p => p.id === row.policy_id)
    observedDeletion(row, policy)
    // A target points at its current or last disposition. An older disposition
    // of that account is not an out-of-date copy of the current one.
    const target = policy?.targets.find(t => t.account_id === row.account_id && t.action_id === row.id)
    if (board.pane.value === 'runs' && board.runs.data?.items.some(run => run.action_id === row.id &&
      run.action_state && (run.action_state !== row.state || run.action_sync !== row.sync ||
        run.action_control_kind !== row.control_kind))) mark('runs')
    const prior = previous || source
    const groups = otherGroupIDs(row).join()
    const groupsChanged = !!row.control_kind && (
      (!!prior && prior.control_kind === row.control_kind && otherGroupIDs(prior).join() !== groups) ||
      (!!target && otherGroupIDs(target, policy?.config.group_id ?? row.group_id).join() !== groups)
    )
    if ((prior && (prior.version !== row.version || prior.state !== row.state || prior.streak !== row.streak ||
      prior.recovery_mode !== row.recovery_mode || prior.recovery_unverified !== row.recovery_unverified ||
      prior.streak_expires_at !== row.streak_expires_at ||
      prior.sync !== row.sync || prior.projection !== row.projection || prior.decision !== row.decision ||
      prior.policy_state !== row.policy_state || prior.reason !== row.reason)) ||
      (previous && previous.recovery_run_ids?.join() !== row.recovery_run_ids?.join()) ||
      (target && (target.membership !== row.state || target.sync !== row.sync ||
        (row.state === 'removed' && target.streak !== row.streak))) || groupsChanged) {
      mark('actions')
      mark('policies')
    }
    if (policy && row.policy_state && policy.state !== row.policy_state) {
      mark('policies')
    }
  }

  function observedRun(row: MonitorRun, previous?: MonitorRun) {
    const prior = previous || board.runs.data?.items.find(r => r.id === row.id)
    const policy = board.selected.value?.id === row.policy_id ? board.selected.value :
      board.policies.data?.items.find(p => p.id === row.policy_id)
    observedDeletion(row, policy)
    const target = policy?.targets.find(t => t.account_id === row.account_id && t.last_attempt?.run_id === row.id)
    const attemptChanged = (left?: MonitorRun['result'], right?: MonitorRun['result']) =>
      !!left !== !!right || !!left && !!right && (
        left.status !== right.status || left.calls !== right.calls || left.scored !== right.scored ||
        left.correct !== right.correct || left.incorrect !== right.incorrect || left.failed !== right.failed ||
        left.ungradable !== right.ungradable || left.cancelled !== right.cancelled ||
        left.dispatch_uncertain !== right.dispatch_uncertain || left.reason !== right.reason ||
        left.model !== right.model || left.upstream_model !== right.upstream_model || left.effort !== right.effort ||
        left.mode !== right.mode || left.planned !== right.planned || left.report_id !== right.report_id ||
        left.expires_at !== right.expires_at
      )
    if ((prior && (prior.status !== row.status || prior.streak !== row.streak || prior.decision !== row.decision ||
      prior.recovery_mode !== row.recovery_mode ||
      prior.reason !== row.reason || prior.action_id !== row.action_id || prior.finished_at !== row.finished_at ||
      prior.action_state !== row.action_state || prior.action_control_kind !== row.action_control_kind ||
      prior.action_sync !== row.action_sync ||
      attemptChanged(prior.result, row.result))) ||
      (target && (target.last_attempt?.status !== row.status || attemptChanged(target.last_attempt, row.result) ||
        (row.origin !== 'once' && row.status === 'completed' &&
          (target.streak !== row.streak || target.decision !== row.decision))))) {
      mark('runs')
      if (policy) mark('policies')
    }
  }

  function flush() {
    waitingForReads = false
    if (paused.value || !changed.size || visible.value !== 'visible' || !current()) return
    // A cancelled adapter request can hang after the list owner has already
    // released its busy state. That stale flight must not block a later return.
    if (flushing && !refreshing.value) {
      flushing = false
      flushEpoch++
    }
    if (refreshing.value) {
      // The other panel may still be loading its first page. A return
      // should not interrupt that read or have to wait for the next poll.
      waitingForReads = true
      return
    }
    const pane = board.pane.value
    const historyChanged = pane !== 'targets' && changed.has(pane)
    const history = pane === 'runs' ? board.runs : pane === 'actions' ? board.actions : undefined
    const requested = new Set<'policies' | 'actions' | 'runs'>()
    if (changed.has('policies') && !board.policies.failure) requested.add('policies')
    if (historyChanged && history && !history.failure) requested.add(pane as 'actions' | 'runs')
    if (!requested.size) return
    const before = { policies: board.policies.updated, actions: board.actions.updated, runs: board.runs.updated }
    const versions = new Map([...requested].map(key => [key, generations.get(key) || 0]))
    flushing = true
    const flight = ++flushEpoch
    refreshSite()
    void board.refresh(true, historyChanged).then(() => {
      if (flight !== flushEpoch) return
      for (const key of requested) {
        const page = key === 'policies' ? board.policies : board[key]
        if (page.updated !== before[key] && generations.get(key) === versions.get(key)) changed.delete(key)
      }
    }).finally(() => {
      if (flight !== flushEpoch) return
      flushing = false
      if (!paused.value && !refreshing.value && [...requested].some(key => changed.has(key))) flush()
    })
  }

  function expiredRun(row: MonitorRun) {
    if (row.origin === 'once') return
    const hasLiveCount = (value?: { decision: string, streak: number }) =>
      !!value && (value.streak > 0 || value.decision !== 'none')
    const listedRun = board.runs.data?.items.find(item => item.id === row.id)
    if (hasLiveCount(listedRun)) mark('runs')
    const selected = board.selected.value?.id === row.policy_id ? board.selected.value : undefined
    const listedPolicy = board.policies.data?.items.find(policy => policy.id === row.policy_id)
    const targetHasLiveCount = (policy?: MonitorPolicy) =>
      !!policy?.targets.some(target => target.last_attempt?.run_id === row.id && hasLiveCount(target))
    if (targetHasLiveCount(selected) || targetHasLiveCount(listedPolicy)) mark('policies')
  }

  watch(paused, active => {
    if (active) {
      const button = document.activeElement
      region = button?.closest<HTMLElement>('.monitor-desk [role="region"][tabindex="0"]') || null
      origin = region && button instanceof HTMLElement ? button : null
    } else flush()
  }, { flush: 'post' })

  // If a newer drawer interrupted the return read, retain the invalidation
  // until that drawer closes and the current panel can accept a fresh GET.
  watch([paused, refreshing], async ([active, loading]) => {
    if (active || loading) return
    if (waitingForReads && !flushing) flush()
    if (!region) return
    await nextTick()
    if (paused.value || refreshing.value || !region) return
    const destination = origin?.isConnected && !origin.matches(':disabled') ? origin : region
    origin = region = null
    if (visible.value !== 'visible' || !destination.isConnected || document.activeElement !== document.body ||
      document.body.classList.contains('modal-open') || destination.closest('[inert]') || !current()) return
    destination.focus({ preventScroll: true })
  }, { flush: 'post' })

  function reset() {
    changed.clear()
    generations.clear()
    origin = region = null
    flushing = false
    waitingForReads = false
    flushEpoch++
  }
  onScopeDispose(reset)
  return { observedAction, observedRun, expiredRun, reset, acknowledge: () => changed.clear() }
}
