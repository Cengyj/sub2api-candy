import type { MonitorConfig, MonitorPolicy, MonitorPreview } from '@/api/admin/candyMonitor'
import { validCandyEffort } from '@/api/admin/candyEffort'

export const intervals = [60, 180, 360, 720, 1440]
export { candyEfforts as efforts } from '@/api/admin/candyEffort'

export function newConfig(): MonitorConfig {
  return {
    name: '', account_ids: [], group_id: 0, model: '', effort: 'medium', mode: 'random',
    rounds: 2, interval_minutes: 360, window_minutes: 10, timezone: 'Asia/Shanghai',
    start_hour: 0, end_hour: 24, daily_budget: 8, duration_days: 7, accept_unknown_cost: false
  }
}

export function validConfig(config: MonitorConfig) {
  const within = (value: number, min: number, max: number) => Number.isSafeInteger(value) && value >= min && value <= max
  if (!config.name.trim() || Array.from(config.name.trim()).length > 64 ||
      !/^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$/.test(config.model) || !validCandyEffort(config.effort) ||
      !['fixed', 'mixed', 'random'].includes(config.mode) || !within(config.rounds, 1, 20) ||
      !within(config.interval_minutes, 60, 1440) || !within(config.window_minutes, 5, 60) ||
      !within(config.daily_budget, 1, 10000) || !within(config.duration_days, 1, 30) ||
      !within(config.start_hour, 0, 23) || !within(config.end_hour, 1, 24) || config.start_hour === config.end_hour ||
      !within(config.group_id, 0, Number.MAX_SAFE_INTEGER) || config.account_ids.length > 100 ||
      (!config.group_id && !config.account_ids.length) || !config.account_ids.every(id => within(id, 1, Number.MAX_SAFE_INTEGER))) return false
  try {
    new Intl.DateTimeFormat('en', { timeZone: config.timezone })
  } catch {
    return false
  }
  return true
}

// Never expand a caller-provided subset. An empty selection is a group snapshot
// only when the administrator explicitly asked for all current direct members.
export function verifyPreview(config: MonitorConfig, data: MonitorPreview) {
  const actual = data.config
  const ids = new Set(actual.account_ids)
  const targets = new Set(data.targets.map(row => row.account_id))
  if (!data.preview_id || !Number.isFinite(Date.parse(data.expires_at)) || !validConfig(actual) ||
    ids.size !== actual.account_ids.length || !ids.size || ids.size !== targets.size ||
    targets.size !== data.targets.length || !actual.account_ids.every(id => targets.has(id)) ||
    (config.account_ids.length && (ids.size !== config.account_ids.length || !config.account_ids.every(id => ids.has(id)))) ||
    (Object.keys(config) as (keyof MonitorConfig)[]).some(key => key !== 'account_ids' && config[key] !== actual[key])) {
    throw { status: 409 }
  }
  return data
}

export function activationIssue(preview: MonitorPreview) {
  if (!preview.eligible) return 'noEligible'
  if (preview.eligible !== preview.config.account_ids.length || !preview.targets.every(row => row.eligible)) return 'partialEligibility'
  if (!Number.isSafeInteger(preview.estimated_7d) || preview.estimated_7d <= 0) return 'noSchedule'
  return ''
}

export function removalSpec(config: MonitorConfig) {
  return config.account_ids.length === 1 && config.group_id > 0 && config.interval_minutes === 360 && config.mode === 'random' && config.rounds === 2
}

export function policyScope(policy: MonitorPolicy) {
  return policy.config.account_ids?.length ?? policy.targets?.length ?? 0
}

export function groupIDs(ids?: number[]) {
  return ids?.map(id => '#' + id).join(', ') || '—'
}
