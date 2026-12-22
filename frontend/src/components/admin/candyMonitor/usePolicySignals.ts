import type { MonitorAction, MonitorPolicy, MonitorRecoveryMode, MonitorSettings, MonitorTarget } from '@/api/admin/candyMonitor'
import { useI18n } from 'vue-i18n'
import { formatDateTime } from '@/utils/format'
import { useCandyLimitLabels } from '@/components/admin/account/useCandyLimitLabels'
import { manuallyManaged, useCandyCheckLabels } from './checkLabels'
import { recoveryThreshold, useMonitorMessages } from './useMonitor'

export const inControl = (row: MonitorTarget) => ['removed', 'conflict'].includes(row.membership)
export const lockedPolicy = (policy: MonitorPolicy) => policy.targets.some(inControl)
export const hasPendingSync = (sync: string) => !!sync && sync !== 'synced'
export const deletionBlocked = (policy: MonitorPolicy) => policy.targets.some(row => inControl(row) || hasPendingSync(row.sync))

// Only an active move accounts for membership in the destination.
// An old destination may now be an independently retained membership.
export function otherGroupIDs(row: MonitorTarget | MonitorAction, sourceGroup?: number) {
  const action = 'current_group_ids' in row
  const state = action ? row.state : row.membership
  const source = action ? row.group_id : sourceGroup
  const destination = state === 'removed' && row.control_kind === 'move' ? row.target_group_id : undefined
  const ids = action ? row.current_group_ids : row.remaining_group_ids
  return [...new Set((ids || []).filter(id => id !== source && id !== destination))].sort((a, b) => a - b)
}

export const actionTone = (key: string): 'manual' | 'passed' | 'held' | 'review' => {
  if (key === 'taken_over') return 'manual'
  if (key === 'restored') return 'passed'
  return key === 'removed' ? 'held' : 'review'
}

// Cache projection is independent of the scheduling safeguard. A missing
// safeguard, unknown policy state or impossible streak is not proof
// of progress, even if the latest test happened to pass.
function checkProgress(
  site: MonitorSettings | undefined, state: MonitorPolicy['state'] | undefined,
  sync: string, streak: number, mode?: MonitorRecoveryMode
) {
  if (!site || !state || sync !== 'synced') return 'review'
  if (!site.enabled || state !== 'enabled') return 'paused'
  if (!site.fleet_ready) return 'review'
  const required = recoveryThreshold(mode)
  if (!required && mode !== 'manual') return 'review'
  if (!Number.isInteger(streak) || streak < 0 || streak > required) return 'review'
  return mode === 'manual' ? 'manual' : 'active'
}

export function recoveryState(row?: MonitorAction, site?: MonitorSettings, expired = false) {
  if (!row?.control_kind || row.state !== 'removed' || row.policy_deleted) return 'none'
  if (row.recovery_unverified) return 'review'
  const state = checkProgress(site, row.policy_state, row.sync, row.streak, row.recovery_mode)
  return state === 'active' && expired ? 'expired' : state
}

// Short dates keep years at boundaries and the exact local time in title.
export function eventTime(at: string) {
  return formatDateTime(at, { hour: '2-digit', minute: '2-digit', second: '2-digit', hour12: false })
}

export function eventDate(at: string, now = Date.now()) {
  return formatDateTime(at, {
    ...(new Date(at).getFullYear() === new Date(now).getFullYear() ? {} : { year: 'numeric' as const }),
    month: '2-digit', day: '2-digit'
  })
}

export function usePolicySignals() {
  const { t } = useI18n()
  const { outcome, notice, policyNotice, membership } = useCandyCheckLabels()
  const { briefReason, label, retestProgress } = useMonitorMessages()
  const { limitLabel } = useCandyLimitLabels()
  const accountName = (row: MonitorTarget) => row.name || t('admin.candyMonitor.account', { id: row.account_id })
  const targetWarning = (row: MonitorTarget) => notice(row.last_attempt?.reason) || policyNotice(row.reason)
  const actionState = (row: MonitorTarget) =>
    row.reason === 'authorization_revoked' && inControl(row) ? 'conflict' :
      manuallyManaged(row) ? 'taken_over' : row.membership

  function priority(row: MonitorTarget) {
    if (actionState(row) === 'conflict' || hasPendingSync(row.sync)) return 0
    if (row.membership === 'removed') return 1
    if (manuallyManaged(row)) return 4
    const result = row.last_attempt && outcome(row.last_attempt, row.reason)
    if (result?.tone === 'wrong' || result?.tone === 'warning') return 2
    if (['skipped', 'expired'].includes(row.last_attempt?.status ?? '') ||
        ['authorization_revoked', 'membership_changed', 'guard_unavailable'].includes(row.reason) ||
        (!row.eligible && !['disabled', 'paused', 'emergency_stop', 'expired'].includes(row.reason))) return 3
    return 4
  }

  // A saved scope may have changed before the first check. Keep the same
  // account filter, but do not present a stale draft as a failed patrol.
  function draftNeedsReview(policy: MonitorPolicy) {
    if (policy.state !== 'draft') return false
    let changed = false
    for (const row of policy.targets) {
      if (row.last_attempt || row.last_valid || row.action_id || inControl(row) || hasPendingSync(row.sync) || manuallyManaged(row)) return false
      if (priority(row) >= 4) continue
      if (row.reason !== 'config_changed') return false
      changed = true
    }
    return changed
  }

  // One latest outcome does not describe the entire policy. Its next run
  // and any open dispositions may all belong to different accounts.
  function summary(policy: MonitorPolicy) {
    let latest: MonitorTarget | undefined
    let next: MonitorTarget | undefined
    let sample: MonitorTarget | undefined
    let unresolved = 0
    let attention = 0
    let limited = 0
    let sampleRank = 4
    let manual = 0
    for (const row of policy.targets) {
      if (row.last_attempt && (!latest?.last_attempt || Date.parse(row.last_attempt.at) > Date.parse(latest.last_attempt.at))) latest = row
      if (manuallyManaged(row)) manual++
      else if (row.next_due && (!next?.next_due || Date.parse(row.next_due) < Date.parse(next.next_due))) next = row
      if (inControl(row) || hasPendingSync(row.sync)) unresolved++
      const rank = priority(row)
      if (rank < 4) {
        attention++
        // The most recent observation is historical, independent of whether
        // this account currently has a scheduled wait.
        if (row.last_attempt?.reason === 'rate_limited') limited++
        if (rank < sampleRank) {
          sample = row
          sampleRank = rank
        }
      }
    }
    // The attention strip names the highest-priority account. Only that
    // account's reason belongs alongside its name, even if another ran last.
    const alert = sample || latest || policy.targets.find(targetWarning)
    const warning = alert && (!manuallyManaged(alert) || alert.last_attempt?.reason) ? targetWarning(alert) : ''
    const mark = latest?.last_attempt && outcome(latest.last_attempt, latest.reason)
    return {
      latest, mark, next, unresolved, attention, limited, sample, draftReview: draftNeedsReview(policy),
      warning: warning === 'rate_limited' ? limitLabel(alert?.last_attempt?.rate_limit) : briefReason(warning),
      manualOnly: manual > 0 && manual === policy.targets.length
    }
  }

  function disposition(row: MonitorTarget) {
    const state = actionState(row)
    if (['removed', 'conflict', 'taken_over', 'restored'].includes(state)) {
      return { tone: actionTone(state), text: membership({ ...row, membership: state }) }
    }
    return undefined
  }

  function targetProgress(row: MonitorTarget, policy: MonitorPolicy, site?: MonitorSettings, expired = false) {
    const active = site?.enabled && site.fleet_ready && policy.state === 'enabled'
    const desk = (key: string, args: Record<string, number> = {}) => t('admin.candyDesk.' + key, args)
    if (manuallyManaged(row) || row.membership === 'conflict') return ''
    if (row.control_kind && row.membership === 'removed') {
      const mode = policy.config.recovery_mode
      const progress = checkProgress(site, policy.state, row.sync, row.streak, mode)
      if (progress === 'paused') return desk('restoreWait')
      if (!row.eligible || progress === 'review') return desk('controlHold')
      if (expired && row.streak > 0 && progress === 'active') return desk('countExpired')
      return retestProgress(row.streak, mode)
    }
    if (expired && (row.streak > 0 || row.decision !== 'none')) return desk('countExpired')
    if (!policy.config.interval_seconds) return label(row.decision || 'none') + ' · ' + t('admin.candyMonitor.streak', { count: row.streak })
    if (policy.config.failure_action === 'none' || !active) return ''
    return desk('currentCount', { count: row.streak }) + ' / ' + policy.config.failure_threshold
  }

  function recovery(row: MonitorAction, progress: ReturnType<typeof recoveryState>) {
    if (progress === 'none') return ''
    if (progress === 'review') return t('admin.candyDesk.controlHold')
    if (progress === 'expired') return t('admin.candyDesk.countExpired')
    if (progress === 'paused') return t('admin.candyDesk.restoreWait')
    return retestProgress(row.streak, row.recovery_mode)
  }

  return { accountName, targetWarning, priority, summary, draftNeedsReview, disposition, recovery, targetProgress }
}
