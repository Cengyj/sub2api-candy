import { beforeEach, describe, expect, it, vi } from 'vitest'
import {
  candyMonitorAPI, monitorOperationID, type MonitorConfig, type MonitorPolicy, type MonitorPreview
} from '@/api/admin/candyMonitor'
import {
  continuousSave, effectiveRecoveryMode, newContinuousConfig, sameContinuousConfig, validContinuousConfig
} from '../continuous'

vi.mock('@/api/admin/candyMonitor', () => ({
  monitorOperationID: vi.fn(() => 'operation'),
  candyMonitorAPI: { previewContinuous: vi.fn(), saveContinuous: vi.fn() }
}))

const api = vi.mocked(candyMonitorAPI)
const pause: MonitorConfig = { ...newContinuousConfig(), group_id: 3, name: '巡检', failure_action: 'pause' }
const active: MonitorConfig = { ...pause, account_type: 'oauth', recovery_mode: 'next_pass' }
const expires = '2099-01-01T00:00:00Z'
function preview(config: MonitorConfig): MonitorPreview {
  return {
    preview_id: 'preview', config, expires_at: expires, site_version: 5, targets: [], eligible: 0, warnings: [],
    planned_24h: 0, available_24h: 0, estimated_7d: 0, removal_block: ''
  }
}

describe('continuous monitor draft', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    api.previewContinuous.mockReset()
    api.saveContinuous.mockReset()
  })

  it('starts without account or recovery restrictions and only applies historical defaults to display', () => {
    const initial = newContinuousConfig()
    expect(initial).toMatchObject({ mode: 'random', rounds: 1, effort: 'medium' })
    expect(initial.failure_action).toBe('none')
    expect(initial.failure_threshold).toBe(1)
    expect(initial).not.toHaveProperty('account_type')
    expect(initial).not.toHaveProperty('recovery_mode')
    expect(effectiveRecoveryMode(initial)).toBeUndefined()
    expect(effectiveRecoveryMode(pause)).toBe('three_passes')
    expect(effectiveRecoveryMode({ ...pause, failure_action: 'move', target_group_id: 4 })).toBe('three_passes')
    expect(pause).not.toHaveProperty('recovery_mode')
  })

  it.each([
    'next_pass', 'three_passes', 'manual', 'after_2_passes', 'after_4_passes', 'after_100_passes'
  ] as const)('supports %s only for automatic controls', recovery_mode => {
    const dynamic = { ...pause, recovery_mode }
    expect(effectiveRecoveryMode(dynamic)).toBe(recovery_mode)
    expect(validContinuousConfig({ ...dynamic, account_type: 'oauth' })).toBe(true)
    expect(validContinuousConfig({ ...dynamic, account_type: 'apikey', failure_action: 'move', target_group_id: 9 })).toBe(true)
    expect(validContinuousConfig({ ...dynamic, group_id: 0, account_ids: [8, 9] })).toBe(true)
    expect(validContinuousConfig({ ...dynamic, failure_action: 'none' })).toBe(false)
  })

  it('only admits single-question fixed or random checks with an exact wire effort', () => {
    const fixed = { ...active, mode: 'fixed' as const }
    expect(validContinuousConfig(fixed)).toBe(true)
    expect(sameContinuousConfig(active, fixed)).toBe(false)
    expect(sameContinuousConfig(fixed, active)).toBe(false)
    for (const effort of ['low', 'medium', 'high', 'xhigh', 'max']) {
      expect(validContinuousConfig({ ...fixed, effort })).toBe(true)
      expect(validContinuousConfig({ ...active, effort })).toBe(true)
      expect(sameContinuousConfig(fixed, { ...fixed, effort })).toBe(effort === 'medium')
    }
    for (const change of [{ mode: 'mixed' }, { mode: '' }, { mode: undefined }, { rounds: 2 },
      { effort: 'ultra' }, { effort: 'HIGH' }, { effort: undefined }, { effort: null }, { effort: 'low ' }]) {
      expect(validContinuousConfig({ ...fixed, ...change } as MonitorConfig)).toBe(false)
    }
  })

  it('does not admit a persisted account type on explicit IDs or unknown option values', () => {
    expect(validContinuousConfig({ ...active, group_id: 0, account_ids: [9] })).toBe(false)
    for (const change of [{ account_type: 'all' }, { account_type: null }, { recovery_mode: '' }, { recovery_mode: 'auto' }]) {
      expect(validContinuousConfig({ ...pause, ...change } as MonitorConfig)).toBe(false)
    }
  })

  it('never treats invalid custom recovery counts as an omitted historical default', async () => {
    for (const recovery_mode of [null, 'after_0_passes', 'after_01_passes', 'after_1_passes', 'after_3_passes',
      'after_04_passes', 'after_4.5_passes', 'after_101_passes']) {
      const draft = { ...pause, recovery_mode } as MonitorConfig
      expect(effectiveRecoveryMode(draft)).toBeUndefined()
      expect(validContinuousConfig(draft)).toBe(false)
      const save = continuousSave(draft, true, undefined, 5, () => true)
      await expect(save(new AbortController().signal)).rejects.toMatchObject({ status: 409 })
    }
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('compares account sets independent of order but preserves exact optional scope in either direction', () => {
    const explicit = { ...pause, group_id: 0, account_ids: [9, 5] }
    expect(sameContinuousConfig(explicit, { ...explicit, account_ids: [5, 9] })).toBe(true)
    expect(sameContinuousConfig({ ...explicit, account_ids: [5, 9, 5] }, explicit)).toBe(false)
    for (const change of [{ account_type: 'oauth' }, { recovery_mode: 'three_passes' }, { recovery_mode: 'after_4_passes' }] as const) {
      const updated = { ...pause, ...change }
      expect(sameContinuousConfig(pause, updated)).toBe(false)
      expect(sameContinuousConfig(updated, pause)).toBe(false)
    }
  })

  it.each([
    { account_type: 'apikey' }, { account_type: undefined }, { recovery_mode: 'manual' }, { recovery_mode: undefined },
    { recovery_mode: 'after_100_passes' }, { effort: 'max' }
  ] as const)('blocks a changed preview before dispatching a write %o', async change => {
    api.previewContinuous.mockResolvedValueOnce(preview({ ...active, ...change }))
    const save = continuousSave(active, true, undefined, 5, () => true)
    await expect(save(new AbortController().signal)).rejects.toMatchObject({ status: 409 })
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('prevents stale or substituted custom recovery approvals from being saved', async () => {
    const draft: MonitorConfig = { ...active, recovery_mode: 'after_4_passes' }
    for (const approval of [
      { ...preview(draft), expires_at: '2000-01-01T00:00:00Z' },
      { ...preview(draft), site_version: 4 },
      preview({ ...draft, recovery_mode: 'after_5_passes' })
    ]) {
      api.previewContinuous.mockResolvedValueOnce(approval)
      const save = continuousSave(draft, true, undefined, 5, () => true)
      await expect(save(new AbortController().signal)).rejects.toMatchObject({ status: 409 })
    }
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it.each([
    'next_pass', 'after_2_passes', 'after_100_passes'
  ] as const)('reuses the approved scope, %s mode and operation through a verification retry', async recovery_mode => {
    const config = { ...active, recovery_mode }
    const draft: MonitorConfig = { ...config }
    const snapshot = preview(config)
    const saved: MonitorPolicy = {
      id: 17, version: 1, state: 'enabled', config, targets: [], created_at: expires, updated_at: expires
    }
    api.previewContinuous.mockResolvedValueOnce(snapshot)
    api.saveContinuous.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' }).mockResolvedValueOnce(saved)
    const save = continuousSave(draft, true, undefined, 5, () => true)
    draft.account_type = 'apikey'
    draft.recovery_mode = 'manual'
    const { signal } = new AbortController()
    await expect(save(signal)).rejects.toMatchObject({ reason: 'STEP_UP_REQUIRED' })
    await expect(save(signal)).resolves.toEqual({ policy: saved, preview: snapshot })
    expect(monitorOperationID).toHaveBeenCalledOnce()
    expect(api.previewContinuous).toHaveBeenCalledOnce()
    expect(api.previewContinuous).toHaveBeenCalledWith(config, true, signal, undefined)
    expect(api.saveContinuous).toHaveBeenCalledTimes(2)
    for (const args of api.saveContinuous.mock.calls) expect(args).toEqual([snapshot, true, undefined, 'operation'])
  })
})
