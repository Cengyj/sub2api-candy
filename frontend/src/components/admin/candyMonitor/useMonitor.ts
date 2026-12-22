import { computed, inject, onBeforeUnmount, provide, ref, shallowRef, watch, type InjectionKey, type Ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { useEventListener } from '@vueuse/core'
import { ContinuousPreviewError } from './continuous'
import { useAuthStore } from '@/stores/auth'
import { candyAdminID } from '@/api/admin/candyEvaluationSession'
import type { MonitorAction, MonitorRecoveryMode, MonitorRun, MonitorTarget } from '@/api/admin/candyMonitor'
import { recoveryThreshold } from '@/api/admin/candyRecovery'
import { isStepUpBlocked, isStepUpCancelled, useStepUp } from '@/composables/useStepUp'

export { recoveryThreshold }

// A partial parse could change the scope of a saved policy. Reject the entire
// selection, including repeated URL parameters, if any ID is malformed.
export function selectedIDs(input: unknown): number[] | null {
  if (typeof input !== 'string' || input.length > 2000) return null
  const text = input.trim()
  if (/^[,，]|[,，]$|[,，]\s*[,，]/.test(text)) return null
  const values = text.split(/[,，\s]+/)
  if (values.length > 100 || values.some(value => !/^[1-9]\d*$/.test(value) || !Number.isSafeInteger(Number(value)))) return null
  return [...new Set(values.map(Number))]
}

export function singleID(input: unknown) {
  return typeof input === 'string' && /^[1-9]\d*$/.test(input) && Number.isSafeInteger(Number(input)) ? Number(input) : null
}

// Keep the page bound to the same administrator even across a token refresh.
// A late read, a queued click or a step-up retry must never cross sign-ins.
export interface MonitorSession {
  current: (event?: StorageEvent) => boolean
  expired: Ref<boolean>
}
const sessionKey: InjectionKey<MonitorSession> = Symbol('candy-monitor-session')

export function useMonitorSession(): MonitorSession {
  // A nested preview can detect a subject change before the storage event.
  // Share expiry with its page so that even already-rendered private rows go away.
  const inherited = inject(sessionKey, null)
  if (inherited) return inherited
  const auth = useAuthStore()
  function readOwner(event?: StorageEvent) {
    const user = auth.user
    if (!auth.isAuthenticated || !auth.isAdmin || user?.role !== 'admin' || user.status !== 'active' || user.deleted_at) return null
    const id = candyAdminID(event)
    return user.id === id ? id : null
  }
  const owner = readOwner()
  const expired = ref(!owner)
  function current(event?: StorageEvent) {
    if (!owner || readOwner(event) !== owner) expired.value = true
    return !expired.value
  }
  // refreshUser replaces Pinia state in this tab before writing localStorage.
  // No storage event is delivered back to the tab that made the change.
  watch(() => [
    auth.isAuthenticated, auth.isAdmin, auth.user?.id, auth.user?.role, auth.user?.status, auth.user?.deleted_at
  ], () => current(), { flush: 'sync' })
  useEventListener(window, 'storage', event => {
    if (event.storageArea && event.storageArea !== localStorage) return
    if (event.key === null) expired.value = true
    else if (event.key === 'auth_user' || event.key === 'auth_token') current(event)
  })
  useEventListener(window, 'focus', () => current())
  useEventListener(document, 'visibilitychange', () => current())
  const session = { current, expired }
  provide(sessionKey, session)
  return session
}

export function manualRetest(run: MonitorRun) {
  return run.origin === 'retest' && run.recovery_mode === 'manual'
}

export function useMonitorMessages() {
  const { t, te } = useI18n()
  function reason(code?: string | null): string {
    if (!code) return ''
    if (/^[a-z][a-z0-9_]{0,63}$/.test(code)) {
      for (const prefix of ['admin.candyMonitor.reason.', 'admin.candyEvaluation.errors.']) {
        if (te(prefix + code)) return t(prefix + code)
      }
    }
    return t('admin.candyMonitor.unknownReason')
  }
  function briefReason(code?: string | null) {
    return code === 'account_busy' ? t('admin.candyDesk.noCapacity') : reason(code)
  }
  function label(code?: string | null) {
    const key = 'admin.candyMonitor.state.' + code
    return code && /^[a-z][a-z0-9_]{0,60}$/.test(code) && te(key) ? t(key) : t('common.unknown')
  }
  function decision(run: MonitorRun, recorded: boolean) {
    const code = recorded ? run.recorded_decision : run.decision
    const count = recorded ? run.recorded_streak : run.streak
    if (!run.interval_seconds && !run.failure_threshold && run.recovery_mode === undefined) return t('admin.candyMonitor.' + (recorded ? 'recordedDecision' : 'currentDecision'), {
      decision: label(code || 'none'), count
    })
    const threshold = run.origin === 'retest' ? recoveryThreshold(run.recovery_mode) : run.failure_threshold
    if (run.origin === 'retest' && !threshold) return t('admin.candyDesk.controlHold')
    if (!recorded && run.origin === 'retest') return t('admin.candyDetail.currentRetests', { count, required: threshold })
    const key = recorded ? 'recorded' : 'current'
    const recommendation = code === 'suggest_removal' ? 'thresholdMet' : code === 'suggest_restore' ? 'restoreMet' : 'tracking'
    return t('admin.candyMonitor.continuous.' + key, {
      decision: t('admin.candyMonitor.continuous.' + recommendation), count, threshold
    })
  }
  function recoveryLabel(mode: MonitorRecoveryMode) {
    if (mode === 'manual') return t('admin.candyDesk.recoveryManual')
    const count = recoveryThreshold(mode)
    if (!count) return t('admin.candyDesk.controlHold')
    return t(count === 1 ? 'admin.candyDesk.recoveryFirst' : 'admin.candyDesk.recoveryPasses', { count })
  }
  function recoveryHint(mode?: MonitorRecoveryMode) {
    if (mode === 'manual') return t('admin.candyDetail.manualHint')
    const count = recoveryThreshold(mode)
    if (!count) return t('admin.candyDesk.controlHold')
    return t(count === 1 ? 'admin.candyDetail.nextPassHint' : 'admin.candyDetail.streakHint', { count })
  }
  function retestProgress(count: number, mode?: MonitorRecoveryMode) {
    if (mode === 'manual') return t('admin.candyDetail.manualProgress')
    const required = recoveryThreshold(mode)
    if (!required) return t('admin.candyDesk.controlHold')
    return t('admin.candyDetail.retestProgress', { count, required })
  }
  function actionSync(row: MonitorAction | MonitorTarget, compact = false) {
    if (!row.control_kind || row.sync !== 'synced') return label(row.sync)
    // A restored or handed-off action retains its original sync confirmation.
    // Cache projection is a separate signal and never determines ownership.
    const state = 'state' in row ? row.state : row.membership
    if (state !== 'removed' || row.reason === 'manual_override' || row.reason === 'authorization_revoked') {
      return t('admin.candyDesk.guardAtAction')
    }
    return t(compact ? 'admin.candyDesk.guard' : 'admin.candyMonitor.continuous.guardReady')
  }
  return { reason, briefReason, label, decision, actionSync, recoveryLabel, recoveryHint, retestProgress }
}

function errorName(error: unknown, write: boolean) {
  if (error instanceof ContinuousPreviewError) return 'previewFailed'
  if (isStepUpBlocked(error)) return 'stepUp'
  const { status, reason } = (error || {}) as { status?: number, reason?: string }
  if (status === 409 && reason === 'MONITOR_SITE_CHANGED') return 'siteChanged'
  switch (status) {
    case 400: case 422: return 'invalid'
    case 401: case 403: return 'forbidden'
    case 404: return 'missing'
    case 409: case 410: case 412: return 'conflict'
    case 423: return 'compliance'
    case 429: return 'rateLimited'
    default: return write ? 'unconfirmed' : 'load'
  }
}

// A component owns one foreground request. Superseded reads are disposable.
// Mutations can only be launched explicitly, never from a polling callback.
export function useMonitorRequest(session = useMonitorSession()) {
  const { t } = useI18n()
  const { current, expired } = session
  const stepUp = useStepUp()
  const failure = shallowRef('')
  const busy = ref(false)
  const writing = ref(false)
  const message = computed(() => {
    const key = expired.value ? 'session' : failure.value
    if (key === 'previewFailed') return t('admin.candyEditor.previewFailed')
    return key ? t('admin.candyMonitor.error.' + key) : ''
  })
  let controller: AbortController | undefined

  function clear() {
    controller?.abort()
    controller = undefined
    stepUp.onCancel()
    writing.value = busy.value = false
    failure.value = ''
  }

  async function request<T>(
    work: (signal: AbortSignal) => Promise<T>,
    apply: (result: T) => void,
    write = false
  ) {
    if (writing.value || !current()) return
    clear()
    controller = new AbortController()
    const { signal } = controller
    busy.value = true
    writing.value = write
    try {
      const run = async () => {
        if (signal.aborted || !current()) throw new Error('expired')
        try {
          return await work(signal)
        } catch (error) {
          // A late STEP_UP_REQUIRED must not open a new prompt in a
          // different session, even when the original write could not abort.
          if (signal.aborted || !current()) throw new Error('expired')
          throw error
        }
      }
      const value = await (write ? stepUp.run(run) : run())
      if (!signal.aborted && current()) apply(value)
    } catch (error) {
      if (!signal.aborted && current() && !isStepUpCancelled(error)) failure.value = errorName(error, write)
    } finally {
      if (!signal.aborted) {
        writing.value = busy.value = false
        controller = undefined
      }
    }
  }
  watch(expired, value => { if (value) clear() }, { flush: 'sync' })
  onBeforeUnmount(clear)
  return { request, clear, failure, message, busy, writing, expired, current, stepUp }
}
