import { useI18n } from 'vue-i18n'
import type { MonitorResult, MonitorSummary } from '@/api/admin/candyMonitor'
import { useMonitorMessages } from './useMonitor'

export function manuallyManaged(item: Pick<MonitorSummary, 'reason' | 'membership'>) {
  return item.reason === 'manual_override' || item.membership === 'taken_over'
}

// Only these completed-run reasons describe a verified score. Legacy runs
// can carry the evidence rejection on the target instead of the report.
const gradedReasons = new Set(['collecting', 'threshold_met', 'score_reset', 'observation_only'])
// A policy can stop, or an action can be blocked, after the run was
// scored. These reasons are harmless only at the target level. A reason
// on the attempt itself must still pass the stricter gradedReasons check.
const policyOnlyReasons = new Set([
  'manual_override', 'expired', 'authorization_expired', 'authorization_revoked',
  'membership_changed', 'config_changed', 'disabled', 'paused', 'emergency_stop',
  'guard_unavailable', 'capacity_unverified', 'fleet_unconfirmed',
  'restore_cooldown', 'group_removal_limit', 'batch_anomaly'
])
const technicalReasons = new Set(['failed', 'timeout', 'rate_limited', 'transport_error', 'upstream_error'])

// The stored last_valid is a scored sample. A repeated question can
// still have a numeric answer while failing the independent evidence check.
export function trustedSample(result: MonitorResult) {
  return result.status === 'completed' && (!result.reason || gradedReasons.has(result.reason)) &&
    !result.failed && !result.dispatch_uncertain && !result.ungradable && !result.cancelled &&
    result.scored > 0 && result.scored === result.planned && result.calls === result.planned &&
    result.correct + result.incorrect === result.scored
}

export function useCandyCheckLabels() {
  const { t } = useI18n()
  const { label } = useMonitorMessages()

  function outcome(result: MonitorResult, targetReason?: string): {
    tone: 'active' | 'warning' | 'neutral' | 'wrong' | 'passed'
    text: string
  } {
    if (['pending', 'queued', 'running', 'cancelling'].includes(result.status)) {
      return { tone: 'active', text: label(result.status) }
    }
    if (result.dispatch_uncertain || result.status === 'uncertain' || result.reason === 'dispatch_uncertain' ||
        (result.status === 'failed' && targetReason === 'dispatch_uncertain')) {
      return { tone: 'warning', text: t('admin.candyEvaluation.uncertain') }
    }
    if (['cancelled', 'expired', 'skipped'].includes(result.status)) return { tone: 'neutral', text: label(result.status) }
    // Capacity and routing can fail before a request is sent. Require a
    // real failed round: a synthetic summary with default zero counters
    // cannot establish whether the upstream received anything.
    if (result.status === 'failed' && result.calls === 0) {
      const unsent = result.dispatch_uncertain === 0 && result.scored === 0 && result.correct === 0 &&
        result.incorrect === 0 && result.ungradable === 0 && Number.isInteger(result.failed) &&
        result.failed > 0 && result.failed <= result.planned
      return { tone: 'warning', text: t(unsent ? 'admin.candyEvaluation.notCalled' : 'admin.candyDesk.failReason') }
    }
    if (result.rate_limit) {
      return { tone: 'warning', text: t('admin.candyEvaluation.limit.badge') }
    }
    if (result.status === 'failed' || technicalReasons.has(result.reason)) {
      return { tone: 'warning', text: t('admin.candyEvaluation.status.failed') }
    }
    if (result.status !== 'completed' || (result.reason && !gradedReasons.has(result.reason)) ||
      (targetReason && !gradedReasons.has(targetReason) && !policyOnlyReasons.has(targetReason))) {
      return { tone: 'warning', text: t('admin.candyCheck.inconclusive') }
    }
    if (result.failed) return { tone: 'warning', text: t('admin.candyEvaluation.status.failed') }
    if (!trustedSample(result)) {
      return { tone: 'warning', text: t('admin.candyCheck.inconclusive') }
    }
    if (result.incorrect) return { tone: 'wrong', text: t('admin.candyCheck.notPassed') }
    return { tone: 'passed', text: t('admin.candyCheck.passed') }
  }

  function notice(code?: string) {
    return code && !gradedReasons.has(code) ? code : ''
  }

  function policyNotice(code?: string) {
    // The policy badge already shows "paused". A cancelled run still
    // needs this reason in its own history and detail view.
    return code === 'paused' ? '' : notice(code)
  }

  function membership(item: Pick<MonitorSummary, 'membership' | 'control_kind' | 'target_group_id'>) {
    if (item.membership === 'removed') {
      if (item.control_kind === 'pause') return t('admin.candyCheck.suspended')
      if (item.control_kind === 'move') {
        return item.target_group_id
          ? t('admin.candyCheck.movedTo', { id: item.target_group_id })
          : t('admin.candyCheck.moved')
      }
    }
    if (item.membership === 'conflict') return t('admin.candyCheck.needsReview')
    return label(item.membership)
  }
  return { outcome, membership, notice, policyNotice }
}
