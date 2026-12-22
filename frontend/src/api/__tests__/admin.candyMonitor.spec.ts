import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import {
  automaticRecoveryMode, candyMonitorAPI as api, recoveryThreshold, type MonitorAction, type MonitorConfig,
  type MonitorPolicy, type MonitorPreview, type MonitorRecoveryMode, type MonitorRun, type MonitorTarget
} from '@/api/admin/candyMonitor'
import { fixturePrompt, fixtureToken } from './candyEvaluationFixtures'

vi.mock('@/i18n', () => ({ getLocale: () => 'zh-CN' }))

const originalAdapter = apiClient.defaults.adapter
const adapter = vi.fn()
const success = (data: unknown) => ({ data: { code: 0, data }, status: 200, headers: {} })
const invalid = { reason: 'invalid_snapshot' }
const base = '/admin/candy-monitor/policies'
const now = '2026-12-20T05:00:00Z'
const previewID = '16387c38-9e29-41fc-b57c-86bf35c07fb7'
const operation = '5eaa4dbd-5569-4e5a-b9ae-fa68b6d39039'
const config: MonitorConfig = {
  name: '每日巡检', account_ids: [], group_id: 15, model: 'gpt-6.1-sol',
  interval_seconds: 120, failure_action: 'none', failure_threshold: 3,
  effort: 'medium', mode: 'random', rounds: 1, timezone: 'UTC', accept_unknown_cost: true,
  interval_minutes: 0, window_minutes: 0, start_hour: 0, end_hour: 0, daily_budget: 0, duration_days: 0
}
const preview: MonitorPreview = {
  preview_id: previewID, expires_at: now, config, targets: [], eligible: 0, planned_24h: 0,
  available_24h: 0, estimated_7d: 0, removal_block: '', warnings: []
}
const policy: MonitorPolicy = {
  id: 13, version: 1, state: 'enabled', config, targets: [], created_at: now, updated_at: now
}
function target(account_id: number): MonitorTarget {
  return {
    account_id, name: '测试账号', upstream_model: config.model, eligible: true, reason: '', removal_block: '',
    remaining_group_ids: [], alternatives: 0, decision: 'none', streak: 0, membership: '', sync: ''
  }
}
const page = (item: unknown) => ({ page: 1, page_size: 20, total: 1, items: [item] })
const invalidModes = [
  null, '', 2, ['after_2_passes'], 'auto', 'after_0_passes', 'after_1_passes', 'after_3_passes',
  'after_02_passes', 'after_010_passes', 'after_101_passes', 'after_2.0_passes', 'after_1e1_passes',
  'after_-2_passes', 'after_+2_passes', 'after_２_passes', 'after_2_pass', 'after_2_passes\n'
]

describe('automatic recovery mode wire values', () => {
  it('round trips all 100 counts with their only accepted spelling', () => {
    expect(recoveryThreshold()).toBe(3)
    expect(recoveryThreshold('manual')).toBe(0)
    for (let count = 1; count <= 100; count++) {
      const mode = automaticRecoveryMode(count)
      expect(mode).toBe(count === 1 ? 'next_pass' : count === 3 ? 'three_passes' : `after_${count}_passes`)
      expect(recoveryThreshold(mode)).toBe(count)
    }
  })

  it('never normalizes unknown modes, malformed counts or aliases', () => {
    for (const bad of invalidModes) expect(recoveryThreshold(bad as MonitorRecoveryMode)).toBe(0)
    for (const bad of [0, -1, 2.5, 101, Infinity, NaN, '2', null, undefined]) {
      expect(automaticRecoveryMode(bad as number)).toBeUndefined()
    }
  })
})

describe('admin candy monitor transport', () => {
  beforeEach(() => {
    localStorage.setItem('auth_user', JSON.stringify({ id: 7 }))
    localStorage.setItem('auth_token', fixtureToken(7))
    adapter.mockReset()
    apiClient.defaults.adapter = adapter
  })

  afterEach(() => {
    apiClient.defaults.adapter = originalAdapter
    for (const key of ['auth_user', 'auth_token', 'refresh_token', 'token_expires_at']) localStorage.removeItem(key)
  })

  it('creates an enabled empty group and never serializes the preview members as explicit IDs', async () => {
    const { signal } = new AbortController()
    const snapshot = { ...config, target_group_id: 0 }
    adapter.mockResolvedValueOnce(success(preview)).mockResolvedValueOnce(success({ ...policy, targets: [target(42)] }))
    const draft = await api.previewContinuous({ ...config, ...{ owner: 77 } }, true, signal)
    const result = await api.saveContinuous(draft, true, undefined, operation)
    expect(result.targets.map(row => row.account_id)).toEqual([42])
    expect(result.config.account_ids).toEqual([])
    expect(adapter).toHaveBeenCalledTimes(2)
    const [[read], [write]] = adapter.mock.calls
    expect(read).toMatchObject({ method: 'post', url: base + '/preview', signal })
    expect(write).toMatchObject({ method: 'post', url: base })
    expect(write.headers.get('X-Admin-UI-Request')).toBe('1')
    expect(JSON.parse(read.data)).toEqual({ config: snapshot, enabled: true })
    expect(JSON.parse(write.data)).toEqual({
      config: snapshot, enabled: true, version: 0, preview_id: previewID, operation_id: operation
    })
  })

  it.each(['fixed', 'random'].flatMap(mode => ['low', 'medium', 'high', 'xhigh', 'max'].map(effort => ({
    mode: mode as 'fixed' | 'random', effort
  }))))('keeps $mode and $effort when reading, enabling and pausing continuous policies', async ({ mode, effort }) => {
    const input: MonitorConfig = { ...config, mode, effort, target_group_id: 0 }
    const paused: MonitorPolicy = { ...policy, config: input, state: 'paused' }
    const active = { ...policy, config: input, version: 2 }
    adapter.mockResolvedValueOnce(success(page(paused))).mockResolvedValueOnce(success(paused))
      .mockResolvedValueOnce(success({ ...preview, config: input })).mockResolvedValueOnce(success(active))
      .mockResolvedValueOnce(success({ ...paused, version: 3 }))
    expect((await api.policies()).items[0].config).toEqual(input)
    const read = await api.policy(paused.id)
    expect(read.config).toEqual(input)
    const draft = await api.previewContinuous(read.config, true, undefined, read)
    expect(draft.config).toEqual(input)
    const saved = await api.saveContinuous(draft, true, read, operation)
    expect(saved).toEqual(active)
    expect((await api.policyOp(saved, 'pause', '', previewID)).config).toEqual(input)
    for (const [request] of adapter.mock.calls.slice(2, 4)) expect(JSON.parse(request.data).config).toEqual(input)
    expect(JSON.parse(adapter.mock.calls[4][0].data)).toEqual({ operation_id: previewID, version: 2, preview_id: '' })
  })

  it('allows an explicit-account edit from random to fixed and snapshots the choice before dispatch', async () => {
    const input: MonitorConfig = { ...config, mode: 'fixed', effort: 'high', group_id: 0, account_ids: [42] }
    const edited = { ...input, target_group_id: 0 }
    const targets = [target(42)]
    adapter.mockResolvedValueOnce(success({ ...preview, config: edited, targets, eligible: 1 }))
      .mockResolvedValueOnce(success({ ...policy, config: edited, targets, state: 'paused', version: 2 }))
    const pending = api.previewContinuous(input, false, undefined, policy)
    input.mode = 'random'
    input.effort = 'medium'
    const draft = await pending
    const saved = await api.saveContinuous(draft, false, policy, operation)
    expect(saved.config).toEqual(edited)
    for (const [request] of adapter.mock.calls) expect(JSON.parse(request.data).config).toEqual(edited)
  })

  it('queries the entire sample once without a preview, grant, extra fields or mutable IDs', async () => {
    const input = { ...config, group_id: 0, account_ids: [7, 5], effort: 'max', extra: true }
    const counts = { model: config.model, members: 2, sampled: 2, available: 2, efforts: { medium: 2, max: 1 } }
    const { signal } = new AbortController()
    adapter.mockResolvedValueOnce(success(counts))
    const pending = api.effortOptions(input, signal, policy)
    input.account_ids.push(1)
    await expect(pending).resolves.toEqual(counts)
    expect(adapter).toHaveBeenCalledOnce()
    const [[req]] = adapter.mock.calls
    expect(req).toMatchObject({ method: 'post', url: base + '/options', signal })
    expect(JSON.parse(req.data)).toEqual({
      config: { ...config, effort: 'max', group_id: 0, account_ids: [5, 7], target_group_id: 0 },
      enabled: false, policy_id: 13, version: 1, policy_schema: 2
    })
    for (const members of [0, 181]) {
      const sample = { model: config.model, members, sampled: Math.min(members, 100), available: 0, efforts: {} }
      adapter.mockResolvedValueOnce(success(sample))
      await expect(api.effortOptions(config)).resolves.toEqual(sample)
    }
  })

  it('rejects unrelated model options, impossible coverage and invalid levels', async () => {
    const data = { model: config.model, members: 2, sampled: 2, available: 2, efforts: { medium: 2 } }
    for (const patch of [{ model: 'other' }, { members: 0 }, { members: 110 }, { available: 3 }, { sampled: 1 },
      { efforts: [] }, { efforts: null }, { efforts: { none: 2 } }, { efforts: { low: 1 } },
      { efforts: { medium: 3 } }, { efforts: { low: 1.5, high: 1 } }, { efforts: { medium: 2, max: 0 } }]) {
      adapter.mockResolvedValueOnce(success({ ...data, ...patch }))
      await expect(api.effortOptions(config)).rejects.toMatchObject(invalid)
    }
    adapter.mockResolvedValueOnce(success(data))
    await expect(api.effortOptions({ ...config, group_id: 0, account_ids: [42] })).rejects.toMatchObject(invalid)
  })

  it('rejects swapped efforts at preview, save and pause even when both are valid levels', async () => {
    const input = { ...config, effort: 'xhigh' }
    adapter.mockResolvedValueOnce(success(preview)).mockResolvedValueOnce(success(policy))
      .mockResolvedValueOnce(success({ ...policy, version: 2, state: 'paused' }))
    await expect(api.previewContinuous(input, true)).rejects.toMatchObject(invalid)
    await expect(api.saveContinuous({ ...preview, config: input }, true, undefined, operation)).rejects.toMatchObject(invalid)
    await expect(api.policyOp({ ...policy, config: input }, 'pause')).rejects.toMatchObject(invalid)
    expect(adapter).toHaveBeenCalledTimes(3)
  })

  it.each(['fixed', 'random'] as const)('rejects a substituted %s mode on preview, save or pause without retrying', async mode => {
    const input: MonitorConfig = { ...config, mode }
    const changed = { ...input, mode: mode === 'fixed' ? 'random' : 'fixed' }
    adapter.mockResolvedValueOnce(success({ ...preview, config: changed }))
      .mockResolvedValueOnce(success({ ...policy, config: changed }))
      .mockResolvedValueOnce(success({ ...policy, state: 'paused', version: 2, config: changed }))
    await expect(api.previewContinuous(input, true)).rejects.toMatchObject(invalid)
    await expect(api.saveContinuous({ ...preview, config: input }, true, undefined, operation)).rejects.toMatchObject(invalid)
    await expect(api.policyOp({ ...policy, config: input }, 'pause')).rejects.toMatchObject(invalid)
    expect(adapter).toHaveBeenCalledTimes(3)
  })

  it('rejects mixed, missing or malformed question modes on continuous reads and before dispatch', async () => {
    const inputs = ['mixed', 'Fixed', '', null, undefined, ['fixed']].map(mode => ({ ...config, mode } as MonitorConfig))
    for (const input of inputs) {
      await expect(api.previewContinuous(input, true)).rejects.toMatchObject(invalid)
      await expect(api.saveContinuous({ ...preview, config: input }, false, policy, operation)).rejects.toMatchObject(invalid)
      expect(() => api.policyOp({ ...policy, config: input }, 'pause')).toThrow()
    }
    expect(adapter).not.toHaveBeenCalled()
    for (const input of inputs) {
      const row = { ...policy, config: input }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(row))
      await expect(api.policies()).rejects.toMatchObject(invalid)
      await expect(api.policy(row.id)).rejects.toMatchObject(invalid)
    }
  })

  it('passes false and the revision through both edit steps for a large dynamic move policy', async () => {
    const move = {
      ...config, failure_action: 'move' as const, recovery_mode: 'after_100_passes' as const,
      target_group_id: 29, interval_seconds: 604800, failure_threshold: 100
    }
    const targets = Array.from({ length: 101 }, (_, index) => target(index + 1))
    adapter.mockResolvedValueOnce(success({ ...preview, config: move, targets, eligible: targets.length }))
      .mockResolvedValueOnce(success({ ...policy, config: move, targets, state: 'paused', version: 2 }))
    const draft = await api.previewContinuous(move, false, undefined, policy)
    const result = await api.saveContinuous(draft, false, policy, operation)
    expect(result.state).toBe('paused')
    const [[read], [write]] = adapter.mock.calls
    expect(JSON.parse(read.data)).toEqual({ config: move, enabled: false, policy_id: 13, version: 1, policy_schema: 2 })
    expect(write).toMatchObject({ method: 'put', url: base + '/13' })
    expect(JSON.parse(write.data)).toEqual({
      config: move, enabled: false, preview_id: previewID, version: 1, operation_id: operation, policy_schema: 2
    })
  })

  it.each([
    { account_type: 'oauth', recovery_mode: 'next_pass' },
    { account_type: 'apikey', recovery_mode: 'manual' },
    { account_type: 'oauth', recovery_mode: 'three_passes' },
    { account_type: 'apikey', recovery_mode: 'after_2_passes' },
    { account_type: 'oauth', recovery_mode: 'after_99_passes' }
  ] as const)('binds $account_type and $recovery_mode to the same dynamic policy through preview and save', async options => {
    const input: MonitorConfig = { ...config, ...options, failure_action: 'move', target_group_id: 29 }
    const returned = { ...input, unknown_scope: [123] }
    adapter.mockResolvedValueOnce(success({ ...preview, config: returned, targets: [target(42)], eligible: 1 }))
      .mockResolvedValueOnce(success({ ...policy, config: returned, targets: [target(48)] }))
    const draft = await api.previewContinuous(input, true)
    expect(draft.config).toEqual(input)
    const saved = await api.saveContinuous(draft, true, undefined, operation)
    expect(saved.config).toEqual(input)
    expect(saved.targets.map(item => item.account_id)).toEqual([48])
    expect(adapter).toHaveBeenCalledTimes(2)
    for (const [request] of adapter.mock.calls) expect(JSON.parse(request.data).config).toEqual(input)
  })

  it.each([
    { account_type: 'oauth' }, { recovery_mode: 'three_passes' }, { recovery_mode: 'after_4_passes' }
  ] as const)('does not add or remove optional signed fields during preflight or save %o', async change => {
    const old: MonitorConfig = { ...config, failure_action: 'pause' }
    const updated = { ...old, ...change }
    for (const [requested, received] of [[old, updated], [updated, old]]) {
      adapter.mockResolvedValueOnce(success({ ...preview, config: received }))
        .mockResolvedValueOnce(success({ ...policy, config: received }))
      await expect(api.previewContinuous(requested, true)).rejects.toMatchObject(invalid)
      await expect(api.saveContinuous({ ...preview, config: requested }, true, undefined, operation)).rejects.toMatchObject(invalid)
    }
    expect(adapter).toHaveBeenCalledTimes(4)
  })

  it('rejects a changed custom count in either the preview or the committed policy', async () => {
    const input: MonitorConfig = { ...config, failure_action: 'pause', recovery_mode: 'after_4_passes' }
    const changed = { ...input, recovery_mode: 'after_5_passes' }
    adapter.mockResolvedValueOnce(success({ ...preview, config: changed }))
      .mockResolvedValueOnce(success({ ...policy, config: changed }))
    await expect(api.previewContinuous(input, true)).rejects.toMatchObject(invalid)
    await expect(api.saveContinuous({ ...preview, config: input }, true, undefined, operation)).rejects.toMatchObject(invalid)
    expect(adapter).toHaveBeenCalledTimes(2)
  })

  it('rejects noncanonical modes on policy reads and before preview or write', async () => {
    for (const bad of invalidModes) {
      const input = { ...config, failure_action: 'pause', recovery_mode: bad } as MonitorConfig
      await expect(api.previewContinuous(input, true)).rejects.toMatchObject(invalid)
      await expect(api.saveContinuous({ ...preview, config: input }, false, policy, operation)).rejects.toMatchObject(invalid)
    }
    expect(adapter).not.toHaveBeenCalled()
    for (const bad of invalidModes) {
      const row = { ...policy, config: { ...config, failure_action: 'pause', recovery_mode: bad } }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(row))
      await expect(api.policies()).rejects.toMatchObject(invalid)
      await expect(api.policy(row.id)).rejects.toMatchObject(invalid)
    }
  })

  it('sorts explicit account IDs on a copy and binds the exact selected pause scope', async () => {
    const input = {
      ...config, group_id: 0, account_ids: [8, 5], failure_action: 'pause' as const, recovery_mode: 'manual' as const,
      interval_seconds: 1, failure_threshold: 1
    }
    const normalized = { ...input, account_ids: [5, 8] }
    adapter.mockResolvedValueOnce(success({ ...preview, config: normalized, targets: [target(8), target(5)], eligible: 2 }))
    const pending = api.previewContinuous(input, true)
    expect(input.account_ids).toEqual([8, 5])
    input.account_ids.push(12)
    const draft = await pending
    expect(draft.config.account_ids).toEqual([5, 8])
    const sent = JSON.parse(adapter.mock.calls[0][0].data).config
    expect(sent.account_ids).toEqual([5, 8])
    expect(sent.recovery_mode).toBe('manual')
    expect(sent).not.toHaveProperty('account_type')
  })

  it.each([
    { mode: 'fixed', rounds: 2 }, { mode: 'fixed', effort: 'ultra' }, { effort: 'minimal' },
    { effort: undefined }, { effort: null }, { effort: 'High' }, { effort: ' high' }, { effort: ['high'] },
    { interval_seconds: 0 }, { interval_seconds: 604801 }, { interval_seconds: 1.5 },
    { failure_threshold: 0 }, { failure_threshold: 101 }, { failure_threshold: Number.NaN },
    { account_type: 'all' }, { account_type: '' }, { account_type: null },
    { group_id: 0, account_ids: [42], account_type: 'oauth' },
    { recovery_mode: 'next_pass' }, { recovery_mode: 'manual' }, { recovery_mode: 'three_passes' }, { recovery_mode: 'after_2_passes' },
    { failure_action: 'pause', recovery_mode: 'never' }, { failure_action: 'pause', recovery_mode: null },
    { failure_action: 'other' }, { failure_action: 'move' }, { failure_action: 'move', target_group_id: 15 },
    { failure_action: 'move', group_id: 0, account_ids: [2], target_group_id: 5 },
    { failure_action: 'pause', target_group_id: 7 }, { target_group_id: null }, { account_ids: [3] },
    { group_id: 0 }, { group_id: 0, account_ids: [1, 1] }, { group_id: 0, account_ids: [0] },
    { group_id: 0, account_ids: [Number.MAX_SAFE_INTEGER + 1] },
    { group_id: 0, account_ids: Array.from({ length: 101 }, (_, i) => i + 1) },
    { model: 'invalid model' }, { name: 'bad\nname' }, { duration_days: 1 }, { accept_unknown_cost: false }
  ])('rejects invalid continuous config %o before dispatch', async change => {
    await expect(api.previewContinuous({ ...config, ...change } as MonitorConfig, true)).rejects.toMatchObject(invalid)
    expect(adapter).not.toHaveBeenCalled()
  })

  it('rejects invalid toggles, revision IDs and operation IDs before dispatch', async () => {
    await expect(api.previewContinuous(config, 1 as unknown as boolean)).rejects.toMatchObject(invalid)
    await expect(api.saveContinuous(preview, true, { id: 13, version: 0 }, operation)).rejects.toMatchObject(invalid)
    await expect(api.saveContinuous(preview, false, undefined, 'invalid')).rejects.toMatchObject(invalid)
    expect(adapter).not.toHaveBeenCalled()
  })

  it.each([
    { config: { ...config, group_id: 9 } }, { config: { ...config, failure_action: 'pause' } },
    { config: { ...config, model: 'different' } }, { config: { ...config, interval_seconds: 60 } },
    { targets: [target(2), target(2)], eligible: 2 }, { targets: [target(2)], eligible: 0 },
    { targets: null }, { expires_at: 'bad' }, { preview_id: '' }
  ])('rejects changed scope and malformed preflight data %o', async change => {
    adapter.mockResolvedValueOnce(success({ ...preview, ...change }))
    await expect(api.previewContinuous(config, true)).rejects.toMatchObject(invalid)
    expect(adapter).toHaveBeenCalledOnce()
  })

  it('refuses dropped or substituted accounts during preview and again before saving', async () => {
    const scope = { ...config, group_id: 0, account_ids: [42, 7] }
    const changed = { ...preview, config: scope, targets: [target(42), target(8)], eligible: 2 }
    adapter.mockResolvedValueOnce(success({ ...changed, targets: [target(42)], eligible: 1 }))
    await expect(api.previewContinuous(scope, true)).rejects.toMatchObject(invalid)
    await expect(api.saveContinuous(changed, true, undefined, operation)).rejects.toMatchObject(invalid)
    expect(adapter).toHaveBeenCalledOnce()
  })

  it.each([{ id: 99 }, { version: 1 }, { state: 'paused' }, { config: { ...config, group_id: 77 } }])(
    'does not retry an unconfirmed save %o', async change => {
      adapter.mockResolvedValueOnce(success({ ...policy, version: 2, ...change }))
      await expect(api.saveContinuous(preview, true, policy, operation)).rejects.toMatchObject(invalid)
      expect(adapter).toHaveBeenCalledOnce()
    }
  )

  it('preserves the legacy preview and save payloads without an enabled field', async () => {
    const legacy: MonitorConfig = {
      name: '旧策略', account_ids: [42], group_id: 15, model: 'gpt-5.4', effort: 'medium', mode: 'random',
      rounds: 2, interval_minutes: 360, window_minutes: 10, timezone: 'UTC', start_hour: 0, end_hour: 24,
      daily_budget: 8, duration_days: 7, accept_unknown_cost: false
    }
    adapter.mockResolvedValueOnce(success({ ...preview, config: legacy })).mockResolvedValueOnce(success(policy))
    await api.save(await api.preview(legacy), undefined, operation)
    const [[read], [write]] = adapter.mock.calls
    expect(JSON.parse(read.data)).toEqual({ config: legacy })
    expect(JSON.parse(write.data)).toEqual({ config: legacy, preview_id: previewID, version: 0, operation_id: operation })
  })

  it('only includes the site revision on an explicit legacy start, on both requests', async () => {
    const legacy: MonitorConfig = {
      name: '旧策略', account_ids: [42], group_id: 15, model: 'gpt-5.4', effort: 'medium', mode: 'random',
      rounds: 2, interval_minutes: 360, window_minutes: 10, timezone: 'UTC', start_hour: 0, end_hour: 24,
      daily_budget: 8, duration_days: 7, accept_unknown_cost: true
    }
    const row: MonitorPolicy = { ...policy, state: 'paused', config: legacy }
    adapter.mockResolvedValueOnce(success({ ...preview, config: legacy, site_version: 9 })).mockResolvedValueOnce(success(policy))
    const result = await api.preview(legacy, undefined, row, 9)
    await api.policyOp(row, 'enable', result.preview_id, operation, 9)
    const [[read], [write]] = adapter.mock.calls
    expect(JSON.parse(read.data)).toEqual({ config: legacy, policy_id: row.id, version: 1, start_site_version: 9 })
    expect(write.url).toBe(base + '/13/enable')
    expect(JSON.parse(write.data)).toEqual({ operation_id: operation, preview_id: previewID, version: 1, start_site_version: 9 })
    expect(() => api.preview(legacy, undefined, undefined, 9)).toThrow()
    expect(() => api.preview(config, undefined, row, 9)).toThrow()
    expect(() => api.policyOp(row, 'pause', previewID, operation, 9)).toThrow()
    expect(() => api.policyOp(row, 'enable', '', operation, 9)).toThrow()
    expect(() => api.policyOp(row, 'enable', previewID, operation, 0)).toThrow()
    expect(adapter).toHaveBeenCalledTimes(2)
  })

  it('allows omitted list targets and historical evidence without a threshold', async () => {
    adapter.mockResolvedValueOnce(success(page({ ...policy, targets: null })))
      .mockResolvedValueOnce(success(page({ streak: 3, recorded_streak: 0 })))
      .mockResolvedValueOnce(success(page({ streak: 100, recorded_streak: 100, interval_seconds: 120, failure_threshold: 100 })))
    expect((await api.policies()).items[0].targets).toEqual([])
    expect((await api.runs()).items[0].failure_threshold).toBeUndefined()
    expect((await api.runs()).items[0].failure_threshold).toBe(100)
  })

  it('keeps policy counts scoped to the administrator and out of settings updates', async () => {
    const counts = { visible_policies: 32, enabled_policies: 0 }
    const settings = { version: 19, enabled: true, concurrency: 3, ...counts }
    adapter.mockResolvedValueOnce(success(settings)).mockResolvedValueOnce(success(settings))
    const read = await api.settings()
    expect(read).toMatchObject(counts)
    await api.updateSettings(read, operation)
    const sent = JSON.parse(adapter.mock.calls[1][0].data)
    expect(sent).not.toHaveProperty('visible_policies')
    expect(sent).not.toHaveProperty('enabled_policies')
  })

  it.each([
    { visible_policies: -1, enabled_policies: 0 }, { visible_policies: 2, enabled_policies: 3 },
    { visible_policies: '5', enabled_policies: 2 }, { enabled_policies: 2 }, { visible_policies: 0 }
  ])('rejects impossible policy totals %o', async counts => {
    adapter.mockResolvedValueOnce(success(counts))
    await expect(api.settings()).rejects.toMatchObject(invalid)
  })

  describe('monitor history and evidence', () => {
    const scope = { policy_id: policy.id, policy_name: config.name, account_id: 42, group_id: config.group_id }
    const names = { account_name: '测试账号', group_name: '主分组' }
    const run: MonitorRun = {
      ...scope, ...names, id: 21, policy_version: 2, action_id: 31, origin: 'scheduled', scheduled_for: now,
      status: 'completed', reason: 'threshold_met', decision: 'none', streak: 0, recorded_streak: 3
    }
    const action: MonitorAction = {
      ...scope, ...names, id: 31, version: 1, policy_state: 'paused', state: 'removed', sync: 'synced',
      projection: 'pending', control_kind: 'move', target_group_id: 29, target_group_name: '观察组', target_added: false,
      reason: 'threshold_met', original_priority: 2, original_created_at: now, removed_at: now, decision: 'none',
      streak: 0, evidence_run_ids: [14, 19, 21], retained_group_ids: [], current_group_ids: [29], can_restore: false
    }

    describe('rate-limited evidence', () => {
      const rate_limit = { kind: 'usage', source: 'sse', reset_at: '2026-12-20T05:04:00Z' }
      const stats = {
        calls: 1, correct: 0, incorrect: 0, ungradable: 0, failed: 1, cancelled: 0, scored: 0, dispatch_uncertain: 0
      }
      const result = {
        ...stats, status: 'failed', reason: 'rate_limited', at: now, model: config.model, upstream_model: config.model,
        effort: 'medium', planned: 1, mode: 'fixed', report_id: previewID, run_id: run.id, rate_limit
      }
      const failed = {
        ...run, action_id: undefined, recorded_streak: 0, status: 'failed', reason: 'rate_limited', interval_seconds: 120, result
      }
      const round = {
        number: 1, kind: 'fixed', numbers: [7, 9, 8, 7, 6, 4], version: 'candy-v1', prompt: fixturePrompt(),
        status: 'failed', called: true, dispatch_uncertain: false, expected: 21, circles: 9, stars: 12,
        answer: null, output: '', error_code: 'rate_limited', rate_limit: { ...rate_limit }
      }
      const totals = { ...stats, accuracy: null, completed: 1 }
      const report = {
        id: previewID, account_id: run.account_id, model: config.model, upstream_model: config.model, effort: 'medium',
        planned: 1, mode: 'fixed', status: 'completed', created_at: now, updated_at: now, rounds: [round],
        stats: totals, fixed: totals, random: { ...totals, completed: 0, calls: 0, failed: 0 }
      }
      const detail = { ...failed, report }
      const waiting = { ...target(42), wait_until: rate_limit.reset_at, next_due: '2026-12-20T05:05:00Z', last_attempt: result }

      it('requests the new representation for history, detail and cancel without modifying the operation', async () => {
        adapter.mockResolvedValueOnce(success(page(failed))).mockResolvedValue(success(detail))
        await expect(api.runs()).resolves.toEqual(page(failed))
        await expect(api.run(run.id)).resolves.toEqual(detail)
        await expect(api.cancel(run.id, operation)).resolves.toEqual(detail)
        expect(adapter).toHaveBeenCalledTimes(3)
        for (const [request] of adapter.mock.calls) {
          expect(request.headers.get('Accept')).toBe('application/json; candy-rate-limit=1')
          expect(request.headers.get('X-Admin-UI-Request')).toBe('1')
        }
        expect(JSON.parse(adapter.mock.calls[2][0].data)).toEqual({ operation_id: operation })
      })

      it('checks that an aggregate matches its round, including on cancellation readback', async () => {
        for (const changed of [undefined, { ...rate_limit, source: 'json' }, { ...rate_limit, extra: 'secret' }]) {
          const mismatch = { ...detail, report: { ...report, rounds: [{ ...round, rate_limit: changed }] } }
          adapter.mockResolvedValue(success(mismatch))
          await expect(api.run(run.id)).rejects.toMatchObject(invalid)
          await expect(api.cancel(run.id, operation)).rejects.toMatchObject(invalid)
        }
        const historical = {
          ...detail, result: { ...result, rate_limit: undefined },
          report: { ...report, rounds: [{ ...round, rate_limit: undefined }] }
        }
        adapter.mockResolvedValueOnce(success(historical))
        await expect(api.run(run.id)).resolves.toEqual(historical)
      })

      it('rejects contradictory projections in results, policies and summaries', async () => {
        for (const patch of [
          { calls: 0 }, { failed: 0 }, { planned: 2 }, { scored: 1 }, { correct: 1 }, { incorrect: 1 },
          { status: 'completed' }, { reason: 'timeout' }, { dispatch_uncertain: 1 }, { cancelled: 1 }, { ungradable: 1 },
          { rate_limit: { ...rate_limit, headers: {} } }, { rate_limit: null }
        ]) {
          const bad = { ...result, ...patch }
          const row = { ...policy, targets: [{ ...waiting, last_attempt: bad }] }
          adapter.mockResolvedValueOnce(success(page({ ...failed, result: bad })))
            .mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(row))
            .mockResolvedValueOnce(success({ enabled: true, items: [{ ...target(42), once_attempt: bad }] }))
          await expect(api.runs()).rejects.toMatchObject(invalid)
          await expect(api.policies()).rejects.toMatchObject(invalid)
          await expect(api.policy(row.id)).rejects.toMatchObject(invalid)
          await expect(api.summaries([42])).rejects.toMatchObject(invalid)
        }
        for (const patch of [{ status: 'completed' }, { reason: 'timeout' }]) {
          adapter.mockResolvedValueOnce(success({ ...detail, ...patch }))
          await expect(api.run(run.id)).rejects.toMatchObject(invalid)
        }
        for (const field of ['last_valid', 'manual_valid']) {
          adapter.mockResolvedValueOnce(success({ enabled: true, items: [{ ...target(42), [field]: result }] }))
          await expect(api.summaries([42])).rejects.toMatchObject(invalid)
        }
      })

      it('preserves the scheduled phase separately from the live wait and validates each endpoint', async () => {
        const current = { ...policy, targets: [waiting] }
        const summary = { enabled: true, items: [{ account_id: 42, streak: 0, last_attempt: result }] }
        adapter.mockResolvedValueOnce(success(current)).mockResolvedValueOnce(success(summary))
        expect((await api.policy(policy.id)).targets[0]).toEqual(waiting)
        await expect(api.summaries([42])).resolves.toEqual(summary)
        for (const patch of [{ wait_until: null }, { wait_until: '2026-02-29T00:00:00Z' },
          { wait_until: now.replace('Z', '+00:00') }, { wait_until: 1 }, { last_valid: result }]) {
          const targets = [{ ...waiting, ...patch }]
          adapter.mockResolvedValueOnce(success({ ...policy, targets }))
            .mockResolvedValueOnce(success({ ...preview, targets, eligible: 1 }))
            .mockResolvedValueOnce(success({ ...policy, config: { ...config, interval_seconds: 0 }, targets }))
          await expect(api.policy(policy.id)).rejects.toMatchObject(invalid)
          await expect(api.previewContinuous(config, false)).rejects.toMatchObject(invalid)
          await expect(api.policy(policy.id)).rejects.toMatchObject(invalid)
        }
      })
    })

    it.each([
      { resource: 'policies', status: 'enabled' }, { resource: 'runs', status: 'abnormal' },
      { resource: 'actions', status: 'unresolved' }, { resource: 'actions', status: 'sync_pending' }
    ] as const)('sends literal names and $resource filter $status in a single GET', async ({ resource, status }) => {
      const filter = {
        account_name: '9%_中文 & A+B', group_name: 'Alpha/乙', policy_name: '0013', status, page: 2, page_size: 10
      }
      const { signal } = new AbortController()
      const response = { items: [], total: 0, page: 2, page_size: 10 }
      adapter.mockResolvedValueOnce(success(response))
      await expect(api[resource](filter, signal)).resolves.toEqual(response)
      expect(adapter).toHaveBeenCalledOnce()
      const [{ method, url, params, data, signal: sentSignal }] = adapter.mock.calls[0]
      expect(method).toBe('get')
      expect(url).toBe('/admin/candy-monitor/' + resource)
      expect(params).toEqual({ ...filter, timezone: expect.any(String) })
      expect(data).toBeUndefined()
      expect(sentSignal).toBe(signal)
    })

    it('retains numeric IDs alongside names for other dimensions and keeps the actual run status', async () => {
      const filter = { account_id: 42, group_id: 15, policy_name: config.name, status: 'abnormal' }
      adapter.mockResolvedValueOnce(success(page(run))).mockResolvedValueOnce(success(run))
      await expect(api.runs(filter)).resolves.toEqual(page(run))
      expect(adapter.mock.calls[0][0].params).toEqual({ ...filter, timezone: expect.any(String) })
      await expect(api.run(run.id)).resolves.toEqual(run)
    })

    it('binds continuous retest report mode to the historical result and keeps legacy mixed runs readable', async () => {
      const stats = {
        calls: 0, completed: 0, correct: 0, incorrect: 0, ungradable: 0, failed: 0, cancelled: 0, scored: 0,
        dispatch_uncertain: 0, accuracy: null
      }
      const result = {
        ...stats, status: 'running', reason: '', at: now, model: config.model, upstream_model: config.model,
        effort: 'medium', planned: 1, mode: 'fixed', report_id: previewID
      }
      const report = {
        id: previewID, account_id: run.account_id, model: config.model, upstream_model: config.model, effort: 'medium',
        planned: 1, mode: 'fixed', status: 'running', created_at: now, updated_at: now, rounds: [], stats, fixed: stats, random: stats
      }
      const retest = { ...run, origin: 'retest', interval_seconds: 120, status: 'running', recorded_streak: 0, result, report }
      const mismatch = { ...retest, report: { ...report, mode: 'random' } }
      const mixed = { ...retest, result: { ...result, mode: 'mixed' }, report: { ...report, mode: 'mixed' } }
      const legacy = { ...mixed, interval_seconds: undefined }
      adapter.mockResolvedValueOnce(success(retest)).mockResolvedValueOnce(success(mismatch))
        .mockResolvedValueOnce(success(page(mixed))).mockResolvedValueOnce(success(legacy))
      await expect(api.run(run.id)).resolves.toEqual(retest)
      await expect(api.run(run.id)).rejects.toMatchObject(invalid)
      await expect(api.runs()).rejects.toMatchObject(invalid)
      await expect(api.run(run.id)).resolves.toEqual(legacy)
      const high = { ...retest, result: { ...result, effort: 'xhigh' }, report: { ...report, effort: 'xhigh' } }
      adapter.mockResolvedValueOnce(success(high)).mockResolvedValueOnce(success({ ...high, report }))
        .mockResolvedValueOnce(success(page({ ...high, report: undefined, result: { ...result, effort: 'ultra' } })))
      await expect(api.run(run.id)).resolves.toEqual(high)
      await expect(api.run(run.id)).rejects.toMatchObject(invalid)
      await expect(api.runs()).rejects.toMatchObject(invalid)
    })

    it('preserves group labels, the attempt origin and the linked action on a policy', async () => {
      const row: MonitorPolicy = {
        ...policy, group_name: names.group_name, target_group_name: action.target_group_name,
        config: { ...config, failure_action: 'move', target_group_id: 29 },
        targets: [{ ...target(42), action_id: action.id, last_attempt_origin: 'retest' }]
      }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(row))
      await expect(api.policies()).resolves.toEqual(page(row))
      await expect(api.policy(row.id)).resolves.toEqual(row)
    })

    it('checks supplied links on legacy policies without requiring new fields', async () => {
      const legacy = {
        ...policy, config: { ...config, interval_seconds: 0, interval_minutes: 360, account_ids: [42] },
        targets: [target(42)]
      }
      adapter.mockResolvedValueOnce(success(legacy))
        .mockResolvedValueOnce(success({ ...legacy, targets: [{ ...target(42), action_id: '31' }] }))
        .mockResolvedValueOnce(success({ ...legacy, targets: [target(0)] }))
      await expect(api.policy(policy.id)).resolves.toEqual(legacy)
      await expect(api.policy(policy.id)).rejects.toMatchObject(invalid)
      await expect(api.policy(policy.id)).rejects.toMatchObject(invalid)
    })

    it.each([
      { recovery_mode: 'manual', count: 0 }, { recovery_mode: 'next_pass', count: 1 },
      { recovery_mode: 'three_passes', count: 3 }, { recovery_mode: 'after_2_passes', count: 2 },
      { recovery_mode: 'after_4_passes', count: 4 }, { recovery_mode: 'after_100_passes', count: 100 }
    ] as const)('keeps deleted policy history and limits $recovery_mode only on retests', async ({ recovery_mode, count }) => {
      const history = { ...run, policy_deleted: true, recovery_mode, recorded_streak: 100 }
      const retest = { ...history, origin: 'retest', recorded_streak: count }
      const resolved = {
        ...action, policy_deleted: true, recovery_mode, state: count ? 'restored' : 'taken_over',
        recovery_run_ids: Array.from({ length: count }, (_, i) => i + 32)
      }
      adapter.mockResolvedValueOnce(success(page(history))).mockResolvedValueOnce(success(retest))
        .mockResolvedValueOnce(success(page(resolved))).mockResolvedValueOnce(success(resolved))
      await expect(api.runs()).resolves.toEqual(page(history))
      await expect(api.run(run.id)).resolves.toEqual(retest)
      await expect(api.actions()).resolves.toEqual(page(resolved))
      await expect(api.action(action.id)).resolves.toEqual(resolved)
    })

    it.each([
      { recovery_mode: 'manual', count: 1 }, { recovery_mode: 'next_pass', count: 2 },
      { recovery_mode: 'three_passes', count: 4 }, { recovery_mode: undefined, count: 4 },
      { recovery_mode: 'after_2_passes', count: 3 }, { recovery_mode: 'after_4_passes', count: 5 },
      { recovery_mode: 'after_100_passes', count: 101 }
    ])('rejects excessive recovery progress and evidence %o', async ({ recovery_mode, count }) => {
      const recovery_run_ids = Array.from({ length: count }, (_, i) => i + 32)
      adapter.mockResolvedValueOnce(success({ ...run, recovery_mode, origin: 'retest', recorded_streak: count }))
        .mockResolvedValueOnce(success(page({ ...run, recovery_mode, origin: 'retest', streak: count, recorded_streak: 0 })))
        .mockResolvedValueOnce(success(page({ ...action, recovery_mode, streak: count })))
        .mockResolvedValueOnce(success({ ...action, recovery_mode, recovery_run_ids }))
      await expect(api.run(run.id)).rejects.toMatchObject(invalid)
      await expect(api.runs()).rejects.toMatchObject(invalid)
      await expect(api.actions()).rejects.toMatchObject(invalid)
      await expect(api.action(action.id)).rejects.toMatchObject(invalid)
    })

    const progress: MonitorAction = {
      ...action, policy_state: 'enabled', recovery_mode: 'three_passes', streak: 1,
      removed_at: '2024-02-28T10:00:00Z'
    }

    it('distinguishes an unverified revision from an old action and rejects inconsistent progress', async () => {
      const row = { ...action, policy_state: 'enabled', recovery_unverified: true }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(row))
      await expect(api.actions()).resolves.toEqual(page(row))
      await expect(api.action(row.id)).resolves.toEqual(row)
      for (const patch of [{ recovery_unverified: 'false' }, { recovery_mode: 'three_passes' },
        { streak: 1 }, { recovery_run_ids: [32] }, { can_restore: true }, { state: 'restored' }]) {
        adapter.mockResolvedValueOnce(success({ ...row, ...patch }))
        await expect(api.action(row.id)).rejects.toMatchObject(invalid)
      }
    })

    it('accepts elapsed custom progress with a valid deadline and independent trigger evidence', async () => {
      const row = { ...progress, recovery_mode: 'after_100_passes', streak: 99, streak_expires_at: '2024-02-29T12:30:00Z' }
      const detail = { ...row, recovery_run_ids: Array.from({ length: 99 }, (_, i) => 32 + i) }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(detail))
      await expect(api.actions()).resolves.toEqual(page(row))
      await expect(api.action(row.id)).resolves.toEqual(detail)
    })

    it('rejects malformed historical modes even without any recovery evidence', async () => {
      for (const recovery_mode of invalidModes) {
        const event = { ...run, recovery_mode, recorded_streak: 0 }
        const disposition = { ...action, recovery_mode }
        adapter.mockResolvedValueOnce(success(page(event))).mockResolvedValueOnce(success(event))
          .mockResolvedValueOnce(success(page(disposition))).mockResolvedValueOnce(success(disposition))
        await expect(api.runs()).rejects.toMatchObject(invalid)
        await expect(api.run(run.id)).rejects.toMatchObject(invalid)
        await expect(api.actions()).rejects.toMatchObject(invalid)
        await expect(api.action(action.id)).rejects.toMatchObject(invalid)
      }
    })

    it.each([
      '2024-02-29T00:00:00.123456789+08:00', '2024-02-29T23:59:59.1-04:00', '2024-02-29T12:30:00Z'
    ])('preserves a valid recovery expiry even if already elapsed %s', async streak_expires_at => {
      const row = { ...progress, streak_expires_at }
      const detail = { ...row, recovery_run_ids: [35] }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(detail))
      await expect(api.actions()).resolves.toEqual(page(row))
      await expect(api.action(row.id)).resolves.toEqual(detail)
    })

    it('accepts the one-pass deadline and older progress without either optional field', async () => {
      const latest = { ...progress, recovery_mode: 'next_pass', streak_expires_at: now }
      const older = { ...progress, recovery_mode: undefined }
      adapter.mockResolvedValueOnce(success(page(older))).mockResolvedValueOnce(success(latest))
      await expect(api.actions()).resolves.toEqual(page(older))
      await expect(api.action(progress.id)).resolves.toEqual(latest)
    })

    it.each([
      null, 0, '', 'not-a-date', '2026-01-01', '2026-01-01T00:00:00', '2026-02-29T12:00:00Z',
      '2024-04-31T12:00:00+08:00', '2026-01-01T24:00:00Z', '2026-01-01T12:00:00+24:00'
    ])('rejects malformed recovery expiry in list and detail %o', async streak_expires_at => {
      const row = { ...progress, streak_expires_at }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(row))
      await expect(api.actions()).rejects.toMatchObject(invalid)
      await expect(api.action(row.id)).rejects.toMatchObject(invalid)
    })

    it.each([
      { streak: 0 }, { state: 'restored' }, { state: 'conflict' }, { control_kind: undefined },
      { recovery_mode: 'manual', streak: 0 }, { recovery_mode: undefined }, { sync: 'pending' },
      { policy_state: 'paused' }, { policy_deleted: true },
      { recovery_mode: 'after_4_passes', sync: 'pending' }, { recovery_mode: 'after_100_passes', state: 'restored' },
      { recovery_mode: 'after_2_passes', streak: 3 }
    ])('rejects a recovery expiry outside an active automatic retest %o', async change => {
      const row = { ...progress, streak_expires_at: now, ...change }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(row))
      await expect(api.actions()).rejects.toMatchObject(invalid)
      await expect(api.action(row.id)).rejects.toMatchObject(invalid)
    })

    it('keeps trigger and recovery runs distinct and preserves a false target_added flag', async () => {
      const detail = { ...action, recovery_run_ids: [34, 36, 35] }
      adapter.mockResolvedValueOnce(success(page(action))).mockResolvedValueOnce(success(detail))
      await expect(api.actions({ policy_id: policy.id, status: 'sync_pending' })).resolves.toEqual(page(action))
      expect(adapter.mock.calls[0][0].params).toMatchObject({ policy_id: policy.id, status: 'sync_pending' })
      await expect(api.action(action.id)).resolves.toEqual(detail)
    })

    it('preserves an explicit warning on partially available trigger evidence', async () => {
      const partial = { ...action, trigger_evidence_incomplete: true, evidence_run_ids: [21] }
      adapter.mockResolvedValueOnce(success(page(partial))).mockResolvedValueOnce(success(partial))
      await expect(api.actions()).resolves.toEqual(page(partial))
      await expect(api.action(action.id)).resolves.toEqual(partial)
    })

    it('accepts empty labels, direct account runs and redacted conflict rows without optional details', async () => {
      const direct = { ...run, group_id: 0, group_name: '', account_name: '' }
      const conflict = {
        id: 35, policy_id: 0, policy_name: '', account_id: 42, group_id: 0, state: 'conflict', streak: 0, evidence_run_ids: []
      }
      adapter.mockResolvedValueOnce(success(page(direct))).mockResolvedValueOnce(success(conflict))
      await expect(api.runs()).resolves.toEqual(page(direct))
      await expect(api.action(conflict.id)).resolves.toEqual(conflict)
    })

    it.each(['policy', 'run', 'action'] as const)('binds %s detail to the requested positive safe ID', async resource => {
      for (const value of [0, -1, 1.5, 2 ** 53]) await expect(api[resource](value)).rejects.toMatchObject(invalid)
      expect(adapter).not.toHaveBeenCalled()
      const row = { policy, run, action }[resource]
      adapter.mockResolvedValueOnce(success(row))
      await expect(api[resource](row.id + 1)).rejects.toMatchObject(invalid)
      expect(adapter).toHaveBeenCalledOnce()
    })

    it.each([
      { group_name: 15 }, { target_group_name: {} },
      { targets: [{ ...target(42), last_attempt_origin: 'unknown' }] },
      { targets: [{ ...target(42), action_id: 0 }] }, { targets: [{ ...target(42), action_id: 2 ** 53 }] }
    ])('rejects malformed policy links and labels in list and detail %o', async change => {
      const row = { ...policy, ...change }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(row))
      await expect(api.policies()).rejects.toMatchObject(invalid)
      await expect(api.policy(policy.id)).rejects.toMatchObject(invalid)
    })

    it.each([
      { policy_deleted: 'false' }, { policy_deleted: 0 }, { recovery_mode: 'unknown' }, { recovery_mode: null },
      { id: -1 }, { policy_id: 0 }, { account_id: 0 }, { group_id: -1 }, { account_name: null }, { group_name: [] }
    ])('rejects malformed run and action identities in a list %o', async change => {
      adapter.mockResolvedValueOnce(success(page({ ...run, ...change })))
        .mockResolvedValueOnce(success(page({ ...action, ...change })))
      await expect(api.runs()).rejects.toMatchObject(invalid)
      await expect(api.actions()).rejects.toMatchObject(invalid)
    })

    it.each(['pending', 'snapshot', 'timeout', 'synced'])('reads the authoritative linked action with %s sync', async sync => {
      const row = { ...run, action_state: 'restored', action_control_kind: 'move', action_sync: sync }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(row))
      await expect(api.runs()).resolves.toEqual(page(row))
      await expect(api.run(run.id)).resolves.toEqual(row)
    })

    it.each([
      { policy_version: 0 }, { policy_version: '2' }, { action_id: -1 }, { action_id: 2 ** 53 }, { action_id: 1.5 },
      { action_id: undefined, action_state: 'restored', action_sync: 'synced' },
      { action_state: 'completed', action_sync: 'synced' }, { action_state: 'restored' },
      { action_state: 'conflict', action_sync: 'ready' }, { action_sync: 'synced' },
      { action_state: 'removed', action_control_kind: 'enable', action_sync: 'pending' }
    ])('rejects malformed run links in list and detail %o', async change => {
      const row = { ...run, ...change }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(row))
      await expect(api.runs()).rejects.toMatchObject(invalid)
      await expect(api.run(run.id)).rejects.toMatchObject(invalid)
    })

    it.each([
      { policy_state: 'removed' }, { target_group_name: 29 }, { target_added: 'false' }, { target_added: 1 },
      { trigger_evidence_incomplete: 1 }, { trigger_evidence_incomplete: 'false' }, { trigger_evidence_incomplete: null },
      { evidence_run_ids: '21' }, { evidence_run_ids: [14, 14] }, { evidence_run_ids: [0] },
      { recovery_run_ids: {} }, { recovery_run_ids: [35, 35] }, { recovery_run_ids: [2 ** 53] },
      { recovery_run_ids: ['34'] }, { recovery_run_ids: [34, 21] }
    ])('rejects invalid action metadata or ambiguous evidence in list and detail %o', async change => {
      const row = { ...action, ...change }
      adapter.mockResolvedValueOnce(success(page(row))).mockResolvedValueOnce(success(row))
      await expect(api.actions()).rejects.toMatchObject(invalid)
      await expect(api.action(action.id)).rejects.toMatchObject(invalid)
    })
  })

  it('keeps move details and one-off status independent of the scheduled streak', async () => {
    const row = {
      account_id: 42, policy_state: 'paused', control_kind: 'move', target_group_id: 29,
      once_attempt: { status: 'failed', reason: 'timeout' }, streak: 100
    }
    const response = { as_of: now, enabled: true, items: [row] }
    adapter.mockResolvedValueOnce(success(response))
      .mockResolvedValueOnce(success({ ...response, items: [{ ...row, streak: 101 }] }))
      .mockResolvedValueOnce(success({ ...response, items: [row, row] }))
    await expect(api.summaries([42])).resolves.toEqual(response)
    await expect(api.summaries([42])).rejects.toMatchObject(invalid)
    await expect(api.summaries([42])).rejects.toMatchObject(invalid)
  })

  describe('account check column', () => {
    const row = { account_id: 7, recent_rounds: ['correct', 'failed'], manual_busy: false, control_version: '4:0' }
    const result = { as_of: now, enabled: true, items: [row] }

    it('uses a single read, asks for the narrow view and accepts ten actual rounds', async () => {
      const body = { ...result, items: [
        { ...row, recent_rounds: Array(10).fill('correct') },
        { ...row, account_id: 42, manual_busy: true, control_version: '0:1', recent_rounds: [] }
      ] }
      adapter.mockResolvedValueOnce(success(body))
      const { signal } = new AbortController()
      await expect(api.trends([42, 7, 5], signal)).resolves.toEqual(body)
      expect(adapter).toHaveBeenCalledOnce()
      const [read] = adapter.mock.calls[0]
      expect(read).toMatchObject({ method: 'post', url: '/admin/candy-monitor/summaries/query', signal })
      expect(JSON.parse(read.data)).toEqual({ view: 'trend', account_ids: [42, 7, 5] })
    })

    it('rejects invalid batches without sending any request', async () => {
      for (const ids of [[], [1, 1], [0], [1.5], [2 ** 53], Array.from({ length: 101 }, (_, i) => i + 1)]) {
        await expect(api.trends(ids)).rejects.toMatchObject(invalid)
      }
      expect(adapter).not.toHaveBeenCalled()
    })

    it.each([
      { as_of: null }, { as_of: 'yesterday' }, { enabled: 1 }, { items: null },
      { items: [null] }, { items: [row, row] }, { items: [{ ...row, account_id: 8 }] },
      ...[
        { manual_busy: 'yes' }, { manual_busy: undefined }, { control_version: null },
        { control_version: '01:1' }, { control_version: '1:2' }, { control_version: 'bad' }, { control_version: '' },
        { recent_rounds: null }, { recent_rounds: ['completed'] }, { recent_rounds: ['empty'] },
        { recent_rounds: Array(11).fill('correct') }
      ].map(change => ({ items: [{ ...row, ...change }] }))
    ])('rejects conflicting or malformed trend data %#', async change => {
      adapter.mockResolvedValueOnce(success({ ...result, ...change }))
      await expect(api.trends([7, 9])).rejects.toMatchObject(invalid)
    })
  })

  it('drops an aborted read and blocks a queued save across administrator sessions', async () => {
    const controller = new AbortController()
    controller.abort()
    await expect(api.previewContinuous(config, true, controller.signal)).rejects.toMatchObject({ code: 'ERR_CANCELED' })
    const pending = api.saveContinuous(preview, true, undefined, operation)
    localStorage.setItem('auth_user', JSON.stringify({ id: 8 }))
    await expect(pending).rejects.toMatchObject({ code: 'ERR_CANCELED' })
    expect(adapter).not.toHaveBeenCalled()
  })
})
