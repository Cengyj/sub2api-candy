import { computed, shallowRef, type Ref } from 'vue'
import { useI18n } from 'vue-i18n'
import {
  candyMonitorAPI as api, monitorOperationID,
  type MonitorPolicy, type MonitorPreview, type MonitorSettings
} from '@/api/admin/candyMonitor'
import { canEnable, continuousSave, ContinuousPreviewError } from './continuous'
import { activationIssue, verifyPreview } from './policy'
import { lockedPolicy } from './usePolicySignals'
import { isStepUpRequired, isStepUpBlocked, isStepUpCancelled } from '@/composables/useStepUp'
import { useMonitorMessages, useMonitorRequest, type MonitorSession } from './useMonitor'
import type { MonitorBoard } from './useMonitorBoard'

export function canStartPolicy(policy: MonitorPolicy, settings?: MonitorSettings) {
  return canEnable(policy.config, settings) && (!!policy.config.interval_seconds ||
    (policy.config.accept_unknown_cost && policy.config.account_ids.length > 0 && !lockedPolicy(policy)))
}

// Keep the legacy fixed member list, budget and authorization. The optional
// site transition belongs to the same operation and the same preview.
function legacyStart(
  policy: MonitorPolicy, siteVersion: number, siteOn: boolean, current: () => boolean,
  onSubmit: () => void, issue: (key: string, preview: MonitorPreview) => void
) {
  const operation = monitorOperationID()
  const startSiteVersion = siteOn ? undefined : siteVersion
  let preview: MonitorPreview | undefined
  return async (signal: AbortSignal) => {
    if (signal.aborted || !current()) throw { status: 409 }
    try {
      preview ??= await api.preview(policy.config, signal, policy, startSiteVersion)
    } catch (error) {
      if (signal.aborted || !current() || isStepUpRequired(error) || isStepUpBlocked(error) || isStepUpCancelled(error)) throw error
      const { status, code, reason } = (error ?? {}) as { status?: number, code?: string, reason?: string }
      if (code === 'ERR_CANCELED') throw { status: 403 }
      if (status === 404 || reason === 'invalid_snapshot') throw { status: 409 }
      if (status && status < 500) throw error
      throw new ContinuousPreviewError()
    }
    if (signal.aborted || !current() || !preview || preview.config?.interval_seconds || !Array.isArray(preview.targets) ||
        !Array.isArray(preview.warnings) || !Array.isArray(preview.config?.account_ids)) throw { status: 409 }
    if (preview.site_version !== siteVersion || preview.warnings.includes('disabled') !== !siteOn ||
        preview.warnings.includes('fleet_unconfirmed')) throw { status: 409, reason: 'MONITOR_SITE_CHANGED' }
    verifyPreview(policy.config, preview)
    if (!(Date.parse(preview.expires_at) > Date.now())) throw { status: 409 }
    const problem = activationIssue(preview)
    if (problem) {
      issue(problem, preview)
      throw new ContinuousPreviewError()
    }
    onSubmit()
    return { policy: await api.policyOp(policy, 'enable', preview.preview_id, operation, startSiteVersion), preview }
  }
}

export function useMonitorToggle(
  session: MonitorSession, board: MonitorBoard, settings: Ref<MonitorSettings | undefined>,
  applied: (policy: MonitorPolicy, preview?: MonitorPreview) => void
) {
  const { t } = useI18n()
  const { request, clear, failure, message: error, writing, current, stepUp } = useMonitorRequest(session)
  const { briefReason } = useMonitorMessages()
  const eligibility = shallowRef<{ id: number, key: string, targets: MonitorPreview['targets'] }>()
  const message = computed(() => {
    if (failure.value !== 'previewFailed' || !eligibility.value) return error.value
    const { id, key, targets } = eligibility.value
    const blocked = targets.filter(row => !row.eligible)
    const examples = blocked.slice(0, 2).map(row => ['#' + row.account_id, briefReason(row.reason)].filter(Boolean).join(' '))
    return [t('admin.candyDesk.startIssue.' + key, { id, count: blocked.length }), ...examples].join(' · ')
  })
  const pending = shallowRef<MonitorPolicy>()
  const blocked = computed(() => !!failure.value && failure.value !== 'previewFailed')
  let submitted = false
  function interrupt() {
    if (!pending.value) return
    // A stop takes priority over any outstanding preview or late step-up.
    // An already dispatched write may still commit. Require a fresh read.
    clear()
    pending.value = undefined
    if (submitted) failure.value = 'unconfirmed'
  }
  async function toggle(policy: MonitorPolicy) {
    if (writing.value || pending.value || blocked.value || !current() || board.policies.failure) return
    if ((board.policies.busy && !board.policies.polling) || !board.policies.data?.items.includes(policy)) return
    const enable = policy.state !== 'enabled'
    if (enable && !canStartPolicy(policy, settings.value)) return
    eligibility.value = undefined
    const siteOn = !!settings.value?.enabled
    const version = settings.value?.version
    submitted = false
    pending.value = policy
    try {
      const valid = () => current() && pending.value === policy && !board.policies.failure &&
        !!board.policies.data?.items.includes(policy) &&
        (!enable || (version === settings.value?.version && siteOn === settings.value?.enabled && canStartPolicy(policy, settings.value)))
      const op = enable ? '' : monitorOperationID()
      const markSubmitted = () => { submitted = true }
      const pause = async () => {
        if (!valid()) throw { status: 409 }
        markSubmitted()
        return { policy: await api.policyOp(policy, 'pause', undefined, op), preview: undefined }
      }
      const work = !enable ? pause : policy.config.interval_seconds
        ? continuousSave(policy.config, true, policy, version, valid, markSubmitted)
        : legacyStart(policy, version!, siteOn, valid, markSubmitted, (key, review) => {
            eligibility.value = { id: policy.id, key, targets: review.targets }
          })
      await request<{ policy: MonitorPolicy, preview?: MonitorPreview }>(work, ({ policy: result, preview }) => {
        if (result.id !== policy.id || result.state !== (enable ? 'enabled' : 'paused')) throw { status: 409 }
        applied(result, preview)
      }, true)
    } finally {
      if (pending.value === policy) pending.value = undefined
    }
  }
  return { pending, writing, stepUp, toggle, interrupt, clear, blocked, message, failure }
}
