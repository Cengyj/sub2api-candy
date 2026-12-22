import {
  candyMonitorAPI as api, monitorOperationID,
  type MonitorConfig, type MonitorPolicy, type MonitorPreview, type MonitorRecoveryMode, type MonitorSettings
} from '@/api/admin/candyMonitor'
import { validRecoveryMode } from '@/api/admin/candyRecovery'
import { validCandyEffort } from '@/api/admin/candyEffort'
import { isStepUpBlocked, isStepUpCancelled, isStepUpRequired } from '@/composables/useStepUp'
import { DEFAULT_CANDY_MODEL } from './modelChoices'

export const DEFAULT_FAILURE_THRESHOLD = 1

export function newContinuousConfig(): MonitorConfig {
  return {
    name: '', group_id: 0, account_ids: [], model: DEFAULT_CANDY_MODEL,
    interval_seconds: 120, failure_action: 'none', failure_threshold: DEFAULT_FAILURE_THRESHOLD, target_group_id: 0,
    mode: 'random', effort: 'medium', rounds: 1, accept_unknown_cost: true,
    interval_minutes: 0, window_minutes: 0, timezone: 'UTC', start_hour: 0,
    end_hour: 0, daily_budget: 0, duration_days: 0
  }
}

export function inRange(value: number | undefined, max: number) {
  return value !== undefined && Number.isSafeInteger(value) && value >= 1 && value <= max
}

const validID = (id?: number) => inRange(id, Number.MAX_SAFE_INTEGER)
export const validModel = (model: string) => /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$/.test(model)

// For display only. Preview and save must preserve the omitted field on
// existing policies rather than changing their signed configuration.
export function effectiveRecoveryMode(config: MonitorConfig): MonitorRecoveryMode | undefined {
  if (config.failure_action !== 'pause' && config.failure_action !== 'move') return undefined
  if (config.recovery_mode === undefined) return 'three_passes'
  return validRecoveryMode(config.recovery_mode) ? config.recovery_mode : undefined
}

export function validContinuousConfig(config: MonitorConfig) {
  if ((config.mode !== 'random' && config.mode !== 'fixed') || config.rounds !== 1 || !validCandyEffort(config.effort)) return false
  const { group_id: group, account_ids: ids, failure_action: action, target_group_id: target } = config
  if (config.account_type !== undefined && (!group || !['oauth', 'apikey'].includes(config.account_type))) return false
  if (config.recovery_mode !== undefined && (action === 'none' || !validRecoveryMode(config.recovery_mode))) return false
  const scope = group === 0
    ? inRange(ids.length, 100) && ids.every(validID) && new Set(ids).size === ids.length
    : validID(group) && ids.length === 0
  const handling = action === 'move'
    ? validID(group) && validID(target) && group !== target
    : (action === 'none' || action === 'pause') && (target ?? 0) === 0
  return scope && handling && inRange(config.interval_seconds, 604800) && inRange(config.failure_threshold, 100) &&
    inRange(Array.from(config.name.trim()).length, 64) && !/\p{Cc}/u.test(config.name) && validModel(config.model)
}

export function canEnable(config: MonitorConfig, site?: MonitorSettings) {
  return site?.fleet_ready === true && validID(site.version) && (config.failure_action !== 'move' || site.mode === 'standard')
}

// A group policy stores the group itself. Members returned for display must
// never become a fixed account list, including during a step-up retry.
export function sameContinuousConfig(a: MonitorConfig, b: MonitorConfig) {
  if (!Array.isArray(b.account_ids) || !validContinuousConfig(b) ||
      a.account_type !== b.account_type || a.recovery_mode !== b.recovery_mode) return false
  const ids = new Set(a.account_ids)
  return ids.size === a.account_ids.length && ids.size === b.account_ids.length && b.account_ids.every(id => ids.has(id)) &&
    (Object.keys(a) as (keyof MonitorConfig)[]).every(key =>
      key === 'account_ids' || (key === 'target_group_id' ? (a[key] ?? 0) === (b[key] ?? 0) : a[key] === b[key]))
}

// Only a local error from the preview call can prove that no save was
// attempted. A server reason on an ambiguous write must not unlock retry.
export class ContinuousPreviewError extends Error {}

// Allocate one operation ID and preview per explicit user action. Verification
// may replay the callback, but cannot silently mint a new approval.
export function continuousSave(
  config: MonitorConfig, enabled: boolean, existing: MonitorPolicy | undefined,
  siteVersion: number | undefined, current: () => boolean, onSubmit?: () => void
) {
  const snapshot = { ...config, account_ids: [...config.account_ids] }
  const operation = monitorOperationID()
  let preview: MonitorPreview | undefined
  return async (signal: AbortSignal) => {
    if (signal.aborted || !current() || !validContinuousConfig(snapshot)) throw { status: 409 }
    try {
      preview ??= await api.previewContinuous(snapshot, enabled, signal, existing)
    } catch (error) {
      if (signal.aborted || !current() || isStepUpRequired(error) || isStepUpBlocked(error) || isStepUpCancelled(error)) throw error
      const { status, reason, code } = (error ?? {}) as { status?: number, reason?: string, code?: string }
      // A deleted target can be replaced in a new draft. When editing, first
      // verify that the policy itself still exists and has the same revision.
      if (status === 404) {
        if (existing) throw { status: 409 }
        throw new ContinuousPreviewError()
      }
      // A non-aborted cancellation can mean the API rejected the session.
      if (code === 'ERR_CANCELED') throw { status: 403 }
      if (status && [400, 401, 403, 409, 410, 412, 422, 423, 429].includes(status)) throw error
      if (reason === 'invalid_snapshot') throw { status: 409 }
      throw new ContinuousPreviewError()
    }
    // An activation or a change to a running policy must still match the
    // site snapshot reviewed before the preview, including after a stop.
    if ((enabled || existing?.state === 'enabled') && (!validID(siteVersion) || preview.site_version !== siteVersion)) {
      throw { status: 409, reason: 'MONITOR_SITE_CHANGED' }
    }
    if (signal.aborted || !current() || !preview.preview_id || !(Date.parse(preview.expires_at) > Date.now()) ||
        !sameContinuousConfig(snapshot, preview.config) || (enabled && preview.warnings?.includes('fleet_unconfirmed'))) {
      throw { status: 409 }
    }
    onSubmit?.()
    const policy = await api.saveContinuous(preview, enabled, existing, operation)
    return { policy, preview }
  }
}
