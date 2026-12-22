import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { fixtureToken } from '@/api/__tests__/candyEvaluationFixtures'
import type { CandyReport } from '@/api/admin/candyEvaluation'
import {
  candyMonitorAPI, monitorOperationID, type MonitorAction, type MonitorPolicy,
  type MonitorResult, type MonitorRun, type MonitorSettings
} from '@/api/admin/candyMonitor'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import ActionDialog from '../ActionDialog.vue'
import ContinuousPolicyRevision from '../ContinuousPolicyRevision.vue'
import MonitorPolicyInfo from '../MonitorPolicyInfo.vue'
import MonitorRecordTable from '../MonitorRecordTable.vue'
import MonitorToggleInfo from '../MonitorToggleInfo.vue'
import PolicyDialog from '../PolicyDialog.vue'
import RunDialog from '../RunDialog.vue'
import { newConfig } from '../policy'

const user = { id: 45, role: 'admin', status: 'active' }
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ user, isAuthenticated: true, isAdmin: true }) }))
vi.mock('@/components/auth/TotpStepUpDialog.vue', () => ({
  default: {
    props: ['controller'],
    template: '<button v-if="controller.visible.value" data-step-up @click="controller.onVerified()" />'
  }
}))
vi.mock('@/api/admin/candyMonitor', () => ({
  monitorOperationID: vi.fn(() => 'detail-operation'),
  candyMonitorAPI: {
    run: vi.fn(), cancel: vi.fn(), action: vi.fn(), previewAction: vi.fn(), actionOp: vi.fn(),
    policy: vi.fn(), policyOp: vi.fn(), preview: vi.fn()
  }
}))
const api = vi.mocked(candyMonitorAPI)
const at = '2026-12-20T07:10:00Z'
const future = '2099-02-04T07:00:00Z'
const result: MonitorResult = {
  at, status: 'completed', reason: '', model: 'gpt-6.1-sol', upstream_model: 'gpt-6.1-sol', effort: 'medium',
  calls: 1, planned: 1, scored: 1, correct: 0, incorrect: 1, cancelled: 0, ungradable: 0, failed: 0,
  dispatch_uncertain: 0, mode: 'random', run_id: 30
}
const record: MonitorRun = {
  id: 30, policy_id: 3, policy_name: 'Demo', policy_version: 4, account_id: 5, account_name: 'North', group_id: 6,
  group_name: 'Source', status: 'completed', reason: 'threshold_met', interval_seconds: 120,
  failure_threshold: 5, origin: 'scheduled', scheduled_for: at, finished_at: at, action_id: 90,
  decision: 'none', streak: 0, recorded_decision: 'suggest_removal', recorded_streak: 5, result
}
const site: MonitorSettings = {
  enabled: true, version: 4, fleet_ready: true, guard_ready: true, guard_reason: '', mode: 'standard',
  allow_removal: true, allow_auto_restore: true, daily_budget: 80, account_budget: 10, used: 2, reserved: 2,
  uncertain: 0, unresolved: 1, concurrency: 2, running: 1, as_of: at
}
const action: MonitorAction = {
  id: 90, policy_id: 3, policy_name: 'Demo', policy_state: 'enabled', version: 3, account_id: 5, account_name: 'North',
  group_id: 6, group_name: 'Source', control_kind: 'move', target_group_id: 8, target_group_name: 'Target',
  target_added: true, original_created_at: at, original_priority: 8, state: 'removed', sync: 'synced', projection: 'pending',
  reason: '', removed_at: at, decision: 'none', streak: 2, can_restore: false, current_group_ids: [8, 11],
  retained_group_ids: [11], evidence_run_ids: [26, 27, 28, 29, 30], recovery_run_ids: [36, 39],
  events: [{ at, kind: 'removed', reason: '' }]
}
const legacy: MonitorPolicy = {
  id: 3, version: 2, state: 'enabled', config: {
    ...newConfig(), name: 'Classic', account_ids: [5], group_id: 6, model: 'gpt-6.1-sol', accept_unknown_cost: true
  },
  group_name: 'Source', created_at: at, updated_at: at, expires_at: future,
  targets: [{
    account_id: 5, name: 'North', upstream_model: result.upstream_model, eligible: true, reason: '', removal_block: '',
    alternatives: 2, remaining_group_ids: [11], decision: 'none', streak: 0, membership: 'bound', sync: 'synced',
    last_attempt: result, last_valid: result
  }]
}

const testID = (name: string) => '[data-testid="monitor-' + name + '"]'
const wrappers: ReturnType<typeof mount>[] = []
const options = (locale = 'zh') => ({
  attachTo: document.body,
  global: {
    stubs: { teleport: true },
    plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })]
  }
})
async function openRun(locale = 'zh') {
  const wrapper = mount(RunDialog, { ...options(locale), props: { id: 30, previousId: 34, nextId: 21 } })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}
async function openAction(row: MonitorAction = action, settings = site, locale = 'zh') {
  api.action.mockResolvedValue(row)
  const wrapper = mount(ActionDialog, { ...options(locale), props: { id: row.id, settings } })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}
async function openPolicy(row: MonitorPolicy = legacy) {
  api.policy.mockResolvedValue(row)
  const wrapper = mount(PolicyDialog, { ...options(), props: { id: row.id, settings: site } })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}

beforeEach(() => {
  localStorage.setItem('auth_user', JSON.stringify(user))
  localStorage.setItem('auth_token', fixtureToken(45))
  api.run.mockResolvedValue(record)
  api.cancel.mockResolvedValue({ ...record, status: 'cancelled' })
  api.previewAction.mockResolvedValue({ preview_id: 'review-90', expires_at: future, action })
  api.actionOp.mockResolvedValue(action)
})
afterEach(() => {
  wrappers.splice(0).forEach(wrapper => wrapper.unmount())
  localStorage.removeItem('auth_token')
  localStorage.removeItem('auth_user')
  vi.useRealTimers()
  vi.restoreAllMocks()
  vi.clearAllMocks()
})

describe('Run drawer', () => {
  it('separates the recorded decision and current streak, with navigation limited to the supplied neighbors', async () => {
    const view = await openRun()
    expect(view.get('.drawer-content').text()).toContain('North')
    expect(view.text()).toContain('Source #6')
    expect(view.text()).toContain('版本 4')
    expect(view.get(testID('run-verdict')).text()).toBe('未通过')
    const decisions = view.get(testID('run-decisions')).text()
    expect(decisions).toContain('关联处置 #90')
    expect(decisions).toContain('已达失败门槛（5/5）')
    expect(decisions).toContain('当前有效计数 · 0')
    expect(view.find('.text-amber-800').exists()).toBe(false)
    await view.get(testID('run-next')).trigger('click')
    await view.get(testID('run-previous')).trigger('click')
    expect(view.emitted('navigate')).toEqual([[21], [34]])
    expect(api.run).toHaveBeenCalledTimes(1)
    await view.setProps({ previousId: 30, nextId: -4 })
    expect(view.get(testID('run-previous')).attributes('disabled')).toBeDefined()
    expect(view.get(testID('run-next')).attributes('disabled')).toBeDefined()
  })

  it('discards a late response while switching records', async () => {
    let resolve!: (data: MonitorRun) => void
    api.run.mockReturnValueOnce(new Promise(done => { resolve = done }))
    const view = await openRun('en')
    const signal = api.run.mock.calls[0][1]
    api.run.mockResolvedValue({ ...record, id: 21, account_name: 'South', reason: '', result: { ...result, run_id: 21, correct: 1, incorrect: 0 } })
    await view.setProps({ id: 21, nextId: undefined })
    expect(signal?.aborted).toBe(true)
    resolve(record)
    await flushPromises()
    expect(view.text()).toContain('South')
    expect(view.text()).not.toContain('North')
    expect(view.get(testID('run-verdict')).text()).toBe('Passed')
    expect(view.text()).not.toContain('admin.')
  })

  it('hides a previously visible report after a denied refresh', async () => {
    const view = await openRun()
    api.run.mockRejectedValueOnce({ status: 403, message: 'private error' })
    await view.get(testID('run-refresh')).trigger('click')
    await flushPromises()
    expect(view.text()).toContain('当前身份无权')
    expect(view.text()).not.toMatch(/North|private error/)
    expect(view.find(testID('run-decisions')).exists()).toBe(false)
  })

  it('keeps technical errors separate from a score and excludes one-off runs from streaks', async () => {
    api.run.mockResolvedValue({ ...record, origin: 'once', reason: 'rate_limited', status: 'failed', result: undefined })
    const view = await openRun()
    expect(view.text()).toContain('请求受到限流')
    expect(view.text()).toContain('不触发自动处理')
    expect(view.text()).toContain('单次观察不计入')
    expect(view.find(testID('run-decisions')).exists()).toBe(false)
  })

  it.each([
    [0, 0, 'account_busy', '未发起'],
    [0, 0, 'failed', '未发起'],
    [1, 0, 'account_busy', '请求失败'],
    [0, 1, 'account_busy', '派发待确认'],
    [0, 0, 'dispatch_uncertain', '派发待确认'],
    [1, 0, 'timeout', '请求失败']
  ] as const)('distinguishes capacity, partial dispatch and technical failures (%i, %i, %s)', async (calls, uncertain, reason, expected) => {
    const failed = {
      ...result, status: 'failed', reason, calls, scored: 0, incorrect: 0, failed: 1, dispatch_uncertain: uncertain
    }
    api.run.mockResolvedValue({
      ...record, reason, status: 'failed', recorded_decision: undefined, recorded_streak: undefined, result: failed
    })
    const view = await openRun()
    expect(view.get(testID('run-verdict')).text()).toBe(expected)
    expect(view.text()).not.toContain('未通过')
    if (reason === 'account_busy') expect(view.text()).toContain('优先保障业务请求')
    if (expected === '未发起') expect(view.text()).not.toContain('请求失败')
  })

  it('运行详情展示 HTTP 200 内嵌错误，单轮报告共用原因和时间，不把过期时间当作重置时间', async () => {
    const reset_at = '2026-12-20T07:11:05Z'
    const retry_at = '2026-12-20T07:10:10Z'
    const rate_limit = { kind: 'usage_organization' as const, source: 'json' as const, reset_at, retry_at }
    const empty = {
      calls: 0, dispatch_uncertain: 0, completed: 0, scored: 0, correct: 0,
      incorrect: 0, ungradable: 0, failed: 0, cancelled: 0, accuracy: null
    }
    const stats = { ...empty, calls: 1, completed: 1, failed: 1 }
    const report: CandyReport = {
      id: '10000000-0000-4000-8000-000000000001', account_id: record.account_id, created_at: at, updated_at: at,
      model: result.model, upstream_model: result.model, effort: 'medium', mode: 'random', planned: 1, status: 'completed',
      stats, fixed: empty, random: stats,
      rounds: [{
        number: 1, kind: 'random', numbers: [3, 4, 5, 6, 7, 8], version: 'fixture', prompt: 'Example question',
        status: 'failed', called: true, dispatch_uncertain: false, expected: 13, circles: 5, stars: 8,
        answer: null, output: '', error_code: 'rate_limited', rate_limit
      }]
    }
    const failure = {
      ...result, status: 'failed', reason: 'rate_limited', failed: 1, scored: 0, incorrect: 0,
      rate_limit, expires_at: future
    }
    api.run.mockResolvedValue({
      ...record, status: 'failed', reason: failure.reason, recorded_decision: undefined, recorded_streak: undefined,
      result: failure, report
    })
    const view = await openRun()
    expect(view.get(testID('run-verdict')).text()).toBe('上游受限')
    expect(view.findAll('[data-testid="candy-limit-details"]')).toHaveLength(1)
    const info = view.get('[data-testid="candy-limit-details"]')
    expect(info.findAll('time').map(node => node.attributes('datetime'))).toEqual([reset_at, retry_at])
    expect(info.text()).toContain('组织用量达上限')
    expect(info.text()).toContain('HTTP 200 · JSON 错误')
    expect(info.text()).toContain('不触发自动处理或恢复')
    expect(view.get('summary').text()).toContain('组织用量达上限')
    expect(view.get(testID('run-decisions')).text()).toContain('#90')
    expect(view.find(testID('run-current')).exists()).toBe(false)
    expect(view.text()).not.toMatch(/HTTP 429|计数证据有效期|巡检等待至|已达失败门槛/)
  })

  it('hides the empty assessment heading for an unscored limit with no associated action', async () => {
    const failed = { ...result, status: 'failed', reason: 'rate_limited', failed: 1, scored: 0, incorrect: 0, expires_at: at }
    api.run.mockResolvedValue({
      ...record, status: 'failed', reason: failed.reason, result: failed, action_id: undefined,
      recorded_decision: undefined, recorded_streak: undefined
    })
    const view = await openRun()
    expect(view.text()).toContain('原因未确认')
    expect(view.find(testID('run-decisions')).exists()).toBe(false)
  })

  it('does not infer an unsent request from a zero-filled summary with no failed rounds', async () => {
    const failure = { ...result, status: 'failed', reason: 'failed', calls: 0, scored: 0, incorrect: 0, failed: 0 }
    api.run.mockResolvedValue({ ...record, status: 'failed', reason: 'failed', result: failure })
    const view = await openRun()
    expect(view.get(testID('run-verdict')).text()).toBe('技术失败')
    expect(view.text()).not.toContain('未发起')
  })

  it('requires confirmation to stop a run, prevents browsing during confirmation and handles double clicks once', async () => {
    const running = { ...record, status: 'running', reason: '', result: undefined, finished_at: undefined }
    api.run.mockResolvedValueOnce(running).mockResolvedValue({ ...running, status: 'cancelled', reason: 'paused' })
    const view = await openRun()
    await view.get(testID('run-cancel')).trigger('click')
    expect(api.cancel).not.toHaveBeenCalled()
    expect(view.find(testID('run-next')).exists()).toBe(false)
    const confirm = view.get(testID('run-cancel'))
    await Promise.all([confirm.trigger('click'), confirm.trigger('click')])
    await flushPromises()
    expect(api.cancel).toHaveBeenCalledTimes(1)
    expect(api.cancel).toHaveBeenCalledWith(30, 'detail-operation')
    expect(view.emitted('changed')).toHaveLength(1)
    expect(view.text()).toContain('此策略已暂停')
    expect(view.find(testID('run-cancel')).exists()).toBe(false)
  })
})

describe('Action drawer', () => {
  it.each([
    { target_added: true, text: '新增了目标组绑定' },
    { target_added: false, text: '账号原本已在目标组' },
    { target_added: undefined, text: '无法核实移组前' }
  ])('explains the prior destination membership when target_added is $target_added', async ({ target_added, text }) => {
    const view = await openAction({ ...action, target_added })
    expect(view.get(testID('move-origin')).text()).toContain(text)
    expect(view.text()).toContain('Source #6')
    expect(view.text()).toContain('Target #8')
    expect(view.text()).toContain('网关保护已生效')
    expect(view.text()).toContain('等待缓存确认')
    expect(view.get(testID('retest-progress')).text()).toContain('复测连续通过 2 / 3 次')
    expect(view.text()).toContain('连续 3 次通过后自动恢复')
    if (target_added === true) expect(view.text()).toContain('自动恢复时只撤销本次新增的绑定')
    if (target_added === false) expect(view.text()).toContain('自动恢复时保留原有目标组绑定')
    expect(view.find(testID('restore')).exists()).toBe(false)
  })

  it('keeps failure and recovery links distinct and the action open while a record is viewed', async () => {
    const view = await openAction(action, site, 'en')
    expect(view.get(testID('triggerEvidence')).findAll('button')).toHaveLength(5)
    expect(view.get(testID('recoveryEvidence')).findAll('button')).toHaveLength(2)
    await view.get(testID('evidence-30')).trigger('click')
    await view.get(testID('evidence-39')).trigger('click')
    expect(view.emitted('run')).toEqual([[30], [39]])
    expect(view.emitted('close')).toBeUndefined()
    expect(view.text()).not.toContain('admin.')
    expect(api.actionOp).not.toHaveBeenCalled()
  })

  it.each([
    { ids: undefined }, { ids: [36] }, { ids: [35, 35] }, { ids: [30, 39] }, { ids: [36, 0] }
  ])('does not reconstruct or display unverifiable recovery evidence ($ids)', async ({ ids }) => {
    const view = await openAction({ ...action, recovery_run_ids: ids })
    expect(view.find(testID('recoveryEvidence')).exists()).toBe(false)
    expect(view.get(testID('triggerEvidence')).findAll('button')).toHaveLength(5)
    expect(view.text()).toContain('暂无可核实的关联记录')
  })

  it('shows all three verified recovery records after restoration without an active retest counter', async () => {
    const view = await openAction({
      ...action, state: 'restored', restored_at: at, recovery_run_ids: [36, 39, 42], streak: 0,
      policy_state: undefined, sync: 'pending'
    })
    await view.setProps({ settings: undefined })
    expect(view.get(testID('action-state')).text()).toContain('已恢复')
    expect(view.get(testID('recoveryEvidence')).findAll('button')).toHaveLength(3)
    expect(view.find(testID('retest-progress')).exists()).toBe(false)
    expect(view.find(testID('take-over')).exists()).toBe(false)
    expect(view.text()).not.toMatch(/复测条件待核对|定时复测|自动恢复时/)
  })

  it('identifies the original site-wide pause after takeover without implying that retests are still running', async () => {
    const view = await openAction({
      ...action, control_kind: 'pause', state: 'taken_over', group_id: 0, group_name: undefined,
      target_group_id: undefined, target_group_name: undefined, target_added: undefined, events: undefined
    })
    expect(view.get(testID('action-state')).text()).toContain('已人工接管')
    expect(view.text()).toContain('全站暂停调度')
    expect(view.text()).not.toMatch(/来源组 #0|复测连续通过|定时复测|Target/)
  })

  it.each(['policy', 'site'])('shows no running recovery when the %s is paused', async scope => {
    const view = await openAction({ ...action, policy_state: scope === 'policy' ? 'paused' : 'enabled' }, { ...site, enabled: scope !== 'site' })
    expect(view.text()).toContain('复测已暂停')
    expect(view.text()).toContain('当前不会自动复测或恢复')
    expect(view.text()).not.toMatch(/定时复测|自动恢复时|复测条件待核对/)
    expect(view.find(testID('retest-progress')).exists()).toBe(false)
    expect(view.find(testID('recoveryEvidence')).exists()).toBe(false)
  })

  it('withdraws live retest progress and recovery guidance when site settings become unavailable', async () => {
    const view = await openAction()
    await view.setProps({ settings: undefined })
    expect(view.text()).toContain('复测条件待核对')
    expect(view.text()).not.toMatch(/复测连续通过|定时复测|自动恢复时|复测已暂停/)
    expect(view.find(testID('retest-progress')).exists()).toBe(false)
    expect(view.find(testID('recoveryEvidence')).exists()).toBe(false)
    expect(view.get(testID('triggerEvidence')).findAll('button')).toHaveLength(5)
    await view.setProps({ settings: site })
    expect(view.get(testID('retest-progress')).text()).toContain('复测连续通过 2 / 3 次')
    expect(view.get(testID('recoveryEvidence')).findAll('button')).toHaveLength(2)
  })

  it.each([
    { change: { policy_state: undefined } }, { change: { sync: 'pending' } }, { change: { sync: 'timeout' } },
    { change: { sync: 'failed' } }, { change: { sync: '' } }, { change: { streak: 4 } }
  ])('requires verified policy, scheduling sync and streak despite a confirmed cache ($change)', async ({ change }) => {
    const view = await openAction({ ...action, ...change, projection: 'confirmed', target_added: false })
    expect(view.text()).toContain('缓存更新已确认')
    expect(view.text()).toContain('账号原本已在目标组')
    expect(view.text()).toContain('复测条件待核对')
    expect(view.text()).not.toMatch(/定时复测|自动恢复时|复测已暂停|复测连续通过/)
    expect(view.find(testID('retest-progress')).exists()).toBe(false)
    expect(view.find(testID('recoveryEvidence')).exists()).toBe(false)
    expect(view.find(testID('take-over')).exists()).toBe(true)
  })

  it('retains legacy synchronization and manual retest rules without a continuous policy state', async () => {
    const view = await openAction({
      ...action, control_kind: undefined, policy_state: undefined, sync: 'pending',
      target_added: undefined, target_group_id: undefined, projection: undefined
    })
    expect(view.text()).toContain('移出后单独授权定向复测')
    expect(view.text()).not.toMatch(/复测条件待核对|复测连续通过|复测已暂停/)
    expect(view.find(testID('retry-sync')).exists()).toBe(true)
  })

  it('keeps owner-only evidence out of the takeover view for a redacted conflict', async () => {
    const view = await openAction({ ...action, state: 'conflict', policy_name: '', reason: 'invalidated' })
    expect(view.text()).not.toMatch(/Demo|触发处置|复测连续通过|操作时间线|新增了目标组绑定/)
    expect(view.find(testID('take-over')).exists()).toBe(true)
    expect(view.find(testID('restore')).exists()).toBe(false)
  })

  it.each([
    { change: { account_id: 6 } }, { change: { target_added: false } },
    { change: { target_added: undefined } }, { change: { target_group_id: 10 } }
  ])('rejects a takeover preview with changed identity or scope ($change)', async ({ change }) => {
    api.previewAction.mockResolvedValueOnce({ preview_id: 'wrong', expires_at: future, action: { ...action, ...change } })
    const view = await openAction()
    await view.get(testID('take-over')).trigger('click')
    await flushPromises()
    expect(view.get(testID('action-confirm')).attributes('disabled')).toBeDefined()
    expect(view.text()).toContain('重新预览')
    expect(api.actionOp).not.toHaveBeenCalled()
  })

  it.each([false, true])('rechecks the reviewed ticket after step-up (expired = %s)', async expired => {
    api.actionOp.mockRejectedValueOnce({ status: 403, reason: 'STEP_UP_REQUIRED' })
    const view = await openAction()
    await view.get(testID('take-over')).trigger('click')
    await flushPromises()
    expect(view.find(testID('evidence-30')).exists()).toBe(false)
    await view.get(testID('action-confirm')).trigger('click')
    await flushPromises()
    expect(api.actionOp).toHaveBeenCalledTimes(1)
    if (expired) vi.spyOn(Date, 'now').mockReturnValue(Date.parse(future) + 1000)
    await view.get('[data-step-up]').trigger('click')
    await flushPromises()
    expect(monitorOperationID).toHaveBeenCalledTimes(1)
    expect(api.actionOp).toHaveBeenCalledTimes(expired ? 1 : 2)
    if (expired) {
      expect(view.text()).toContain('重新预览')
      expect(view.emitted('changed')).toBeUndefined()
    } else {
      expect(api.actionOp.mock.calls[1]).toEqual([action, 'take-over', 'review-90', 'detail-operation'])
      expect(api.actionOp.mock.calls[1]).toEqual(api.actionOp.mock.calls[0])
      expect(view.emitted('changed')).toEqual([['take-over']])
    }
  })

  it('drops previous account details on a denied preview', async () => {
    api.previewAction.mockRejectedValueOnce({ status: 403, message: 'private error' })
    const view = await openAction()
    await view.get(testID('take-over')).trigger('click')
    await flushPromises()
    expect(view.text()).toContain('当前身份无权')
    expect(view.text()).not.toMatch(/North|private error|Demo/)
    expect(view.find(testID('action-confirm')).exists()).toBe(false)
  })
})

describe('Recovery modes and deleted policy history', () => {
  const retest: MonitorRun = {
    ...record, origin: 'retest', recovery_mode: 'next_pass', recorded_decision: 'suggest_restore',
    recorded_streak: 1, result: { ...result, correct: 1, incorrect: 0 }
  }
  const nextPass: MonitorAction = { ...action, recovery_mode: 'next_pass', streak: 1, recovery_run_ids: [36] }
  const manual: MonitorAction = { ...action, recovery_mode: 'manual', streak: 0, recovery_run_ids: [] }
  function policyWithRecovery(mode: MonitorAction['recovery_mode']): MonitorPolicy {
    return {
      ...legacy, state: 'paused',
      config: {
        ...legacy.config, interval_seconds: 120, failure_action: 'move',
        failure_threshold: 5, target_group_id: 8, recovery_mode: mode
      }
    }
  }
  function history(list: 'runs' | 'actions', row: MonitorRun | MonitorAction, policy?: MonitorPolicy) {
    const view = mount(MonitorRecordTable, {
      ...options(),
      props: {
        list, settings: site, policy, expanded: new Set([row.id]),
        runs: 'origin' in row ? [row] : [], actions: 'state' in row ? [row] : []
      }
    })
    wrappers.push(view)
    return view
  }

  it.each([
    { mode: 'next_pass', expected: '首次完整通过后自动恢复' },
    { mode: 'manual', expected: '直到管理员接管' },
    { mode: 'after_2_passes', expected: '连续 2 次通过后自动恢复' },
    { mode: 'after_100_passes', expected: '连续 100 次通过后自动恢复' },
    { mode: 'three_passes', expected: '连续 3 次通过后自动恢复' },
    { mode: undefined, expected: '连续 3 次通过后自动恢复' }
  ] as const)('uses the saved recovery rule in the selected policy details ($mode)', ({ mode, expected }) => {
    const view = mount(MonitorToggleInfo, {
      ...options(), props: { policy: policyWithRecovery(mode), siteOn: true }
    })
    wrappers.push(view)
    expect(view.find('[role="dialog"]').exists()).toBe(false)
    expect(view.find(testID('toggle-confirm')).exists()).toBe(false)
    expect(view.get('#monitor-impact-3').text()).toContain('上游费用')
    expect(view.text()).not.toContain('同时开启站点巡检')
    expect(view.text()).toContain(expected)
    expect(view.text()).toContain('保留其他分组')
    if (mode === 'manual' || mode === 'next_pass') expect(view.text()).not.toContain('连续 3 次')
  })

  it.each([['oauth', 'OAuth'], ['apikey', 'API Key']] as const)('shows the %s group scope and charges for outstanding retests before resuming', (type, title) => {
    const policy = policyWithRecovery('next_pass')
    policy.config = { ...policy.config, account_ids: [], account_type: type }
    policy.targets = [{ ...policy.targets[0], membership: 'removed', control_kind: 'move' }]
    const view = mount(MonitorToggleInfo, {
      ...options(), props: { policy, siteOn: false }
    })
    wrappers.push(view)
    expect(view.text()).toContain('同时开启站点巡检')
    expect(view.text()).toContain('只检测组内的 ' + title + ' 账号')
    expect(view.text()).toContain('1 个账号被暂停或移组')
    expect(view.text()).toContain('已移出来源组的账号也可能产生调用费用')
    expect(view.text()).not.toContain('全部类型')
  })

  it('applies the one-pass threshold to progress, evidence, movement guidance and historical decisions', async () => {
    const view = await openAction(nextPass)
    const progress = view.get(testID('retest-progress'))
    expect(progress.text()).toContain('复测连续通过 1 / 1 次')
    expect(progress.findAll('[aria-hidden="true"] span')).toHaveLength(1)
    expect(view.text()).toContain('首次完整通过后自动恢复')
    expect(view.text()).toContain('自动恢复时只撤销本次新增的绑定')
    expect(view.get(testID('recoveryEvidence')).findAll('button')).toHaveLength(1)
    expect(history('actions', nextPass).text()).toContain('复测连续通过 1 / 1 次')
    api.run.mockResolvedValue(retest)
    const runView = await openRun()
    for (const wrapper of [runView, history('runs', retest)]) {
      expect(wrapper.text()).toContain('已达恢复门槛（1/1）')
      expect(wrapper.text()).toContain('当前有效计数 · 0 / 1')
      expect(wrapper.text()).not.toContain('已达失败门槛')
    }
  })

  it('shows the saved threshold in policy settings and in the conflicting server revision', async () => {
    const policy = policyWithRecovery('after_4_passes')
    const row = mount(MonitorPolicyInfo, {
      ...options(), props: { policy, settings: site }
    })
    const revision = mount(ContinuousPolicyRevision, {
      ...options(), props: { original: policy, latest: { ...policyWithRecovery('after_100_passes'), version: 3 } }
    })
    wrappers.push(row, revision)
    const details = row.get(testID('config-3')).text()
    expect(details).toContain('连续 4 次通过后自动恢复')
    expect(details.match(/连续 4 次通过/g)).toHaveLength(1)
    expect(revision.text()).toContain('连续 100 次通过后恢复')
    expect(revision.text()).not.toContain('连续 4 次通过后恢复')
    await revision.setProps({ latest: policyWithRecovery(undefined) })
    expect(revision.text()).toContain('连续 3 次通过后恢复')
    await revision.setProps({ latest: policyWithRecovery('manual') })
    expect(revision.text()).toContain('人工恢复')
    expect(revision.text()).not.toContain('连续 3 次通过后恢复')
  })

  it('uses two segments and requires two distinct recovery records for a two-pass rule', async () => {
    const current: MonitorAction = { ...action, recovery_mode: 'after_2_passes', streak: 1, recovery_run_ids: [36] }
    const view = await openAction(current)
    const progress = view.get(testID('retest-progress'))
    expect(progress.text()).toContain('复测连续通过 1 / 2 次')
    expect(progress.findAll('[aria-hidden="true"] span')).toHaveLength(2)
    expect(history('actions', current).findAll('.recovery i')).toHaveLength(2)
    const restored: MonitorAction = { ...current, state: 'restored', streak: 0, restored_at: at }
    expect((await openAction(restored)).find(testID('recoveryEvidence')).exists()).toBe(false)
    const complete = await openAction({ ...restored, recovery_run_ids: [36, 39] })
    expect(complete.get(testID('recoveryEvidence')).findAll('button')).toHaveLength(2)
    expect(complete.find(testID('retest-progress')).exists()).toBe(false)
  })

  it.each([
    { mode: 'after_4_passes', count: 4 },
    { mode: 'after_100_passes', count: 100 }
  ] as const)('renders one compact bar and uses the saved denominator in every retest view ($count)', async ({ mode, count }) => {
    const streak = count - 1
    const current: MonitorAction = { ...action, recovery_mode: mode, streak, recovery_run_ids: undefined }
    const policy = policyWithRecovery(mode)
    policy.state = 'enabled'
    policy.targets = [{ ...legacy.targets[0], control_kind: 'move', membership: 'removed', action_id: action.id, streak }]
    const view = await openAction(current, site, 'en')
    const list = history('actions', current, policy)
    expect(view.text()).toContain('After ' + count + ' consecutive passes')
    expect(view.get(testID('retest-progress')).text()).toContain('Retest passes ' + streak + ' / ' + count)
    expect(view.find(testID('recoveryEvidence')).exists()).toBe(false)
    for (const area of [view.get(testID('retest-progress')), list.get('.recovery')]) {
      expect(area.findAll('progress')).toHaveLength(1)
      const bar = area.get<HTMLProgressElement>('progress').element
      expect(bar.max).toBe(count)
      expect(bar.value).toBe(streak)
      expect(area.findAll('[aria-hidden="true"] span, i')).toHaveLength(0)
    }
    for (const section of ['actions-row-90', 'actions-context-90']) {
      expect(list.get(testID(section)).text()).toContain('复测连续通过 ' + streak + ' / ' + count + ' 次')
    }
    const run: MonitorRun = { ...retest, recovery_mode: mode, recorded_streak: count, streak }
    api.run.mockResolvedValue(run)
    for (const wrapper of [await openRun(), history('runs', run)]) {
      expect(wrapper.text()).toContain('已达恢复门槛（' + count + '/' + count + '）')
      expect(wrapper.text()).toContain('当前有效计数 · ' + streak + ' / ' + count)
    }
  })

  it('withdraws an expired custom progress bar without erasing a historical recovery verdict', async () => {
    const expired = new Date(0).toISOString()
    const row: MonitorAction = { ...action, recovery_mode: 'after_4_passes', streak_expires_at: expired }
    for (const wrapper of [await openAction(row), history('actions', row)]) {
      expect(wrapper.text()).toContain('上次计数已过期')
      expect(wrapper.text()).not.toContain('复测连续通过')
      expect(wrapper.find('progress').exists()).toBe(false)
      expect(wrapper.find(testID('recoveryEvidence')).exists()).toBe(false)
    }
    const run: MonitorRun = {
      ...retest, recovery_mode: 'after_4_passes', recorded_streak: 4, streak: 2,
      result: { ...result, correct: 1, incorrect: 0, expires_at: expired }
    }
    api.run.mockResolvedValue(run)
    for (const wrapper of [await openRun(), history('runs', run)]) {
      expect(wrapper.text()).toContain('已达恢复门槛（4/4）')
      expect(wrapper.text()).not.toContain('当前有效计数')
    }
  })

  it('does not infer a legacy three-pass threshold when the revision could not be verified', async () => {
    const unverified = { ...action, recovery_unverified: true, streak: 0, recovery_run_ids: [] }
    for (const wrapper of [await openAction(unverified), history('actions', unverified)]) {
      expect(wrapper.text()).toContain('复测条件待核对')
      expect(wrapper.text()).not.toMatch(/复测连续通过|0\s*\/\s*3/)
      expect(wrapper.find(testID('retest-progress')).exists()).toBe(false)
    }
  })

  it.each(['after_1_passes', 'after_3_passes', 'after_101_passes'] as const)('does not infer recovery from an invalid mode %s', async mode => {
    const invalid: MonitorAction = { ...action, recovery_mode: mode, streak: 0, recovery_run_ids: [] }
    const view = await openAction(invalid)
    expect(view.find(testID('retest-progress')).exists()).toBe(false)
    expect(view.find(testID('recoveryEvidence')).exists()).toBe(false)
    for (const wrapper of [view, history('actions', invalid)]) {
      expect(wrapper.text()).toContain('复测条件待核对')
      expect(wrapper.text()).not.toMatch(/复测连续通过|连续 3 次通过|自动恢复时/)
    }
  })

  it('retires action and expanded account counts at separate deadlines without polling or modifying the decision', async () => {
    vi.useFakeTimers()
    const until = (ms: number) => new Date(Date.now() + ms).toISOString()
    const active = { ...action, recovery_mode: 'three_passes' as const, streak_expires_at: until(2000) }
    const policy = policyWithRecovery('three_passes')
    policy.state = 'enabled'
    policy.targets = [{
      ...legacy.targets[0], control_kind: 'move', action_id: action.id, membership: 'removed', streak: 2,
      last_valid: { ...result, expires_at: until(3000) }
    }]
    const dialog = await openAction(active)
    const list = history('actions', active, policy)
    const runList = history('runs', {
      ...record, streak: 5, decision: 'suggest_removal', result: { ...result, expires_at: until(1000) }
    })
    const summary = list.get(testID('actions-row-90'))
    const account = list.get(testID('actions-context-90'))
    expect(dialog.get(testID('retest-progress')).text()).toContain('2 / 3')
    expect(dialog.get(testID('recoveryEvidence')).findAll('button')).toHaveLength(2)
    expect(summary.text()).toContain('2 / 3')
    expect(account.text()).toContain('2 / 3')
    expect(runList.text()).toContain('当前有效计数')
    await vi.advanceTimersByTimeAsync(1000)
    expect(runList.text()).not.toContain('当前有效计数')
    expect(runList.text()).toContain('已达失败门槛（5/5）')
    expect(runList.text()).toContain('上次计数已过期')
    await vi.advanceTimersByTimeAsync(1000)
    expect(dialog.find(testID('retest-progress')).exists()).toBe(false)
    expect(dialog.text()).toContain('上次计数已过期')
    expect(dialog.find(testID('recoveryEvidence')).exists()).toBe(false)
    expect(dialog.get(testID('triggerEvidence')).findAll('button')).toHaveLength(5)
    expect(summary.text()).toContain('上次计数已过期')
    expect(summary.text()).not.toContain('2 / 3')
    expect(account.text()).toContain('2 / 3')
    await vi.advanceTimersByTimeAsync(1000)
    expect(account.text()).toContain('上次计数已过期')
    expect(account.text()).not.toContain('2 / 3')
    expect(api.action).toHaveBeenCalledTimes(1)
    expect(api.actionOp).not.toHaveBeenCalled()
    expect(api.run).not.toHaveBeenCalled()
  })

  it('never shows automatic progress or a promise to undo a move in manual mode', async () => {
    const view = await openAction(manual)
    expect(view.text()).toContain('仍会定时复测，直到管理员接管')
    expect(view.text()).toContain('不会自动恢复')
    expect(view.find(testID('retest-progress')).exists()).toBe(false)
    expect(view.find(testID('recoveryEvidence')).exists()).toBe(false)
    expect(view.text()).not.toMatch(/自动恢复时|复测连续通过/)
    expect(view.find(testID('take-over')).exists()).toBe(true)
    const policy = policyWithRecovery('manual')
    policy.state = 'enabled'
    policy.targets = [{ ...legacy.targets[0], control_kind: 'move', action_id: action.id, membership: 'removed' }]
    const actionList = history('actions', manual, policy)
    expect(actionList.get(testID('actions-row-90')).text()).toContain('继续定向复测，需人工恢复')
    expect(actionList.get(testID('actions-context-90')).text()).toContain('继续定向复测，需人工恢复')
    expect(actionList.find('.decision-cell i').exists()).toBe(false)
    const checked: MonitorRun = {
      ...retest, recovery_mode: 'manual', reason: '', recorded_decision: 'none', recorded_streak: 0
    }
    api.run.mockResolvedValue(checked)
    const runView = await openRun()
    expect(runView.get(testID('run-verdict')).text()).toBe('通过')
    for (const wrapper of [runView, history('runs', checked)]) {
      expect(wrapper.text()).toContain('本次复测不触发自动恢复')
      expect(wrapper.text()).not.toMatch(/已达恢复门槛|当前有效计数|连续计数/)
    }
  })

  it('keeps historical links and verdicts while removing links to a deleted policy', async () => {
    const ended: MonitorAction = {
      ...nextPass, policy_deleted: true, policy_state: undefined, state: 'restored', streak: 0, restored_at: at
    }
    const deleted = { ...retest, policy_deleted: true }
    const actionView = await openAction(ended)
    expect(actionView.text()).toContain('策略已删除')
    expect(actionView.find(testID('retest-progress')).exists()).toBe(false)
    await actionView.get(testID('evidence-36')).trigger('click')
    expect(actionView.emitted('run')).toEqual([[36]])
    api.run.mockResolvedValue(deleted)
    const runView = await openRun()
    expect(runView.text()).toContain('策略已删除')
    expect(runView.text()).toContain('已达恢复门槛（1/1）')
    expect(runView.find(testID('run-current')).exists()).toBe(false)
    const runs = history('runs', deleted, legacy)
    const actions = history('actions', ended, legacy)
    for (const table of [runs, actions]) {
      expect(table.text()).toContain('策略已删除')
      expect(table.text()).toContain('Demo #3')
      expect(table.find('.policy-link').exists()).toBe(false)
      expect(table.text()).not.toContain('当前有效计数')
    }
    await runs.get(testID('linked-action-30')).trigger('click')
    await actions.get(testID('action-90')).trigger('click')
    await runs.get(testID('run-30')).trigger('click')
    expect(runs.emitted('action')).toEqual([[90]])
    expect(actions.emitted('action')).toEqual([[90]])
    expect(runs.emitted('run')).toEqual([[30]])
  })

  it('does not infer a historical recovery threshold when evidence is unavailable', async () => {
    const view = await openAction({
      ...action, state: 'restored', streak: 0, recovery_run_ids: undefined, restored_at: at
    })
    expect(view.text()).toContain('暂无可核实')
    expect(view.text()).not.toMatch(/复测连续通过|连续 3 次|首次完整通过/)
    expect(view.find(testID('recoveryEvidence')).exists()).toBe(false)
  })
})

describe('Live drawer snapshots', () => {
  const current: MonitorRun = { ...record, decision: 'suggest_removal', streak: 5 }
  const restored: MonitorAction = {
    ...action, version: 4, state: 'restored', restored_at: at, streak: 0,
    projection: 'confirmed', recovery_run_ids: [36, 39, 42]
  }
  beforeEach(() => { vi.useFakeTimers() })

  it('updates the effective decision, preserves the expanded report and stops once the count is reset', async () => {
    const empty = {
      calls: 0, dispatch_uncertain: 0, completed: 0, scored: 0, correct: 0,
      incorrect: 0, ungradable: 0, failed: 0, cancelled: 0, accuracy: null
    }
    const stats = { ...empty, calls: 1, completed: 1, scored: 1, incorrect: 1, accuracy: 0 }
    const report: CandyReport = {
      id: '10000000-0000-4000-8000-000000000001', account_id: record.account_id, created_at: at, updated_at: at,
      model: result.model, upstream_model: result.model, effort: 'medium', mode: 'random', planned: 1, status: 'completed',
      stats, fixed: empty, random: stats,
      rounds: [{
        number: 1, kind: 'random', numbers: [1, 2, 3, 4, 5, 6], version: 'fixture', prompt: 'Example question',
        status: 'incorrect', called: true, dispatch_uncertain: false, expected: 13, circles: 5, stars: 8,
        answer: '12', output: 'Example response'
      }]
    }
    const expiring = {
      ...current,
      result: { ...current.result!, expires_at: new Date(Date.now() + 20000).toISOString() },
      report
    }
    api.run.mockResolvedValue(expiring)
    const view = await openRun()
    const details = view.get<HTMLDetailsElement>('details').element
    const output = view.get<HTMLElement>('pre').element
    const body = view.get('.modal-body').element
    details.open = true
    output.focus()
    body.scrollTop = 222
    await vi.advanceTimersByTimeAsync(14999)
    expect(api.run).toHaveBeenCalledTimes(1)
    expect(view.get(testID('run-current')).text()).toContain('当前有效计数 · 5')
    await vi.advanceTimersByTimeAsync(1)
    expect(api.run).toHaveBeenCalledTimes(2)
    expect(view.get(testID('run-current')).text()).toContain('当前有效计数 · 5')
    await vi.advanceTimersByTimeAsync(4999)
    expect(view.emitted('expired')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(1)
    expect(view.emitted('expired')).toEqual([[expect.objectContaining({ id: 30 })]])
    expect(view.find(testID('run-current')).exists()).toBe(false)
    expect(view.text()).toContain('计数证据已过期，仅保留历史判定')
    expect(view.text()).toContain('已达失败门槛（5/5）')
    expect(view.get('details').element).toBe(details)
    expect(details.open).toBe(true)
    expect(document.activeElement).toBe(output)
    expect(body.scrollTop).toBe(222)
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.run).toHaveBeenCalledTimes(2)
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it('retires a current count at evidence expiry even before the next poll', async () => {
    api.run.mockResolvedValue({ ...current, result: { ...result, expires_at: new Date(Date.now() + 2000).toISOString() } })
    const view = await openRun()
    expect(view.find(testID('run-current')).exists()).toBe(true)
    await vi.advanceTimersByTimeAsync(2000)
    expect(view.find(testID('run-current')).exists()).toBe(false)
    expect(view.text()).toContain('证据已过期')
    expect(view.text()).toContain('计数证据已过期，仅保留历史判定')
    expect(view.text()).toContain('已达失败门槛（5/5）')
    await vi.advanceTimersByTimeAsync(15000)
    expect(api.run).toHaveBeenCalledTimes(1)
  })

  it('suspends five-second run polling during confirmation and never dispatches a cancellation by timer', async () => {
    api.run.mockResolvedValue({ ...record, status: 'running', finished_at: undefined, result: undefined })
    const view = await openRun()
    await vi.advanceTimersByTimeAsync(5000)
    expect(api.run).toHaveBeenCalledTimes(2)
    await view.get(testID('run-cancel')).trigger('click')
    await vi.advanceTimersByTimeAsync(35000)
    expect(api.run).toHaveBeenCalledTimes(2)
    expect(view.get(testID('run-cancel')).text()).toContain('确认停止本次')
    expect(view.get(testID('run-cancel')).attributes('disabled')).toBeDefined()
    expect(view.text()).toContain('保留上次读取的数据')
    expect(view.text()).not.toContain('关闭详情后后台任务继续执行')
    expect(view.get(testID('run-verdict')).text()).not.toContain('运行中')
    await view.get(testID('run-cancel')).trigger('click')
    expect(api.cancel).not.toHaveBeenCalled()
    api.run.mockResolvedValueOnce(record)
    await view.get(testID('run-back')).trigger('click')
    await flushPromises()
    expect(api.run).toHaveBeenCalledTimes(3)
    expect(view.find(testID('run-cancel')).exists()).toBe(false)
    expect(view.text()).not.toContain('保留上次读取的数据')
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it('requires an up-to-date review of a legacy sync retry with no preview token', async () => {
    const view = await openAction({
      ...action, control_kind: undefined, policy_state: undefined, sync: 'pending',
      target_added: undefined, target_group_id: undefined, projection: undefined
    })
    await view.get(testID('retry-sync')).trigger('click')
    expect(view.get(testID('action-confirm')).attributes('disabled')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(31000)
    expect(view.get(testID('action-confirm')).attributes('disabled')).toBeDefined()
    expect(view.text()).toContain('返回并刷新')
    await view.get(testID('action-confirm')).trigger('click')
    expect(api.actionOp).not.toHaveBeenCalled()
    expect(api.action).toHaveBeenCalledTimes(1)
  })

  it('hides a live count after a failed poll until a successful manual refresh', async () => {
    api.run.mockResolvedValueOnce(current).mockRejectedValueOnce({ status: 503, message: 'private error' })
    const view = await openRun()
    await vi.advanceTimersByTimeAsync(45000)
    expect(api.run).toHaveBeenCalledTimes(2)
    expect(view.text()).toContain('已达失败门槛（5/5）')
    expect(view.text()).not.toMatch(/当前有效计数|private error/)
    await view.get(testID('run-refresh')).trigger('click')
    await flushPromises()
    expect(view.get(testID('run-current')).text()).toContain('当前有效计数 · 0')
  })

  it('pauses when the page is hidden and rechecks on visibility instead of waiting another cycle', async () => {
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
    api.run.mockResolvedValueOnce(current)
    const view = await openRun()
    visibility.mockReturnValue('hidden')
    document.dispatchEvent(new Event('visibilitychange'))
    await vi.advanceTimersByTimeAsync(45000)
    expect(api.run).toHaveBeenCalledTimes(1)
    visibility.mockReturnValue('visible')
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(api.run).toHaveBeenCalledTimes(2)
    expect(view.get(testID('run-current')).text()).toContain('当前有效计数 · 0')
  })

  it('checks open actions and outstanding cache sync, then stops after confirmation', async () => {
    const view = await openAction()
    api.action.mockResolvedValueOnce({ ...restored, projection: 'pending' }).mockResolvedValue(restored)
    await vi.advanceTimersByTimeAsync(15000)
    expect(view.get(testID('action-state')).text()).toContain('已恢复')
    expect(view.text()).toContain('等待缓存确认')
    expect(view.find(testID('retest-progress')).exists()).toBe(false)
    expect(view.get(testID('recoveryEvidence')).findAll('button')).toHaveLength(3)
    await vi.advanceTimersByTimeAsync(45000)
    expect(view.text()).toContain('缓存更新已确认')
    expect(api.action).toHaveBeenCalledTimes(3)
    expect(view.emitted('refresh-site')).toHaveLength(2)
    expect(api.actionOp).not.toHaveBeenCalled()
  })

  it.each(['restored', 'taken_over'] as const)('revalidates %s membership on return without restarting polling', async state => {
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
    const view = await openAction({ ...restored, state })
    const stamp = view.get(testID('action-read')).attributes('datetime')
    expect(view.get(testID('action-read')).text()).toContain('读取于')
    expect(view.text()).toContain('#8, #11')
    visibility.mockReturnValue('hidden')
    document.dispatchEvent(new Event('visibilitychange'))
    api.action.mockResolvedValue({ ...restored, state, current_group_ids: [15, 19] })
    await vi.advanceTimersByTimeAsync(60000)
    expect(api.action).toHaveBeenCalledTimes(1)
    visibility.mockReturnValue('visible')
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(view.get(testID('action-read')).attributes('datetime')).not.toBe(stamp)
    expect(view.text()).toContain('#15, #19')
    expect(view.text()).not.toContain('#8, #11')
    await vi.advanceTimersByTimeAsync(60000)
    expect(api.action).toHaveBeenCalledTimes(2)
    expect(api.actionOp).not.toHaveBeenCalled()
  })

  it('aborts the pending refresh while the evidence drawer is open and ignores a late response', async () => {
    const view = await openAction()
    let finish!: (value: MonitorAction) => void
    api.action.mockReturnValueOnce(new Promise(resolve => { finish = resolve })).mockResolvedValue(restored)
    const link = view.get<HTMLButtonElement>(testID('evidence-39'))
    link.element.focus()
    await vi.advanceTimersByTimeAsync(15000)
    expect(document.activeElement).toBe(link.element)
    expect(view.get(testID('evidence-39')).element).toBe(link.element)
    await link.trigger('click')
    await view.setProps({ covered: true })
    expect(api.action.mock.calls[1][1]?.aborted).toBe(true)
    await vi.advanceTimersByTimeAsync(60000)
    expect(api.action).toHaveBeenCalledTimes(2)
    await view.setProps({ covered: false })
    await flushPromises()
    finish(action)
    await flushPromises()
    expect(api.action).toHaveBeenCalledTimes(3)
    expect(view.get(testID('action-state')).text()).toContain('已恢复')
  })

  it('does not allow a slow poll to overwrite a takeover preview or interrupt step-up', async () => {
    const view = await openAction()
    let finish!: (value: MonitorAction) => void
    api.action.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await vi.advanceTimersByTimeAsync(15000)
    await view.get(testID('take-over')).trigger('click')
    await flushPromises()
    expect(api.action.mock.calls[1][1]?.aborted).toBe(true)
    finish(restored)
    await vi.advanceTimersByTimeAsync(15000)
    expect(view.get(testID('action-confirm')).attributes('disabled')).toBeUndefined()
    api.actionOp.mockRejectedValueOnce({ status: 403, reason: 'STEP_UP_REQUIRED' })
    await view.get(testID('action-confirm')).trigger('click')
    await vi.advanceTimersByTimeAsync(30000)
    expect(view.find('[data-step-up]').exists()).toBe(true)
    expect(api.action).toHaveBeenCalledTimes(2)
    expect(api.actionOp).toHaveBeenCalledTimes(1)
  })

  it('keeps historical links on a failed read, suppresses stale progress and clears private data on denial', async () => {
    const view = await openAction()
    api.action.mockRejectedValueOnce({ status: 503 }).mockRejectedValueOnce({ status: 403 })
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.action).toHaveBeenCalledTimes(2)
    expect(view.find(testID('retest-progress')).exists()).toBe(false)
    expect(view.find(testID('take-over')).exists()).toBe(false)
    expect(view.find(testID('evidence-30')).exists()).toBe(true)
    expect(view.text()).toContain('复测条件待核对')
    await view.get(testID('action-refresh')).trigger('click')
    await flushPromises()
    expect(view.text()).toContain('当前身份无权')
    expect(view.text()).not.toMatch(/North|Demo|Source|Target/)
    expect(view.find(testID('evidence-30')).exists()).toBe(false)
  })

  it('marks a partial trigger chain without hiding the remaining links or warning about recovery records', async () => {
    const view = await openAction({ ...action, evidence_run_ids: [30], trigger_evidence_incomplete: true })
    expect(view.get(testID('incomplete-evidence')).text()).toContain('部分触发记录')
    expect(view.findAll(testID('incomplete-evidence'))).toHaveLength(1)
    expect(view.get(testID('triggerEvidence')).findAll('button')).toHaveLength(1)
    api.action.mockResolvedValue({ ...action, evidence_run_ids: [], trigger_evidence_incomplete: true })
    await vi.advanceTimersByTimeAsync(15000)
    expect(view.find(testID('incomplete-evidence')).exists()).toBe(false)
    expect(view.text()).toContain('暂无可核实')
  })
})

describe('Legacy policy drawer', () => {
  it('preserves the old editor, authorization and observation controls for existing policies', async () => {
    const view = await openPolicy({ ...legacy, removal_until: '2000-02-04T07:00:00Z' })
    expect(view.get('.drawer-content').text()).toContain('旧版策略')
    expect(view.text()).toContain('Source #6')
    expect(view.get(testID('policy-grant')).text()).toContain('已过期')
    expect(view.find(testID('arm')).exists()).toBe(true)
    await view.get(testID('policy-edit')).trigger('click')
    expect(view.emitted('edit')).toHaveLength(1)
    await view.get(testID('once')).trigger('click')
    expect(view.text()).toContain('试跑不会累积移出证据')
    expect(api.policyOp).not.toHaveBeenCalled()
    await view.get(testID('policy-confirm')).trigger('click')
    await flushPromises()
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expect(api.policyOp.mock.calls[0].slice(1)).toEqual(['observe-once', undefined, 'detail-operation'])
  })

  it('rejects a continuous policy from the legacy drawer', async () => {
    const view = await openPolicy({ ...legacy, config: { ...legacy.config, interval_seconds: 120 } })
    expect(view.text()).toContain('重新预览')
    expect(view.find(testID('policy-edit')).exists()).toBe(false)
    expect(view.find(testID('arm')).exists()).toBe(false)
  })

  it('clears member details after a missing policy response', async () => {
    api.preview.mockRejectedValueOnce({ status: 404, message: 'private error' })
    const view = await openPolicy()
    await view.get(testID('arm')).trigger('click')
    await flushPromises()
    expect(view.text()).toContain('记录已失效')
    expect(view.text()).not.toMatch(/Classic|North|private error|Source/)
    expect(view.find(testID('policy-confirm')).exists()).toBe(false)
  })
})
