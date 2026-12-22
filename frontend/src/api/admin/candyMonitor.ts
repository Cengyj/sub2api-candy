import { CanceledError, type AxiosRequestHeaders } from 'axios'
import { apiClient } from '../client'
import { candyAdminID, matchesCandyAdmin } from './candyEvaluationSession'
import { checkReport, InvalidSnapshot, validID } from './candyEvaluationValidation'
import type { CandyMode, CandyReport } from './candyEvaluation'
import { validCandyEffort, type CandyEffort } from './candyEffort'
import { candyAccept, sameCandyRateLimit, validCandyLimitTime, validCandyRateLimit, type CandyRateLimit } from './candyRateLimit'
import { recoveryThreshold, validRecoveryMode, type MonitorRecoveryMode } from './candyRecovery'
import { checkTrendPage, type MonitorTrendPage } from './candyTrend'

export { automaticRecoveryMode, recoveryThreshold, type MonitorRecoveryMode } from './candyRecovery'

export type MonitorMode = 'standard' | 'shared' | 'isolated'
export type MonitorOrigin = 'scheduled' | 'once' | 'retest'
export type MonitorDecision = 'none' | 'suggest_removal' | 'suggest_restore'
export type MonitorFailureAction = 'none' | 'pause' | 'move'
export type MonitorAccountType = 'oauth' | 'apikey'
interface MonitorControl {
  control_kind?: Exclude<MonitorFailureAction, 'none'>
  target_group_id?: number
}
export interface MonitorResult {
  status: string
  reason: string
  rate_limit?: CandyRateLimit
  at: string
  expires_at?: string
  model: string
  upstream_model: string
  effort: string
  planned: number
  calls: number
  scored: number
  correct: number
  incorrect: number
  failed: number
  ungradable: number
  cancelled: number
  dispatch_uncertain: number
  mode: CandyMode
  report_id?: string
  run_id?: number
}
export interface MonitorSummary extends MonitorControl {
  account_id: number
  manual_attempt?: MonitorResult
  manual_valid?: MonitorResult
  once_attempt?: MonitorResult
  last_attempt?: MonitorResult
  last_valid?: MonitorResult
  policy_id?: number
  policy_state?: MonitorPolicy['state']
  group_id?: number
  policy_name?: string
  policy_count: number
  next_due?: string
  decision: MonitorDecision
  streak: number
  membership: string
  sync: string
  reason: string
}
export interface MonitorSummaries {
  as_of: string
  enabled: boolean
  items: MonitorSummary[]
}
export interface MonitorSettings {
  /** Unfiltered policy counts for the signed-in administrator only. */
  visible_policies?: number
  enabled_policies?: number
  version: number
  enabled: boolean
  allow_removal: boolean
  allow_auto_restore: boolean
  daily_budget: number
  account_budget: number
  concurrency: number
  used: number
  reserved: number
  uncertain: number
  continuous_used?: number
  continuous_reserved?: number
  continuous_uncertain?: number
  running: number
  unresolved: number
  mode: MonitorMode
  fleet_ready: boolean
  guard_ready: boolean
  guard_reason: string
  as_of: string
}
export interface MonitorConfig {
  name: string
  account_ids: number[]
  group_id: number
  account_type?: MonitorAccountType
  model: string
  effort: string
  mode: CandyMode
  rounds: number
  interval_minutes: number
  window_minutes: number
  timezone: string
  start_hour: number
  end_hour: number
  daily_budget: number
  duration_days: number
  accept_unknown_cost: boolean
  interval_seconds?: number
  failure_action?: MonitorFailureAction
  failure_threshold?: number
  recovery_mode?: MonitorRecoveryMode
  target_group_id?: number
}
export interface MonitorTarget extends MonitorControl {
  action_id?: number
  last_attempt_origin?: MonitorOrigin
  account_id: number
  name: string
  upstream_model: string
  eligible: boolean
  reason: string
  removal_block: string
  remaining_group_ids: number[]
  alternatives: number
  next_due?: string
  /** Current wait deadline. The schedule itself still follows next_due. */
  wait_until?: string
  last_attempt?: MonitorResult
  last_valid?: MonitorResult
  decision: MonitorDecision
  streak: number
  membership: string
  sync: string
}
// A local estimate over the current scope. It carries no preview or write authority.
export interface MonitorEffortOptions {
  model: string
  members: number
  sampled: number
  available: number
  efforts: Partial<Record<CandyEffort, number>>
}
export interface MonitorPreview {
  preview_id: string
  site_version?: number
  members?: number
  retest_targets?: number
  retests_outside_scope?: number
  expires_at: string
  config: MonitorConfig
  targets: MonitorTarget[]
  eligible: number
  planned_24h: number
  available_24h: number
  estimated_7d: number
  earliest_decision?: string
  removal_block: string
  warnings: string[]
}
export interface MonitorPolicy {
  group_name?: string
  target_group_name?: string
  id: number
  version: number
  state: 'draft' | 'enabled' | 'paused' | 'expired'
  config: MonitorConfig
  expires_at?: string
  removal_until?: string
  targets: MonitorTarget[]
  created_at: string
  updated_at: string
}
export interface MonitorPolicyDeletion {
  id: number
  version: number
  deleted: true
}
export interface MonitorRun {
  policy_deleted?: boolean
  recovery_mode?: MonitorRecoveryMode
  account_name?: string
  group_name?: string
  policy_version?: number
  action_id?: number
  /** The current state of a verified action link, independent of the historical score. */
  action_state?: MonitorAction['state']
  action_control_kind?: MonitorControl['control_kind']
  action_sync?: string
  id: number
  policy_id: number
  policy_name: string
  interval_seconds?: number
  failure_threshold?: number
  account_id: number
  group_id: number
  origin: MonitorOrigin
  scheduled_for: string
  finished_at?: string
  status: string
  reason: string
  result?: MonitorResult
  decision: MonitorDecision
  streak: number
  // Historical evidence only. Authorization and membership are checked separately.
  recorded_decision?: string
  recorded_streak?: number
  report?: CandyReport
}
export interface MonitorAction extends MonitorControl {
  policy_deleted?: boolean
  recovery_mode?: MonitorRecoveryMode
  recovery_unverified?: boolean
  streak_expires_at?: string
  account_name?: string
  group_name?: string
  target_group_name?: string
  policy_state?: MonitorPolicy['state']
  target_added?: boolean
  trigger_evidence_incomplete?: boolean
  recovery_run_ids?: number[]
  projection?: 'confirmed' | 'timeout' | 'pending' | 'superseded'
  id: number
  policy_id: number
  policy_name: string
  account_id: number
  group_id: number
  version: number
  state: 'removed' | 'restored' | 'taken_over' | 'conflict'
  sync: string
  reason: string
  original_priority: number
  original_created_at: string
  removed_at: string
  restored_at?: string
  retest_until?: string
  auto_restore_until?: string
  decision: MonitorDecision
  streak: number
  evidence_run_ids: number[]
  retained_group_ids: number[]
  current_group_ids: number[]
  can_restore: boolean
  events?: { at: string, kind: string, reason: string }[]
}
export interface MonitorActionPreview {
  preview_id: string
  expires_at: string
  action: MonitorAction
}
export interface MonitorFilter {
  account_name?: string
  group_name?: string
  policy_name?: string
  account_id?: number
  group_id?: number
  policy_id?: number
  status?: string
  page?: number
  page_size?: number
}
export interface MonitorPage<T> { items: T[], total: number, page: number, page_size: number }
export type MonitorPolicyOp = 'enable' | 'pause' | 'observe-once' | 'arm-removal' | 'disarm-removal'
export type MonitorActionOp = 'authorize-retest' | 'revoke-retest' | 'authorize-restore' | 'revoke-restore' | 'restore' | 'take-over' | 'retry-sync'

const root = '/admin/candy-monitor'
const policyStates: MonitorPolicy['state'][] = ['draft', 'enabled', 'paused', 'expired']
const monitorOrigins: MonitorOrigin[] = ['scheduled', 'once', 'retest']

export function monitorOperationID() {
  if (crypto.randomUUID) return String(crypto.randomUUID())
  const b = crypto.getRandomValues(new Uint8Array(16))
  b[6] = (b[6] & 15) | 64
  b[8] = (b[8] & 63) | 128
  return Array.from(b, (v, i) => ([4, 6, 8, 10].includes(i) ? '-' : '') + v.toString(16).padStart(2, '0')).join('')
}

function id(n: number): number {
  if (!Number.isSafeInteger(n) || n <= 0) throw new InvalidSnapshot()
  return n
}

function within(value: unknown, min: number, max: number): value is number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= min && value <= max
}

function continuousMode(mode: unknown) {
  return mode === 'fixed' || mode === 'random'
}

// Never echo a server-provided object into a write. Keep dynamic scopes empty
// even when the preview contains current members, and sort a private copy of
// explicit IDs so a delayed request cannot pick up edits to the form.
function continuousConfig(value: MonitorConfig): MonitorConfig {
  if (!value || typeof value.name !== 'string' || !value.name.trim() || Array.from(value.name).length > 64 ||
      /\p{Cc}/u.test(value.name) || typeof value.model !== 'string' || !/^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$/.test(value.model) ||
      !within(value.interval_seconds, 1, 604800) || !within(value.failure_threshold, 1, 100) ||
      !['none', 'pause', 'move'].includes(value.failure_action ?? '') ||
      (value.recovery_mode !== undefined && (value.failure_action === 'none' || !validRecoveryMode(value.recovery_mode))) ||
      (value.account_type !== undefined && (!value.group_id || !['oauth', 'apikey'].includes(value.account_type))) ||
      !within(value.group_id, 0, Number.MAX_SAFE_INTEGER) || !Array.isArray(value.account_ids) ||
      value.account_ids.length > 100 || (value.group_id === 0) !== (value.account_ids.length > 0) ||
      value.rounds !== 1 || !continuousMode(value.mode) || !validCandyEffort(value.effort) || value.timezone !== 'UTC' ||
      value.accept_unknown_cost !== true || value.interval_minutes !== 0 || value.window_minutes !== 0 ||
      value.start_hour !== 0 || value.end_hour !== 0 || value.daily_budget !== 0 || value.duration_days !== 0) {
    throw new InvalidSnapshot()
  }
  const accounts = Array.from(value.account_ids, id).sort((a, b) => a - b)
  const { target_group_id = 0 } = value
  if (new Set(accounts).size !== accounts.length ||
      (value.failure_action === 'move'
        ? !value.group_id || !within(target_group_id, 1, Number.MAX_SAFE_INTEGER) || value.group_id === target_group_id
        : target_group_id !== 0)) throw new InvalidSnapshot()
  return {
    name: value.name, account_ids: accounts, group_id: value.group_id, model: value.model,
    ...(value.account_type === undefined ? {} : { account_type: value.account_type }),
    ...(value.recovery_mode === undefined ? {} : { recovery_mode: value.recovery_mode }),
    interval_seconds: value.interval_seconds, failure_action: value.failure_action,
    failure_threshold: value.failure_threshold, target_group_id,
    effort: value.effort, mode: value.mode, rounds: 1, timezone: 'UTC', accept_unknown_cost: true,
    interval_minutes: 0, window_minutes: 0, start_hour: 0, end_hour: 0, daily_budget: 0, duration_days: 0
  }
}

function continuousRequest(input: MonitorConfig, enabled: boolean, existing?: Pick<MonitorPolicy, 'id' | 'version'>) {
  if (typeof enabled !== 'boolean') throw new InvalidSnapshot()
  const revision = existing ? { policy_id: id(existing.id), version: id(existing.version), policy_schema: 2 } : {}
  return { config: continuousConfig(input), enabled, ...revision }
}

function checkEvidence(row: MonitorControl & { streak: number, recorded_streak?: number }) {
  if (!within(row?.streak, 0, 100) ||
      (row.recorded_streak !== undefined && !within(row.recorded_streak, 0, 100)) ||
      (row.control_kind !== undefined && !['pause', 'move'].includes(row.control_kind)) ||
      (row.target_group_id !== undefined && !within(row.target_group_id, 0, Number.MAX_SAFE_INTEGER))) {
    throw new InvalidSnapshot()
  }
}

// Only a confirmed, failed single call can carry a projected limit. A
// multi-round report may still contain 429s on its individual rounds.
function checkResultLimit(result?: MonitorResult) {
  if (result?.rate_limit === undefined) return
  if (!validCandyRateLimit(result.rate_limit) || result.status !== 'failed' || result.reason !== 'rate_limited' ||
      result.planned !== 1 || result.calls !== 1 || result.failed !== 1 || result.dispatch_uncertain !== 0 ||
      result.scored !== 0 || result.correct !== 0 || result.incorrect !== 0 || result.ungradable !== 0 ||
      result.cancelled !== 0) throw new InvalidSnapshot()
}

function checkTargetLimits(target: MonitorTarget) {
  if (!target || target.last_valid?.rate_limit !== undefined ||
      (target.wait_until !== undefined && !validCandyLimitTime(target.wait_until))) throw new InvalidSnapshot()
  checkResultLimit(target.last_attempt)
}

function checkedLegacyLimits<T extends MonitorPreview | MonitorPolicy>(snapshot: T): T {
  if (Array.isArray(snapshot.targets)) snapshot.targets.forEach(checkTargetLimits)
  return snapshot
}

function checkTargets(targets: MonitorTarget[], config: MonitorConfig, preview = false) {
  if (!Array.isArray(targets)) throw new InvalidSnapshot()
  const seen = new Set<number>()
  const explicit = new Set(config.account_ids)
  let eligible = 0
  for (const target of targets) {
    checkEvidence(target)
    checkTargetLimits(target)
    if (target.action_id !== undefined) id(target.action_id)
    const account = id(target.account_id)
    if (seen.has(account) || typeof target.eligible !== 'boolean' ||
        (!config.group_id && !explicit.has(account))) throw new InvalidSnapshot()
    seen.add(account)
    if (target.eligible) eligible++
  }
  if (preview && !config.group_id && seen.size !== explicit.size) throw new InvalidSnapshot()
  return eligible
}

function checkedPreview(preview: MonitorPreview, expected?: MonitorConfig) {
  const config = continuousConfig(preview?.config)
  if (!validID(preview.preview_id) || !Number.isFinite(Date.parse(preview.expires_at)) ||
      (preview.retest_targets !== undefined && !within(preview.retest_targets, 0, Number.MAX_SAFE_INTEGER)) ||
      (preview.retests_outside_scope !== undefined && (!config.group_id || !within(preview.retests_outside_scope, 0, preview.retest_targets ?? 0))) ||
      (expected && JSON.stringify(expected) !== JSON.stringify(config)) ||
      checkTargets(preview.targets, config, true) !== preview.eligible ||
      !Array.isArray(preview.warnings) || !preview.warnings.every(warning => typeof warning === 'string')) {
    throw new InvalidSnapshot()
  }
  return { ...preview, config }
}

function checkedPolicy(policy: MonitorPolicy, list = false) {
  id(policy?.id)
  id(policy.version)
  if (!policy.config || !policyStates.includes(policy.state)) throw new InvalidSnapshot()
  const targets = list && policy.targets == null ? [] : policy.targets
  if (!Array.isArray(targets)) throw new InvalidSnapshot()
  if (policy.config.interval_seconds === undefined || policy.config.interval_seconds === 0) {
    if (policy.config.account_type !== undefined || policy.config.recovery_mode !== undefined) throw new InvalidSnapshot()
    return checkedLegacyLimits({ ...policy, targets })
  }
  const config = continuousConfig(policy.config)
  checkTargets(targets, config)
  return { ...policy, config, targets }
}

async function request<T>(method: 'get'|'post'|'put', path: string, body?: object, signal?: AbortSignal): Promise<T> {
  const admin = candyAdminID()
  if (admin == null) throw new CanceledError()
  const transforms = apiClient.defaults.transformRequest ?? []
  const { data } = await apiClient.request<T>({
    method, url: root + path, signal,
    headers: { Accept: candyAccept },
    ...(method === 'get' ? { params: body } : { data: body }),
    transformRequest: [
      ...(Array.isArray(transforms) ? transforms : [transforms]),
      (value: unknown, headers: AxiosRequestHeaders) => {
        if (!matchesCandyAdmin(admin, headers.get('Authorization'))) throw new CanceledError()
        return value
      }
    ]
  })
  if (admin !== candyAdminID() || signal?.aborted) throw new CanceledError()
  if (!data || typeof data !== 'object' || Array.isArray(data)) throw new InvalidSnapshot()
  return data
}

async function page<T>(path: string, filter: MonitorFilter, signal?: AbortSignal) {
  const data = await request<MonitorPage<T>>('get', path, filter, signal)
  if (!Array.isArray(data.items) || !within(data.total, data.items.length, Number.MAX_SAFE_INTEGER) ||
      !within(data.page, 1, Number.MAX_SAFE_INTEGER) || !within(data.page_size, 1, 100) ||
      data.items.length > data.page_size) throw new InvalidSnapshot()
  return data
}

function checkNames(...values: unknown[]) {
  if (values.some(value => value !== undefined && typeof value !== 'string')) throw new InvalidSnapshot()
}

function checkedReadPolicy(snapshot: MonitorPolicy, list = false) {
  const policy = checkedPolicy(snapshot, list)
  checkNames(policy.group_name, policy.target_group_name)
  for (const target of policy.targets) {
    if (!target || (target.last_attempt_origin !== undefined && !monitorOrigins.includes(target.last_attempt_origin))) {
      throw new InvalidSnapshot()
    }
    // Legacy policies skip the continuous target checks in checkedPolicy.
    if (!policy.config.interval_seconds) {
      if (target.account_id !== undefined) id(target.account_id)
      if (target.action_id !== undefined) id(target.action_id)
    }
  }
  return policy
}

function checkReadIdentity(row: MonitorRun | MonitorAction, allowRedactedPolicy = false) {
  checkNames(row.account_name, row.group_name)
  if ((row.policy_deleted !== undefined && typeof row.policy_deleted !== 'boolean') ||
      (row.recovery_mode !== undefined && !validRecoveryMode(row.recovery_mode))) throw new InvalidSnapshot()
  // Historical projections can omit IDs. Explicit accounts have no source
  // group and conflicts may hide the former owner's policy.
  if (row.id !== undefined) id(row.id)
  if (row.account_id !== undefined) id(row.account_id)
  if (row.policy_id !== undefined && !(allowRedactedPolicy && row.policy_id === 0)) id(row.policy_id)
  if (row.group_id !== undefined && !within(row.group_id, 0, Number.MAX_SAFE_INTEGER)) throw new InvalidSnapshot()
}

function checkRun(run: MonitorRun) {
  checkEvidence(run)
  checkReadIdentity(run)
  checkResultLimit(run.result)
  if (run.report) checkReport(run.report, run.account_id, run.result?.report_id)
  if (run.result?.rate_limit && (run.status !== 'failed' || run.reason !== 'rate_limited' ||
      (run.report && (run.report.planned !== 1 ||
        !sameCandyRateLimit(run.result.rate_limit, run.report.rounds?.[0]?.rate_limit))))) throw new InvalidSnapshot()
  if (run.origin === 'retest' && Math.max(run.streak, run.recorded_streak ?? 0) > recoveryThreshold(run.recovery_mode)) {
    throw new InvalidSnapshot()
  }
  // A later revision may use another question or effort. Only compare this run's snapshots.
  if (run.interval_seconds && ((run.result && (!continuousMode(run.result.mode) || !validCandyEffort(run.result.effort))) ||
      (run.report && (!run.result || run.result.mode !== run.report.mode || run.result.effort !== run.report.effort)))) {
    throw new InvalidSnapshot()
  }
  if (run.action_id !== undefined) id(run.action_id)
  if (run.action_state !== undefined || run.action_control_kind !== undefined || run.action_sync !== undefined) {
    if (!run.action_id || !['removed', 'restored', 'taken_over', 'conflict'].includes(run.action_state ?? '') ||
        (run.action_control_kind !== undefined && !['pause', 'move'].includes(run.action_control_kind)) ||
        !['pending', 'snapshot', 'synced', 'timeout'].includes(run.action_sync ?? '')) throw new InvalidSnapshot()
  }
  if (run.policy_version !== undefined) id(run.policy_version)
  if ((run.interval_seconds !== undefined && !within(run.interval_seconds, 1, 604800)) ||
      (run.failure_threshold !== undefined && !within(run.failure_threshold, 1, 100))) throw new InvalidSnapshot()
}

function checkedRunDetail(run: MonitorRun, runId: number) {
  if (run.id !== runId) throw new InvalidSnapshot()
  checkRun(run)
  return run
}

// Go timestamps include a zone and may have nanosecond precision. Check
// the local calendar date before applying the offset, as Date.parse alone
// can roll an impossible date into the following month.
function validStreakExpiry(value: unknown) {
  if (typeof value !== 'string' ||
      !/^\d{4}-\d{2}-\d{2}T(?:[01]\d|2[0-3]):[0-5]\d:[0-5]\d(?:\.\d{1,9})?(?:Z|[+-](?:[01]\d|2[0-3]):[0-5]\d)$/.test(value) ||
      !Number.isFinite(Date.parse(value))) return false
  const day = value.slice(0, 10)
  return new Date(day).toISOString().startsWith(day)
}

function checkAction(action: MonitorAction) {
  checkEvidence(action)
  checkReadIdentity(action, action.state === 'conflict')
  checkNames(action.target_group_name)
  if (action.policy_state !== undefined && !policyStates.includes(action.policy_state)) throw new InvalidSnapshot()
  if (action.recovery_unverified !== undefined && typeof action.recovery_unverified !== 'boolean') throw new InvalidSnapshot()
  if (action.recovery_unverified && (!action.control_kind || action.state !== 'removed' ||
      action.recovery_mode !== undefined || action.streak || action.recovery_run_ids?.length || action.can_restore)) {
    throw new InvalidSnapshot()
  }
  const limit = recoveryThreshold(action.recovery_mode)
  if (action.streak > limit || (action.recovery_run_ids?.length ?? 0) > limit) throw new InvalidSnapshot()
  // A valid snapshot may expire in transit. The view checks freshness.
  if (action.streak_expires_at !== undefined && (!validStreakExpiry(action.streak_expires_at) ||
      !action.control_kind || action.state !== 'removed' || action.streak === 0 ||
      action.recovery_mode === undefined || limit === 0 ||
      action.sync !== 'synced' || action.policy_state !== 'enabled' || action.policy_deleted)) throw new InvalidSnapshot()
  // Scheduled triggers and recovery retests cannot refer to the same run.
  const seen = new Set<number>()
  for (const list of [action.evidence_run_ids, action.recovery_run_ids]) {
    if (list == null) continue
    if (!Array.isArray(list)) throw new InvalidSnapshot()
    for (const runId of list) {
      if (seen.has(runId)) throw new InvalidSnapshot()
      seen.add(id(runId))
    }
  }
  if (action.trigger_evidence_incomplete !== undefined && typeof action.trigger_evidence_incomplete !== 'boolean') throw new InvalidSnapshot()
  if (action.target_added !== undefined && typeof action.target_added !== 'boolean') throw new InvalidSnapshot()
}

export const candyMonitorAPI = {
  async trends(accountIds: number[], signal?: AbortSignal) {
    const ids = new Set(accountIds.map(id))
    if (!ids.size || ids.size > 100 || ids.size !== accountIds.length) throw new InvalidSnapshot()
    const data = await request<MonitorTrendPage>('post', '/summaries/query', {
      view: 'trend', account_ids: accountIds
    }, signal)
    return checkTrendPage(data, ids)
  },
  async summaries(accountIds: number[], signal?: AbortSignal) {
    const ids = new Set(accountIds.map(id))
    if (!ids.size || ids.size > 100) throw new InvalidSnapshot()
    const data = await request<MonitorSummaries>('post', '/summaries/query', { account_ids: Array.from(ids) }, signal)
    if (typeof data.enabled !== 'boolean' || !Array.isArray(data.items) || data.items.some(item => !item || !ids.delete(item.account_id))) {
      throw new InvalidSnapshot()
    }
    for (const row of data.items) {
      checkEvidence(row)
      if (row.last_valid?.rate_limit !== undefined || row.manual_valid?.rate_limit !== undefined) throw new InvalidSnapshot()
      checkResultLimit(row.last_attempt)
      checkResultLimit(row.once_attempt)
      checkResultLimit(row.manual_attempt)
    }
    return data
  },
  async settings(signal?: AbortSignal) {
    const result = await request<MonitorSettings>('get', '/settings', undefined, signal)
    const { visible_policies: visible, enabled_policies: enabled } = result
    if ((visible !== undefined || enabled !== undefined) &&
        (!within(visible, 0, Number.MAX_SAFE_INTEGER) || !within(enabled, 0, visible))) throw new InvalidSnapshot()
    return result
  },
  updateSettings(settings: MonitorSettings, op = monitorOperationID()) {
    const { version, enabled, allow_removal, allow_auto_restore, daily_budget, account_budget, concurrency } = settings
    return request<MonitorSettings>('put', '/settings', {
      operation_id: op, version, enabled, allow_removal, allow_auto_restore, daily_budget, account_budget, concurrency
    })
  },
  stop(op = monitorOperationID()) {
    return request<MonitorSettings>('post', '/emergency-stop', { operation_id: op })
  },
  preview(
    config: MonitorConfig, signal?: AbortSignal, existing?: Pick<MonitorPolicy, 'id' | 'version'>, startSiteVersion?: number
  ) {
    if (startSiteVersion !== undefined && (!existing || config.interval_seconds || !config.accept_unknown_cost)) throw new InvalidSnapshot()
    const revision = existing ? { policy_id: id(existing.id), version: id(existing.version) } : {}
    return request<MonitorPreview>('post', '/policies/preview', {
      config, ...revision, ...(startSiteVersion === undefined ? {} : { start_site_version: id(startSiteVersion) })
    }, signal).then(snapshot => checkedLegacyLimits(snapshot))
  },
  async effortOptions(input: MonitorConfig, signal?: AbortSignal, existing?: Pick<MonitorPolicy, 'id' | 'version'>) {
    const body = continuousRequest(input, false, existing)
    const data = await request<MonitorEffortOptions>('post', '/policies/options', body, signal)
    const { model, members, sampled, available, efforts } = data
    if (model !== body.config.model || !within(members, 0, Number.MAX_SAFE_INTEGER) ||
        (!body.config.group_id && members !== body.config.account_ids.length) ||
        sampled !== Math.min(members, 100) || !within(available, 0, sampled) ||
        !efforts || typeof efforts !== 'object' || Array.isArray(efforts) ||
        Object.entries(efforts).some(([level, n]) => !validCandyEffort(level) || !within(n, 1, available)) ||
        Object.values(efforts).reduce((total, n) => total + n, 0) < available) throw new InvalidSnapshot()
    return { model, members, sampled, available, efforts }
  },
  async previewContinuous(
    input: MonitorConfig, enabled: boolean, signal?: AbortSignal, existing?: Pick<MonitorPolicy, 'id' | 'version'>
  ) {
    const body = continuousRequest(input, enabled, existing)
    const preview = await request<MonitorPreview>('post', '/policies/preview', body, signal)
    return checkedPreview(preview, body.config)
  },
  async policies(filter: MonitorFilter = {}, signal?: AbortSignal) {
    const data = await page<MonitorPolicy>('/policies', filter, signal)
    return { ...data, items: data.items.map(row => checkedReadPolicy(row, true)) }
  },
  async policy(policyId: number, signal?: AbortSignal) {
    const policy = await request<MonitorPolicy>('get', `/policies/${id(policyId)}`, undefined, signal)
    if (policy.id !== policyId) throw new InvalidSnapshot()
    return checkedReadPolicy(policy)
  },
  save(preview: MonitorPreview, existing?: MonitorPolicy, op = monitorOperationID()) {
    return request<MonitorPolicy>(existing ? 'put' : 'post', existing ? `/policies/${id(existing.id)}` : '/policies', {
      config: preview.config, preview_id: preview.preview_id, version: existing?.version ?? 0, operation_id: op
    }).then(snapshot => checkedLegacyLimits(snapshot))
  },
  async saveContinuous(
    preview: MonitorPreview, enabled: boolean, existing?: Pick<MonitorPolicy, 'id' | 'version'>, op = monitorOperationID()
  ) {
    if (typeof enabled !== 'boolean' || !validID(op)) throw new InvalidSnapshot()
    const { config, preview_id } = checkedPreview(preview)
    const policyId = existing ? id(existing.id) : 0
    const version = existing ? id(existing.version) : 0
    const policy = checkedPolicy(await request<MonitorPolicy>(
      policyId ? 'put' : 'post', policyId ? `/policies/${policyId}` : '/policies',
      { config, enabled, preview_id, version, operation_id: op, ...(existing ? { policy_schema: 2 } : {}) }
    ))
    // An idempotent replay reads the latest version, which another admin
    // may already have changed. Never report that as the requested write.
    if ((policyId && policy.id !== policyId) || policy.version <= version ||
        (enabled ? policy.state !== 'enabled' : !['draft', 'paused'].includes(policy.state)) ||
        JSON.stringify(config) !== JSON.stringify(policy.config)) throw new InvalidSnapshot()
    return policy
  },
  async deletePolicy(policy: Pick<MonitorPolicy, 'id' | 'version'>, op = monitorOperationID()): Promise<MonitorPolicyDeletion> {
    const policyId = id(policy?.id)
    const version = id(policy.version)
    if (version === Number.MAX_SAFE_INTEGER || !validID(op)) throw new InvalidSnapshot()
    const result = await request<MonitorPolicyDeletion>('post', `/policies/${policyId}/delete`, {
      operation_id: op, version
    })
    if (result.id !== policyId || result.version !== version + 1 || result.deleted !== true) throw new InvalidSnapshot()
    return { id: policyId, version: version + 1, deleted: true }
  },
  policyOp(policy: MonitorPolicy, action: MonitorPolicyOp, previewId = '', op = monitorOperationID(), startSiteVersion?: number) {
    if (startSiteVersion !== undefined && (action !== 'enable' || !validID(previewId) || policy.config.interval_seconds ||
        !policy.config.accept_unknown_cost || policy.state === 'enabled')) throw new InvalidSnapshot()
    const expected = policy.config.interval_seconds ? continuousConfig(policy.config) : undefined
    const pending = request<MonitorPolicy>('post', `/policies/${id(policy.id)}/${action}`, {
      operation_id: op, version: policy.version, preview_id: previewId,
      ...(startSiteVersion === undefined ? {} : { start_site_version: id(startSiteVersion) })
    })
    if (!expected) return pending.then(snapshot => checkedLegacyLimits(snapshot))
    // Pausing never edits the configuration. A replay can return a later revision.
    return pending.then(snapshot => {
      const result = checkedPolicy(snapshot)
      if (result.id !== policy.id || JSON.stringify(result.config) !== JSON.stringify(expected)) throw new InvalidSnapshot()
      return result
    })
  },
  async runs(filter: MonitorFilter = {}, signal?: AbortSignal) {
    const data = await page<MonitorRun>('/runs', filter, signal)
    data.items.forEach(checkRun)
    return data
  },
  async run(runId: number, signal?: AbortSignal) {
    const run = await request<MonitorRun>('get', `/runs/${id(runId)}`, undefined, signal)
    return checkedRunDetail(run, runId)
  },
  cancel(runId: number, op = monitorOperationID()) {
    return request<MonitorRun>('post', `/runs/${id(runId)}/cancel`, { operation_id: op })
      .then(run => checkedRunDetail(run, runId))
  },
  async actions(filter: MonitorFilter = {}, signal?: AbortSignal) {
    const data = await page<MonitorAction>('/actions', filter, signal)
    data.items.forEach(checkAction)
    return data
  },
  async action(actionId: number, signal?: AbortSignal) {
    const action = await request<MonitorAction>('get', `/actions/${id(actionId)}`, undefined, signal)
    if (action.id !== actionId) throw new InvalidSnapshot()
    checkAction(action)
    return action
  },
  previewAction(actionId: number, signal?: AbortSignal) {
    return request<MonitorActionPreview>('post', `/actions/${id(actionId)}/preview`, {}, signal)
  },
  actionOp(action: MonitorAction, operation: MonitorActionOp, previewId = '', op = monitorOperationID()) {
    return request<MonitorAction>('post', `/actions/${id(action.id)}/${operation}`, {
      operation_id: op, version: action.version, preview_id: previewId
    })
  }
}
