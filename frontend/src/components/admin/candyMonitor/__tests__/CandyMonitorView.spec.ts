import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { reactive } from 'vue'
import { fixtureToken } from '@/api/__tests__/candyEvaluationFixtures'
import { candyMonitorAPI, monitorOperationID, type MonitorAction, type MonitorConfig, type MonitorPolicy, type MonitorRun, type MonitorSettings } from '@/api/admin/candyMonitor'
import { candyEvaluationAPI } from '@/api/admin/candyEvaluation'
import { list as listAccounts } from '@/api/admin/accounts'
import { list as listGroups } from '@/api/admin/groups'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import { formatDateTime } from '@/utils/format'
import CandyMonitorView from '@/views/admin/CandyMonitorView.vue'
import CandyMonitorSettings from '../CandyMonitorSettings.vue'
import { newConfig, removalSpec, validConfig, verifyPreview } from '../policy'
import { selectedIDs } from '../useMonitor'
import { newContinuousConfig, validContinuousConfig } from '../continuous'

const admin = { id: 45, role: 'admin', status: 'active', deleted_at: null as string | null }
const auth = reactive({ isAuthenticated: true, isAdmin: true, user: { ...admin } })
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))

const route = reactive({ path: '/admin/candy-monitor', hash: '', query: {} as Record<string, string> })
const router = {
  replace: vi.fn(async ({ query }: { path: string, query: Record<string, string> }) => { route.query = query })
}
vi.mock('vue-router', () => ({ useRoute: () => route, useRouter: () => router }))
vi.mock('@/components/layout/AppLayout.vue', () => ({ default: { template: '<main><slot /></main>' } }))
vi.mock('@/components/auth/TotpStepUpDialog.vue', () => ({
  default: {
    props: ['controller'],
    template: '<div v-if="controller.visible.value"><button data-step="yes" @click="controller.onVerified()" /><button data-step="no" @click="controller.onCancel()" /></div>'
  }
}))
vi.mock('@/api/admin/groups', () => ({ list: vi.fn(async () => ({ items: [{ id: 3, name: 'Group A' }, { id: 8, name: 'Group B' }] })) }))
vi.mock('@/api/admin/accounts', () => ({ list: vi.fn(async () => ({ items: [
  { id: 7, name: 'Account 7', platform: 'openai', type: 'oauth' },
  { id: 8, name: 'Child', platform: 'openai', type: 'apikey', parent_account_id: 7 },
  { id: 9, name: 'Unsupported', platform: 'openai', type: 'upstream' }
] })) }))
vi.mock('@/api/admin/candyEvaluation', () => ({ candyEvaluationAPI: { options: vi.fn(), create: vi.fn(), runRound: vi.fn() } }))
vi.mock('@/api/admin/candyMonitor', () => ({
  monitorOperationID: vi.fn(() => 'fixture-operation'),
  candyMonitorAPI: {
    settings: vi.fn(), updateSettings: vi.fn(), stop: vi.fn(), policies: vi.fn(), policy: vi.fn(), preview: vi.fn(),
    policyOp: vi.fn(), deletePolicy: vi.fn(), save: vi.fn(), previewContinuous: vi.fn(), saveContinuous: vi.fn(), effortOptions: vi.fn(),
    run: vi.fn(), runs: vi.fn(), cancel: vi.fn(), action: vi.fn(),
    actions: vi.fn(), previewAction: vi.fn(), actionOp: vi.fn()
  }
}))

const api = vi.mocked(candyMonitorAPI)
const at = '2026-12-20T11:32:00Z'
const far = '2099-01-01T00:00:00Z'
const config: MonitorConfig = { ...newConfig(), name: 'Demo', account_ids: [7], group_id: 3, model: 'gpt-5.4', accept_unknown_cost: true }
const target = {
  account_id: 7, name: 'Account 7', upstream_model: 'gpt-5.4', eligible: true, reason: '', removal_block: '',
  remaining_group_ids: [4], alternatives: 2, decision: 'none' as const, streak: 0, membership: 'bound', sync: 'synced'
}
const snapshot = (input: MonitorConfig) => ({
  config: input, preview_id: 'preview', expires_at: far, targets: [target], eligible: 1, planned_24h: 8,
  ...(input.interval_seconds ? { site_version: site.version } : {}),
  available_24h: 8, estimated_7d: 56, warnings: [], removal_block: '',
  earliest_decision: new Date(Date.now() + 12 * 3600000).toISOString()
})
const site: MonitorSettings = {
  version: 8, enabled: true, allow_removal: true, allow_auto_restore: false, daily_budget: 80, account_budget: 8, concurrency: 2,
  used: 2, reserved: 3, uncertain: 1, running: 0, unresolved: 0, mode: 'standard', fleet_ready: true, guard_ready: true, guard_reason: '', as_of: at
}
const policy: MonitorPolicy = { id: 10, version: 2, state: 'enabled', config, targets: [target], expires_at: far, created_at: at, updated_at: at }
const continuous: MonitorPolicy = {
  ...policy, id: 20, config: { ...newContinuousConfig(), name: 'Live', group_id: 3 }, expires_at: undefined
}
const run: MonitorRun = {
  id: 21, policy_id: 10, policy_name: 'Demo', account_id: 7, group_id: 3, origin: 'scheduled',
  scheduled_for: at, status: 'running', reason: '', decision: 'none', streak: 0
}
const action: MonitorAction = {
  id: 32, policy_id: 10, policy_name: 'Demo', account_id: 7, group_id: 3, version: 4, state: 'removed', sync: 'synced',
  reason: '', original_priority: 12, original_created_at: at, removed_at: at, decision: 'suggest_restore', streak: 3,
  evidence_run_ids: [21], retained_group_ids: [4], current_group_ids: [4], can_restore: true
}
const page = <T>(items: T[]) => ({ items, total: items.length, page: 1, page_size: 10 })
const wrappers: ReturnType<typeof mount>[] = []

async function open(query: Record<string, string> = {}, locale = 'zh') {
  route.query = query
  const wrapper = mount(CandyMonitorView, {
    attachTo: document.body,
    global: {
      stubs: { teleport: true, RouterLink: true },
      plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })]
    }
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}
async function closeTop(wrapper: Awaited<ReturnType<typeof open>>) {
  await wrapper.findAll('[role="dialog"]').at(-1)!.get('button[aria-label="关闭"]').trigger('click')
  await flushPromises()
}

async function openGatewaySettings() {
  const wrapper = mount(CandyMonitorSettings, {
    attachTo: document.body,
    global: {
      stubs: { teleport: true, RouterLink: true },
      plugins: [createI18n({ legacy: false, locale: 'zh', messages: { en, zh } })]
    }
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}
const testID = (name: string) => '[data-testid="monitor-' + name + '"]'
const failureRadio = (value: string) => 'input[type="radio"][name="failure_action"][value="' + value + '"]'
const toggleError = '.panel-message[role="alert"]'

function expectNoToggleDialog(wrapper: Awaited<ReturnType<typeof open>>) {
  expect(wrapper.find(testID('toggle-confirm')).exists()).toBe(false)
  expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
}

function previewWithSkippedAccount() {
  api.previewContinuous.mockImplementationOnce(async input => ({
    ...snapshot(input), eligible: 0, targets: [{ ...target, eligible: false, reason: 'unsupported_model' }]
  }))
}

async function chooseAction(wrapper: Awaited<ReturnType<typeof open>>, value: 'pause' | 'move') {
  const dialog = wrapper.get('[role="dialog"]')
  const radio = dialog.get<HTMLInputElement>(failureRadio(value))
  expect(radio.element.disabled).toBe(false)
  await radio.setValue(true)
  expect(radio.element.checked).toBe(true)
  expect(dialog.get<HTMLInputElement>(failureRadio('none')).element.checked).toBe(false)
}

async function expectMoveDisabled(wrapper: Awaited<ReturnType<typeof open>>) {
  const dialog = wrapper.get('[role="dialog"]')
  const move = dialog.get<HTMLInputElement>(failureRadio('move'))
  expect(move.isVisible()).toBe(true)
  expect(move.element.disabled).toBe(true)
  move.element.click()
  await flushPromises()
  expect(move.element.checked).toBe(false)
  expect(dialog.get<HTMLInputElement>(failureRadio('none')).element.checked).toBe(true)
  expect(dialog.find('[name="target_group_id"]').exists()).toBe(false)
}

function showDraftAfterSave() {
  api.saveContinuous.mockImplementationOnce(async ({ config }) => {
    const draft: MonitorPolicy = { ...continuous, state: 'draft', config }
    api.policy.mockResolvedValue(draft)
    api.policies.mockResolvedValue(page([draft]))
    return draft
  })
}

beforeEach(() => {
  vi.clearAllMocks()
  Object.assign(auth, { isAuthenticated: true, isAdmin: true, user: { ...admin } })
  localStorage.setItem('auth_user', JSON.stringify(admin))
  localStorage.setItem('auth_token', fixtureToken(45))
  api.settings.mockResolvedValue(site)
  api.policies.mockResolvedValue(page([policy]))
  api.policy.mockResolvedValue(policy)
  api.policyOp.mockResolvedValue(policy)
  api.preview.mockImplementation(async input => snapshot(input))
  api.previewContinuous.mockImplementation(async input => snapshot(input))
  api.effortOptions.mockImplementation(async ({ model }) => ({ model, members: 0, sampled: 0, available: 0, efforts: {} }))
  api.saveContinuous.mockImplementation(async (preview, enabled) => ({
    ...continuous, version: 3, config: preview.config, state: enabled ? 'enabled' : 'paused'
  }))
  api.save.mockResolvedValue({ ...policy, state: 'draft' })
  api.runs.mockResolvedValue(page([run]))
  api.run.mockResolvedValue(run)
  api.cancel.mockResolvedValue({ ...run, status: 'cancelled' })
  api.actions.mockResolvedValue(page([action]))
  api.action.mockResolvedValue(action)
  api.previewAction.mockResolvedValue({ preview_id: 'action-preview', expires_at: far, action })
  api.actionOp.mockResolvedValue(action)
})

afterEach(() => {
  wrappers.splice(0).forEach(wrapper => wrapper.unmount())
  localStorage.removeItem('auth_user')
  localStorage.removeItem('auth_token')
  vi.useRealTimers()
  vi.restoreAllMocks()
})

describe('Candy monitor scope and configuration', () => {
  it('rejects unsafe, partial and oversized selections instead of widening the scope', () => {
    expect(selectedIDs('7, 9 7，11')).toEqual([7,9,11])
    for (const value of ['', '0', '-1', '12e2', '7,foo', '7,,8', '1.2', '9007199254740992', ['1','2'], Array(101).fill(1).join(',')]) {
      expect(selectedIDs(value)).toBeNull()
    }
    expect(validConfig({ ...config, group_id: 0, account_ids: [] })).toBe(false)
    expect(validConfig({ ...config, start_hour: 23, end_hour: 4 })).toBe(true)
    expect(validConfig({ ...config, start_hour: 6, end_hour: 6 })).toBe(false)
    expect(validConfig({ ...config, timezone: 'Bad/Zone' })).toBe(false)
    expect(removalSpec({ ...config, mode: 'mixed' })).toBe(false)
    expect(removalSpec({ ...config, rounds: 1 })).toBe(false)
    expect(removalSpec(config)).toBe(true)
  })

  it('a selected subset and all settings must match the preview', () => {
    expect(verifyPreview({ ...config, account_ids: [] }, snapshot(config)).config.account_ids).toEqual([7])
    expect(() => verifyPreview(config, snapshot({ ...config, account_ids: [7,8] }))).toThrow()
    expect(() => verifyPreview(config, snapshot({ ...config, accept_unknown_cost: false }))).toThrow()
    expect(() => verifyPreview(config, { ...snapshot(config), targets: [target, target] })).toThrow()
  })
})

describe('Continuous monitoring', () => {
  it('uses the administrator totals and site activity, independently of page size and quota telemetry', async () => {
    api.settings.mockResolvedValue({
      ...site, visible_policies: 45, enabled_policies: 18, running: 2, unresolved: 23,
      continuous_used: 666, continuous_reserved: 73, continuous_uncertain: 5
    })
    api.policies.mockResolvedValue(page([continuous]))
    const wrapper = await open()
    expect(wrapper.get(testID('policy-count')).text()).toContain('45')
    expect(wrapper.get(testID('enabled-count')).text()).toContain('18')
    expect(wrapper.get(testID('running-count')).text()).toContain('2')
    expect(wrapper.get(testID('unresolved')).text()).toContain('23')
    expect(wrapper.get(testID('overview')).text()).not.toMatch(/并发上限|定时巡检 · 24|用量|预留|预算|666|73/)
    expect(wrapper.get(testID('overview')).text()).not.toContain('2 / 2')
    expect(wrapper.find(testID('settings-edit')).exists()).toBe(false)
    await wrapper.get(testID('state-policies')).setValue('paused')
    await flushPromises()
    expect(wrapper.get(testID('policy-count')).text()).toContain('45')
    expect(wrapper.get(testID('enabled-count')).text()).toContain('18')
  })

  it.each([['zh', '已暂停'], ['en', 'Paused']])('shows drafts alongside paused policies in both %s filters', async (locale, label) => {
    const saved: MonitorPolicy = { ...continuous, state: 'draft' }
    const paused: MonitorPolicy = { ...continuous, state: 'paused', id: 22 }
    api.policies.mockResolvedValue(page([saved, paused]))
    const wrapper = await open({ group_id: '3' }, locale)
    const filter = wrapper.get<HTMLSelectElement>(testID('state-policies'))
    const choices = ['', 'enabled', 'paused', 'expired']
    expect(Array.from(filter.element.options, option => option.value)).toEqual(choices)
    expect(wrapper.get('.policy-panel').text()).not.toMatch(/草稿|\bdraft\b/i)
    for (const id of [20, 22]) {
      const button = wrapper.get(testID('toggle-' + id))
      expect(button.text()).toBe(label)
      expect(button.attributes('aria-pressed')).toBe('false')
      expect(button.attributes('aria-describedby')).toContain('monitor-risk-' + id)
      const card = wrapper.get(testID('card-' + id))
      expect(card.get('#monitor-risk-' + id).text()).not.toBe('')
      expect(card.find('details, summary, [aria-expanded]').exists()).toBe(false)
    }
    await filter.setValue('paused')
    await flushPromises()
    const params = { group_id: 3, status: 'inactive', page: 1, page_size: 10 }
    expect(api.policies).toHaveBeenLastCalledWith(params, expect.any(AbortSignal))
    expect(filter.element.value).toBe('paused')
    await wrapper.get(testID('filters-policies')).trigger('click')
    await flushPromises()
    const advanced = wrapper.get<HTMLSelectElement>('[role="dialog"] select[name="status"]')
    expect(Array.from(advanced.element.options, option => option.value)).toEqual(choices)
    expect(advanced.element.value).toBe('paused')
    await wrapper.get('[name="filter_policy"]').setValue('Live')
    await wrapper.get(testID('apply-policies')).trigger('click')
    await flushPromises()
    expect(api.policies).toHaveBeenLastCalledWith({ ...params, policy_name: 'Live' }, expect.any(AbortSignal))
    await filter.setValue('enabled')
    await flushPromises()
    expect(api.policies).toHaveBeenLastCalledWith({ ...params, policy_name: 'Live', status: 'enabled' }, expect.any(AbortSignal))
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it('does not substitute the current page for a missing server aggregate', async () => {
    const wrapper = await open()
    expect(wrapper.get(testID('policy-count')).text()).toContain('—')
    expect(wrapper.get(testID('enabled-count')).text()).toContain('—')
  })

  it('refreshes verified action state even when the run outcome did not change', async () => {
    const initial: MonitorRun = {
      ...run, status: 'completed', action_id: 32, action_state: 'removed', action_control_kind: 'pause', action_sync: 'synced'
    }
    const recovered: MonitorRun = { ...initial, action_state: 'restored' }
    api.runs.mockResolvedValueOnce(page([initial])).mockResolvedValue(page([recovered]))
    api.action.mockResolvedValue({ ...action, state: 'restored', control_kind: 'pause' })
    const wrapper = await open({ tab: 'runs' })
    expect(wrapper.get(testID('linked-action-21')).text()).toContain('已暂停调度')
    await wrapper.get(testID('linked-action-21')).trigger('click')
    await flushPromises()
    await closeTop(wrapper)
    expect(api.runs).toHaveBeenCalledTimes(2)
    expect(wrapper.get(testID('linked-action-21')).text()).toContain('已恢复')
  })

  it('closes a create deep link without leaving a URL that reopens the drawer', async () => {
    const wrapper = await open({ create: '1', legacy: '1', account_ids: '7', group_id: '3', tab: 'policies' })
    await wrapper.get('[role="dialog"] button[aria-label="取消"]').trigger('click')
    await flushPromises()

    expect(router.replace).toHaveBeenCalledWith({
      path: '/admin/candy-monitor', hash: '', query: { account_ids: '7', group_id: '3', tab: 'policies' }
    })
    expect(route.query).toEqual({ account_ids: '7', group_id: '3', tab: 'policies' })
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)

    const reopened = await open({ ...route.query })
    expect(reopened.find('[role="dialog"]').exists()).toBe(false)
  })

  it.each([true, false])('consumes the multi-account launch once without reloading the board (create=%s)', async explicit => {
    const wrapper = await open({ ...(explicit ? { create: '1' } : {}), account_ids: '7,11,7', group_id: '3', origin: 'test' })
    const card = wrapper.get(testID('card-10')).element
    await wrapper.get('[role="dialog"] button[aria-label="取消"]').trigger('click')
    await flushPromises()
    expect(route.query).toEqual({ group_id: '3', origin: 'test' })
    expect(api.settings).toHaveBeenCalledTimes(1)
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.runs).toHaveBeenCalledTimes(1)
    expect(wrapper.get(testID('card-10')).element).toBe(card)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    const reopened = await open({ ...route.query })
    expect(reopened.find('[role="dialog"]').exists()).toBe(false)
  })

  it.each(['navigate', 'logout', 'unmount'])('discards a save callback when its launch scope changes during replace (%s)', async mode => {
    const wrapper = await open({ account_ids: '7,11' })
    let finish!: () => void
    router.replace.mockImplementationOnce(() => new Promise<void>(resolve => { finish = resolve }))
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(router.replace).toHaveBeenCalledTimes(1)
    if (mode === 'navigate') route.query = { tab: 'actions', account_ids: '9' }
    else if (mode === 'logout') auth.isAuthenticated = false
    else wrapper.unmount()
    await flushPromises()
    const reads = api.policies.mock.calls.length
    finish()
    await flushPromises()
    expect(api.policy).not.toHaveBeenCalled()
    expect(api.policies).toHaveBeenCalledTimes(reads)
    expect(wrapper.find('.panel-message[role="status"]').exists()).toBe(false)
    if (mode === 'navigate') {
      expect(api.actions).toHaveBeenLastCalledWith({ account_id: 9, page: 1, page_size: 10 }, expect.any(AbortSignal))
      expect(wrapper.find(testID('actions-row-32')).exists()).toBe(true)
    }
  })

  it('creates a disabled account policy in one save, preserving the selected subset and the default model', async () => {
    const wrapper = await open({ create: '1', account_ids: '7,11,7' })
    expect(wrapper.get(testID('scope-accounts')).attributes('aria-pressed')).toBe('true')
    expect(wrapper.get(testID('remove-account-7')).text()).toContain('Account 7')
    expect(wrapper.get(testID('remove-account-11')).text()).toContain('#11')
    expect(wrapper.get<HTMLInputElement>('[name="interval_seconds"]').element.value).toBe('120')
    expect(wrapper.get<HTMLInputElement>('[name="model"]').element.value).toBe('gpt-6.1-sol')
    expect(wrapper.find(testID('policy-enabled')).exists()).toBe(false)
    expect(wrapper.get(testID('save')).text()).toBe('保存策略')
    expect(wrapper.get<HTMLInputElement>(failureRadio('none')).element.checked).toBe(true)
    expect(wrapper.get(testID('scope-summary')).text()).toContain('2 个账号')
    expect(wrapper.get('[role="dialog"]').text()).not.toMatch(/720 次|预计用量|预算|每天最多|调用上限/)
    for (const name of ['account_ids', 'window_minutes', 'daily_budget', 'start_hour', 'duration_days']) {
      expect(wrapper.find('[name="' + name + '"]').exists()).toBe(false)
    }
    const threshold = wrapper.get<HTMLInputElement>('[name="failure_threshold"]')
    expect(threshold.element.value).toBe('1')
    expect(threshold.isVisible()).toBe(false)
    expect(wrapper.get(testID('recovery')).isVisible()).toBe(false)
    expect(wrapper.get<HTMLInputElement>(failureRadio('pause')).isVisible()).toBe(true)
    expect(threshold.element.matches(':disabled')).toBe(true)
    expect(api.previewContinuous).not.toHaveBeenCalled()
    const save = wrapper.get(testID('save'))
    await Promise.all([save.trigger('click'), save.trigger('click')])
    await flushPromises()
    const config = { ...newContinuousConfig(), name: '2 个账号 巡检', account_ids: [7, 11] }
    expect(api.previewContinuous).toHaveBeenCalledWith(config, false, expect.any(AbortSignal), undefined)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).toHaveBeenCalledWith(expect.objectContaining({ config }), false, undefined, 'fixture-operation')
    expect(route.query).toEqual({})
    expect(api.settings).toHaveBeenCalledTimes(2)
    expect(api.policies).toHaveBeenCalledTimes(2)
    expect(api.runs).toHaveBeenCalledTimes(1)
    expect(api.policy).toHaveBeenCalledTimes(1)
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(api.updateSettings).not.toHaveBeenCalled()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('keeps a live group scope even when the preview lists current members and site monitoring was off', async () => {
    api.settings.mockResolvedValue({ ...site, enabled: false })
    showDraftAfterSave()
    const wrapper = await open({ create: '1', group_id: '3' })
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).toContain('后续新加入的账号')
    expect(dialog.text()).not.toMatch(/同时开启站点巡检|上游费用/)
    expect(dialog.get<HTMLSelectElement>('[name="group_id"]').element.value).toBe('3')
    for (const model of ['gpt-6-astra', 'gpt-6.3-astra', 'gpt-6.2-sol', 'gpt-6.1-sol']) {
      await dialog.findAll('button').find(button => button.text() === model)!.trigger('click')
      expect(dialog.get<HTMLInputElement>('[name="model"]').element.value).toBe(model)
    }
    await dialog.get('[name="interval_seconds"]').setValue(60)
    await dialog.get('[name="effort"]').setValue('xhigh')
    await dialog.get(testID('question-fixed')).setValue(true)
    await chooseAction(wrapper, 'move')
    expect(dialog.get('[name="target_group_id"]').element.matches(':disabled')).toBe(false)
    expect(dialog.get<HTMLInputElement>('[name="failure_threshold"]').element.value).toBe('1')
    expect(dialog.text()).toContain('保留其他分组')
    expect(dialog.text()).toContain('连续 3 次通过')
    expect(dialog.text()).toContain('超时、网络故障和限流')
    expect(dialog.find('[name="target_group_id"] option[value="3"]').exists()).toBe(false)
    expect(dialog.get(testID('save')).attributes('disabled')).toBeDefined()
    await dialog.get('[name="target_group_id"]').setValue('8')
    await dialog.get('[name="failure_threshold"]').setValue(5)
    await dialog.get(testID('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledWith(expect.objectContaining({
      account_ids: [], group_id: 3, interval_seconds: 60, mode: 'fixed', effort: 'xhigh', failure_action: 'move', failure_threshold: 5, target_group_id: 8
    }), false, expect.any(AbortSignal), undefined)
    expect(api.saveContinuous).toHaveBeenCalledWith(expect.objectContaining({
      config: expect.objectContaining({ account_ids: [], group_id: 3 }), targets: [target]
    }), false, undefined, 'fixture-operation')
    expect(wrapper.get('.panel-message[role="status"]').text()).toContain('当前未开启')

    await wrapper.get(testID('select-20')).trigger('click')
    const activation = wrapper.get('.target-pane ' + testID('config-20'))
    expect(wrapper.get(testID('question-mode-20')).text()).toBe('固定题')
    expect(wrapper.get(testID('effort-20')).text()).toContain('xhigh')
    expect(activation.text()).toContain('思考强度 xhigh')
    expect(activation.get('summary').text()).toContain('固定题')
    await activation.get('summary').trigger('click')
    expectNoToggleDialog(wrapper)
    expect(activation.text()).toContain('同时开启站点巡检')
    expect(activation.text()).toContain('保留其他分组')
    const risk = activation.get('#monitor-impact-20').text()
    for (const text of ['上游费用', '占用并发', '业务请求优先']) expect(risk).toContain(text)
    const toggle = wrapper.get(testID('toggle-20'))
    expect(toggle.attributes('aria-describedby')).toContain('monitor-risk-20')
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    await toggle.trigger('click')
    await flushPromises()
    expectNoToggleDialog(wrapper)
    const draft = { ...continuous, state: 'draft', config: api.saveContinuous.mock.calls[0][0].config }
    expect(api.previewContinuous).toHaveBeenNthCalledWith(2, draft.config, true, expect.any(AbortSignal), draft)
    expect(api.saveContinuous).toHaveBeenNthCalledWith(2, expect.objectContaining({ config: draft.config }), true, draft, 'fixture-operation')
    expect(api.updateSettings).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(api.preview).not.toHaveBeenCalled()
  })

  it('rejects invalid cadence, thresholds, scope and stale destinations', async () => {
    const wrapper = await open({ create: '1', group_id: '3' })
    const save = wrapper.get(testID('save'))
    for (const value of ['', '0', '-3', '0.5', '604801']) {
      await wrapper.get('[name="interval_seconds"]').setValue(value)
      expect(save.attributes('disabled')).toBeDefined()
    }
    await wrapper.get('[name="interval_seconds"]').setValue(604800)
    expect(save.attributes('disabled')).toBeUndefined()
    await chooseAction(wrapper, 'pause')
    for (const value of ['', '0', '1.5', '101']) {
      await wrapper.get('[name="failure_threshold"]').setValue(value)
      expect(save.attributes('disabled')).toBeDefined()
    }
    await wrapper.get('[name="failure_threshold"]').setValue(100)
    expect(save.attributes('disabled')).toBeUndefined()
    await chooseAction(wrapper, 'move')
    await wrapper.get('[name="target_group_id"]').setValue('8')
    await wrapper.get('[name="group_id"]').setValue('8')
    expect(save.attributes('disabled')).toBeDefined()
    await wrapper.get(testID('scope-accounts')).trigger('click')
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>(failureRadio('none')).element.checked).toBe(true)
    expect(wrapper.get<HTMLInputElement>(failureRadio('move')).element.checked).toBe(false)
    expect(save.attributes('disabled')).toBeDefined()
    await wrapper.get('[name="selected_account"][value="7"]').setValue(true)
    expect(save.attributes('disabled')).toBeUndefined()
    await wrapper.get('[name="model"]').setValue('!bogus')
    expect(save.attributes('disabled')).toBeDefined()
    await wrapper.get('[name="model"]').setValue('custom-model')
    await wrapper.get(testID('remove-account-7')).trigger('click')
    expect(save.attributes('disabled')).toBeDefined()
    expect(api.previewContinuous).not.toHaveBeenCalled()
    for (const account_ids of [[0], [7, 7], Array.from({ length: 101 }, (_, n) => n + 1)]) {
      expect(validContinuousConfig({ ...continuous.config, account_ids, group_id: 0 })).toBe(false)
    }
  })
})

describe('Continuous monitoring safeguards', () => {
  it.each([site.version + 1, site.version - 1, undefined, 0])('blocks an edit if the preview site revision is %s', async site_version => {
    api.policies.mockResolvedValue(page([continuous]))
    api.previewContinuous.mockImplementationOnce(async input => ({ ...snapshot(input), site_version }))
    const wrapper = await open()
    await wrapper.get(testID('policy-20')).trigger('click')
    await flushPromises()
    await wrapper.get('[name="interval_seconds"]').setValue(53)
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('已阻止保存')
    expect(wrapper.get('[role="alert"]').text()).toContain('紧急停止')
    expect(wrapper.get(testID('save')).attributes('disabled')).toBeDefined()
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.previewContinuous).toHaveBeenCalledWith(expect.objectContaining({ interval_seconds: 53 }), false, expect.any(AbortSignal), continuous)
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it.each([site.version + 1, site.version - 1, undefined, 0])('blocks activation from the card if the preview site revision is %s', async site_version => {
    vi.useFakeTimers()
    const row: MonitorPolicy = { ...continuous, state: 'paused' }
    api.policies.mockResolvedValue(page([row]))
    api.previewContinuous.mockImplementationOnce(async input => ({ ...snapshot(input), site_version }))
    const wrapper = await open()
    expect(api.previewContinuous).not.toHaveBeenCalled()
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expectNoToggleDialog(wrapper)
    expect(wrapper.get(toggleError).text()).toContain('已阻止开启')
    expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeDefined()
    await vi.advanceTimersByTimeAsync(45000)
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.previewContinuous).toHaveBeenCalledWith(row.config, true, expect.any(AbortSignal), row)
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it('can save a disabled policy without authorizing activation across a site revision', async () => {
    api.previewContinuous.mockImplementationOnce(async input => ({ ...snapshot(input), site_version: site.version + 1 }))
    const wrapper = await open({ create: '1', account_ids: '7' })
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledWith(expect.anything(), false, expect.any(AbortSignal), undefined)
    expect(api.saveContinuous).toHaveBeenCalledWith(expect.anything(), false, undefined, 'fixture-operation')
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it.each([
    ['unsupported_model', '此账号无法直接调用所选文本模型'],
    ['insufficient_concurrency', '并发数不足 2'],
    ['upstream response with private details', '原因暂不明确']
  ])('shows a preflight sample with a safe reason for %s', async (code, message) => {
    api.previewContinuous.mockImplementationOnce(async input => ({
      ...snapshot(input), members: 300, eligible: 0, targets: [{ ...target, eligible: false, reason: code }]
    }))
    const wrapper = await open({ create: '1', group_id: '3' })
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('本次预检抽查 1 个账号，其中 1 个暂不可测')
    expect(wrapper.text()).not.toMatch(/每天最多|预计用量|预算|300 个暂不可测/)
    expect(wrapper.text()).toContain(message)
    expect(wrapper.text()).not.toContain('private details')
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous.mock.calls[0][1]).toBe(false)
  })

  it('discards an old preview and account selection when the account link changes on the same page', async () => {
    let finish!: (value: ReturnType<typeof snapshot>) => void
    api.previewContinuous.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const wrapper = await open({ create: '1', account_ids: '7' })
    await wrapper.get(testID('save')).trigger('click')
    const [input, , signal] = api.previewContinuous.mock.calls[0]
    route.query = { create: '1', account_ids: '11' }
    await flushPromises()
    expect(signal?.aborted).toBe(true)
    finish(snapshot(input))
    await flushPromises()
    expect(wrapper.find(testID('remove-account-7')).exists()).toBe(false)
    expect(wrapper.get(testID('remove-account-11')).text()).toContain('#11')
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('refreshes visible status with reads only, suspending the timer while a policy is being edited', async () => {
    vi.useFakeTimers()
    api.policies.mockResolvedValue(page([continuous]))
    const wrapper = await open()
    await vi.advanceTimersByTimeAsync(15000)
    expect(api.policies).toHaveBeenCalledTimes(2)
    expect(api.settings).toHaveBeenCalledTimes(2)
    await wrapper.get(testID('policy-20')).trigger('click')
    await flushPromises()
    await wrapper.get('[name="interval_seconds"]').setValue(47)
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.policies).toHaveBeenCalledTimes(2)
    expect(api.settings).toHaveBeenCalledTimes(2)
    expect(wrapper.get<HTMLInputElement>('[name="interval_seconds"]').element.value).toBe('47')
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
  })
  it.each(['standard', 'shared', 'isolated'] as const)('supports a site-wide scheduling pause under %s', async mode => {
    api.settings.mockResolvedValue({ ...site, mode, guard_ready: false, allow_removal: false })
    showDraftAfterSave()
    const wrapper = await open({ create: '1', account_ids: '7' }, 'en')
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).not.toMatch(/admin\.candyMonitor|[\u3400-\u9fff]/)
    await expectMoveDisabled(wrapper)
    await chooseAction(wrapper, 'pause')
    expect(dialog.find('[name="target_group_id"]').exists()).toBe(false)
    expect(dialog.get('[name="failure_threshold"]').element.matches(':disabled')).toBe(false)
    expect(dialog.text()).toContain('across all groups and models')
    await dialog.get('[name="model"]').setValue('custom-model')
    await dialog.get(testID('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledWith(expect.objectContaining({
      group_id: 0, account_ids: [7], model: 'custom-model', failure_action: 'pause', failure_threshold: 1, target_group_id: 0
    }), false, expect.any(AbortSignal), undefined)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous.mock.calls[0][1]).toBe(false)
    const config = api.saveContinuous.mock.calls[0][0].config
    const draft = { ...continuous, config, state: 'draft' }
    await wrapper.get(testID('select-20')).trigger('click')
    const details = wrapper.get('.target-pane ' + testID('config-20'))
    await details.get('summary').trigger('click')
    expect(details.text()).not.toMatch(/admin\.candy|[\u3400-\u9fff]/)
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expectNoToggleDialog(wrapper)
    expect(api.previewContinuous).toHaveBeenNthCalledWith(2, config, true, expect.any(AbortSignal), draft)
    expect(api.saveContinuous).toHaveBeenNthCalledWith(2, expect.objectContaining({ config }), true, draft, 'fixture-operation')
  })

  it.each(['shared', 'isolated'] as const)('prevents group moves under %s even for a group policy', async mode => {
    api.settings.mockResolvedValue({ ...site, mode })
    const wrapper = await open({ create: '1', group_id: '3' })
    await expectMoveDisabled(wrapper)
    expect(wrapper.text()).toContain('移动分组仅适用于标准模式')
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('blocks activation while the fleet is unconfirmed and still permits a disabled save', async () => {
    api.settings.mockResolvedValue({ ...site, enabled: false, fleet_ready: false })
    showDraftAfterSave()
    const wrapper = await open({ create: '1', group_id: '3' })
    expect(wrapper.find(testID('policy-enabled')).exists()).toBe(false)
    expect(wrapper.get('[role="dialog"]').text()).toContain('尚未确认所有服务实例')
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledWith(expect.anything(), false, expect.any(AbortSignal), undefined)
    expect(api.saveContinuous).toHaveBeenCalledWith(expect.anything(), false, undefined, 'fixture-operation')
    const toggle = wrapper.get(testID('toggle-20'))
    expect(toggle.attributes('disabled')).toBeDefined()
    await toggle.trigger('click')
    expect(wrapper.find(testID('toggle-confirm')).exists()).toBe(false)
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it.each(['edit', 'activate'])('retains the original revision and one operation across administrator verification for %s', async path => {
    const activate = path === 'activate'
    const row: MonitorPolicy = { ...continuous, state: activate ? 'paused' : 'enabled' }
    api.policies.mockResolvedValue(page([row]))
    api.saveContinuous.mockRejectedValueOnce({ status: 403, reason: 'STEP_UP_REQUIRED' })
    const wrapper = await open()
    await wrapper.get(testID(activate ? 'toggle-20' : 'policy-20')).trigger('click')
    await flushPromises()
    if (!activate) {
      expect(wrapper.find(testID('policy-enabled')).exists()).toBe(false)
      expect(wrapper.get(testID('save')).text()).toBe('保存并暂停')
      await wrapper.get('[name="interval_seconds"]').setValue(1)
      await wrapper.get(testID('save')).trigger('click')
      await flushPromises()
    } else {
      expectNoToggleDialog(wrapper)
      expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeDefined()
      expect(wrapper.get(testID('toggle-20')).attributes('aria-busy')).toBe('true')
    }
    const config = activate ? row.config : { ...row.config, interval_seconds: 1 }
    expect(api.previewContinuous).toHaveBeenCalledWith(config, activate, expect.any(AbortSignal), row)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).toHaveBeenCalledWith(expect.objectContaining({ config }), activate, row, 'fixture-operation')
    await wrapper.get('[data-step="yes"]').trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).toHaveBeenCalledTimes(2)
    expect(api.saveContinuous.mock.calls[0]).toEqual(api.saveContinuous.mock.calls[1])
    expect(monitorOperationID).toHaveBeenCalledTimes(1)
  })

  for (const path of ['create', 'edit', 'activate']) {
    const activate = path === 'activate'
    const changes = ['expired', 'scope', 'handling', 'mode']
    if (activate) changes.push('fleet')
    it.each(changes)(`rejects a changed preview (%s) before ${path}`, async change => {
      api.previewContinuous.mockImplementationOnce(async input => ({
        ...snapshot(input),
        ...(change === 'expired' && { expires_at: '2000-01-01T00:00:00Z' }),
        ...(change === 'scope' && { config: { ...input, account_ids: [7] } }),
        ...(change === 'handling' && { config: { ...input, failure_action: 'pause' as const } }),
        ...(change === 'mode' && { config: { ...input, mode: 'fixed' as const } }),
        ...(change === 'fleet' && { warnings: ['fleet_unconfirmed'] })
      }))
      api.policies.mockResolvedValue(page([{ ...continuous, state: activate ? 'paused' : 'enabled' }]))
      const wrapper = await open(path === 'create' ? { create: '1', group_id: '3' } : {})
      if (path === 'edit') {
        await wrapper.get(testID('policy-20')).trigger('click')
        await flushPromises()
        await wrapper.get('[name="interval_seconds"]').setValue(53)
      }
      const submit = testID(activate ? 'toggle-20' : 'save')
      await wrapper.get(submit).trigger('click')
      await flushPromises()
      if (activate) expectNoToggleDialog(wrapper)
      expect(wrapper.get(activate ? toggleError : '[role="dialog"]').text()).toContain('重新预览')
      expect(wrapper.get(submit).attributes('disabled')).toBeDefined()
      await wrapper.get(submit).trigger('click')
      await flushPromises()
      expect(api.previewContinuous).toHaveBeenCalledTimes(1)
      expect(api.previewContinuous.mock.calls[0][1]).toBe(activate)
      expect(api.saveContinuous).not.toHaveBeenCalled()
      expect(api.policyOp).not.toHaveBeenCalled()
    })
  }

  it.each(['create', 'activate'])('aborts before save when another operator signs in during the %s preview', async path => {
    let finish!: (value: ReturnType<typeof snapshot>) => void
    api.previewContinuous.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const activate = path === 'activate'
    api.policies.mockResolvedValue(page([{ ...continuous, state: 'paused' }]))
    const wrapper = await open(activate ? {} : { create: '1', group_id: '3' })
    await wrapper.get(testID(activate ? 'toggle-20' : 'save')).trigger('click')
    if (activate) {
      expectNoToggleDialog(wrapper)
      const toggle = wrapper.get(testID('toggle-20'))
      expect(toggle.attributes('aria-busy')).toBe('true')
      expect(toggle.attributes('disabled')).toBeDefined()
      await toggle.trigger('click')
      expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    }
    const [input, , signal] = api.previewContinuous.mock.calls[0]
    auth.user = { ...auth.user, id: 46 }
    expect(signal?.aborted).toBe(true)
    finish(snapshot(input))
    await flushPromises()
    expect(wrapper.text()).toContain('管理员会话已变更')
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('never replays a timed-out save and avoids leaking server details', async () => {
    api.saveContinuous.mockRejectedValueOnce(new Error('private upstream body'))
    const wrapper = await open({ create: '1', group_id: '3' })
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('尚未确认操作结果')
    expect(wrapper.text()).not.toContain('private upstream body')
    expect(wrapper.get(testID('save')).attributes('disabled')).toBeDefined()
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
  })
})

describe('Live policy scope and status', () => {
  it.each([
    ['zh', '调度保护就绪', '等待各服务实例确认巡检保护。'],
    ['en', 'Guard ready', 'Waiting for all instances to confirm monitoring safeguards.']
  ])('distinguishes account enrollment from site compatibility in %s', async (locale, ready, pending) => {
    const enrollment = { ...target, reason: 'fleet_unconfirmed' }
    api.policies.mockResolvedValue(page([{ ...continuous, targets: [enrollment] }]))
    const wrapper = await open({}, locale)
    expect(wrapper.get(testID('overview')).text()).toContain(ready)
    expect(wrapper.get(testID('card-20')).text()).toContain(pending)
    await wrapper.get(testID('select-20')).trigger('click')
    expect(wrapper.get(testID('target-7')).text()).toContain(pending)

    api.policies.mockResolvedValue(page([continuous]))
    api.policy.mockResolvedValue(continuous)
    await wrapper.get(testID('refresh')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('overview')).text()).toContain(ready)
    expect(wrapper.get(testID('card-20')).text()).not.toContain(pending)
    expect(wrapper.get(testID('target-7')).text()).not.toContain(pending)
  })

  it('offers all pages of active OpenAI groups by name and allows an empty live group', async () => {
    type Groups = Awaited<ReturnType<typeof listGroups>>
    vi.mocked(listGroups)
      .mockResolvedValueOnce({ items: [{ id: 3, name: 'Source' }], pages: 2 } as Groups)
      .mockResolvedValueOnce({ items: [{ id: 22, name: 'New group' }], pages: 2 } as Groups)
    api.previewContinuous.mockImplementationOnce(async input => ({ ...snapshot(input), targets: [], eligible: 0, members: 0 }))
    const wrapper = await open()
    await wrapper.get(testID('create')).trigger('click')
    await flushPromises()
    expect(listGroups).toHaveBeenCalledWith(2, 100, { platform: 'openai', status: 'active' }, { signal: expect.any(AbortSignal) })
    await wrapper.get('[name="group_id"]').setValue('22')
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledWith(expect.objectContaining({
      name: 'New group 巡检', account_ids: [], group_id: 22
    }), false, expect.any(AbortSignal), undefined)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('来源组目前为空')
  })

  it('ignores late account search results after a new query', async () => {
    vi.useFakeTimers()
    type Accounts = Awaited<ReturnType<typeof listAccounts>>
    let finish!: (value: Accounts) => void
    vi.mocked(listAccounts).mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const wrapper = await open({ create: '1', account_ids: '10' })
    const signal = vi.mocked(listAccounts).mock.calls[0][3]?.signal
    await wrapper.get('[name="account_search"]').setValue('Account')
    expect(signal?.aborted).toBe(true)
    await vi.advanceTimersByTimeAsync(300)
    await flushPromises()
    expect(listAccounts).toHaveBeenLastCalledWith(1, 20, { platform: 'openai', lite: '1', search: 'Account', sort_by: 'id', sort_order: 'asc' }, { signal: expect.any(AbortSignal) })
    finish({ items: [{ id: 5, name: 'Obsolete', platform: 'openai', type: 'apikey' }] } as Accounts)
    await flushPromises()
    expect(wrapper.get(testID('account-options')).text()).toContain('Account 7')
    expect(wrapper.get(testID('account-options')).text()).not.toMatch(/Obsolete|Child|Unsupported/)
    await wrapper.get('[name="selected_account"][value="7"]').setValue(true)
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledWith(expect.objectContaining({ account_ids: [10, 7] }), false, expect.any(AbortSignal), undefined)
  })

  it('keeps unstarted checks visible and dates the latest attempt after local midnight', async () => {
    vi.useFakeTimers()
    const local = new Date(2026, 11, 31, 23, 59, 45)
    vi.setSystemTime(local)
    const last_attempt = {
      status: 'failed', at: local.toISOString(), model: continuous.config.model, upstream_model: continuous.config.model, effort: 'medium',
      reason: 'account_busy', planned: 1, calls: 0, scored: 0, correct: 0, incorrect: 0, failed: 1, ungradable: 0,
      cancelled: 0, dispatch_uncertain: 0, mode: 'random' as const, run_id: 21
    }
    api.policies.mockResolvedValue(page([{ ...continuous, targets: [{ ...target, last_attempt }] }]))
    api.runs.mockResolvedValue(page([{ ...run, result: last_attempt, reason: 'account_busy', status: 'failed' }]))
    const wrapper = await open()
    const card = () => wrapper.get(testID('card-20'))
    expect(card().get('.latest time').text()).toBe('23:59:45')
    expect(card().text()).toContain('未发起')
    expect(card().text()).toContain('未能确认账号有空闲容量')
    expect(card().find(testID('attention-20')).exists()).toBe(true)
    expect(wrapper.get(testID('runs-row-21')).text()).toContain('未发起')
    await vi.advanceTimersByTimeAsync(31000)
    await flushPromises()
    expect(card().get('.latest time').text()).toContain('2026')
    await wrapper.get(testID('select-20')).trigger('click')
    const row = wrapper.get(testID('target-7')).text()
    expect(row).toContain('未发起')
    expect(row).not.toMatch(/请求失败|未通过/)
  })

  it('shows the latest check, earliest next due and direct per-policy run history', async () => {
    const last_attempt = {
      status: 'completed', at, model: continuous.config.model, upstream_model: continuous.config.model, effort: 'medium',
      reason: '', planned: 1, calls: 1, scored: 1, correct: 0, incorrect: 1, failed: 0, ungradable: 0,
      cancelled: 0, dispatch_uncertain: 0, mode: 'random' as const, run_id: 21
    }
    api.policies.mockResolvedValue(page([{ ...continuous, targets: [{ ...target, last_attempt, next_due: far }] }]))
    const wrapper = await open()
    expect(wrapper.text()).toContain('每 120 秒一次')
    const card = wrapper.get(testID('card-20'))
    expect(card.text()).toContain('最近 · Account 7')
    expect(card.get('[title="正确 0 / 可判分 1"]').text()).toContain('未通过')
    expect(card.text()).toContain('下次 · Account 7')
    expect(card.text()).toContain('2099')
    await wrapper.get(testID('select-20')).trigger('click')
    expect(wrapper.get(testID('target-7')).text()).toContain('正确 0 / 可判分 1')
    expect(wrapper.get(testID('target-7')).text()).toContain('下次计划')
    await wrapper.get(testID('policy-runs-20')).trigger('click')
    await flushPromises()
    expect(api.runs).toHaveBeenCalledWith(expect.objectContaining({ policy_id: 20 }), expect.any(AbortSignal))
  })

  it.each(['paused', 'emergency_stop'])('keeps a verified recovery visible after %s', async reason => {
    const last_attempt = {
      status: 'completed', at, model: continuous.config.model, upstream_model: continuous.config.model, effort: 'medium',
      reason: '', planned: 1, calls: 1, scored: 1, correct: 1, incorrect: 0, failed: 0, ungradable: 0,
      cancelled: 0, dispatch_uncertain: 0, mode: 'random' as const, run_id: 8
    }
    const restored = { ...target, reason, last_attempt, membership: 'restored', control_kind: 'pause' }
    api.policies.mockResolvedValue(page([{ ...continuous, state: 'paused', targets: [restored] }]))
    const wrapper = await open()
    expect(wrapper.text()).toContain('已暂停')
    expect(wrapper.text()).toContain('已恢复')
    expect(wrapper.text()).not.toMatch(/无法判定|原因暂不明确|下一次计划|未通过/)
    expect(wrapper.findAll('li .badge-success').map(node => node.text())).toEqual(['通过'])
    await wrapper.get(testID('select-20')).trigger('click')
    const row = wrapper.get(testID('target-7'))
    expect(row.get('.badge-success').text()).toBe('通过')
    expect(row.text()).toContain('已恢复')
    expect(row.text()).toContain('暂无计划')
    if (reason === 'emergency_stop') expect(wrapper.text()).toContain('站点已执行紧急停止')
  })

  it('shows the reason for a cancelled run after a policy pause in the list and details', async () => {
    const cancelled = { ...run, status: 'cancelled', reason: 'paused' }
    api.runs.mockResolvedValue(page([cancelled]))
    api.run.mockResolvedValue(cancelled)
    const wrapper = await open({ tab: 'runs' })
    expect(wrapper.text()).toContain('此策略已暂停')
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="dialog"]').text()).toContain('此策略已暂停')
  })

  it.each(['duplicate_table', 'unverified_effort', ''])('filters rejected evidence from the legacy trusted result (%s)', async reason => {
    const last_attempt = {
      status: 'completed', at, model: config.model, upstream_model: config.model, effort: 'medium',
      reason, planned: 2, calls: 2, scored: 2, correct: 2, incorrect: 0, failed: 0, ungradable: 0,
      cancelled: 0, dispatch_uncertain: 0, mode: 'random' as const, run_id: 21
    }
    api.policy.mockResolvedValue({ ...policy, targets: [{ ...target, last_attempt, last_valid: last_attempt }] })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    const detail = wrapper.get('[role="dialog"]')
    expect(detail.text()).toContain('2 / 2')
    const scores = detail.findAll('dd').filter(node => node.text().includes('2 / 2'))
    expect(scores).toHaveLength(reason ? 1 : 2)
    if (reason) expect(detail.text()).toMatch(/题目重复|未回显可核实的推理强度/)
  })

  it('does not hide a failed attempt behind a later policy state change', async () => {
    const last_attempt = {
      status: 'failed', at, model: continuous.config.model, upstream_model: continuous.config.model, effort: 'medium',
      reason: 'rate_limited', planned: 1, calls: 1, scored: 0, correct: 0, incorrect: 0, failed: 1,
      ungradable: 0, cancelled: 0, dispatch_uncertain: 0, mode: 'random' as const, run_id: 9
    }
    api.policies.mockResolvedValue(page([{ ...continuous, state: 'paused',
      targets: [{ ...target, last_attempt, reason: 'emergency_stop' }] }]))
    const wrapper = await open()
    expect(wrapper.text()).toContain('请求受到限流')
    expect(wrapper.text()).not.toContain('原因暂不明确')
  })

  it('keeps manual takeovers out of the next due and streak displays', async () => {
    api.policies.mockResolvedValue(page([{ ...continuous, targets: [{ ...target, reason: 'manual_override', next_due: far, streak: 7 }] }]))
    const wrapper = await open()
    expect(wrapper.text()).toContain('已人工接管')
    expect(wrapper.text()).not.toContain('连续 7 次')
    expect(wrapper.text()).not.toContain('2099')
  })

  it('keeps the card flat and routes schedule and group clicks to the selected account list', async () => {
    api.policies.mockResolvedValue(page([{ ...continuous, state: 'paused', group_name: 'Source' }]))
    const wrapper = await open()
    const card = wrapper.get(testID('card-20'))
    const toggle = card.get(testID('toggle-20'))
    expect(toggle.text()).toBe('已暂停')
    expect(toggle.get('.state-dot').attributes('aria-hidden')).toBe('true')
    expect(card.find('details, summary, [aria-expanded]').exists()).toBe(false)
    for (const selector of ['.schedule', '.scope']) {
      expect(card.attributes('data-selected')).toBe('false')
      await card.get(selector).trigger('click')
      expect(card.attributes('data-selected')).toBe('true')
      expect(wrapper.get('.target-pane ' + testID('config-20')).attributes('open')).toBeUndefined()
      expect(wrapper.get(testID('target-7')).exists()).toBe(true)
      await wrapper.get(testID('all')).trigger('click')
      await flushPromises()
    }
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
    expectNoToggleDialog(wrapper)
  })

  it('distinguishes unavailable settings from a disabled site when viewing policy parameters', async () => {
    api.settings.mockRejectedValue({ status: 503 })
    api.policies.mockResolvedValue(page([{ ...continuous, state: 'paused' }]))
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    const info = wrapper.get(testID('config-20'))
    await info.get('summary').trigger('click')
    expect(info.text()).toContain('无法确认站点状态')
    expect(info.text()).not.toContain('同时开启站点巡检')
    expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeDefined()
    expect(wrapper.get(testID('emergency')).attributes('disabled')).toBeUndefined()
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })

  it('reviews and closes activation details without requesting a preview or writing the policy or site', async () => {
    api.policies.mockResolvedValue(page([{ ...continuous, state: 'draft' }]))
    api.settings.mockResolvedValue({ ...site, enabled: false })
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    const disclosure = wrapper.get('.target-pane ' + testID('config-20'))
    await disclosure.get('summary').trigger('click')
    expect(disclosure.text()).toContain('同时开启站点巡检')
    await disclosure.get('summary').trigger('click')
    await flushPromises()
    expectNoToggleDialog(wrapper)
    expect(disclosure.attributes('open')).toBeUndefined()
    expect(wrapper.get(testID('toggle-20')).attributes('aria-pressed')).toBe('false')
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it.each(['enabled', 'paused', 'draft'] as const)('toggles a %s policy once on rapid clicks and refreshes its state without a success banner', async state => {
    vi.useFakeTimers()
    const row = { ...continuous, state }
    const active = state === 'enabled'
    const updated: MonitorPolicy = { ...row, state: active ? 'paused' : 'enabled', version: row.version + 1 }
    api.policies.mockResolvedValueOnce(page([row])).mockResolvedValue(page([updated]))
    let finish!: (result: MonitorPolicy) => void
    const pending = new Promise<MonitorPolicy>(resolve => { finish = resolve })
    if (active) api.policyOp.mockReturnValueOnce(pending)
    else api.saveContinuous.mockReturnValueOnce(pending)
    const wrapper = await open()
    const toggle = wrapper.get(testID('toggle-20'))
    expect(toggle.element).toBeInstanceOf(HTMLButtonElement)
    expect(toggle.attributes('role')).not.toBe('switch')
    expect(toggle.text()).toBe(active ? '已启用' : '已暂停')
    expect(toggle.attributes('aria-pressed')).toBe(String(active))
    expect(toggle.attributes('aria-haspopup')).toBeUndefined()
    const details = wrapper.get(testID('card-20')).get('#monitor-risk-20')
    expect(details.text()).toContain(active ? '在途请求' : '上游费用')
    expect(details.text()).not.toContain('同时开启站点巡检')
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    await Promise.all([toggle.trigger('click'), toggle.trigger('click')])
    await flushPromises()
    expectNoToggleDialog(wrapper)
    const busy = wrapper.get(testID('toggle-20'))
    expect(busy.attributes('aria-pressed')).toBe(String(active))
    expect(busy.attributes('aria-busy')).toBe('true')
    expect(busy.attributes('disabled')).toBeDefined()
    await busy.trigger('click')
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.policyOp).toHaveBeenCalledTimes(active ? 1 : 0)
    expect(api.previewContinuous).toHaveBeenCalledTimes(active ? 0 : 1)
    expect(api.saveContinuous).toHaveBeenCalledTimes(active ? 0 : 1)
    finish(updated)
    await flushPromises()
    expectNoToggleDialog(wrapper)
    const refreshed = wrapper.get(testID('toggle-20'))
    expect(refreshed.text()).toBe(active ? '已暂停' : '已启用')
    expect(refreshed.attributes('aria-pressed')).toBe(String(!active))
    expect(refreshed.attributes('aria-busy')).not.toBe('true')
    expect(refreshed.attributes('disabled')).toBeUndefined()
    expect(wrapper.find('.panel-message').exists()).toBe(false)
    expect(wrapper.get(testID('card-20')).attributes('data-selected')).toBe('false')
    expect(monitorOperationID).toHaveBeenCalledTimes(1)
    if (active) {
      expect(api.policyOp).toHaveBeenCalledTimes(1)
      expect(api.policyOp).toHaveBeenCalledWith(row, 'pause', undefined, 'fixture-operation')
      expect(api.previewContinuous).not.toHaveBeenCalled()
      expect(api.saveContinuous).not.toHaveBeenCalled()
    } else {
      expect(api.policyOp).not.toHaveBeenCalled()
      expect(api.previewContinuous).toHaveBeenCalledWith(row.config, true, expect.any(AbortSignal), row)
      expect(api.saveContinuous).toHaveBeenCalledTimes(1)
      expect(api.saveContinuous).toHaveBeenCalledWith(expect.anything(), true, row, 'fixture-operation')
    }
    expect(api.policies).toHaveBeenCalledTimes(2)
  })
})

describe('Legacy policy card controls', () => {
  const paused: MonitorPolicy = { ...policy, state: 'paused' }
  const started: MonitorPolicy = { ...policy, version: policy.version + 1 }
  const button = testID('toggle-10')
  function legacyPreview(input = config, siteOn = true) {
    return {
      ...snapshot(input), preview_id: 'legacy-reviewed', site_version: site.version,
      warnings: siteOn ? ['unknown_cost'] : ['unknown_cost', 'disabled'],
      removal_block: siteOn ? '' : 'disabled'
    }
  }

  function expectCardOnly(wrapper: Awaited<ReturnType<typeof open>>) {
    expectNoToggleDialog(wrapper)
    expect(wrapper.get(testID('card-10')).attributes('data-selected')).toBe('false')
    expect(wrapper.get<HTMLInputElement>(testID('check-10')).element.checked).toBe(false)
    expect(api.policy).not.toHaveBeenCalled()
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(api.save).not.toHaveBeenCalled()
    expect(api.updateSettings).not.toHaveBeenCalled()
  }

  it.each([true, false])('enables only the reviewed observation plan once on rapid clicks (site enabled = %s)', async siteOn => {
    const startSiteVersion = siteOn ? undefined : site.version
    const row: MonitorPolicy = { ...paused, state: siteOn ? 'paused' : 'draft' }
    api.settings.mockResolvedValueOnce({ ...site, enabled: siteOn })
    api.policies.mockResolvedValueOnce(page([row, continuous])).mockResolvedValue(page([started, continuous]))
    let finish!: (plan: ReturnType<typeof legacyPreview>) => void
    api.preview.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    api.policyOp.mockResolvedValue(started)
    const wrapper = await open()
    const toggle = wrapper.get(button)
    expect(toggle.element).toBeInstanceOf(HTMLButtonElement)
    expect(toggle.text()).toBe('已暂停')
    expect(toggle.attributes('aria-pressed')).toBe('false')
    expect(toggle.attributes('aria-haspopup')).toBeUndefined()
    expect(toggle.attributes('aria-describedby')).toBe('monitor-risk-10')
    const notice = wrapper.get(testID('card-10')).get('#monitor-risk-10').text()
    expect(notice).toContain('不会授权自动移出')
    expect(notice).toContain('每 24 小时最多调用')
    expect(api.preview).not.toHaveBeenCalled()
    await Promise.all([toggle.trigger('click'), toggle.trigger('click')])
    await flushPromises()
    expectCardOnly(wrapper)
    expect(wrapper.get(button).attributes('aria-busy')).toBe('true')
    expect(wrapper.get(button).attributes('disabled')).toBeDefined()
    await wrapper.get(button).trigger('click')
    expect(api.preview).toHaveBeenCalledTimes(1)
    expect(api.preview).toHaveBeenCalledWith(row.config, expect.any(AbortSignal), row, startSiteVersion)
    expect(api.policyOp).not.toHaveBeenCalled()
    finish(legacyPreview(row.config, siteOn))
    await flushPromises()
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expect(api.policyOp).toHaveBeenCalledWith(row, 'enable', 'legacy-reviewed', 'fixture-operation', startSiteVersion)
    expect(monitorOperationID).toHaveBeenCalledTimes(1)
    expect(api.policies).toHaveBeenCalledTimes(2)
    expect(wrapper.get(button).attributes('aria-pressed')).toBe('true')
    expect(wrapper.get(button).attributes('disabled')).toBeUndefined()
    expect(wrapper.find(toggleError).exists()).toBe(false)
    expectCardOnly(wrapper)
  })

  it('allows pausing a legacy grant when new activations are blocked, without preflight or extra authorization', async () => {
    const row: MonitorPolicy = { ...policy, removal_until: far, config: { ...config, accept_unknown_cost: false } }
    api.settings.mockResolvedValue({ ...site, fleet_ready: false, guard_ready: false })
    api.policies.mockResolvedValueOnce(page([row])).mockResolvedValue(page([{ ...paused, version: row.version + 1 }]))
    api.policyOp.mockResolvedValue({ ...paused, version: row.version + 1 })
    const wrapper = await open()
    const toggle = wrapper.get(button)
    expect(toggle.attributes('aria-pressed')).toBe('true')
    expect(toggle.attributes('aria-describedby')).toBe('monitor-risk-10')
    expect(toggle.attributes('disabled')).toBeUndefined()
    await Promise.all([toggle.trigger('click'), toggle.trigger('click')])
    await flushPromises()
    expectCardOnly(wrapper)
    expect(api.preview).not.toHaveBeenCalled()
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expect(api.policyOp).toHaveBeenCalledWith(row, 'pause', undefined, 'fixture-operation')
    expect(wrapper.get(button).attributes('aria-pressed')).toBe('false')
  })

  it.each([
    { cause: 'cost', reason: /费用/, row: { ...paused, config: { ...config, accept_unknown_cost: false } } },
    { cause: 'removed', reason: /未结|处置/, row: { ...paused, targets: [{ ...target, membership: 'removed' }] } },
    { cause: 'conflict', reason: /未结|处置/, row: { ...paused, targets: [{ ...target, membership: 'conflict' }] } }
  ])('explains and blocks legacy activation for $cause', async ({ row, reason }) => {
    api.policies.mockResolvedValue(page([row]))
    const wrapper = await open()
    const toggle = wrapper.get(button)
    expect(toggle.attributes('disabled')).toBeDefined()
    expect(toggle.attributes('aria-description')).toMatch(reason)
    expect(toggle.attributes('title')).toBe(toggle.attributes('aria-description'))
    await toggle.trigger('click')
    await flushPromises()
    expect(api.preview).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
    expectCardOnly(wrapper)
  })

  it.each([
    { issue: 'unconfirmed fleet', patch: { warnings: ['fleet_unconfirmed'] } },
    { issue: 'unexpected site stop', patch: { warnings: ['disabled'] } },
    { issue: 'missing site stop warning', patch: { warnings: ['unknown_cost'] }, siteOff: true },
    { issue: 'missing site revision', patch: { site_version: undefined } },
    { issue: 'advanced site revision', patch: { site_version: site.version + 1 } },
    { issue: 'stale site revision', patch: { site_version: site.version - 1 } },
    { issue: 'expired preview', patch: { expires_at: '2000-01-01T00:00:00Z' } },
    { issue: 'missing approval', patch: { preview_id: '' } },
    { issue: 'continuous schema', patch: { config: { ...config, interval_seconds: 120 } } },
    { issue: 'changed model', patch: { config: { ...config, model: 'another-model' } } },
    { issue: 'changed accounts', patch: { config: { ...config, account_ids: [8] }, targets: [{ ...target, account_id: 8 }] } }
  ])('blocks a legacy preview with $issue', async ({ patch, siteOff }) => {
    api.settings.mockResolvedValue({ ...site, enabled: !siteOff })
    api.policies.mockResolvedValue(page([paused]))
    api.preview.mockResolvedValueOnce({ ...legacyPreview(config, !siteOff), ...patch })
    const wrapper = await open()
    await wrapper.get(button).trigger('click')
    await flushPromises()
    expect(wrapper.get(toggleError).text()).not.toBe('')
    expect(wrapper.get(button).attributes('aria-pressed')).toBe('false')
    expect(api.preview).toHaveBeenCalledTimes(1)
    expect(api.policyOp).not.toHaveBeenCalled()
    expectCardOnly(wrapper)
  })

  it.each([
    ['none', '当前没有可检测的账号'],
    ['partial', '账号必须全部可检测'],
    ['schedule', '没有可执行的周期']
  ])('explains legacy eligibility failures (%s) and requires a fresh preview on manual retry', async (issue, explanation) => {
    vi.useFakeTimers()
    const targets = [target, { ...target, account_id: 8, name: 'Account 8' }]
    const row = { ...paused, config: { ...config, account_ids: [7, 8] }, targets }
    const approved = { ...legacyPreview(row.config), targets, eligible: 2, preview_id: 'fresh-approval' }
    const eligible = issue === 'none' ? 0 : issue === 'partial' ? 1 : 2
    api.policies.mockResolvedValue(page([row]))
    api.preview.mockResolvedValueOnce({
      ...approved, preview_id: 'rejected', eligible, estimated_7d: issue === 'schedule' ? 0 : 56,
      targets: targets.map((account, index) => ({
        ...account, eligible: index < eligible, reason: index === 1 ? 'config_changed' : 'private backend details'
      }))
    })
    const wrapper = await open()
    await wrapper.get(button).trigger('click')
    await flushPromises()
    expect(wrapper.get(toggleError).text()).toContain(explanation)
    expect(wrapper.get(toggleError).text()).toContain('策略 #10')
    expect(wrapper.get(toggleError).text()).not.toContain('private backend details')
    if (issue !== 'schedule') expect(wrapper.get(toggleError).text()).toContain('#8 配置已变化')
    expect(wrapper.get(button).attributes('disabled')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.preview).toHaveBeenCalledTimes(1)
    expect(api.policyOp).not.toHaveBeenCalled()
    const active: MonitorPolicy = { ...row, version: row.version + 1, state: 'enabled' }
    api.preview.mockResolvedValueOnce(approved)
    api.policyOp.mockResolvedValueOnce(active)
    api.policies.mockResolvedValue(page([active]))
    await wrapper.get(button).trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledTimes(2)
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expect(api.policyOp).toHaveBeenCalledWith(row, 'enable', 'fresh-approval', 'fixture-operation', undefined)
    expect(wrapper.find(toggleError).exists()).toBe(false)
    expectCardOnly(wrapper)
  })

  it('defers the legacy preflight until verification and never starts the site separately', async () => {
    api.settings.mockResolvedValueOnce({ ...site, enabled: false })
    api.policies.mockResolvedValueOnce(page([paused])).mockResolvedValue(page([started]))
    api.preview.mockRejectedValueOnce({ status: 403, reason: 'STEP_UP_REQUIRED' }).mockResolvedValue(legacyPreview(config, false))
    api.policyOp.mockResolvedValue(started)
    const wrapper = await open()
    await wrapper.get(button).trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledTimes(1)
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(wrapper.get(button).attributes('aria-busy')).toBe('true')
    await wrapper.get('[data-step="yes"]').trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledTimes(2)
    expect(api.preview.mock.calls[0]).toEqual(api.preview.mock.calls[1])
    expect(api.preview).toHaveBeenCalledWith(config, expect.any(AbortSignal), paused, site.version)
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expect(api.policyOp).toHaveBeenCalledWith(paused, 'enable', 'legacy-reviewed', 'fixture-operation', site.version)
    expect(monitorOperationID).toHaveBeenCalledTimes(1)
    expectCardOnly(wrapper)
  })

  it.each(['verified', 'cancelled', 'expired'])('keeps one legacy approval and site revision across verification (%s)', async outcome => {
    api.settings.mockResolvedValueOnce({ ...site, enabled: false })
    api.policies.mockResolvedValueOnce(page([paused])).mockResolvedValue(page([started]))
    api.preview.mockResolvedValueOnce(legacyPreview(config, false))
    api.policyOp.mockRejectedValueOnce({ status: 403, reason: 'STEP_UP_REQUIRED' }).mockResolvedValue(started)
    const wrapper = await open()
    await wrapper.get(button).trigger('click')
    await flushPromises()
    expect(wrapper.get(button).attributes('disabled')).toBeDefined()
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expect(api.policyOp).toHaveBeenCalledWith(paused, 'enable', 'legacy-reviewed', 'fixture-operation', site.version)
    if (outcome === 'expired') vi.spyOn(Date, 'now').mockReturnValue(Date.parse(far) + 1)
    await wrapper.get(outcome === 'cancelled' ? '[data-step="no"]' : '[data-step="yes"]').trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledTimes(1)
    expect(api.policyOp).toHaveBeenCalledTimes(outcome === 'verified' ? 2 : 1)
    if (outcome === 'verified') expect(api.policyOp.mock.calls[1]).toEqual(api.policyOp.mock.calls[0])
    expect(monitorOperationID).toHaveBeenCalledTimes(1)
    expect(wrapper.get(button).attributes('aria-pressed')).toBe(String(outcome === 'verified'))
    expect(wrapper.find(toggleError).exists()).toBe(outcome === 'expired')
    expectCardOnly(wrapper)
  })
})

describe('Continuous monitoring history', () => {
  it.each([
    ['confirmed', '缓存更新已确认'], ['pending', '等待缓存确认'],
    ['timeout', '缓存确认超时'], ['superseded', '已有更新的变更']
  ] as const)('distinguishes gateway safeguards from cache status (%s)', async (projection, text) => {
    api.action.mockResolvedValue({ ...action, control_kind: 'pause', projection })
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).toContain('网关保护已生效')
    expect(dialog.text()).toContain('调度缓存确认')
    expect(dialog.text()).toContain(text)
    expect(dialog.find(testID('retry-sync')).exists()).toBe(false)
  })

  it.each([
    ['restored', '已恢复'], ['taken_over', '已人工接管']
  ] as const)('shows the terminal %s state without a new retest counter', async (state, text) => {
    const row = { ...action, control_kind: 'pause' as const, state, streak: 0, decision: 'none' as const }
    api.actions.mockResolvedValue(page([row]))
    api.action.mockResolvedValue(row)
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).toContain(text)
    expect(wrapper.text()).not.toContain('复测连续通过')
    expect(dialog.text()).not.toContain('定时复测')
    expect(dialog.find(testID('take-over')).exists()).toBe(false)
  })

  it.each(['score_reset', 'collecting', 'threshold_met'])('keeps normal progress (%s) out of warnings and uses neutral decisions', async reason => {
    const result = {
      status: 'completed', at, model: continuous.config.model, upstream_model: continuous.config.model, effort: 'medium',
      reason, planned: 1, calls: 1, scored: 1, correct: 0, incorrect: 1, failed: 0, ungradable: 0,
      cancelled: 0, dispatch_uncertain: 0, mode: 'random' as const, run_id: 21
    }
    const row = {
      ...run, reason, result, status: 'completed', interval_seconds: 120, failure_threshold: 1,
      recorded_decision: 'suggest_removal', recorded_streak: 1, decision: 'suggest_removal' as const, streak: 1
    }
    api.runs.mockResolvedValue(page([row]))
    api.run.mockResolvedValue(row)
    api.policies.mockResolvedValue(page([{ ...continuous, targets: [{ ...target, last_attempt: result, reason }] }]))
    const wrapper = await open()
    expect(wrapper.find('li .text-amber-800').exists()).toBe(false)
    await wrapper.get(testID('tab-runs')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('runs-account-21')).trigger('click')
    expect(wrapper.get(testID('runs-context-21')).text()).toContain('已达失败门槛（1/1）')
    expect(wrapper.find('li .text-amber-800').exists()).toBe(false)
    expect(wrapper.find('li .badge-warning').exists()).toBe(false)
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toContain('建议移出')
    expect(wrapper.find('[role="dialog"] .text-amber-800').exists()).toBe(false)
  })

  it.each([
    { origin: 'scheduled', decision: 'suggest_removal', count: 5, text: '已达失败门槛（5/5）' },
    { origin: 'retest', decision: 'suggest_restore', count: 3, text: '已达恢复门槛（3/3）' }
  ] as const)('uses the recorded $origin threshold in the list and detail', async ({ origin, decision, count, text }) => {
    const row = {
      ...run, status: 'completed', interval_seconds: 2, failure_threshold: 5, origin, recorded_decision: decision, recorded_streak: count
    }
    api.runs.mockResolvedValue(page([row]))
    api.run.mockResolvedValue(row)
    const wrapper = await open({ tab: 'runs' })
    expect(wrapper.get(testID('runs-row-21')).text()).not.toContain('当前有效计数')
    await wrapper.get(testID('runs-account-21')).trigger('click')
    expect(wrapper.get(testID('runs-context-21')).text()).toContain(text)
    expect(wrapper.get(testID('runs-context-21')).text()).toContain('当前有效计数 · 0')
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).toContain(text)
    expect(dialog.text()).not.toContain('建议移出')
  })

  it.each([
    ['timeout', '请求超时'], ['transport_error', '网络连接异常'], ['rate_limited', '请求受到限流'], ['upstream_error', '上游服务异常']
  ])('labels technical errors without recommending an action (%s)', async (reason, message) => {
    api.runs.mockResolvedValue(page([{ ...run, status: 'failed', reason, interval_seconds: 120, failure_threshold: 5 }]))
    const wrapper = await open({ tab: 'runs' })
    expect(wrapper.text()).toContain(message)
    await wrapper.get(testID('runs-account-21')).trigger('click')
    expect(wrapper.get(testID('runs-context-21')).text()).toContain('不触发自动处理')
    expect(wrapper.text()).not.toContain('已达失败门槛')
  })

  it.each([
    { kind: 'pause', message: '已暂停调度', group: 0, destination: 0 },
    { kind: 'move', message: '已移至组 #8', group: 3, destination: 8 }
  ] as const)('allows only takeover for a $kind action and locks the original policy', async ({ kind, message, group, destination }) => {
    const row = { ...action, control_kind: kind, group_id: group, target_group_id: destination }
    const member = { ...target, control_kind: kind, membership: 'removed', target_group_id: destination }
    api.policies.mockResolvedValue(page([{ ...continuous, targets: [member] }]))
    api.actions.mockResolvedValue(page([row]))
    api.action.mockResolvedValue(row)
    api.previewAction.mockResolvedValue({ preview_id: 'takeover', expires_at: far, action: row })
    const wrapper = await open()
    expect(wrapper.get(testID('policy-20')).attributes('disabled')).toBeDefined()
    expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeUndefined()
    await wrapper.get(testID('policy-actions-20')).trigger('click')
    await flushPromises()
    expect(api.actions).toHaveBeenCalledWith(expect.objectContaining({ policy_id: 20 }), expect.any(AbortSignal))
    expect(wrapper.text()).toContain(message)
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).toContain(message)
    expect(dialog.text()).toContain('网关保护已生效')
    expect(dialog.text()).not.toContain('来源组 #0')
    expect(dialog.text()).not.toContain('未授权')
    for (const key of ['authorize-retest', 'authorize-restore', 'retry-sync', 'restore']) {
      expect(dialog.find(testID(key)).exists()).toBe(false)
    }
    await dialog.get(testID('take-over')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="dialog"]').text()).toContain('接管后不再自动复测')
    await wrapper.get(testID('action-confirm')).trigger('click')
    await flushPromises()
    expect(api.actionOp).toHaveBeenCalledWith(row, 'take-over', 'takeover', 'fixture-operation')
  })

  it('keeps a changed control destination out of a takeover confirmation', async () => {
    const row = { ...action, control_kind: 'move' as const, target_group_id: 8 }
    api.action.mockResolvedValue(row)
    api.previewAction.mockResolvedValue({ preview_id: 'stale', expires_at: far, action: { ...row, target_group_id: 9 } })
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('take-over')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('action-confirm')).attributes('disabled')).toBeDefined()
    expect(api.actionOp).not.toHaveBeenCalled()
  })
})

describe('CandyMonitorView', () => {
  it('offers policy creation and emergency stop without a gateway settings editor', async () => {
    const wrapper = await open()
    expect(wrapper.find(testID('settings-edit')).exists()).toBe(false)
    expect(wrapper.text()).not.toContain('高级设置')
    expect(wrapper.get(testID('create')).attributes('disabled')).toBeUndefined()
    expect(wrapper.get(testID('emergency')).attributes('disabled')).toBeUndefined()
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it('loads read-only data, honors account filters, and displays localized settings', async () => {
    const wrapper = await open({ tab: 'runs', account_ids: '7' }, 'en')
    expect(api.runs).toHaveBeenCalledWith({ page: 1, page_size: 10, account_id: 7 }, expect.any(AbortSignal))
    expect(wrapper.text()).toContain('Run history')
    expect(wrapper.text()).not.toMatch(/admin\.candyMonitor|[\u3400-\u9fff]/)
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(api.actionOp).not.toHaveBeenCalled()
    expect(candyEvaluationAPI.create).not.toHaveBeenCalled()
    expect(candyEvaluationAPI.runRound).not.toHaveBeenCalled()
  })

  it('keeps an invalid deep link out of both the form and the list query', async () => {
    const wrapper = await open({ create: '1', account_ids: '5,broken' })
    expect(api.policies).not.toHaveBeenCalled()
    expect(wrapper.find('[name="account_ids"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('有效账号 ID')
  })

  it('allows a draft while stopped, with no automatic authorization or dispatch', async () => {
    api.settings.mockResolvedValue({ ...site, enabled: false, allow_removal: false })
    api.policy.mockResolvedValue({ ...policy, state: 'draft' })
    const wrapper = await open({ create: '1', legacy: '1', account_ids: '7,7' })
    expect(wrapper.get<HTMLInputElement>('[name="account_ids"]').element.value).toBe('7')
    await wrapper.get('[name="name"]').setValue('Demo')
    await wrapper.get('[name="model"]').setValue('gpt-5.4')
    await wrapper.get(testID('preview')).trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledWith(expect.objectContaining({ account_ids: [7], group_id: 0, accept_unknown_cost: false }), expect.any(AbortSignal))
    expect(api.save).not.toHaveBeenCalled()
    const button = wrapper.get(testID('save'))
    await Promise.all([button.trigger('click'), button.trigger('click')])
    await flushPromises()
    expect(api.save).toHaveBeenCalledTimes(1)
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(wrapper.get(testID('enable')).attributes('disabled')).toBeDefined()
  })

  it('uses a fresh preview for activation with a separate one-time operation ID', async () => {
    api.policy.mockResolvedValue({ ...policy, state: 'draft' })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('enable')).trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledWith(config, expect.any(AbortSignal), expect.objectContaining({ id: 10, version: 2 }))
    expect(api.policyOp).not.toHaveBeenCalled()
    await wrapper.get(testID('policy-confirm')).trigger('click')
    await flushPromises()
    expect(api.policyOp).toHaveBeenCalledWith(expect.objectContaining({ version: 2 }), 'enable', 'preview', 'fixture-operation')
    expect(api.policyOp).toHaveBeenCalledTimes(1)
  })

  it.each(['shared', 'isolated'] as const)('keeps removal unavailable in %s mode', async mode => {
    api.settings.mockResolvedValue({ ...site, mode, allow_removal: false })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('arm')).attributes('disabled')).toBeDefined()
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it.each(['shared', 'isolated'] as const)('keeps removal disabled in gateway settings under %s mode', async mode => {
    api.settings.mockResolvedValue({ ...site, mode, allow_removal: false })
    const wrapper = await openGatewaySettings()
    await wrapper.get(testID('settings-edit')).trigger('click')
    expect(wrapper.get(testID('allow_removal')).attributes('disabled')).toBeDefined()
    expect(api.updateSettings).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it('shows the protection reason and does not arm a blocked group', async () => {
    api.preview.mockResolvedValue({ ...snapshot(config), removal_block: 'last_group' })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('arm')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('最后一个有效组')
    expect(wrapper.get(testID('policy-confirm')).attributes('disabled')).toBeDefined()
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it('shows current and retained groups, previews restoration and checks the latest action version', async () => {
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('优先级 12')
    await wrapper.get(testID('restore')).trigger('click')
    await flushPromises()
    expect(api.actionOp).not.toHaveBeenCalled()
    await wrapper.get(testID('action-confirm')).trigger('click')
    await flushPromises()
    expect(api.actionOp).toHaveBeenCalledWith(action, 'restore', 'action-preview', 'fixture-operation')
  })

  it('does not restore a stale action when another administrator changed the membership', async () => {
    api.previewAction.mockResolvedValue({ preview_id: 'changed', expires_at: far, action: { ...action, version: 5, state: 'conflict' } })
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('restore')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('重新预览')
    expect(wrapper.get(testID('action-confirm')).attributes('disabled')).toBeDefined()
    expect(api.actionOp).not.toHaveBeenCalled()
  })

  it('requires an explicit second click to stop a run', async () => {
    const wrapper = await open({ tab: 'runs' })
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('run-cancel')).trigger('click')
    expect(api.cancel).not.toHaveBeenCalled()
    api.run.mockResolvedValue({ ...run, status: 'cancelled' })
    await wrapper.get(testID('run-cancel')).trigger('click')
    await flushPromises()
    expect(api.cancel).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('已取消')
  })

  it.each(['dashboard', 'gateway'])('keeps the emergency action available when site settings cannot be loaded (%s)', async surface => {
    api.settings.mockRejectedValue({ status: 503 })
    api.stop.mockResolvedValue({ ...site, enabled: false, allow_removal: false })
    const wrapper = surface === 'dashboard' ? await open() : await openGatewaySettings()
    if (surface === 'dashboard') expect(wrapper.find(testID('settings-edit')).exists()).toBe(false)
    else expect(wrapper.get(testID('settings-edit')).attributes('disabled')).toBeDefined()
    expect(wrapper.get(testID('emergency')).attributes('disabled')).toBeUndefined()
    await wrapper.get(testID('emergency')).trigger('click')
    expect(api.stop).not.toHaveBeenCalled()
    await wrapper.get(testID('settings-submit')).trigger('click')
    await flushPromises()
    expect(api.stop).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('已提交全站停止')
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it('clears private data immediately on a role change even if the subject ID is unchanged', async () => {
    const wrapper = await open()
    expect(wrapper.text()).toContain('Demo')
    window.dispatchEvent(new StorageEvent('storage', { key: 'auth_user', newValue: JSON.stringify({ id: 45, role: 'user' }) }))
    await flushPromises()
    expect(wrapper.text()).not.toContain('Demo')
    expect(wrapper.text()).toContain('管理员会话已变更')
  })
})

describe('Deleting monitoring policies', () => {
  const standby: MonitorPolicy = {
    ...continuous, id: 30, version: 7, state: 'paused', config: { ...continuous.config, name: 'Standby' }
  }
  const receipt = ({ id, version }: Pick<MonitorPolicy, 'id' | 'version'>) => ({
    id, version: version + 1, deleted: true as const
  })
  const alert = '[role="dialog"] [role="alert"]'
  const status = '.panel-message[role="status"]'
  const check = (wrapper: Awaited<ReturnType<typeof open>>, id: number | 'page') =>
    wrapper.get<HTMLInputElement>(testID('check-' + id))

  beforeEach(() => {
    api.deletePolicy.mockReset().mockImplementation(async row => receipt(row))
  })

  it('reviews only the clicked policy and preserves independent checkboxes on cancellation', async () => {
    api.policies.mockResolvedValue(page([policy, continuous]))
    const wrapper = await open()
    await check(wrapper, 10).setValue(true)
    await wrapper.get(testID('delete-20')).trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).toContain('删除巡检策略')
    expect(dialog.text()).toContain('无法撤销')
    expect(dialog.text()).toContain('账号、分组和历史记录会保留')
    expect(dialog.text()).toContain('其中 1 条正在启用')
    expect(dialog.get('li').text()).toContain('Live')
    expect(dialog.get('li').text()).toContain('#20')
    expect(dialog.text()).not.toContain('Demo')
    expect(api.deletePolicy).not.toHaveBeenCalled()
    await dialog.get('button[aria-label="取消"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(check(wrapper, 10).element.checked).toBe(true)
    expect(wrapper.get(testID('all')).attributes('aria-pressed')).toBe('true')
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.deletePolicy).not.toHaveBeenCalled()
    expect(monitorOperationID).not.toHaveBeenCalled()
  })

  it.each(['pause', 'activate'])('clears the previous card link after %s on an unselected policy followed by deletion', async operation => {
    const active = operation === 'activate'
    const before: MonitorPolicy = { ...continuous, state: active ? 'paused' : 'enabled' }
    const after: MonitorPolicy = { ...continuous, state: active ? 'enabled' : 'paused', version: continuous.version + 1 }
    api.policies.mockResolvedValueOnce(page([policy, before])).mockResolvedValue(page([policy, after]))
    if (active) previewWithSkippedAccount()
    else api.policyOp.mockResolvedValue(after)
    const wrapper = await open()
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expectNoToggleDialog(wrapper)
    expect(wrapper.get(testID('toggle-20')).attributes('aria-pressed')).toBe(String(active))
    if (active) expect(wrapper.get('.panel-message').text()).toContain('#20')
    else expect(wrapper.find('.panel-message').exists()).toBe(false)
    expect(wrapper.get(testID('all')).attributes('aria-pressed')).toBe('true')
    await wrapper.get(testID('delete-20')).trigger('click')
    api.policies.mockResolvedValue(page([policy]))
    await wrapper.get(testID('delete-confirm')).trigger('click')
    await flushPromises()
    expect(wrapper.get('.panel-message').text()).toContain('已删除')
    expect(wrapper.find(testID('card-20')).exists()).toBe(false)
    expect(wrapper.find(testID('locate-policy')).exists()).toBe(false)
    expect(api.policy).not.toHaveBeenCalled()
  })

  it('deletes the active policy at its displayed revision and restores the previous account-filtered history', async () => {
    api.policies.mockResolvedValue(page([policy, continuous]))
    const wrapper = await open({ account_ids: '7' })
    await wrapper.get(testID('select-20')).trigger('click')
    expect(wrapper.get(testID('target-7')).text()).toContain('Account 7')
    await wrapper.get(testID('delete-20')).trigger('click')
    api.policies.mockResolvedValue(page([policy]))
    api.runs.mockResolvedValue(page([{ ...run, policy_id: 20, policy_name: 'Live', status: 'completed', policy_deleted: true }]))
    await wrapper.get(testID('delete-confirm')).trigger('click')
    await flushPromises()
    expect(api.deletePolicy.mock.calls).toEqual([[{ id: 20, version: 2 }, 'fixture-operation']])
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(api.policy).not.toHaveBeenCalled()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.find(testID('card-20')).exists()).toBe(false)
    expect(wrapper.find(testID('clear-policy')).exists()).toBe(false)
    expect(wrapper.find(testID('target-7')).exists()).toBe(false)
    expect(wrapper.get(testID('tab-runs')).attributes('aria-pressed')).toBe('true')
    expect(api.runs).toHaveBeenLastCalledWith({ account_id: 7, page: 1, page_size: 10 }, expect.any(AbortSignal))
    const history = wrapper.get(testID('runs-row-21'))
    expect(history.text()).toContain('策略已删除')
    expect(history.find('.policy-link').exists()).toBe(false)
    expect(history.find(testID('run-21')).exists()).toBe(true)
    expect(wrapper.get(status).text()).toContain('已删除 1 条策略')
  })

  it('retains the selected policy and its applied history filters when deleting another policy', async () => {
    api.policies.mockResolvedValue(page([policy, standby]))
    const wrapper = await open()
    await wrapper.get(testID('policy-runs-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('state-runs')).setValue('running')
    await flushPromises()
    await wrapper.get(testID('delete-30')).trigger('click')
    expect(wrapper.get('[role="dialog"]').text()).not.toContain('正在启用')
    api.policies.mockResolvedValue(page([policy]))
    await wrapper.get(testID('delete-confirm')).trigger('click')
    await flushPromises()
    expect(api.deletePolicy.mock.calls).toEqual([[{ id: 30, version: 7 }, 'fixture-operation']])
    expect(wrapper.get(testID('select-10')).attributes('aria-pressed')).toBe('true')
    expect(wrapper.find(testID('card-30')).exists()).toBe(false)
    expect(wrapper.get<HTMLSelectElement>(testID('state-runs')).element.value).toBe('running')
    expect(api.runs).toHaveBeenLastCalledWith({ policy_id: 10, status: 'running', page: 1, page_size: 10 }, expect.any(AbortSignal))
  })

  it('checks only eligible rows on this page and excludes unresolved actions and incomplete scheduling sync', async () => {
    const protectedRows = [
      { membership: 'removed' }, { membership: 'conflict' }, { sync: 'pending' }, { sync: 'timeout' }
    ].map((change, index) => ({
      ...continuous, id: index + 40, config: { ...continuous.config, name: 'Protected ' + index },
      targets: [target, { ...target, account_id: 8, ...change }]
    }))
    api.policies.mockResolvedValue(page([policy, ...protectedRows, standby]))
    const wrapper = await open()
    expect(wrapper.get(testID('delete-selected')).attributes('disabled')).toBeDefined()
    await check(wrapper, 'page').setValue(true)
    for (const { id } of protectedRows) {
      expect(check(wrapper, id).element.disabled).toBe(true)
      expect(check(wrapper, id).element.checked).toBe(false)
      expect(wrapper.get(testID('delete-' + id)).attributes('disabled')).toBeDefined()
      expect(wrapper.get(testID('delete-' + id)).attributes('title')).toContain('未结处置')
    }
    expect(check(wrapper, 10).element.checked).toBe(true)
    expect(check(wrapper, 30).element.checked).toBe(true)
    expect(wrapper.get('.select-bar [role="status"]').text()).toContain('已选 2 条')
    await wrapper.get(testID('delete-selected')).trigger('click')
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).toContain('删除 2 条巡检策略')
    expect(dialog.text()).toContain('其中 1 条正在启用')
    expect(dialog.text()).not.toContain('Protected')
    expect(api.deletePolicy).not.toHaveBeenCalled()
    api.policies.mockResolvedValue(page(protectedRows))
    await wrapper.get(testID('delete-confirm')).trigger('click')
    await flushPromises()
    expect(api.deletePolicy.mock.calls.map(([row]) => row)).toEqual([{ id: 10, version: 2 }, { id: 30, version: 7 }])
    expect(check(wrapper, 'page').element.disabled).toBe(true)
    expect(wrapper.get(testID('delete-selected')).attributes('disabled')).toBeDefined()
    expect(wrapper.get(status).text()).toContain('已删除 2 条策略')
  })

  it('drops changed and newly protected versions during polling and never restores old checks after paging', async () => {
    vi.useFakeTimers()
    const first = { ...page([policy, continuous, standby]), total: 11 }
    const updated = { ...first, items: [
      { ...policy }, { ...continuous, version: 3 }, { ...standby, targets: [{ ...target, sync: 'pending' }] }
    ] }
    api.policies.mockResolvedValueOnce(first).mockResolvedValue(updated)
    const wrapper = await open()
    await check(wrapper, 'page').setValue(true)
    await vi.advanceTimersByTimeAsync(15000)
    await flushPromises()
    expect(check(wrapper, 10).element.checked).toBe(true)
    expect(check(wrapper, 20).element.checked).toBe(false)
    expect(check(wrapper, 30).element.checked).toBe(false)
    expect(check(wrapper, 'page').element.indeterminate).toBe(true)
    expect(wrapper.get('.select-bar [role="status"]').text()).toContain('已选 1 条')
    api.policies.mockResolvedValueOnce({ ...page([{ ...policy, id: 50 }]), page: 2, total: 11 })
    await wrapper.get(testID('next-policies')).trigger('click')
    await flushPromises()
    expect(check(wrapper, 50).element.checked).toBe(false)
    expect(wrapper.get(testID('delete-selected')).attributes('disabled')).toBeDefined()
    await wrapper.get(testID('prev-policies')).trigger('click')
    await flushPromises()
    expect(check(wrapper, 10).element.checked).toBe(false)
    expect(wrapper.find(testID('uncheck')).exists()).toBe(false)
    expect(api.deletePolicy).not.toHaveBeenCalled()
  })

  async function openBatch(rows: MonitorPolicy[]) {
    api.policies.mockResolvedValue(page(rows))
    const wrapper = await open()
    await check(wrapper, 'page').setValue(true)
    await wrapper.get(testID('delete-selected')).trigger('click')
    return wrapper
  }

  it('allocates one operation per row and replays only the challenged version after verification', async () => {
    const wrapper = await openBatch([policy, standby])
    vi.mocked(monitorOperationID).mockReturnValueOnce('first-operation').mockReturnValueOnce('second-operation')
    api.deletePolicy.mockResolvedValueOnce(receipt(policy)).mockRejectedValueOnce({ status: 403, reason: 'STEP_UP_REQUIRED' })
    await wrapper.get(testID('delete-confirm')).trigger('click')
    await flushPromises()
    const first = [{ id: 10, version: 2 }, 'first-operation']
    const second = [{ id: 30, version: 7 }, 'second-operation']
    expect(api.deletePolicy.mock.calls).toEqual([first, second])
    expect(wrapper.get('[role="dialog"] [role="status"]').text()).toContain('已删除 1 / 2')
    expect(api.policies).toHaveBeenCalledTimes(1)
    api.policies.mockResolvedValue(page([]))
    await wrapper.get('[data-step="yes"]').trigger('click')
    await flushPromises()
    expect(monitorOperationID).toHaveBeenCalledTimes(2)
    expect(api.deletePolicy.mock.calls).toEqual([first, second, second])
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.get(status).text()).toContain('已删除 2 条策略')
    expect(api.policies).toHaveBeenCalledTimes(2)
  })

  it('does not replay the first request or advance the batch after a cancelled verification', async () => {
    const wrapper = await openBatch([policy, standby])
    api.deletePolicy.mockRejectedValueOnce({ status: 403, reason: 'STEP_UP_REQUIRED' })
    await wrapper.get(testID('delete-confirm')).trigger('click')
    await flushPromises()
    await wrapper.get('[data-step="no"]').trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('delete-confirm')).attributes('disabled')).toBeUndefined()
    await wrapper.get('[role="dialog"] button[aria-label="取消"]').trigger('click')
    await flushPromises()
    expect(api.deletePolicy.mock.calls).toEqual([[{ id: 10, version: 2 }, 'fixture-operation']])
    expect(wrapper.find(status).exists()).toBe(false)
    expect(api.policies).toHaveBeenCalledTimes(1)
  })

  it.each([
    { cause: 'timeout', error: { code: 'ECONNABORTED' }, hint: '不会自动重试' },
    { cause: 'changed version', error: { status: 409 }, hint: '配置、授权或成员关系已变化' },
    { cause: 'new control', error: { status: 409, reason: 'CANDY_MONITOR_POLICY_IN_USE' }, hint: '请先处理未结处置' }
  ])('stops on $cause, exposes partial progress and never resends the uncertain row', async ({ error, hint }) => {
    vi.useFakeTimers()
    const wrapper = await openBatch([policy, continuous, standby])
    api.deletePolicy.mockResolvedValueOnce(receipt(policy)).mockRejectedValueOnce({ ...error, message: 'private details' })
    await wrapper.get(testID('delete-confirm')).trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    const rows = dialog.findAll('li')
    expect(rows[0].text()).toContain('已删除')
    expect(rows[1].text()).toContain('待核对')
    expect(rows[2].text()).toContain('未提交')
    expect(dialog.text()).toContain('已删除 1 / 3')
    expect(dialog.text()).not.toContain('private details')
    expect(wrapper.get(alert).text()).toContain(hint)
    expect(dialog.find(testID('delete-confirm')).exists()).toBe(false)
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.policies).toHaveBeenCalledTimes(1)
    api.policies.mockResolvedValue(page([continuous, standby]))
    await dialog.get('button[aria-label="关闭"]').trigger('click')
    await flushPromises()
    expect(api.policies).toHaveBeenCalledTimes(2)
    expect(wrapper.find(testID('card-10')).exists()).toBe(false)
    expect(wrapper.find(testID('card-20')).exists()).toBe(true)
    expect(wrapper.find(testID('card-30')).exists()).toBe(true)
    expect(wrapper.get(status).text()).toContain('本次删除已停止')
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.deletePolicy.mock.calls.map(([row]) => row.id)).toEqual([10, 20])
    expect(monitorOperationID).toHaveBeenCalledTimes(2)
  })

  it('serializes deletions, ignores double confirmation and pauses polling for the entire write', async () => {
    vi.useFakeTimers()
    const wrapper = await openBatch([policy, standby])
    let finish!: (value: ReturnType<typeof receipt>) => void
    api.deletePolicy.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const confirm = wrapper.get(testID('delete-confirm'))
    await Promise.all([confirm.trigger('click'), confirm.trigger('click')])
    await flushPromises()
    expect(api.deletePolicy).toHaveBeenCalledTimes(1)
    expect(wrapper.get(testID('delete-confirm')).attributes('disabled')).toBeDefined()
    expect(wrapper.find('[role="dialog"] .modal-header button').exists()).toBe(false)
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }))
    const unload = new Event('beforeunload', { cancelable: true })
    window.dispatchEvent(unload)
    expect(unload.defaultPrevented).toBe(true)
    await vi.advanceTimersByTimeAsync(45000)
    expect(wrapper.get('[role="dialog"]').text()).toContain('删除中')
    expect(api.deletePolicy.mock.calls.map(([row]) => row.id)).toEqual([10])
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.runs).toHaveBeenCalledTimes(1)
    expect(api.settings).toHaveBeenCalledTimes(1)
    api.policies.mockResolvedValue(page([]))
    finish(receipt(policy))
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(api.policies).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(15000)
    expect(api.policies).toHaveBeenCalledTimes(3)
    expect(api.deletePolicy.mock.calls.map(([row]) => row.id)).toEqual([10, 30])
  })

  it('abandons the remaining batch after an administrator change during a slow deletion', async () => {
    const wrapper = await openBatch([policy, standby])
    let finish!: (value: ReturnType<typeof receipt>) => void
    api.deletePolicy.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await wrapper.get(testID('delete-confirm')).trigger('click')
    expect(api.deletePolicy).toHaveBeenCalledTimes(1)
    auth.user.id = 46
    await flushPromises()
    finish(receipt(policy))
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('管理员会话已变更')
    expect(wrapper.text()).not.toContain('Standby')
    expect(api.deletePolicy).toHaveBeenCalledTimes(1)
    expect(api.policies).toHaveBeenCalledTimes(1)
  })

  it('returns to the last nonempty page after deleting the final row, retaining the group filter', async () => {
    const first = page(Array.from({ length: 10 }, (_, index) => ({ ...policy, id: 100 + index })))
    api.policies.mockResolvedValueOnce({ ...first, total: 11 })
      .mockResolvedValueOnce({ ...page([standby]), page: 2, total: 11 })
      .mockResolvedValueOnce({ ...page([]), page: 2, total: 10 })
      .mockResolvedValue(first)
    const wrapper = await open({ group_id: '3' })
    await wrapper.get(testID('next-policies')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('delete-30')).trigger('click')
    await wrapper.get(testID('delete-confirm')).trigger('click')
    await flushPromises()
    expect(api.deletePolicy).toHaveBeenCalledTimes(1)
    expect(api.policies.mock.calls.map(([filter]) => filter)).toEqual(
      [1, 2, 2, 1].map(number => ({ group_id: 3, page: number, page_size: 10 }))
    )
    expect(wrapper.find(testID('card-30')).exists()).toBe(false)
    expect(wrapper.find(testID('card-100')).exists()).toBe(true)
    expect(wrapper.find(testID('next-policies')).exists()).toBe(false)
    expect(wrapper.get(status).text()).toContain('已删除 1 条策略')
  })
})

describe('Monitor dialog safety and updates', () => {
  it('isolates legacy grants and budgets from the interval scheduler in gateway settings', async () => {
    const wrapper = await openGatewaySettings()
    expect(wrapper.get(testID('settings-edit')).text()).toBe('站点设置')
    expect(wrapper.text()).not.toContain('高级设置')
    expect(wrapper.get('details').text()).not.toMatch(/并发上限|运行中|未结处置/)
    await wrapper.get(testID('settings-edit')).trigger('click')
    const standard = wrapper.get(testID('settings-site'))
    const old = wrapper.get(testID('settings-legacy'))
    expect(standard.find(testID('enabled')).exists()).toBe(true)
    expect(standard.find('[name="concurrency"]').exists()).toBe(true)
    expect(standard.text()).not.toMatch(/次数|调用上限|预算|预留/)
    expect(old.element.tagName).toBe('DETAILS')
    expect(old.attributes('open')).toBeUndefined()
    await old.get('summary').trigger('click')
    expect(old.text()).toContain('仅用于旧版策略')
    expect(old.find('[name="daily_budget"]').exists()).toBe(true)
    expect(old.find('[name="account_budget"]').exists()).toBe(true)
    expect(old.find(testID('allow_auto_restore')).exists()).toBe(true)
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it('saves the exact site revision with dependent switches cleared when monitoring is disabled', async () => {
    api.settings.mockResolvedValue({ ...site, allow_auto_restore: true })
    api.updateSettings.mockResolvedValue({ ...site, enabled: false, allow_removal: false })
    const wrapper = await openGatewaySettings()
    await wrapper.get(testID('settings-edit')).trigger('click')
    await wrapper.get(testID('enabled')).trigger('click')
    expect(wrapper.get(testID('allow_removal')).attributes('aria-checked')).toBe('false')
    expect(wrapper.get(testID('allow_auto_restore')).attributes('disabled')).toBeDefined()
    await wrapper.get('[name="account_budget"]').setValue('101')
    expect(wrapper.get(testID('settings-submit')).attributes('disabled')).toBeDefined()
    await wrapper.get('[name="account_budget"]').setValue('8')
    await wrapper.get(testID('settings-submit')).trigger('click')
    await flushPromises()
    expect(api.updateSettings).toHaveBeenCalledWith(expect.objectContaining({
      version: 8, enabled: false, allow_removal: false, allow_auto_restore: false
    }), 'fixture-operation')
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it('expands a whole-group selection only for the preview and stores its exact snapshot', async () => {
    api.preview.mockImplementation(async input => snapshot({ ...input, account_ids: [7] }))
    const wrapper = await open({ create: '1', legacy: '1', group_id: '3' })
    expect(wrapper.get<HTMLInputElement>('[name="whole_group"]').element.checked).toBe(true)
    expect(wrapper.get('[name="account_ids"]').attributes('disabled')).toBeDefined()
    await wrapper.get('[name="name"]').setValue('Demo')
    await wrapper.get('[name="model"]').setValue('gpt-5.4')
    await wrapper.get('[name="accept_unknown_cost"]').setValue(true)
    await wrapper.get(testID('preview')).trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledWith(expect.objectContaining({ group_id: 3, account_ids: [] }), expect.any(AbortSignal))
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    expect(api.save).toHaveBeenCalledWith(expect.objectContaining({ config, preview_id: 'preview' }), undefined, 'fixture-operation')
  })

  it('discards an obsolete list even if the client ignores cancellation', async () => {
    let finish!: (value: ReturnType<typeof page<MonitorPolicy>>) => void
    api.policies.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const wrapper = await open()
    const signal = api.policies.mock.calls[0][1]!
    await wrapper.get(testID('tab-runs')).trigger('click')
    await flushPromises()
    expect(signal.aborted).toBe(false)
    api.policies.mockResolvedValue(page([continuous]))
    await wrapper.get(testID('state-policies')).setValue('enabled')
    await flushPromises()
    expect(signal.aborted).toBe(true)
    finish(page([policy]))
    await flushPromises()
    expect(wrapper.find(testID('policy-10')).exists()).toBe(false)
    expect(wrapper.find(testID('policy-20')).exists()).toBe(true)
    expect(wrapper.find(testID('run-21')).exists()).toBe(true)
  })

  it('blocks expired previews before enabling and never falls back to a blank approval', async () => {
    api.preview.mockResolvedValue({ ...snapshot(config), expires_at: '2000-01-01T00:00:00Z' })
    api.policy.mockResolvedValue({ ...policy, state: 'paused' })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('enable')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('预览已过期')
    expect(wrapper.find(testID('policy-confirm')).exists()).toBe(false)
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it('keeps trials separate from evidence and requires a second explicit click', async () => {
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('once')).trigger('click')
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('试跑不会累积移出证据')
    const confirm = wrapper.get(testID('policy-confirm'))
    await Promise.all([confirm.trigger('click'), confirm.trigger('click')])
    await flushPromises()
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expect(api.policyOp).toHaveBeenCalledWith(policy, 'observe-once', undefined, 'fixture-operation')
    expect(api.runs).toHaveBeenCalledWith(expect.objectContaining({ policy_id: policy.id }), expect.any(AbortSignal))
  })

  it('does not resend an operation after a timeout or expose upstream errors', async () => {
    api.policyOp.mockRejectedValueOnce({ message: 'Sensitive upstream text' })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('once')).trigger('click')
    await wrapper.get(testID('policy-confirm')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('尚未确认操作结果')
    expect(wrapper.text()).not.toContain('Sensitive upstream text')
    expect(wrapper.get(testID('policy-confirm')).attributes('disabled')).toBeDefined()
    expect(api.policyOp).toHaveBeenCalledTimes(1)
  })

  it('does not submit a stale preview when a second tab changes the token before the click', async () => {
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('arm')).trigger('click')
    await flushPromises()
    localStorage.setItem('auth_token', fixtureToken(46))
    localStorage.setItem('auth_user', JSON.stringify({ id: 46, role: 'admin' }))
    await wrapper.get(testID('policy-confirm')).trigger('click')
    await flushPromises()
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(wrapper.text()).toContain('管理员会话已变更')
  })

  it.each(['authorize-retest','authorize-restore','take-over'] as const)('checks the action preview for %s', async op => {
    const entry = op === 'authorize-restore' ? { ...action, retest_until: far } : action
    api.settings.mockResolvedValue({ ...site, allow_auto_restore: true })
    api.action.mockResolvedValue(entry)
    api.previewAction.mockResolvedValue({ preview_id: 'fresh', expires_at: far, action: entry })
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    await wrapper.get(testID(op)).trigger('click')
    await flushPromises()
    expect(api.previewAction).toHaveBeenCalledWith(32, expect.any(AbortSignal))
    expect(api.actionOp).not.toHaveBeenCalled()
    await wrapper.get(testID('action-confirm')).trigger('click')
    await flushPromises()
    expect(api.actionOp).toHaveBeenCalledWith(entry, op, 'fresh', 'fixture-operation')
  })
})

describe('Single-target approval and step-up', () => {
  it('allows observation for a multi-account policy but does not offer removal approval', async () => {
    api.policy.mockResolvedValue({ ...policy, config: { ...config, account_ids: [7,8] } })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('arm')).attributes('disabled')).toBeDefined()
    expect(wrapper.get(testID('once')).attributes('disabled')).toBeUndefined()
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  async function startRemoval() {
    api.policyOp.mockRejectedValueOnce({ status: 403, reason: 'STEP_UP_REQUIRED' })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('arm')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('policy-confirm')).trigger('click')
    await flushPromises()
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    return wrapper
  }

  it('reuses the original operation ID and reviewed preview after administrator verification', async () => {
    const wrapper = await startRemoval()
    await wrapper.get('[data-step="yes"]').trigger('click')
    await flushPromises()
    expect(api.policyOp).toHaveBeenCalledTimes(2)
    expect(monitorOperationID).toHaveBeenCalledTimes(1)
    expect(api.policyOp.mock.calls[1]).toEqual(api.policyOp.mock.calls[0])
    expect(api.policyOp.mock.calls[1]).toEqual([policy, 'arm-removal', 'preview', 'fixture-operation'])
  })

  it('refuses to replay an expired preview after verification', async () => {
    const wrapper = await startRemoval()
    vi.spyOn(Date, 'now').mockReturnValue(Date.parse(far) + 1)
    await wrapper.get('[data-step="yes"]').trigger('click')
    await flushPromises()
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('重新预览')
  })

  it('does not replay a cancelled verification', async () => {
    const wrapper = await startRemoval()
    await wrapper.get('[data-step="no"]').trigger('click')
    await flushPromises()
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expect(wrapper.find('[data-step="yes"]').exists()).toBe(false)
  })

  it('blocks an account switch while verification is open', async () => {
    const wrapper = await startRemoval()
    localStorage.setItem('auth_user', JSON.stringify({ id: 48, role: 'admin' }))
    localStorage.setItem('auth_token', fixtureToken(48))
    await wrapper.get('[data-step="yes"]').trigger('click')
    await flushPromises()
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expect(wrapper.text()).toContain('管理员会话已变更')
  })
})

describe('Action conflict and evidence details', () => {
  it('only offers takeover for a redacted conflict, without inferring a missing identity', async () => {
    const shared = { ...action, state: 'conflict' as const, sync: 'pending', policy_name: '', evidence_run_ids: [], can_restore: false }
    api.actions.mockResolvedValue(page([shared]))
    api.action.mockResolvedValue(shared)
    api.previewAction.mockResolvedValue({ preview_id: 'expired-owner', expires_at: far, action: shared })
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('card-10')).text()).toContain('Demo')
    expect(wrapper.get('.history-panel').text()).not.toContain('Demo')
    expect(wrapper.get(testID('actions-row-32')).find('.policy-link').exists()).toBe(false)
    expect(wrapper.get('[role="dialog"]').text()).not.toContain('Demo')
    for (const key of ['retry-sync','authorize-retest','restore','authorize-restore']) {
      expect(wrapper.find(testID(key)).exists()).toBe(false)
    }
    await wrapper.get(testID('take-over')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('action-confirm')).trigger('click')
    await flushPromises()
    expect(api.actionOp).toHaveBeenCalledWith(shared, 'take-over', 'expired-owner', 'fixture-operation')
  })

  it('does not present capacity figures from a saved policy as a live preview', async () => {
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toContain('合格替代')
    await wrapper.get(testID('arm')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('合格替代 2 个')
  })

  it('does not authorize retesting with a different policy member', async () => {
    api.policy.mockResolvedValue({ ...policy, config: { ...config, account_ids: [9] } })
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('authorize-retest')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('action-confirm')).attributes('disabled')).toBeDefined()
    expect(wrapper.text()).toContain('重新预览')
    expect(api.actionOp).not.toHaveBeenCalled()
  })
})

describe('Scheduling sync and site permissions', () => {
  it.each(['pending', 'snapshot', 'timeout'])('keeps restoration blocked while sync is %s', async sync => {
    api.action.mockResolvedValue({ ...action, sync })
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('同步确认前不能授权')
    expect(wrapper.find(testID('authorize-retest')).exists()).toBe(false)
    expect(wrapper.find(testID('restore')).exists()).toBe(false)
    await wrapper.get(testID('retry-sync')).trigger('click')
    await wrapper.get(testID('action-confirm')).trigger('click')
    await flushPromises()
    expect(api.actionOp).toHaveBeenCalledWith(expect.objectContaining({ id: 32 }), 'retry-sync', undefined, 'fixture-operation')
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it('warns that changes revoke approvals, and an unchanged site configuration cannot be resubmitted', async () => {
    const wrapper = await openGatewaySettings()
    await wrapper.get(testID('settings-edit')).trigger('click')
    expect(wrapper.text()).toContain('暂停全部已启用策略并撤销授权')
    expect(wrapper.get(testID('settings-submit')).attributes('disabled')).toBeDefined()
    await wrapper.get('[name="daily_budget"]').setValue('70')
    expect(wrapper.get(testID('settings-submit')).attributes('disabled')).toBeUndefined()
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it('permits manual restoration with eligible evidence after emergency stop without allowing new retests', async () => {
    api.settings.mockResolvedValue({ ...site, enabled: false, allow_removal: false })
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    expect(wrapper.find(testID('authorize-retest')).exists()).toBe(false)
    expect(wrapper.find(testID('restore')).exists()).toBe(true)
  })
})

describe('Session changes while monitoring', () => {
  it.each([
    { id: 46 }, { role: 'user' }, { status: 'disabled' }, { deleted_at: at }
  ])('hides the current list and details when Pinia changes in this tab (%o)', async change => {
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('Account 7')
    auth.user = { ...auth.user, ...change }
    await flushPromises()
    expect(wrapper.text()).toContain('管理员会话已变更')
    expect(wrapper.text()).not.toContain('Account 7')
    expect(wrapper.text()).not.toContain('Demo')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it.each([{ status: 'disabled' }, { deleted_at: at }])('closes open details when another tab reports %o', async change => {
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    window.dispatchEvent(new StorageEvent('storage', { key: 'auth_user', newValue: JSON.stringify({ ...admin, ...change }) }))
    await flushPromises()
    expect(wrapper.text()).toContain('管理员会话已变更')
    expect(wrapper.text()).not.toContain('Account 7')
  })

  it('aborts a pending details request on logout and discards any late response', async () => {
    let finish!: (value: MonitorPolicy) => void
    api.policy.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    const signal = api.policy.mock.calls[0][1]!
    auth.isAuthenticated = false
    expect(signal.aborted).toBe(true)
    finish(policy)
    await flushPromises()
    expect(wrapper.text()).not.toContain('Account 7')
    expect(wrapper.text()).not.toContain('Demo')
    expect(wrapper.text()).toContain('管理员会话已变更')
  })
})

describe('Policy preview eligibility', () => {
  it('includes the existing revision in the preview for an edit', async () => {
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('policy-edit')).trigger('click')
    await flushPromises()
    await wrapper.get('[name="name"]').setValue('Revised')
    await wrapper.get(testID('preview')).trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledWith({ ...config, name: 'Revised' }, expect.any(AbortSignal), policy)
    expect(api.save).not.toHaveBeenCalled()
  })

  it('requires all reviewed accounts to be eligible for activation', async () => {
    const plan = { ...config, account_ids: [7, 8] }
    const targets = [target, { ...target, account_id: 8, eligible: false }]
    api.policy.mockResolvedValue({ ...policy, state: 'draft', config: plan, targets })
    api.preview.mockResolvedValue({ ...snapshot(plan), targets })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('enable')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('请缩小范围')
    expect(wrapper.get(testID('policy-confirm')).attributes('disabled')).toBeDefined()
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it('requires a feasible cycle within the preview window', async () => {
    api.policy.mockResolvedValue({ ...policy, state: 'draft' })
    api.preview.mockResolvedValue({ ...snapshot(config), estimated_7d: 0 })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('enable')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('请调整预算')
    expect(wrapper.get(testID('policy-confirm')).attributes('disabled')).toBeDefined()
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it.each(['disabled', 'fleet_unconfirmed'])('honors a more recent %s warning in an activation preview', async warning => {
    api.policy.mockResolvedValue({ ...policy, state: 'draft' })
    api.preview.mockResolvedValue({ ...snapshot(config), warnings: [warning] })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('enable')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('policy-confirm')).attributes('disabled')).toBeDefined()
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it('requires the earliest removal decision to fit the remaining approval window', async () => {
    api.policy.mockResolvedValue({ ...policy, expires_at: new Date(Date.now() + 3600000).toISOString() })
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('arm')).trigger('click')
    await flushPromises()
    expect(api.preview).toHaveBeenCalledWith(config, expect.any(AbortSignal), expect.objectContaining({ id: 10, version: 2 }))
    expect(wrapper.text()).toContain('无法完成连续三个周期')
    expect(wrapper.get(testID('policy-confirm')).attributes('disabled')).toBeDefined()
    expect(api.policyOp).not.toHaveBeenCalled()
  })
})

describe('Site compatibility and group safeguards', () => {
  const unconfirmed = { ...site, fleet_ready: false, guard_ready: false, guard_reason: 'fleet_unconfirmed' }

  it('explains a site-wide block once without covering the last account warning on every paused policy', async () => {
    api.settings.mockResolvedValue({ ...unconfirmed, enabled: false })
    const paused: MonitorPolicy = { ...continuous, state: 'paused', targets: [{ ...target, reason: 'emergency_stop' }] }
    api.policies.mockResolvedValue(page([paused, { ...paused, id: 21, config: { ...paused.config, name: 'Backup' } }]))
    const wrapper = await open()
    expect(wrapper.text().match(/尚未确认所有服务实例/g)).toHaveLength(1)
    for (const id of [20, 21]) {
      const row = wrapper.get(testID('card-' + id))
      expect(row.text()).toContain('站点已执行紧急停止')
      expect(row.text()).not.toContain('尚未确认所有服务实例')
      const toggle = row.get(testID('toggle-' + id))
      expect(toggle.attributes('disabled')).toBeDefined()
      expect(toggle.attributes('aria-description')).toContain('尚未确认所有服务实例')
      expect(toggle.attributes('title')).toBe(toggle.attributes('aria-description'))
    }
  })

  it('blocks first activation on an unconfirmed fleet', async () => {
    api.settings.mockResolvedValue({ ...unconfirmed, enabled: false, allow_removal: false })
    const wrapper = await openGatewaySettings()
    expect(wrapper.text()).toContain('尚未确认所有服务实例')
    await wrapper.get(testID('settings-edit')).trigger('click')
    expect(wrapper.get(testID('enabled')).attributes('disabled')).toBeDefined()
    expect(wrapper.get(testID('allow_removal')).attributes('disabled')).toBeDefined()
    expect(wrapper.get(testID('settings-submit')).attributes('disabled')).toBeDefined()
  })

  it('keeps emergency stop available on the dashboard when compatibility is no longer confirmed', async () => {
    api.settings.mockResolvedValue({ ...unconfirmed, allow_auto_restore: true })
    const wrapper = await open()
    expect(wrapper.get(testID('emergency')).attributes('disabled')).toBeUndefined()
    expect(wrapper.find(testID('settings-edit')).exists()).toBe(false)
  })

  it('allows shutdown in gateway settings when compatibility is no longer confirmed', async () => {
    const disabled = { ...unconfirmed, enabled: false, allow_removal: false }
    api.settings.mockResolvedValue({ ...unconfirmed, allow_auto_restore: true })
    api.updateSettings.mockResolvedValue(disabled)
    const wrapper = await openGatewaySettings()
    expect(wrapper.get(testID('emergency')).attributes('disabled')).toBeUndefined()
    await wrapper.get(testID('settings-edit')).trigger('click')
    expect(wrapper.get('[role="dialog"]').text().match(/尚未确认所有服务实例/g)).toHaveLength(1)
    await wrapper.get('[name="daily_budget"]').setValue('120')
    expect(wrapper.get(testID('settings-submit')).attributes('disabled')).toBeDefined()
    expect(wrapper.get(testID('enabled')).attributes('disabled')).toBeUndefined()
    await wrapper.get(testID('enabled')).trigger('click')
    expect(wrapper.get(testID('enabled')).attributes('disabled')).toBeDefined()
    await wrapper.get(testID('settings-submit')).trigger('click')
    await flushPromises()
    expect(api.updateSettings).toHaveBeenCalledWith(expect.objectContaining({
      enabled: false, allow_removal: false, allow_auto_restore: false
    }), 'fixture-operation')
  })

  it('blocks new authorizations while keeping pause and disarm available', async () => {
    const armed = { ...policy, removal_until: far }
    api.settings.mockResolvedValue(unconfirmed)
    api.policy.mockResolvedValue(armed)
    const wrapper = await open()
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('once')).attributes('disabled')).toBeDefined()
    expect(wrapper.get(testID('pause')).attributes('disabled')).toBeUndefined()
    await wrapper.get(testID('disarm')).trigger('click')
    expect(wrapper.text()).toContain('观察沿用原计划时点')
    expect(wrapper.text()).toContain('系统将暂停策略')
    await wrapper.get(testID('policy-confirm')).trigger('click')
    await flushPromises()
    expect(api.policyOp).toHaveBeenCalledWith(armed, 'disarm-removal', undefined, 'fixture-operation')
    api.policy.mockResolvedValue({ ...policy, state: 'paused' })
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('enable')).attributes('disabled')).toBeDefined()
    expect(api.preview).not.toHaveBeenCalled()
  })

  it('permits observation after the fleet is confirmed without a protected group', async () => {
    api.settings.mockResolvedValue({ ...site, guard_ready: false, guard_reason: 'group_not_guarded', allow_removal: false })
    const wrapper = await open()
    expect(wrapper.text()).toContain('全部实例兼容性已确认')
    expect(wrapper.text()).toContain('可继续观察')
    await wrapper.get(testID('policy-10')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('arm')).attributes('disabled')).toBeDefined()
    expect(wrapper.get(testID('once')).attributes('disabled')).toBeUndefined()
  })

  it.each([false, true])('prevents new automatic actions on an unconfirmed fleet (retest active = %s)', async active => {
    api.settings.mockResolvedValue({ ...unconfirmed, guard_ready: true, allow_auto_restore: true })
    api.action.mockResolvedValue({ ...action, retest_until: active ? far : undefined })
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    expect(wrapper.find(testID('authorize-retest')).exists()).toBe(false)
    expect(wrapper.find(testID('authorize-restore')).exists()).toBe(false)
    expect(wrapper.find(testID('revoke-retest')).exists()).toBe(active)
    expect(wrapper.find(testID('take-over')).exists()).toBe(true)
    expect(wrapper.find(testID('restore')).exists()).toBe(true)
  })

  it('keeps site step-up controls outside the parent settings form', async () => {
    api.stop.mockRejectedValueOnce({ status: 403, reason: 'STEP_UP_REQUIRED' })
    const wrapper = mount({
      components: { CandyMonitorSettings },
      template: '<form><CandyMonitorSettings /></form>'
    }, {
      attachTo: document.body,
      global: {
        stubs: { RouterLink: true },
        plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh } })]
      }
    })
    wrappers.push(wrapper)
    await flushPromises()
    await wrapper.get(testID('emergency')).trigger('click')
    document.querySelector<HTMLButtonElement>(testID('settings-submit'))!.click()
    await flushPromises()
    const verify = document.querySelector<HTMLButtonElement>('[data-step="yes"]')
    expect(verify).not.toBeNull()
    expect(verify!.closest('form')).toBeNull()
    document.querySelector<HTMLButtonElement>('[data-step="no"]')!.click()
    await flushPromises()
    expect(api.stop).toHaveBeenCalledTimes(1)
  })
})

describe('Run recommendations at completion and under current approval', () => {
  const finished = { ...run, status: 'completed', reason: 'threshold_met', finished_at: at }

  it.each([
    { origin: 'scheduled', recorded_decision: 'suggest_removal', suggestion: '建议移出' },
    { origin: 'retest', recorded_decision: 'suggest_restore', suggestion: '建议恢复' }
  ] as const)('keeps $origin history visible after the projection is reset', async ({ origin, recorded_decision, suggestion }) => {
    const row = { ...finished, origin, recorded_decision, recorded_streak: 3 }
    api.runs.mockResolvedValue(page([row]))
    api.run.mockResolvedValue(row)
    const wrapper = await open({ tab: 'runs' })
    const recorded = '执行当时 · ' + suggestion + '（3/3）'
    const current = '按当前授权和版本 · 暂无建议（0/3）'
    await wrapper.get(testID('runs-account-21')).trigger('click')
    expect(wrapper.get(testID('runs-context-21')).text()).toContain(recorded)
    expect(wrapper.get(testID('runs-context-21')).text()).toContain(current)
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    const dialog = wrapper.get('[role="dialog"]')
    expect(dialog.text()).toContain(recorded)
    expect(dialog.text()).toContain(current)
    expect(dialog.text()).toContain('历史建议仅供复核')
    expect(dialog.text()).toContain('实际分组变更')
    expect(dialog.text()).not.toMatch(/已移出|已恢复/)
    expect(dialog.find(testID('arm')).exists()).toBe(false)
    expect(dialog.find(testID('restore')).exists()).toBe(false)
    expect(api.previewAction).not.toHaveBeenCalled()
    expect(api.actionOp).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it('shows the historical count separately from the current count in English', async () => {
    const row = { ...finished, recorded_decision: 'none', recorded_streak: 2, reason: 'collecting' }
    api.runs.mockResolvedValue(page([row]))
    api.run.mockResolvedValue(row)
    const wrapper = await open({ tab: 'runs' }, 'en')
    await wrapper.get(testID('runs-account-21')).trigger('click')
    expect(wrapper.get(testID('runs-context-21')).text()).toContain('At the time of the run · No recommendation (2/3)')
    expect(wrapper.get(testID('runs-context-21')).text()).toContain('Under current approval and revision · No recommendation (0/3)')
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="dialog"]').text()).toContain('Historical recommendations are for review only.')
    expect(wrapper.text()).not.toContain('admin.candyMonitor')
  })

  it.each([
    {},
    { recorded_decision: 'removed', recorded_streak: 3 },
    { recorded_decision: 'suggest_restore', recorded_streak: 3 },
    { recorded_decision: 'suggest_removal', recorded_streak: 1 },
    { recorded_decision: 'suggest_removal' },
    { recorded_decision: 'suggest_removal', recorded_streak: 3, origin: 'once' },
    { recorded_decision: 'suggest_removal', recorded_streak: 3, status: 'failed' }
  ] as const)('does not reconstruct a recommendation from a reason or incomplete history (%o)', async extra => {
    const row = { ...finished, ...extra }
    api.runs.mockResolvedValue(page([row]))
    api.run.mockResolvedValue(row)
    const wrapper = await open({ tab: 'runs' })
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).not.toContain('执行当时 ·')
    expect(wrapper.text()).not.toContain('历史建议仅供复核')
    expect(wrapper.get('[role="dialog"]').text()).not.toMatch(/建议移出|建议恢复|已移出|已恢复/)
    expect(api.actionOp).not.toHaveBeenCalled()
  })
})

describe('Capacity in draft previews', () => {
  async function previewCapacity(warnings: string[], reason: string, locale = 'zh') {
    const removal_block = warnings.includes('disabled') ? 'disabled' : reason
    api.preview.mockImplementation(async input => ({
      ...snapshot(input), warnings, removal_block, eligible: 0,
      targets: [{ ...target, eligible: false, reason, removal_block, alternatives: 0 }]
    }))
    const wrapper = await open({ create: '1', legacy: '1', group_id: '3', account_ids: '7' }, locale)
    await wrapper.get('[name="name"]').setValue('Draft')
    await wrapper.get('[name="model"]').setValue('gpt-5.4')
    await wrapper.get(testID('preview')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('save')).attributes('disabled')).toBeUndefined()
    expect(api.updateSettings).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
    return wrapper.get('[role="dialog"]').text()
  }

  it.each([
    { warnings: ['disabled'], prompt: '请先开启站点巡检，再重新预览' },
    { warnings: ['fleet_unconfirmed'], prompt: '请先确认所有服务实例兼容巡检，再重新预览' },
    { warnings: ['fleet_unconfirmed', 'disabled'], prompt: '先确认所有服务实例兼容巡检，开启站点巡检后再重新预览' }
  ])('explains prerequisites for capacity checks with $warnings', async ({ warnings, prompt }) => {
    const text = await previewCapacity(warnings, 'account_busy')
    expect(text).toContain(prompt)
    expect(text).toContain('合格替代数量待核实')
    expect(text).not.toMatch(/账号繁忙|合格替代 0 个|优先保障业务请求/)
  })

  it('distinguishes unverified spare capacity from a busy account in a live preview', async () => {
    const text = await previewCapacity([], 'account_busy')
    expect(text).toContain('暂未核实账号有足够的空闲容量')
    expect(text).toContain('合格替代数量待核实')
    expect(text).not.toMatch(/账号繁忙|合格替代 0 个|请先开启站点巡检/)
  })

  it('keeps a verified zero visible for insufficient alternatives', async () => {
    const text = await previewCapacity([], 'insufficient_alternatives')
    expect(text).toContain('合格替代 0 个')
    expect(text).toContain('组内合格替代账号不足')
    expect(text).not.toContain('合格替代数量待核实')
  })

  it('localizes a disabled-site capacity warning without claiming a measured zero', async () => {
    const text = await previewCapacity(['disabled'], 'account_busy', 'en')
    expect(text).toContain('Enable site monitoring, then preview again.')
    expect(text).toContain('Eligible alternatives not yet verified')
    expect(text).not.toMatch(/Account busy|0 eligible alternatives|admin\.candyMonitor/)
  })
})

describe('Linked monitoring panels', () => {
  const pass = {
    status: 'completed', at, model: continuous.config.model, upstream_model: continuous.config.model, effort: 'medium',
    reason: '', planned: 1, calls: 1, scored: 1, correct: 1, incorrect: 0, failed: 0, ungradable: 0,
    cancelled: 0, dispatch_uncertain: 0, mode: 'random' as const, run_id: 21
  }
  const held = {
    ...target, account_id: 8, name: 'Bravo', membership: 'removed', action_id: 32, control_kind: 'pause' as const,
    streak: 2, last_attempt: { ...pass, run_id: 19, at: '2026-12-20T11:31:00Z' }, last_attempt_origin: 'retest' as const,
    next_due: '2026-12-20T11:33:00Z'
  }
  const mixed: MonitorPolicy = {
    ...continuous, config: { ...continuous.config, failure_action: 'pause' }, group_name: 'Source',
    targets: [
      { ...target, name: 'Alpha', last_attempt: pass, next_due: far },
      held,
      { ...target, name: 'Charlie', account_id: 9, last_attempt: {
        ...pass, status: 'failed', at: '2026-12-20T11:30:00Z', reason: 'timeout',
        correct: 0, scored: 0, failed: 1, run_id: 18
      } }
    ]
  }
  const restriction: MonitorAction = {
    ...action, control_kind: 'pause', account_id: 8, account_name: 'Bravo', policy_state: 'enabled',
    policy_id: 20, policy_name: 'Live', streak: 2, can_restore: false, evidence_run_ids: [12, 13, 14],
    decision: 'none', recovery_run_ids: [16, 19], retest_until: far, auto_restore_until: far
  }

  it.each([
    ['青岚', false], ['青岚 巡检', false], ['青岚 · OAuth 巡检', false], ['华东备用', true]
  ] as const)('keeps the source in the header without a separate row for %s', async (name, showGroup) => {
    api.policies.mockResolvedValue(page([{
      ...continuous, config: { ...continuous.config, name, account_type: 'oauth' }, group_name: '青岚'
    }]))
    const wrapper = await open()
    const card = wrapper.get(testID('card-20'))
    const header = card.get('.identity')
    const scope = header.get('.scope')
    expect(card.findAll('.scope')).toHaveLength(1)
    expect(header.get('.title strong').text()).toBe(name)
    expect(header.get('.title').attributes('aria-describedby')).toBe(scope.attributes('id'))
    expect(scope.attributes('title')).toBe('动态组 · 青岚 · OAuth · 已登记 1')
    expect(scope.find('.source-name').exists()).toBe(showGroup)
    if (showGroup) expect(scope.get('.source-name').text()).toBe('青岚')
    expect(scope.get('.source-type').text()).toBe('OAuth')
    expect(card.find('.schedule .source-name').exists()).toBe(false)
  })

  it('keeps one visible owner and a usable run link when the latest and next IDs match', async () => {
    const name = 'ops-1234567890+patrol@example.com'
    api.policies.mockResolvedValue(page([{ ...continuous, targets: [{ ...target, name, last_attempt: pass, next_due: far }] }]))
    api.run.mockResolvedValue({ ...run, status: 'completed', policy_id: 20, result: pass })
    const wrapper = await open()
    const card = wrapper.get(testID('card-20'))
    expect(card.get('.owner').text()).toBe(name)
    expect(card.findAll('.who')).toHaveLength(0)
    expect(card.get('.latest').text()).toContain('最近 · ' + name)
    expect(card.get('.next').text()).toContain('下次 · ' + name)
    expect(card.get('.next time').attributes('datetime')).toBe(far)
    await card.get('button.latest').trigger('click')
    await flushPromises()
    expect(api.run).toHaveBeenCalledWith(21, expect.any(AbortSignal))
    expect(card.attributes('data-selected')).toBe('false')
    expect(wrapper.get(testID('run-verdict')).text()).toBe('通过')
  })

  it('distinguishes namesakes and their unresolved action even when the visible owner changes', async () => {
    const current = { ...target, name: held.name, last_attempt: pass, next_due: far }
    const pair = { ...mixed, targets: [current, held] }
    api.policies.mockResolvedValue(page([pair]))
    const wrapper = await open()
    const card = wrapper.get(testID('card-20'))
    expect(card.find('.owner').exists()).toBe(false)
    expect(card.get('.latest .account-id').text()).toBe('#7')
    expect(card.get('.next .account-id').text()).toBe('#8')
    expect(card.get(testID('attention-20')).text()).toContain('#8')
    expect(card.get(testID('policy-actions-20')).text()).toContain('未结 1')
    api.policies.mockResolvedValue(page([{ ...pair, state: 'paused' }]))
    await wrapper.get(testID('refresh')).trigger('click')
    await flushPromises()
    expect(card.find('.next').exists()).toBe(false)
    expect(card.get('.owner .account-id').text()).toBe('#7')
    expect(card.get(testID('attention-20')).text()).toContain('#8')
  })

  it('keeps unavailable evidence as text and never claims a scheduled run while paused', async () => {
    api.policies.mockResolvedValue(page([{
      ...continuous, state: 'paused', targets: [{ ...target, last_attempt: { ...pass, run_id: undefined }, next_due: far }]
    }]))
    const wrapper = await open()
    const card = wrapper.get(testID('card-20'))
    expect(card.find('button.latest').exists()).toBe(false)
    expect(card.get('.latest time').attributes('datetime')).toBe(at)
    expect(card.find('.next').exists()).toBe(false)
    await card.get('.latest').trigger('click')
    expect(card.attributes('data-selected')).toBe('true')
    expect(api.run).not.toHaveBeenCalled()
  })

  describe('Draft configuration review', () => {
    const changed = { ...target, name: 'Alpha', reason: 'config_changed', eligible: false }
    const sibling = { ...target, account_id: 8, name: 'Bravo' }
    const draft: MonitorPolicy = { ...mixed, state: 'draft', targets: [changed, sibling] }

    it.each([
      { locale: 'zh', title: '配置已变更，核对 2 个账号', filter: '待核对配置 2', cause: '配置已变化', first: '等待首次检测' },
      { locale: 'en', title: 'Configuration changed · Review 2', filter: 'Check configuration 2', cause: 'Settings changed', first: 'No checks yet' }
    ])('links an untested draft to just the changed accounts in $locale', async ({ locale, title, filter, cause, first }) => {
      api.policies.mockResolvedValue(page([{
        ...draft, targets: [changed, sibling, { ...changed, account_id: 9, name: 'Charlie' }]
      }]))
      const wrapper = await open({}, locale)
      const card = wrapper.get(testID('card-20'))
      const link = card.get(testID('attention-20'))
      expect(link.text()).toContain(title)
      expect(link.text()).not.toMatch(/需关注|to review/)
      expect(card.find(testID('policy-actions-20')).exists()).toBe(false)
      await link.trigger('click')
      expect(card.attributes('data-selected')).toBe('true')
      const review = wrapper.get(testID('targets-review'))
      expect(review.text()).toContain(filter)
      expect(review.attributes('aria-pressed')).toBe('true')
      for (const id of [7, 9]) {
        const row = wrapper.get(testID('target-' + id))
        expect(row.text()).toContain(first)
        expect(row.text()).toContain(cause)
        expect(row.find(testID('target-run-' + id)).exists()).toBe(false)
      }
      expect(wrapper.find(testID('target-8')).exists()).toBe(false)
      await review.trigger('click')
      expect(review.attributes('aria-pressed')).toBe('false')
      expect(wrapper.get(testID('target-8')).text()).toContain('Bravo')
      await wrapper.get(testID('search-targets')).setValue('Bravo')
      await link.trigger('click')
      expect(wrapper.get<HTMLInputElement>(testID('search-targets')).element.value).toBe('')
      expect(wrapper.find(testID('target-8')).exists()).toBe(false)
      expect(wrapper.get(testID('target-9')).text()).toContain('Charlie')
      expect(api.actionOp).not.toHaveBeenCalled()
      expect(api.policyOp).not.toHaveBeenCalled()
    })

    it('does not ask for a configuration review on an unchanged draft', async () => {
      api.policies.mockResolvedValue(page([{ ...draft, targets: [sibling] }]))
      const wrapper = await open()
      expect(wrapper.find(testID('attention-20')).exists()).toBe(false)
      await wrapper.get(testID('select-20')).trigger('click')
      expect(wrapper.get(testID('targets-review')).text()).toContain('只看需关注 0')
    })

    it.each(['enabled', 'paused', 'expired'] as const)('keeps the usual attention filter for a %s policy', async state => {
      api.policies.mockResolvedValue(page([{ ...draft, state }]))
      const wrapper = await open()
      const link = wrapper.get(testID('attention-20'))
      expect(link.text()).toContain('需关注 1')
      await link.trigger('click')
      expect(wrapper.get(testID('targets-review')).text()).toContain('只看需关注 1')
      expect(wrapper.get(testID('target-7')).text()).toContain('配置已变化')
      expect(wrapper.find(testID('target-8')).exists()).toBe(false)
    })

    it.each([
      { issue: '已暂停调度', row: { membership: 'removed', control_kind: 'pause', action_id: 32 }, openAction: true },
      { issue: '已移至组 #8', row: { membership: 'removed', control_kind: 'move', target_group_id: 8, action_id: 32 }, openAction: true },
      { issue: '待人工核对', row: { membership: 'conflict', reason: 'config_changed', eligible: false }, openAction: true },
      { issue: '同步待确认', row: { sync: 'sync_pending' }, openAction: true },
      { issue: '成员关系已变更', row: { reason: 'membership_changed' }, openAction: false },
      { issue: '未通过', row: { last_attempt: { ...pass, correct: 0, incorrect: 1 } }, openAction: false },
      { issue: '请求超时', row: { last_attempt: { ...pass, status: 'failed', reason: 'timeout', correct: 0, scored: 0, failed: 1 } }, openAction: false }
    ] as const)('keeps $issue visible alongside a changed draft account', async ({ issue, row, openAction }) => {
      api.policies.mockResolvedValue(page([{ ...draft, targets: [changed, { ...sibling, ...row }] }]))
      const wrapper = await open()
      const card = wrapper.get(testID('card-20'))
      const link = card.get(testID('attention-20'))
      expect(link.text()).toContain('需关注 2')
      expect(card.find(testID('policy-actions-20')).exists()).toBe(openAction)
      await link.trigger('click')
      expect(wrapper.get(testID('targets-review')).text()).toContain('只看需关注 2')
      expect(wrapper.get(testID('target-7')).text()).toContain('配置已变化')
      expect(wrapper.get(testID('target-8')).text()).toContain(issue)
      if (openAction) {
        expect(card.get(testID('policy-actions-20')).text()).toContain('未结 1')
        await card.get(testID('policy-actions-20')).trigger('click')
        await flushPromises()
        expect(api.actions).toHaveBeenCalledWith(expect.objectContaining({ policy_id: 20, status: 'unresolved' }), expect.any(AbortSignal))
      }
    })

    it.each([
      { history: 'a passed check', row: { last_attempt: pass } },
      { history: 'earlier evidence', row: { last_valid: pass } },
      { history: 'a restored action', row: { membership: 'restored', action_id: 32 } },
      { history: 'a manual override', row: { reason: 'manual_override' } }
    ])('does not describe a draft with $history as untested', async ({ row }) => {
      api.policies.mockResolvedValue(page([{ ...draft, targets: [changed, { ...sibling, ...row }] }]))
      const wrapper = await open()
      const link = wrapper.get(testID('attention-20'))
      expect(link.text()).toContain('需关注 1')
      await link.trigger('click')
      expect(wrapper.get(testID('targets-review')).text()).toContain('只看需关注 1')
      expect(wrapper.find(testID('target-8')).exists()).toBe(false)
    })
  })

  it('keeps the attention reason attached to its account when another account ran later', async () => {
    api.policies.mockResolvedValue(page([{
      ...mixed, targets: [
        { ...target, name: 'Alpha', reason: 'config_changed', eligible: false },
        { ...target, name: 'Charlie', account_id: 9, reason: 'membership_changed', last_attempt: pass }
      ]
    }]))
    const wrapper = await open()
    const card = wrapper.get(testID('card-20'))
    const strip = card.get(testID('attention-20'))
    expect(card.text()).toContain('最近 · Charlie')
    expect(strip.text()).toContain('需关注 2')
    expect(strip.text()).toContain('Alpha')
    expect(strip.get('[title]').attributes('title')).toContain('Alpha · 配置已变化')
    expect(card.text()).not.toContain('成员关系已变更')
    await strip.trigger('click')
    expect(wrapper.get(testID('target-7')).text()).toContain('配置已变化')
    expect(wrapper.get(testID('target-9')).text()).toContain('成员关系已变更')
  })

  it('同组只有一个账号受限时直接标明其名称和原因，不将最近通过归给它', async () => {
    api.policies.mockResolvedValue(page([{
      ...mixed, targets: [mixed.targets[0], {
        ...target, name: 'Charlie', account_id: 9, reason: 'rate_limited', last_attempt: {
          ...pass, status: 'failed', at: '2026-12-20T11:31:59Z', reason: 'rate_limited',
          correct: 0, scored: 0, failed: 1, run_id: 18,
          rate_limit: { kind: 'credit', source: 'http_429' }
        }
      }]
    }]))
    const wrapper = await open()
    const card = wrapper.get(testID('card-20'))
    expect(card.get('.latest').text()).toContain('最近 · Alpha')
    const strip = card.get(testID('attention-20')).text()
    expect(strip).toContain('需关注 1')
    expect(strip).toContain('Charlie')
    expect(strip).toContain('可用余额不足')
    expect(strip).not.toMatch(/最近受限 1|Alpha|通过/)
  })

  it('区分最近受限、当前等待和实际下次巡检，同组通过和未结处置都保留', async () => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date(at))
    const wait_until = '2026-12-20T11:32:02Z'
    const next_due = '2026-12-20T11:34:00Z'
    const limited = {
      ...pass, status: 'failed', at: '2026-12-20T11:31:59Z', reason: 'rate_limited',
      correct: 0, scored: 0, failed: 1, run_id: 18,
      rate_limit: { kind: 'requests' as const, source: 'http_429' as const, reset_at: wait_until }
    }
    api.policies.mockResolvedValue(page([{
      ...mixed, targets: [
        mixed.targets[0], held,
        { ...target, account_id: 9, name: 'Charlie', reason: limited.reason, last_attempt: limited, wait_until, next_due },
        { ...target, account_id: 10, name: 'Delta', last_attempt: { ...limited, run_id: 17 }, next_due }
      ]
    }]))
    const wrapper = await open()
    const card = wrapper.get(testID('card-20'))
    expect(card.get('.latest').text()).toContain('最近 · Alpha')
    expect(card.get('.latest').text()).toContain('通过')
    expect(card.get(testID('policy-actions-20')).text()).toContain('未结 1')
    const strip = card.get(testID('attention-20'))
    expect(strip.text()).toContain('需关注 3')
    expect(strip.text()).toContain('最近受限 2')
    expect(strip.text()).toContain('Bravo')
    await strip.trigger('click')
    const charlie = wrapper.get(testID('target-9'))
    expect(charlie.get('.account-cell time').attributes('datetime')).toBe(wait_until)
    expect(charlie.get('.account-cell').text()).toContain('巡检等待至')
    expect(charlie.get('.account-cell').text()).toContain('下次计划 · ' + formatDateTime(next_due))
    expect(charlie.get('.check-cell').text()).toContain('请求次数受限')
    expect(charlie.get('.decision-cell').text()).not.toContain('限流')
    expect(wrapper.get(testID('target-10')).text()).not.toContain('巡检等待至')
    await charlie.get(testID('expand-9')).trigger('click')
    const details = charlie.get('[data-testid="candy-limit-details"]')
    expect(details.text()).toContain('上游 HTTP 429')
    expect(details.text()).toContain('预计重置')
    await vi.advanceTimersByTimeAsync(2100)
    expect(charlie.text()).not.toMatch(/巡检等待至|已恢复|未通过/)
    expect(details.get('time').attributes('datetime')).toBe(wait_until)
    expect(strip.text()).toContain('最近受限 2')
    expect(api.policies).toHaveBeenCalledTimes(1)
  })

  it('keeps a held account and a timeout visible behind a different account’s latest pass', async () => {
    api.policies.mockResolvedValue(page([mixed]))
    api.action.mockResolvedValue(restriction)
    api.run.mockResolvedValue({ ...run, id: 19, account_id: 8, policy_id: 20, origin: 'retest', status: 'completed', result: held.last_attempt })
    const wrapper = await open()
    const card = wrapper.get(testID('card-20'))
    expect(card.text()).toContain('最近 · Alpha')
    expect(card.text()).toContain('下次 · Bravo')
    expect(card.get(testID('attention-20')).text()).toContain('需关注 2')
    expect(card.get(testID('policy-actions-20')).text()).toContain('未结 1')
    expect(card.get(testID('policy-20')).attributes('disabled')).toBeDefined()
    await card.get(testID('attention-20')).trigger('click')
    expect(wrapper.find(testID('target-7')).exists()).toBe(false)
    const b = wrapper.get(testID('target-8'))
    expect(b.text()).toMatch(/已暂停调度/)
    expect(b.text()).toContain('复测连续通过 2 / 3')
    expect(b.text()).toContain('定向复测')
    const c = wrapper.get(testID('target-9'))
    expect(c.text()).toContain('请求超时')
    expect(c.text()).not.toMatch(/未通过|答错|正确 0/)
    await b.get(testID('target-action-8')).trigger('click')
    await flushPromises()
    expect(api.action).toHaveBeenCalledWith(32, expect.any(AbortSignal))
    expect(wrapper.get(testID('triggerEvidence')).text()).toContain('#14')
    await wrapper.get(testID('recoveryEvidence')).get(testID('evidence-19')).trigger('click')
    await flushPromises()
    expect(api.run).toHaveBeenCalledWith(19, expect.any(AbortSignal))
    expect(wrapper.find(testID('run-next')).exists()).toBe(false)
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(2)
    expect(api.actionOp).not.toHaveBeenCalled()
  })

  it('keeps the selected scope and a filtered second page through polling and a nested visit', async () => {
    vi.useFakeTimers()
    api.policies.mockResolvedValue(page([mixed]))
    api.runs.mockImplementation(async filter => {
      const items = Array.from({ length: 10 }, (_, i) => ({
        ...run, id: 40 - ((filter?.page ?? 1) - 1) * 10 - i, policy_id: 20, account_id: 8,
        policy_name: 'Live', account_name: 'Bravo', status: 'completed'
      }))
      return { items, total: 24, page: filter?.page ?? 1, page_size: 10 }
    })
    api.run.mockImplementation(async id => ({ ...run, status: 'completed', id, policy_id: 20, account_id: 8 }))
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('expand-8')).trigger('click')
    await wrapper.get(testID('tab-runs')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('search-runs')).setValue('Bravo')
    await wrapper.get('form[role="search"][aria-label="运行记录"]').trigger('submit')
    await flushPromises()
    await wrapper.get(testID('next-runs')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('runs-account-27')).trigger('click')
    expect(wrapper.get(testID('runs-context-27')).text()).toContain('复测连续通过 2 / 3')
    const region = wrapper.get(testID('scroll-runs'))
    Object.defineProperty(region.element, 'clientHeight', { value: 240 })
    region.element.scrollTop = 185
    await region.trigger('scroll')
    const expected = { page: 2, page_size: 10, policy_id: 20, account_name: 'Bravo' }
    const before = api.runs.mock.calls.length
    await vi.advanceTimersByTimeAsync(15000)
    expect(api.runs).toHaveBeenCalledTimes(before + 1)
    expect(api.runs).toHaveBeenLastCalledWith(expected, expect.any(AbortSignal))
    expect(wrapper.get(testID('runs-context-27')).text()).toContain('Bravo')
    await wrapper.get(testID('run-27')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('run-next')).trigger('click')
    await flushPromises()
    expect(api.run).toHaveBeenLastCalledWith(26, expect.any(AbortSignal))
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.runs).toHaveBeenCalledTimes(before + 1)
    await wrapper.get('[role="dialog"] button[aria-label="关闭"]').trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('card-20')).attributes('data-selected')).toBe('true')
    expect(wrapper.get(testID('runs-context-27')).text()).toContain('Bravo')
    expect(wrapper.get(testID('scroll-runs')).element.scrollTop).toBe(185)
    await wrapper.get(testID('tab-targets')).trigger('click')
    expect(wrapper.get(testID('expanded-8')).text()).toContain('Bravo')
    await wrapper.get(testID('tab-runs')).trigger('click')
    await flushPromises()
    expect(api.runs).toHaveBeenLastCalledWith(expected, expect.any(AbortSignal))
    expect(wrapper.get(testID('scroll-runs')).element.scrollTop).toBe(185)
    expect(wrapper.find(testID('runs-context-27')).exists()).toBe(true)
  })

  it('does not starve a slow site read or refresh the underlying lists during an action visit', async () => {
    vi.useFakeTimers()
    api.policies.mockResolvedValue(page([mixed]))
    api.action.mockResolvedValue(restriction)
    const wrapper = await open()
    await wrapper.get(testID('attention-20')).trigger('click')
    await wrapper.get(testID('target-action-8')).trigger('click')
    await flushPromises()
    let finish!: (s: MonitorSettings) => void
    api.settings.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await vi.advanceTimersByTimeAsync(15000)
    const signal = api.settings.mock.calls.at(-1)?.[0]
    expect(api.settings).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(15000)
    expect(api.settings).toHaveBeenCalledTimes(2)
    expect(signal?.aborted).toBe(false)
    expect(api.action).toHaveBeenCalledTimes(3)
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.runs).toHaveBeenCalledTimes(1)
    finish({ ...site, fleet_ready: false })
    await flushPromises()
    expect(wrapper.get('[role="dialog"]').text()).toContain('复测条件待核对')
    expect(wrapper.find(testID('retest-progress')).exists()).toBe(false)
    expect(api.actionOp).not.toHaveBeenCalled()
  })

  it('names only the destination verified for the account action', async () => {
    api.policies.mockResolvedValue(page([{
      ...mixed, config: { ...mixed.config, failure_action: 'move', target_group_id: 31 }, target_group_name: 'West',
      targets: [
        { ...held, control_kind: 'move', target_group_id: 31 },
        { ...held, account_id: 9, name: 'Charlie', control_kind: 'move', target_group_id: 55 }
      ]
    }]))
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('expand-8')).trigger('click')
    await wrapper.get(testID('expand-9')).trigger('click')
    expect(wrapper.get(testID('expanded-8')).text()).toMatch(/West\s*#31/)
    expect(wrapper.get(testID('expanded-9')).text()).toContain('#55')
    expect(wrapper.get(testID('expanded-9')).text()).not.toContain('West')
  })

  it('keeps account filters local to a policy and restores them when returning', async () => {
    api.policies.mockResolvedValue(page([mixed, { ...continuous, id: 22, config: { ...continuous.config, name: 'Other' } }]))
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('expand-8')).trigger('click')
    await wrapper.get(testID('history-runs-8')).trigger('click')
    await flushPromises()
    const scoped = { page: 1, page_size: 10, policy_id: 20, account_id: 8 }
    expect(api.runs).toHaveBeenLastCalledWith(scoped, expect.any(AbortSignal))
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('history-actions-8')).trigger('click')
    await flushPromises()
    expect(api.actions).toHaveBeenLastCalledWith(scoped, expect.any(AbortSignal))
    await wrapper.get(testID('policy-runs-22')).trigger('click')
    await flushPromises()
    const other = { page: 1, page_size: 10, policy_id: 22 }
    expect(api.runs).toHaveBeenLastCalledWith(other, expect.any(AbortSignal))
    await wrapper.get(testID('tab-actions')).trigger('click')
    await flushPromises()
    expect(api.actions).toHaveBeenLastCalledWith(other, expect.any(AbortSignal))
    await wrapper.get(testID('policy-runs-20')).trigger('click')
    await flushPromises()
    expect(api.runs).toHaveBeenLastCalledWith(scoped, expect.any(AbortSignal))
    await wrapper.get(testID('tab-actions')).trigger('click')
    await flushPromises()
    expect(api.actions).toHaveBeenLastCalledWith(scoped, expect.any(AbortSignal))
  })

  it('keeps history but does not promise retests or a next run while instances are unconfirmed', async () => {
    api.settings.mockResolvedValue({ ...site, enabled: true, fleet_ready: false })
    api.policies.mockResolvedValue(page([mixed]))
    api.action.mockResolvedValue(restriction)
    const wrapper = await open()
    const card = wrapper.get(testID('card-20'))
    expect(card.text()).toContain('最近 · Alpha')
    expect(card.text()).toContain('等待实例兼容性确认')
    expect(card.text()).not.toContain('下次 · Bravo')
    await card.get(testID('attention-20')).trigger('click')
    const row = wrapper.get(testID('target-8'))
    expect(row.text()).toContain('复测条件待核对')
    expect(row.text()).not.toContain('复测连续通过')
    await row.get(testID('target-action-8')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="dialog"]').text()).toContain('复测条件待核对')
    expect(wrapper.find(testID('retest-progress')).exists()).toBe(false)
    expect(wrapper.get(testID('triggerEvidence')).text()).toContain('#14')
  })

  it('discards late history when switching from A to B and leaves the policy request untouched', async () => {
    api.policies.mockResolvedValue(page([mixed, { ...continuous, id: 22, config: { ...continuous.config, name: 'Other' } }]))
    const wrapper = await open()
    let late!: (result: ReturnType<typeof page<MonitorRun>>) => void
    api.runs.mockReturnValueOnce(new Promise(resolve => { late = resolve }))
    await wrapper.get(testID('policy-runs-20')).trigger('click')
    const signal = api.runs.mock.calls.at(-1)?.[1]
    api.runs.mockResolvedValueOnce(page([{ ...run, id: 23, policy_id: 22, policy_name: 'Other' }]))
    await wrapper.get(testID('policy-runs-22')).trigger('click')
    await flushPromises()
    expect(signal?.aborted).toBe(true)
    late(page([{ ...run, policy_id: 20, policy_name: 'Live' }]))
    await flushPromises()
    expect(wrapper.find(testID('run-21')).exists()).toBe(false)
    expect(wrapper.get(testID('runs-row-23')).text()).toContain('Other')
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.runs).toHaveBeenLastCalledWith({ page: 1, page_size: 10, policy_id: 22 }, expect.any(AbortSignal))
    await wrapper.get(testID('clear-policy')).trigger('click')
    expect(api.runs).toHaveBeenLastCalledWith({ page: 1, page_size: 10 }, expect.any(AbortSignal))
  })

  it('shows an inaccessible site total without inferring restoration or substituting removed', async () => {
    api.settings.mockResolvedValue({ ...site, unresolved: 12 })
    api.actions.mockResolvedValue(page([]))
    const wrapper = await open()
    await wrapper.get(testID('unresolved')).trigger('click')
    await flushPromises()
    expect(api.actions).toHaveBeenLastCalledWith({ page: 1, page_size: 10, status: 'unresolved' }, expect.any(AbortSignal))
    expect(wrapper.get(testID('visible-scope')).text()).toContain('全站共有 12 条未结处置')
    expect(wrapper.get(testID('scroll-actions')).text()).toContain('没有可见的未结处置')
    expect(wrapper.get(testID('scroll-actions')).text()).not.toMatch(/已恢复|全部正常/)
    await wrapper.get(testID('state-actions')).setValue('conflict')
    expect(api.actions).toHaveBeenLastCalledWith(expect.objectContaining({ status: 'conflict' }), expect.any(AbortSignal))
    await wrapper.get(testID('state-actions')).setValue('sync_pending')
    expect(api.actions).toHaveBeenLastCalledWith(expect.objectContaining({ status: 'sync_pending' }), expect.any(AbortSignal))
  })

  it('does not suggest hidden unresolved records when the verified site total is zero', async () => {
    api.settings.mockResolvedValue({ ...site, unresolved: 0 })
    api.actions.mockResolvedValue(page([]))
    const wrapper = await open()
    await wrapper.get(testID('unresolved')).trigger('click')
    await flushPromises()
    const empty = wrapper.get(testID('scroll-actions')).text()
    expect(empty).toContain('没有匹配结果')
    expect(empty).not.toContain('其他管理员')
    expect(wrapper.find(testID('visible-scope')).exists()).toBe(false)
  })


  it('retries one failed panel independently, clearing privileged stale data on denial', async () => {
    api.runs.mockRejectedValueOnce({ status: 503 })
    const wrapper = await open()
    expect(wrapper.get('.history-panel [role="alert"]').text()).toContain('暂时无法读取')
    expect(wrapper.get(testID('card-10')).text()).toContain('Demo')
    await wrapper.get('.history-panel [role="alert"] button').trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('run-21')).exists()).toBe(true)
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.settings).toHaveBeenCalledTimes(1)
    api.policies.mockRejectedValueOnce({ status: 403 })
    await wrapper.get(testID('refresh')).trigger('click')
    await flushPromises()
    expect(wrapper.find(testID('card-10')).exists()).toBe(false)
    expect(wrapper.get('.policy-panel [role="alert"]').text()).toContain('无权')
    expect(wrapper.get(testID('run-21')).exists()).toBe(true)
    await wrapper.get('.policy-panel [role="alert"] button').trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('card-10')).text()).toContain('Demo')
    expect(api.runs).toHaveBeenCalledTimes(3)
  })

  it.each([403, 404, 423])('offers retry in the visible account panel when the policy list is denied (%s)', async status => {
    vi.useFakeTimers()
    api.policies.mockResolvedValue(page([continuous]))
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    expect(wrapper.get(testID('target-7')).text()).toContain('Account 7')
    api.policies.mockRejectedValueOnce({ status })
    await vi.advanceTimersByTimeAsync(15000)
    await flushPromises()
    const pane = wrapper.get('.history-panel.is-mobile')
    expect(pane.text()).not.toContain('Account 7')
    expect(pane.get('[role="alert"]').text()).toContain('重试')
    const reads = api.runs.mock.calls.length
    if (status === 404) {
      api.policies.mockResolvedValueOnce(page([]))
      api.policy.mockResolvedValueOnce(continuous)
    }
    await pane.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(pane.find('[role="alert"]').exists()).toBe(false)
    expect(pane.get(testID('target-7')).text()).toContain('Account 7')
    expect(api.runs).toHaveBeenCalledTimes(reads)
    expect(api.policy).toHaveBeenCalledTimes(status === 404 ? 1 : 0)
  })

  it('keeps draft searches separate from applied status, account, policy and group filters', async () => {
    const wrapper = await open()
    const input = wrapper.get<HTMLInputElement>(testID('search-runs'))
    await input.setValue('Bravo')
    await wrapper.get(testID('state-runs')).setValue('abnormal')
    await flushPromises()
    expect(api.runs).toHaveBeenLastCalledWith({ page: 1, page_size: 10, status: 'abnormal' }, expect.any(AbortSignal))
    expect(input.element.value).toBe('Bravo')
    expect(wrapper.get('.history-panel').text()).toContain('未应用')
    await wrapper.get(testID('filters-runs')).trigger('click')
    await wrapper.get('[name="filter_policy"]').setValue('=123')
    await wrapper.get('[name="filter_group"]').setValue('#5')
    await wrapper.get(testID('apply-runs')).trigger('click')
    await flushPromises()
    expect(api.runs).toHaveBeenLastCalledWith({
      page: 1, page_size: 10, account_name: 'Bravo', policy_name: '123', group_id: 5, status: 'abnormal'
    }, expect.any(AbortSignal))
    await input.setValue('#0')
    await wrapper.get('form[role="search"][aria-label="运行记录"]').trigger('submit')
    expect(wrapper.get('.history-panel [role="alert"]').text()).toContain('正整数')
    expect(api.runs).toHaveBeenCalledTimes(3)
  })

  it('ignores auto-repeated Enter and the second click of a double-click after the first write completes', async () => {
    const row: MonitorPolicy = { ...continuous, state: 'paused' }
    api.policies.mockResolvedValueOnce(page([row])).mockResolvedValue(page([continuous]))
    const wrapper = await open()
    const button = () => wrapper.get(testID('toggle-20'))
    button().element.dispatchEvent(new MouseEvent('click', { detail: 1, bubbles: true }))
    await flushPromises()
    expect(button().attributes('aria-pressed')).toBe('true')
    const key = (repeat: boolean) => new KeyboardEvent('keydown', { key: 'Enter', repeat, cancelable: true })
    expect(button().element.dispatchEvent(key(true))).toBe(false)
    expect(button().element.dispatchEvent(key(false))).toBe(true)
    button().element.dispatchEvent(new MouseEvent('click', { detail: 2, bubbles: true }))
    await flushPromises()
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
  })

  it('keeps the status button across equivalent reads but retires it if its meaning changes mid-gesture', async () => {
    vi.useFakeTimers()
    api.policies.mockResolvedValue(page([continuous]))
    const wrapper = await open()
    const button = () => wrapper.get(testID('toggle-20'))
    const pause = button().element
    await vi.advanceTimersByTimeAsync(15000)
    expect(button().element).toBe(pause)
    api.settings.mockResolvedValue({ ...site, enabled: false, version: site.version + 1 })
    api.policies.mockResolvedValue(page([{ ...continuous, state: 'paused', version: continuous.version + 1 }]))
    await vi.advanceTimersByTimeAsync(15000)
    const start = button().element
    expect(start).not.toBe(pause)
    expect(button().attributes('aria-pressed')).toBe('false')
    api.settings.mockResolvedValue({ ...site, enabled: false, version: site.version + 2 })
    await vi.advanceTimersByTimeAsync(15000)
    expect(button().element).not.toBe(start)
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it('takes a single status click during a quiet refresh and ignores its late paused snapshot', async () => {
    vi.useFakeTimers()
    const row: MonitorPolicy = { ...continuous, state: 'paused' }
    const stale = page([row])
    api.policies.mockResolvedValueOnce(stale)
    const wrapper = await open()
    let finish!: (result: typeof stale) => void
    api.policies.mockReturnValueOnce(new Promise(resolve => { finish = resolve })).mockResolvedValue(page([continuous]))
    await vi.advanceTimersByTimeAsync(15000)
    const signal = api.policies.mock.calls.at(-1)?.[1]
    expect(signal?.aborted).toBe(false)
    const button = wrapper.get(testID('toggle-20'))
    expect(button.attributes('disabled')).toBeUndefined()
    expect(wrapper.get(testID('policy-20')).attributes('disabled')).toBeDefined()
    expect(wrapper.get(testID('check-20')).attributes('disabled')).toBeDefined()
    await button.trigger('click')
    expect(signal?.aborted).toBe(true)
    await flushPromises()
    finish(stale)
    await flushPromises()
    expectNoToggleDialog(wrapper)
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(wrapper.get(testID('toggle-20')).attributes('aria-pressed')).toBe('true')
  })

  it('allows one explicit retry after an activation preview fails, without leaking the error or replaying on a timer', async () => {
    vi.useFakeTimers()
    const row: MonitorPolicy = { ...continuous, state: 'paused' }
    api.policies.mockResolvedValue(page([row]))
    api.previewContinuous.mockRejectedValueOnce({ status: 503, message: 'private backend details' })
    const wrapper = await open()
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expectNoToggleDialog(wrapper)
    expect(wrapper.get(toggleError).text()).toContain('策略预检失败')
    expect(wrapper.text()).not.toContain('private backend details')
    expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeUndefined()
    await vi.advanceTimersByTimeAsync(45000)
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).not.toHaveBeenCalled()
    api.policies.mockResolvedValue(page([continuous]))
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledTimes(2)
    expect(api.previewContinuous).toHaveBeenLastCalledWith(row.config, true, expect.any(AbortSignal), row)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(wrapper.find(toggleError).exists()).toBe(false)
    expect(wrapper.get(testID('toggle-20')).attributes('aria-pressed')).toBe('true')
  })

  it.each(['pause', 'activate'])('blocks an uncertain %s until an explicit refresh succeeds and uses the new revision on retry', async operation => {
    vi.useFakeTimers()
    const activate = operation === 'activate'
    const row: MonitorPolicy = { ...continuous, state: activate ? 'paused' : 'enabled' }
    const write = activate ? api.saveContinuous : api.policyOp
    api.policies.mockResolvedValue(page([row]))
    write.mockRejectedValueOnce({ status: 504, message: 'private backend details' })
    const wrapper = await open()
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expectNoToggleDialog(wrapper)
    expect(wrapper.get(toggleError).text()).toContain('尚未确认操作结果')
    expect(wrapper.text()).not.toContain('private backend details')
    expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeDefined()
    await wrapper.get(testID('toggle-20')).trigger('click')
    await vi.advanceTimersByTimeAsync(45000)
    expect(write).toHaveBeenCalledTimes(1)
    expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeDefined()
    api.policies.mockRejectedValueOnce({ status: 503 })
    await wrapper.get(testID('refresh')).trigger('click')
    await flushPromises()
    expect(wrapper.get(toggleError).text()).toContain('尚未确认操作结果')
    expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeDefined()
    const revised = { ...row, version: row.version + 1 }
    api.policies.mockResolvedValue(page([revised]))
    await wrapper.get(testID('refresh')).trigger('click')
    await flushPromises()
    expect(wrapper.find(toggleError).exists()).toBe(false)
    expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeUndefined()
    expect(write).toHaveBeenCalledTimes(1)
    const result: MonitorPolicy = { ...revised, version: revised.version + 1, state: activate ? 'enabled' : 'paused' }
    write.mockResolvedValueOnce(result)
    api.policies.mockResolvedValue(page([result]))
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expect(write).toHaveBeenCalledTimes(2)
    if (activate) {
      expect(api.previewContinuous).toHaveBeenCalledTimes(2)
      expect(api.saveContinuous).toHaveBeenLastCalledWith(expect.anything(), true, revised, 'fixture-operation')
    } else {
      expect(api.previewContinuous).not.toHaveBeenCalled()
      expect(api.policyOp).toHaveBeenLastCalledWith(revised, 'pause', undefined, 'fixture-operation')
    }
    expect(wrapper.get(testID('toggle-20')).attributes('aria-pressed')).toBe(String(activate))
  })

  it.each(['preview', 'save', 'pause'])('cancelling second-factor verification at %s releases the status button without replaying', async phase => {
    const row: MonitorPolicy = { ...continuous, state: phase === 'pause' ? 'enabled' : 'paused' }
    api.policies.mockResolvedValue(page([row]))
    const challenge = phase === 'pause' ? api.policyOp : phase === 'save' ? api.saveContinuous : api.previewContinuous
    challenge.mockRejectedValueOnce({ status: 403, reason: 'STEP_UP_REQUIRED' })
    const wrapper = await open()
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expectNoToggleDialog(wrapper)
    expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeDefined()
    await wrapper.get('[data-step="no"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-step="yes"]').exists()).toBe(false)
    expect(wrapper.find('.panel-message').exists()).toBe(false)
    expect(wrapper.get(testID('toggle-20')).attributes('aria-pressed')).toBe(String(phase === 'pause'))
    expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeUndefined()
    expect(api.policyOp).toHaveBeenCalledTimes(phase === 'pause' ? 1 : 0)
    expect(api.previewContinuous).toHaveBeenCalledTimes(phase === 'pause' ? 0 : 1)
    expect(api.saveContinuous).toHaveBeenCalledTimes(phase === 'save' ? 1 : 0)
    expect(monitorOperationID).toHaveBeenCalledTimes(1)
  })

  it.each(['preview', 'write'])('prioritises emergency stop over an in-flight activation at %s', async phase => {
    let finish!: () => void
    api.settings.mockResolvedValue({ ...site, enabled: false })
    api.policies.mockResolvedValue(page([{ ...continuous, state: 'paused' }]))
    api.stop.mockResolvedValue({ ...site, version: site.version + 1, enabled: false })
    if (phase === 'preview') {
      api.previewContinuous.mockImplementationOnce(input => new Promise(resolve => {
        finish = () => resolve(snapshot(input))
      }))
    } else {
      api.saveContinuous.mockImplementationOnce(() => new Promise((_, reject) => {
        finish = () => reject({ status: 403, reason: 'STEP_UP_REQUIRED' })
      }))
    }
    const wrapper = await open()
    expect(wrapper.get('.mobile-tip').text()).toContain('开启站点巡检')
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('toggle-20')).attributes('aria-busy')).toBe('true')
    const emergency = wrapper.get(testID('emergency'))
    expect(emergency.element.closest('[inert]')).toBeNull()
    await emergency.trigger('click')
    await flushPromises()
    finish()
    await flushPromises()
    expect(api.previewContinuous.mock.calls[0][2].aborted).toBe(true)
    expect(wrapper.find('[data-step="yes"]').exists()).toBe(false)
    expect(api.stop).not.toHaveBeenCalled()
    await wrapper.get(testID('settings-submit')).trigger('click')
    await flushPromises()
    expect(api.stop).toHaveBeenCalledTimes(1)
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).toHaveBeenCalledTimes(phase === 'write' ? 1 : 0)
    expect(wrapper.find(toggleError).exists()).toBe(phase === 'write')
  })

  it.each(['filtered', 'unavailable'])('keeps a receipt when the changed card is %s after refresh', async mode => {
    api.policies.mockResolvedValue(page([continuous]))
    api.policyOp.mockResolvedValue({ ...continuous, version: 3, state: 'paused' })
    const wrapper = await open()
    if (mode === 'filtered') {
      await wrapper.get(testID('state-policies')).setValue('enabled')
      await flushPromises()
      api.policies.mockResolvedValueOnce(page([]))
    } else api.policies.mockRejectedValueOnce({ status: 503 })
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expect(wrapper.get('.panel-message[role="status"]').text()).toContain('策略 #20 已暂停')
    expect(wrapper.find(testID('locate-policy')).exists()).toBe(mode === 'filtered')
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expectNoToggleDialog(wrapper)
  })

  it.each(['id', 'state'])('rejects a successful pause response with mismatched %s', async mismatch => {
    api.policies.mockResolvedValue(page([continuous]))
    api.policyOp.mockResolvedValueOnce({ ...continuous, id: mismatch === 'id' ? 22 : 20, state: mismatch === 'state' ? 'enabled' : 'paused' })
    const wrapper = await open()
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expectNoToggleDialog(wrapper)
    expect(wrapper.get(toggleError).text()).toContain('配置、授权或成员关系已变化')
    expect(wrapper.get(testID('toggle-20')).attributes('aria-pressed')).toBe('true')
    expect(wrapper.get(testID('toggle-20')).attributes('disabled')).toBeDefined()
    expect(api.policyOp).toHaveBeenCalledTimes(1)
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('protects the settings draft from dismissal and lets the operator keep editing', async () => {
    const wrapper = await openGatewaySettings()
    await wrapper.get(testID('settings-edit')).trigger('click')
    await wrapper.get('[name="concurrency"]').setValue(4)
    await wrapper.get('[role="dialog"] button[aria-label="关闭"]').trigger('click')
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(2)
    const confirm = wrapper.get(testID('discard')).element.closest('[role="dialog"]')!
    confirm.querySelector<HTMLButtonElement>('button')!.click()
    await flushPromises()
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(1)
    expect(wrapper.get<HTMLInputElement>('[name="concurrency"]').element.value).toBe('4')
    await wrapper.get('[role="dialog"] button[aria-label="关闭"]').trigger('click')
    await wrapper.get(testID('discard')).trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it('keeps the policy draft and pauses dashboard reads until the operator confirms dismissal', async () => {
    vi.useFakeTimers()
    api.policies.mockResolvedValue(page([continuous]))
    const wrapper = await open()
    await wrapper.get(testID('policy-20')).trigger('click')
    await flushPromises()
    const interval = wrapper.get<HTMLInputElement>('[name="interval_seconds"]')
    await interval.setValue('47')
    const close = wrapper.get('[role="dialog"] button[aria-label="取消"]')
    await close.trigger('click')
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(2)
    expect(wrapper.get(testID('save')).attributes('disabled')).toBeDefined()
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.settings).toHaveBeenCalledTimes(1)
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.runs).toHaveBeenCalledTimes(1)
    const confirm = wrapper.get(testID('discard')).element.closest('[role="dialog"]')!
    confirm.querySelector<HTMLButtonElement>('button')!.click()
    await flushPromises()
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(1)
    expect(interval.element.value).toBe('47')
    await close.trigger('click')
    await wrapper.get(testID('discard')).trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it('does not open a late second-factor prompt in the gateway settings after a session switch', async () => {
    let reject!: (e: unknown) => void
    api.updateSettings.mockReturnValueOnce(new Promise((_, fail) => { reject = fail }))
    const wrapper = await openGatewaySettings()
    await wrapper.get(testID('settings-edit')).trigger('click')
    await wrapper.get('[name="concurrency"]').setValue(4)
    await wrapper.get(testID('settings-submit')).trigger('click')
    expect(api.updateSettings).toHaveBeenCalledTimes(1)
    auth.user.id = 46
    reject({ status: 403, reason: 'STEP_UP_REQUIRED' })
    await flushPromises()
    expect(wrapper.find('[data-step="yes"]').exists()).toBe(false)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(api.updateSettings).toHaveBeenCalledTimes(1)
  })
})

describe('Policy threshold and scoped notices', () => {
  const alternate: MonitorPolicy = { ...continuous, id: 22, config: { ...continuous.config, name: 'Other' } }
  const paused: MonitorPolicy = { ...continuous, state: 'paused' }
  const message = '.panel-message[role="status"]'

  it('reviews the configured accounts before activation without adding unrelated retests', async () => {
    api.policies.mockResolvedValue(page([{
      ...paused, config: { ...paused.config, group_id: 0, account_ids: [7, 8, 9, 10] },
      targets: [target, { ...target, account_id: 11, name: 'Outside' }]
    }]))
    const wrapper = await open()
    expect(wrapper.get(testID('card-20')).attributes('data-selected')).toBe('false')
    await wrapper.get(testID('select-20')).trigger('click')
    const details = wrapper.get('.target-pane ' + testID('config-20'))
    await details.get('summary').trigger('click')
    expectNoToggleDialog(wrapper)
    const list = details.get(testID('confirm-accounts'))
    expect(list.text()).toContain('4 个账号')
    expect(list.text()).toContain('Account 7 #7 / #8 / #9')
    expect(list.get('summary').text()).toContain('其余 1 个账号')
    await list.get('summary').trigger('click')
    expect(list.get('li').text()).toBe('#10')
    expect(list.text()).not.toMatch(/Outside|#11/)
    expect(wrapper.get(testID('card-20')).attributes('data-selected')).toBe('true')
    await wrapper.get(testID('all')).trigger('click')
    expect(wrapper.get(testID('card-20')).attributes('data-selected')).toBe('false')
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it.each([
    { locale: 'zh', threshold: '连续答错满 5 次', current: '有效连续计数 1 / 5' },
    { locale: 'en', threshold: 'After 5 consecutive wrong answers', current: 'Current streak 1 / 5' }
  ])('distinguishes the configured threshold from the live streak in $locale', async ({ locale, threshold, current }) => {
    api.policies.mockResolvedValue(page([{
      ...continuous, config: { ...continuous.config, failure_action: 'pause', failure_threshold: 5 },
      targets: [{ ...target, streak: 1 }]
    }]))
    const wrapper = await open({}, locale)
    expect(wrapper.get(testID('card-20')).attributes('data-selected')).toBe('false')
    await wrapper.get(testID('select-20')).trigger('click')
    const disclosure = wrapper.get('.target-pane ' + testID('config-20'))
    expect(disclosure.attributes('open')).toBeUndefined()
    await disclosure.get('summary').trigger('click')
    expect(disclosure.text()).toContain(threshold)
    expect(wrapper.get(testID('card-20')).attributes('data-selected')).toBe('true')
    expect(wrapper.get(testID('target-7')).text()).toContain(current)
    expect(wrapper.get(testID('target-7')).text()).not.toContain(threshold)
  })

  it('identifies the newly saved policy even when the editor selects its scope, then clears the message for another selection', async () => {
    api.policies.mockResolvedValueOnce(page([alternate])).mockResolvedValue(page([paused, alternate]))
    api.policy.mockResolvedValue(paused)
    const wrapper = await open({ create: '1', group_id: '3' })
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('card-20')).attributes('data-selected')).toBe('true')
    expect(wrapper.get(testID('tab-policies')).attributes('aria-pressed')).toBe('true')
    expect(wrapper.find('.policy-panel.is-mobile').exists()).toBe(true)
    expect(wrapper.find(testID('locate-policy')).exists()).toBe(false)
    expect(wrapper.get(message).text()).toMatch(/策略\s*#20\b/)
    expect(wrapper.get(message).text()).toContain('已保存')
    await wrapper.get(testID('select-22')).trigger('click')
    expect(wrapper.get(testID('card-22')).attributes('data-selected')).toBe('true')
    expect(wrapper.find(message).exists()).toBe(false)
  })

  it('keeps page and filters after creating a policy, then locates its exact ID only on request', async () => {
    const draft: MonitorPolicy = { ...continuous, state: 'draft' }
    const first = page(Array.from({ length: 10 }, (_, index) => ({ ...alternate, id: 100 + index })))
    api.policies.mockImplementation(async filter => {
      if (filter?.policy_id === draft.id) return page([draft])
      if (filter?.page === 2) return { ...page([alternate]), page: 2, total: 11 }
      return { ...first, total: 11 }
    })
    api.policy.mockResolvedValue(draft)
    api.saveContinuous.mockResolvedValueOnce(draft)
    const wrapper = await open({ group_id: '3' })
    await wrapper.get(testID('state-policies')).setValue('enabled')
    await flushPromises()
    await wrapper.get(testID('next-policies')).trigger('click')
    await flushPromises()
    const currentPage = { group_id: 3, status: 'enabled', page: 2, page_size: 10 }
    expect(api.policies).toHaveBeenLastCalledWith(currentPage, expect.any(AbortSignal))
    await wrapper.get(testID('policy-runs-22')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('tab-policies')).attributes('aria-pressed')).toBe('false')
    await wrapper.get(testID('create')).trigger('click')
    await flushPromises()
    await wrapper.get('[name="group_id"]').setValue('3')
    await wrapper.get('[name="name"]').setValue(draft.config.name)
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    expect(api.policies).toHaveBeenLastCalledWith(currentPage, expect.any(AbortSignal))
    expect(api.policies.mock.calls.every(([filter]) => !filter?.policy_id)).toBe(true)
    expect(wrapper.get(testID('tab-policies')).attributes('aria-pressed')).toBe('true')
    expect(wrapper.find('.policy-panel.is-mobile').exists()).toBe(true)
    expect(wrapper.find(testID('card-22')).exists()).toBe(true)
    expect(wrapper.find(testID('card-20')).exists()).toBe(false)
    const notice = wrapper.get(message)
    expect(notice.text()).toContain('策略 #20 已保存，当前未开启')
    const locate = notice.get(testID('locate-policy'))
    expect(locate.text()).toBe('定位策略')
    await locate.trigger('click')
    await flushPromises()
    expect(api.policies).toHaveBeenLastCalledWith({ policy_id: 20, page: 1, page_size: 10 }, expect.any(AbortSignal))
    expect(wrapper.get(testID('card-20')).attributes('data-selected')).toBe('true')
    expect(wrapper.get(testID('toggle-20')).attributes('aria-pressed')).toBe('false')
    expect(wrapper.find(testID('card-22')).exists()).toBe(false)
    expect(wrapper.find(testID('locate-policy')).exists()).toBe(false)
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous.mock.calls[0][1]).toBe(false)
    expect(api.policyOp).not.toHaveBeenCalled()
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it.each([
    ['skipped', '此账号无法直接调用所选文本模型'],
    ['empty', '来源组目前为空'],
    ['retest', '另有复测安排的账号共 2 个，其中 1 个在当前检测范围外']
  ])('keeps an activation notice scoped to the affected policy when the preview reports %s', async (reason, text) => {
    api.policies.mockResolvedValueOnce(page([paused, alternate])).mockResolvedValue(page([continuous, alternate]))
    if (reason === 'skipped') previewWithSkippedAccount()
    else if (reason === 'empty') {
      api.previewContinuous.mockImplementationOnce(async input => ({ ...snapshot(input), targets: [], eligible: 0, members: 0 }))
    } else {
      api.previewContinuous.mockImplementationOnce(async input => ({ ...snapshot(input), retest_targets: 2, retests_outside_scope: 1 }))
    }
    const wrapper = await open()
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expectNoToggleDialog(wrapper)
    expect(wrapper.get(message).text()).toMatch(/策略\s*#20\b/)
    expect(wrapper.get(message).text()).toMatch(/已开启|已启用/)
    expect(wrapper.get(message).text()).toContain(text)
    await wrapper.get(testID('policy-runs-22')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('card-22')).attributes('data-selected')).toBe('true')
    expect(wrapper.find(message).exists()).toBe(false)
  })

  it('clears an enable notice when the selected policy leaves the page and a remote read reports another administrator paused it', async () => {
    vi.useFakeTimers()
    const active = { ...continuous, version: 3 }
    previewWithSkippedAccount()
    api.policies.mockResolvedValueOnce(page([paused, alternate])).mockResolvedValue(page([active, alternate]))
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expect(wrapper.get(message).text()).toMatch(/已开启|已启用/)
    expect(wrapper.get(message).text()).toContain('本次预检抽查')

    api.policies.mockResolvedValue(page([alternate]))
    api.policy.mockResolvedValue(active)
    await vi.advanceTimersByTimeAsync(15000)
    await flushPromises()
    expect(wrapper.find(testID('card-20')).exists()).toBe(false)
    expect(api.policy).toHaveBeenLastCalledWith(20, expect.any(AbortSignal))
    expect(wrapper.get(message).text()).toMatch(/已开启|已启用/)

    api.policy.mockResolvedValue({ ...paused, version: 4, targets: [{ ...target, name: 'Updated remotely' }] })
    await vi.advanceTimersByTimeAsync(15000)
    await flushPromises()
    expect(wrapper.get(testID('target-7')).text()).toContain('Updated remotely')
    expect(wrapper.find(message).exists()).toBe(false)
    expect(api.policyOp).not.toHaveBeenCalled()
  })

  it('withdraws the active monitoring claim after site polling reports an emergency stop', async () => {
    vi.useFakeTimers()
    previewWithSkippedAccount()
    api.policies.mockResolvedValueOnce(page([paused])).mockResolvedValue(page([continuous]))
    const wrapper = await open()
    await wrapper.get(testID('toggle-20')).trigger('click')
    await flushPromises()
    expect(wrapper.get(message).text()).toMatch(/已开启|已启用/)
    expect(wrapper.get(message).text()).toContain('本次预检抽查')
    api.settings.mockResolvedValue({ ...site, enabled: false, version: site.version + 1 })
    api.policies.mockResolvedValue(page([paused]))
    await vi.advanceTimersByTimeAsync(15000)
    expect(wrapper.text()).toContain('巡检已关闭')
    expect(wrapper.findAll(message).map(node => node.text()).join('')).not.toMatch(/将在后台持续巡检|正在巡检|持续运行/)
  })

  it('keeps a success notice during typing and clears it when the new filter is applied', async () => {
    api.policies.mockResolvedValue(page([paused]))
    const wrapper = await open({ create: '1', group_id: '3' })
    await wrapper.get(testID('save')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('search-policies')).setValue('Something else')
    expect(wrapper.get(message).text()).toContain('已保存')
    await wrapper.get('.policy-panel form[role="search"]').trigger('submit')
    await flushPromises()
    expect(wrapper.find(message).exists()).toBe(false)
  })
})

describe('Returning from a monitored detail drawer', () => {
  const initial: MonitorAction = {
    ...action, account_name: 'Bravo', policy_name: 'Live', policy_id: 20, policy_state: 'enabled',
    control_kind: 'pause', decision: 'none', streak: 0, can_restore: false, projection: 'confirmed'
  }
  const firstPass: MonitorAction = { ...initial, streak: 1, recovery_run_ids: [22] }
  const restored: MonitorAction = {
    ...initial, state: 'restored', restored_at: far, version: initial.version + 1, recovery_run_ids: [22, 23, 24]
  }
  const completed: MonitorRun = {
    ...run, status: 'completed', finished_at: at, recorded_decision: 'none', recorded_streak: 0,
    result: {
      status: 'completed', at, model: config.model, upstream_model: config.model, effort: 'medium', reason: '',
      planned: 2, calls: 2, scored: 2, correct: 2, incorrect: 0, failed: 0, ungradable: 0,
      cancelled: 0, dispatch_uncertain: 0, mode: 'random', run_id: 21
    }
  }

  beforeEach(() => {
    vi.useFakeTimers()
    api.action.mockResolvedValue(initial)
    api.actions.mockResolvedValue(page([initial]))
  })

  it('refreshes a changed same-version streak on close and keeps the filtered second page expanded during a slow GET', async () => {
    const second = { ...page([initial]), total: 11, page: 2 }
    const first = { ...page(Array.from({ length: 10 }, (_, n) => ({ ...initial, id: 42 - n }))), total: 11 }
    api.actions.mockImplementation(async filter => filter?.page === 2 ? second : first)
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('search-actions')).setValue('Bravo')
    await wrapper.get('.history-panel form[role="search"]').trigger('submit')
    await flushPromises()
    await wrapper.get(testID('state-actions')).setValue('removed')
    await flushPromises()
    await wrapper.get(testID('next-actions')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('actions-account-32')).trigger('click')
    const row = wrapper.get(testID('actions-row-32'))
    expect(row.text()).toContain('复测连续通过 0 / 3')
    const viewport = wrapper.get(testID('scroll-actions'))
    Object.defineProperty(viewport.element, 'clientHeight', { value: 240 })
    viewport.element.scrollTop = 90
    await viewport.trigger('scroll')

    const before = api.actions.mock.calls.length
    await row.get(testID('action-32')).trigger('click')
    await flushPromises()
    api.action.mockResolvedValue(firstPass)
    await vi.advanceTimersByTimeAsync(15000)
    expect(wrapper.get(testID('retest-progress')).text()).toContain('复测连续通过 1 / 3')
    expect(api.actions).toHaveBeenCalledTimes(before)
    let finish!: (data: typeof second) => void
    api.actions.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await closeTop(wrapper)
    expect(api.actions).toHaveBeenCalledTimes(before + 1)
    expect(api.actions).toHaveBeenLastCalledWith({
      page: 2, page_size: 10, account_name: 'Bravo', status: 'removed'
    }, expect.any(AbortSignal))
    expect(wrapper.get(testID('actions-context-32')).text()).toContain('Bravo')
    expect(wrapper.get(testID('actions-row-32')).element).toBe(row.element)
    finish({ ...second, items: [firstPass] })
    await flushPromises()
    expect(wrapper.get(testID('actions-row-32')).text()).toContain('复测连续通过 1 / 3')
    expect(wrapper.get(testID('actions-context-32')).text()).toContain('Bravo')
    expect(wrapper.get<HTMLInputElement>(testID('search-actions')).element.value).toBe('Bravo')
    expect(wrapper.get<HTMLSelectElement>(testID('state-actions')).element.value).toBe('removed')
    expect(wrapper.get(testID('scroll-actions')).element.scrollTop).toBe(90)
    expect(api.actions).toHaveBeenCalledTimes(before + 1)
    expect(api.actionOp).not.toHaveBeenCalled()
  })

  it('coalesces multiple changes, including recovery seen on return from evidence, until the outer drawer closes', async () => {
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    api.action.mockResolvedValue(firstPass)
    await vi.advanceTimersByTimeAsync(15000)
    expect(wrapper.get(testID('retest-progress')).text()).toContain('复测连续通过 1 / 3')
    api.run.mockResolvedValue({ ...completed, policy_name: initial.policy_name, policy_id: initial.policy_id })
    await wrapper.get(testID('evidence-21')).trigger('click')
    await flushPromises()
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(2)
    api.action.mockResolvedValue(restored)
    api.actions.mockResolvedValue(page([restored]))
    await closeTop(wrapper)
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(1)
    expect(wrapper.get(testID('action-state')).text()).toContain('已恢复')
    expect(api.actions).toHaveBeenCalledTimes(1)
    await closeTop(wrapper)
    expect(api.actions).toHaveBeenCalledTimes(2)
    expect(wrapper.get(testID('actions-row-32')).text()).toContain('已恢复')
    expect(wrapper.get(testID('actions-row-32')).text()).not.toContain('复测连续通过')
    expect(api.actionOp).not.toHaveBeenCalled()
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it('returns a run that finished during a five-second poll without waiting for the next board timer', async () => {
    const wrapper = await open({ tab: 'runs', account_ids: '7' })
    await wrapper.get(testID('runs-account-21')).trigger('click')
    expect(wrapper.get(testID('runs-row-21')).text()).toContain('运行中')
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    api.run.mockResolvedValue(completed)
    api.runs.mockResolvedValue(page([completed]))
    await vi.advanceTimersByTimeAsync(5000)
    expect(wrapper.get(testID('run-verdict')).text()).toContain('通过')
    expect(api.runs).toHaveBeenCalledTimes(1)
    await closeTop(wrapper)
    expect(api.runs).toHaveBeenCalledTimes(2)
    expect(api.runs).toHaveBeenLastCalledWith({ page: 1, page_size: 10, account_id: 7 }, expect.any(AbortSignal))
    expect(wrapper.get(testID('runs-row-21')).text()).toContain('正确 2 / 可判分 2')
    expect(wrapper.find(testID('runs-context-21')).exists()).toBe(true)
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it('refreshes an unselected policy card when the first detail read shows that its latest run has finished', async () => {
    const other = { ...continuous, targets: [{ ...target, account_id: 8, name: 'Selected account' }] }
    const card = (status: 'running' | 'completed'): MonitorPolicy => ({
      ...policy, targets: [{ ...target, name: 'Bravo', last_attempt: status === 'completed' ? completed.result : {
        ...completed.result!, status, calls: 0, scored: 0, correct: 0
      } }]
    })
    api.policies.mockResolvedValueOnce(page([other, card('running')])).mockResolvedValue(page([other, card('completed')]))
    api.run.mockResolvedValue(completed)
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('expand-8')).trigger('click')
    const unselected = wrapper.get(testID('card-10'))
    expect(unselected.text()).toContain('运行中')
    await unselected.findAll('button').find(button => button.text().includes('最近 · Bravo'))!.trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('run-verdict')).text()).toBe('通过')
    expect(api.policies).toHaveBeenCalledTimes(1)
    await closeTop(wrapper)
    expect(api.policies).toHaveBeenCalledTimes(2)
    expect(wrapper.get(testID('card-10')).text()).toContain('通过')
    expect(wrapper.get(testID('card-10')).text()).not.toContain('运行中')
    expect(wrapper.get(testID('card-20')).attributes('data-selected')).toBe('true')
    expect(wrapper.get(testID('expanded-8')).text()).toContain('Selected account')
  })

  it.each([
    { before: 0, scored: 0, summary: '调用 1 / 2' },
    { before: 1, scored: 1, summary: '正确 1 / 可判分 1' }
  ])('updates a still-running row when only its in-flight measurements advance ($summary)', async ({ before, scored, summary }) => {
    const reading = (calls: number, correct: number): MonitorRun => ({
      ...run, result: { ...completed.result!, status: 'running', calls, scored: correct, correct }
    })
    const start = reading(before, 0)
    const next = reading(1, scored)
    api.runs.mockResolvedValueOnce(page([start])).mockResolvedValue(page([next]))
    api.run.mockResolvedValueOnce(start).mockResolvedValue(next)
    const wrapper = await open({ tab: 'runs' })
    expect(wrapper.get(testID('runs-row-21')).text()).not.toContain(summary)
    await wrapper.get(testID('runs-account-21')).trigger('click')
    expect(wrapper.get(testID('runs-context-21')).text()).not.toContain(summary)
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(5000)
    expect(wrapper.get(testID('run-verdict')).text()).toBe('运行中')
    expect(wrapper.get('[role="dialog"]').text()).toContain(summary)
    expect(api.runs).toHaveBeenCalledTimes(1)
    await closeTop(wrapper)
    expect(api.runs).toHaveBeenCalledTimes(2)
    expect(wrapper.get(testID('runs-context-21')).text()).toContain(summary)
    if (scored) expect(wrapper.get(testID('runs-row-21')).text()).toContain(summary)
    else expect(wrapper.get(testID('runs-row-21')).text()).not.toContain('调用')
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it('finishes an interrupted return refresh after an unrelated unchanged detail closes', async () => {
    const second: MonitorAction = { ...initial, id: 33, account_id: 8, account_name: 'Charlie' }
    const oldPage = page([second, initial])
    api.actions.mockResolvedValue(oldPage)
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('actions-account-32')).trigger('click')
    api.action.mockResolvedValueOnce(firstPass).mockResolvedValue(second)
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('retest-progress')).text()).toContain('复测连续通过 1 / 3')
    let finish!: (data: typeof oldPage) => void
    api.actions.mockReturnValueOnce(new Promise(resolve => { finish = resolve })).mockResolvedValue(page([second, firstPass]))
    await closeTop(wrapper)
    const inFlight = api.actions.mock.calls.at(-1)?.[1]
    expect(inFlight?.aborted).toBe(false)
    await wrapper.get(testID('action-33')).trigger('click')
    await flushPromises()
    expect(inFlight?.aborted).toBe(true)
    expect(wrapper.get('[role="dialog"]').text()).toContain('Charlie')
    expect(api.actions).toHaveBeenCalledTimes(2)
    await closeTop(wrapper)
    expect(api.actions).toHaveBeenCalledTimes(3)
    expect(wrapper.get(testID('actions-row-32')).text()).toContain('复测连续通过 1 / 3')
    finish(oldPage)
    await flushPromises()
    expect(wrapper.get(testID('actions-row-32')).text()).toContain('复测连续通过 1 / 3')
    expect(wrapper.get(testID('actions-context-32')).text()).toContain('Bravo')
    expect(api.actionOp).not.toHaveBeenCalled()
  })

  it('leaves the board untouched after repeated equivalent detail responses', async () => {
    api.action.mockImplementation(async () => ({
      ...firstPass, evidence_run_ids: [21], recovery_run_ids: [22], events: [{ kind: 'removed', at, reason: '' }]
    }))
    api.actions.mockResolvedValue(page([{ ...initial, streak: 1 }]))
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.action).toHaveBeenCalledTimes(3)
    const priorSettingsReads = api.settings.mock.calls.length
    await closeTop(wrapper)
    expect(api.actions).toHaveBeenCalledTimes(1)
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.settings).toHaveBeenCalledTimes(priorSettingsReads)
    expect(api.runs).not.toHaveBeenCalled()
  })

  it('detects an action that has already advanced on the first detail read', async () => {
    const wrapper = await open({ tab: 'actions' })
    api.action.mockResolvedValue(firstPass)
    api.actions.mockResolvedValue(page([firstPass]))
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('retest-progress')).text()).toContain('复测连续通过 1 / 3')
    expect(api.actions).toHaveBeenCalledTimes(1)
    await closeTop(wrapper)
    expect(api.actions).toHaveBeenCalledTimes(2)
    expect(wrapper.get(testID('actions-row-32')).text()).toContain('复测连续通过 1 / 3')
  })

  it('finishes a return update immediately after a slow first read in the other panel', async () => {
    const left = page([policy])
    let ready!: (value: typeof left) => void
    api.policies.mockReturnValueOnce(new Promise(resolve => { ready = resolve }))
    const wrapper = await open({ tab: 'actions' })
    api.action.mockResolvedValue(firstPass)
    api.actions.mockResolvedValue(page([firstPass]))
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('retest-progress')).text()).toContain('复测连续通过 1 / 3')
    await closeTop(wrapper)
    expect(api.actions).toHaveBeenCalledTimes(1)
    expect(api.policies.mock.calls[0][1]?.aborted).toBe(false)
    ready(left)
    await flushPromises()
    expect(api.actions).toHaveBeenCalledTimes(2)
    expect(wrapper.get(testID('actions-row-32')).text()).toContain('复测连续通过 1 / 3')
    await vi.advanceTimersByTimeAsync(14000)
    expect(api.actions).toHaveBeenCalledTimes(2)
    expect(api.policies).toHaveBeenCalledTimes(2)
  })

  it.each([32, 33])('does not confuse a restored action with a newer failure streak or another disposition (latest #%s)', async id => {
    api.actions.mockResolvedValue(page([restored]))
    api.action.mockResolvedValue(restored)
    api.policies.mockResolvedValue(page([{
      ...continuous, targets: [{
        ...target, membership: id === 32 ? 'restored' : 'removed', control_kind: 'pause', action_id: id, streak: 2
      }]
    }]))
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    const before = api.settings.mock.calls.length
    expect(wrapper.get(testID('action-state')).text()).toContain('已恢复')
    await closeTop(wrapper)
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.actions).toHaveBeenCalledTimes(1)
    expect(api.settings).toHaveBeenCalledTimes(before)
  })

  it('detects a run that already finished before the first detail read', async () => {
    const wrapper = await open({ tab: 'runs' })
    api.run.mockResolvedValue(completed)
    api.runs.mockResolvedValue(page([completed]))
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('run-verdict')).text()).toContain('通过')
    expect(api.runs).toHaveBeenCalledTimes(1)
    await closeTop(wrapper)
    expect(api.runs).toHaveBeenCalledTimes(2)
    expect(wrapper.get(testID('runs-row-21')).text()).toContain('正确 2 / 可判分 2')
  })

  it('updates the selected policy account after viewing its changing action directly from the target list', async () => {
    const tracked = (streak: number): MonitorPolicy => ({
      ...continuous, config: { ...continuous.config, failure_action: 'pause' },
      targets: [
        { ...target, name: 'Alpha', account_id: 6, control_kind: 'pause', membership: 'removed', action_id: 31, streak: 2 },
        { ...target, name: 'Bravo', control_kind: 'pause', membership: 'removed', action_id: 32, streak }
      ]
    })
    api.policies.mockResolvedValue(page([tracked(0)]))
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('expand-7')).trigger('click')
    expect(wrapper.get(testID('target-6')).text()).toContain('复测连续通过 2 / 3')
    expect(wrapper.get(testID('target-7')).text()).toContain('复测连续通过 0 / 3')
    await wrapper.get(testID('target-action-7')).trigger('click')
    await flushPromises()
    api.action.mockResolvedValue(firstPass)
    api.policies.mockResolvedValue(page([tracked(1)]))
    await vi.advanceTimersByTimeAsync(15000)
    expect(api.policies).toHaveBeenCalledTimes(1)
    await closeTop(wrapper)
    expect(api.policies).toHaveBeenCalledTimes(2)
    expect(wrapper.get(testID('target-7')).text()).toContain('复测连续通过 1 / 3')
    expect(wrapper.get(testID('target-6')).text()).toContain('复测连续通过 2 / 3')
    expect(wrapper.get(testID('expanded-7')).text()).toContain('Bravo')
    expect(wrapper.get(testID('card-20')).attributes('data-selected')).toBe('true')
    api.actions.mockResolvedValue(page([firstPass]))
    await wrapper.get(testID('tab-actions')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    await closeTop(wrapper)
    expect(api.actions).toHaveBeenCalledTimes(1)
    expect(api.policies).toHaveBeenCalledTimes(2)
  })

  it('refreshes a selected policy when a detail finds newly changed retained groups', async () => {
    const retained = (groups: number[]): MonitorPolicy => ({
      ...continuous,
      targets: [{
        ...target, control_kind: 'pause', membership: 'removed', action_id: 32, remaining_group_ids: groups
      }]
    })
    const held: MonitorAction = {
      ...action, policy_id: 20, control_kind: 'pause', current_group_ids: [4], retained_group_ids: [4]
    }
    api.policies.mockResolvedValue(page([retained([4])]))
    api.action.mockResolvedValue(held)
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('tab-targets')).trigger('click')
    expect(wrapper.get(testID('target-7')).text()).not.toContain('#6')
    await wrapper.get(testID('expand-7')).trigger('click')
    expect(wrapper.get(testID('expanded-7')).text()).toContain('#4')
    expect(wrapper.get(testID('expanded-7')).text()).not.toContain('#6')
    await wrapper.get(testID('target-action-7')).trigger('click')
    await flushPromises()
    api.action.mockResolvedValue({ ...held, current_group_ids: [4, 6], retained_group_ids: [4, 6] })
    api.policies.mockResolvedValue(page([retained([4, 6])]))
    await vi.advanceTimersByTimeAsync(15000)
    expect(api.policies).toHaveBeenCalledTimes(1)
    await closeTop(wrapper)
    expect(api.policies).toHaveBeenCalledTimes(2)
    expect(wrapper.get(testID('expanded-7')).text()).toContain('#4')
    expect(wrapper.get(testID('expanded-7')).text()).toContain('#6')
  })

  it.each(['restored', 'taken_over'] as const)('refreshes on return when a %s move destination is independently rejoined', async state => {
    const tracked = (groups: number[]): MonitorPolicy => ({
      ...continuous,
      config: { ...continuous.config, failure_action: 'move', target_group_id: 9 },
      targets: [{
        ...target, control_kind: 'move', target_group_id: 8, membership: state,
        action_id: restored.id, remaining_group_ids: groups
      }]
    })
    api.policies.mockResolvedValueOnce(page([tracked([4])])).mockResolvedValue(page([tracked([4, 8])]))
    api.action.mockResolvedValue({ ...restored, state, control_kind: 'move', target_group_id: 8, current_group_ids: [3, 4, 8] })
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('expand-7')).trigger('click')
    expect(wrapper.get(testID('expanded-7')).text()).not.toContain('#8')
    await wrapper.get(testID('target-action-7')).trigger('click')
    await flushPromises()
    expect(api.policies).toHaveBeenCalledTimes(1)
    await closeTop(wrapper)
    expect(api.policies).toHaveBeenCalledTimes(2)
    expect(wrapper.get(testID('expanded-7')).text()).toContain('其他分组 · #4 / #8')
    await wrapper.get(testID('target-action-7')).trigger('click')
    await flushPromises()
    await closeTop(wrapper)
    expect(api.policies).toHaveBeenCalledTimes(2)
  })

  it('refreshes retained groups for an unselected policy opened through its run link', async () => {
    const tracked = (groups: number[]): MonitorPolicy => ({
      ...policy,
      targets: [{
        ...target, control_kind: 'pause', membership: 'removed', action_id: 32,
        remaining_group_ids: groups, decision: 'none', streak: 0
      }]
    })
    const held: MonitorAction = {
      ...action, policy_id: 10, group_id: 3, control_kind: 'pause', decision: 'none', streak: 0,
      current_group_ids: [3, 4], retained_group_ids: [3, 4], can_restore: false
    }
    const linkedRun = { ...run, action_id: 32 }
    api.policies.mockResolvedValueOnce(page([tracked([3, 4]), continuous])).mockResolvedValue(page([tracked([3, 4, 6]), continuous]))
    api.runs.mockResolvedValue(page([linkedRun]))
    api.run.mockResolvedValue(linkedRun)
    api.action.mockResolvedValueOnce(held).mockResolvedValue({ ...held, current_group_ids: [3, 4, 6], retained_group_ids: [3, 4, 6] })

    const wrapper = await open({ tab: 'runs' })
    expect(wrapper.get(testID('card-10')).attributes('data-selected')).toBe('false')
    await wrapper.get(testID('linked-action-21')).trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(15000)
    expect(api.policies).toHaveBeenCalledTimes(1)
    await closeTop(wrapper)
    expect(api.policies).toHaveBeenCalledTimes(2)

    await wrapper.get(testID('select-10')).trigger('click')
    await wrapper.get(testID('expand-7')).trigger('click')
    expect(wrapper.get(testID('expanded-7')).text()).toContain('其他分组 · #4 / #6')
  })

  it('does not refresh lists when the first detail read is already expired and the list has no live count', async () => {
    const expired = { ...completed, result: { ...completed.result!, expires_at: '2000-01-01T00:00:00.000Z' } }
    api.runs.mockResolvedValue(page([expired]))
    api.run.mockResolvedValue(expired)
    const wrapper = await open({ tab: 'runs' })
    expect(api.runs).toHaveBeenCalledTimes(1)
    expect(api.policies).toHaveBeenCalledTimes(1)

    for (let i = 0; i < 2; i++) {
      await wrapper.get(testID('run-21')).trigger('click')
      await flushPromises()
      await closeTop(wrapper)
      expect(api.runs).toHaveBeenCalledTimes(1)
      expect(api.policies).toHaveBeenCalledTimes(1)
    }
  })

  it('refreshes live counts when evidence expires while its detail remains open', async () => {
    const liveResult = { ...completed.result!, expires_at: new Date(Date.now() + 1500).toISOString() }
    const live: MonitorRun = {
      ...completed, interval_seconds: 120, failure_threshold: 3, decision: 'suggest_removal', streak: 3,
      recorded_decision: 'suggest_removal', recorded_streak: 3, result: liveResult
    }
    const expired: MonitorRun = { ...live, decision: 'none', streak: 0 }
    const liveTarget = { ...target, last_attempt: liveResult, decision: 'suggest_removal' as const, streak: 3 }
    const activePolicy: MonitorPolicy = {
      ...policy,
      config: { ...config, interval_seconds: 120, failure_action: 'pause', failure_threshold: 3 },
      targets: [liveTarget]
    }
    const clearedPolicy: MonitorPolicy = {
      ...activePolicy, targets: [{ ...liveTarget, decision: 'none', streak: 0 }]
    }
    api.runs.mockResolvedValueOnce(page([live])).mockResolvedValue(page([expired]))
    api.run.mockResolvedValue(live)
    api.policies.mockResolvedValueOnce(page([activePolicy])).mockResolvedValue(page([clearedPolicy]))

    const wrapper = await open({ tab: 'runs' })
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="dialog"]').text()).toContain('当前有效计数 · 3')
    await vi.advanceTimersByTimeAsync(2500)
    expect(wrapper.get('[role="dialog"]').text()).toContain('证据已过期')
    await closeTop(wrapper)

    expect(api.runs).toHaveBeenCalledTimes(2)
    expect(api.policies).toHaveBeenCalledTimes(2)
    await wrapper.get(testID('runs-account-21')).trigger('click')
    expect(wrapper.get(testID('runs-context-21')).text()).toContain('当前有效计数 · 0')
    expect(wrapper.get(testID('runs-context-21')).text()).not.toContain('当前有效计数 · 3')
  })

  it('does not re-read a run list just because an unchanged run was opened and polled', async () => {
    api.run.mockImplementation(async () => ({ ...run }))
    const wrapper = await open({ tab: 'runs' })
    await wrapper.get(testID('run-21')).trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(10000)
    expect(api.run).toHaveBeenCalledTimes(3)
    await closeTop(wrapper)
    expect(api.runs).toHaveBeenCalledTimes(1)
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it('reconciles a changed effective count when opening the latest run from an account without a history list', async () => {
    const result = { ...completed.result!, expires_at: far, correct: 0, incorrect: 2 }
    const tracked = (streak: number): MonitorPolicy => ({
      ...continuous, config: { ...continuous.config, failure_action: 'pause', failure_threshold: 3 },
      targets: [{ ...target, streak, last_attempt: result }]
    })
    api.policies.mockResolvedValueOnce(page([tracked(2)])).mockResolvedValue(page([tracked(0)]))
    api.run.mockResolvedValue({ ...completed, policy_id: 20, recorded_streak: 2, result })
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    expect(wrapper.get(testID('target-7')).text()).toContain('有效连续计数 2 / 3')
    await wrapper.get(testID('target-run-7')).trigger('click')
    await flushPromises()
    await closeTop(wrapper)
    expect(api.policies).toHaveBeenCalledTimes(2)
    expect(api.runs).toHaveBeenCalledTimes(1)
    expect(wrapper.get(testID('target-7')).text()).toContain('有效连续计数 0 / 3')
  })

  it('never starts a new return read after the page is unmounted', async () => {
    const wrapper = await open({ tab: 'actions' })
    api.action.mockResolvedValue(firstPass)
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    let finish!: () => void
    api.actions.mockReturnValueOnce(new Promise(resolve => { finish = () => resolve(page([firstPass])) }))
    await closeTop(wrapper)
    expect(api.actions).toHaveBeenCalledTimes(2)
    const signal = api.actions.mock.calls[1][1]
    wrapper.unmount()
    expect(signal?.aborted).toBe(true)
    finish()
    await flushPromises()
    expect(api.actions).toHaveBeenCalledTimes(2)
    expect(api.policies).toHaveBeenCalledTimes(2)
  })

  it('drops pending board updates when the administrator changes while the drawer is open', async () => {
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    api.action.mockResolvedValue(firstPass)
    await vi.advanceTimersByTimeAsync(15000)
    expect(wrapper.get(testID('retest-progress')).text()).toContain('复测连续通过 1 / 3')
    auth.user.id = 46
    await flushPromises()
    await vi.advanceTimersByTimeAsync(30000)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('管理员会话已变更')
    expect(wrapper.text()).not.toContain('Bravo')
    expect(api.actions).toHaveBeenCalledTimes(1)
    expect(api.policies).toHaveBeenCalledTimes(1)
    expect(api.actionOp).not.toHaveBeenCalled()
  })

  it.each(['restored', 'taken_over'])('separates the current policy destination from a %s move', async membership => {
    api.policies.mockResolvedValue(page([{
      ...continuous,
      config: { ...continuous.config, failure_action: 'move', target_group_id: 9 },
      target_group_name: 'New destination',
      targets: [{ ...target, membership, control_kind: 'move', target_group_id: 8, remaining_group_ids: [4, 8] }]
    }]))
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('expand-7')).trigger('click')
    const details = wrapper.get(testID('expanded-7')).text()
    expect(details).toMatch(/目标分组 · New destination\s*#9/)
    expect(details).toContain('其他分组 · #4 / #8')
    expect(details).not.toContain('本次处置移入组')
  })

  it('keeps the old destination in other memberships after switching to observation only', async () => {
    api.policies.mockResolvedValue(page([{
      ...continuous,
      config: { ...continuous.config, failure_action: 'none', target_group_id: 0 },
      targets: [{ ...target, membership: 'restored', control_kind: 'move', target_group_id: 8, remaining_group_ids: [8] }]
    }]))
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('expand-7')).trigger('click')
    const details = wrapper.get(testID('expanded-7')).text()
    expect(details).not.toContain('目标分组')
    expect(details).toContain('其他分组 · #8')
  })

  it('removes the selected source and destination from the other group labels', async () => {
    api.policies.mockResolvedValue(page([{
      ...continuous,
      config: { ...continuous.config, failure_action: 'move', target_group_id: 8 },
      targets: [
        { ...target, membership: 'removed', control_kind: 'pause', remaining_group_ids: [3, 4] },
        { ...target, account_id: 8, membership: 'removed', control_kind: 'move', target_group_id: 8, remaining_group_ids: [4, 8] }
      ]
    }]))
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    for (const id of [7, 8]) {
      await wrapper.get(testID('expand-' + id)).trigger('click')
      const details = wrapper.get(testID('expanded-' + id)).text()
      expect(details).toContain('来源组')
      expect(details).toContain('其他分组 · #4')
      expect(details).not.toMatch(/其他分组 · #3|#4 \/ #8/)
    }
  })

  it('returns keyboard focus to the list when the restored record leaves the unresolved filter', async () => {
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('unresolved')).trigger('click')
    await flushPromises()
    const detail = wrapper.get<HTMLButtonElement>(testID('action-32'))
    detail.element.focus()
    await detail.trigger('click')
    await flushPromises()
    api.action.mockResolvedValue(restored)
    await vi.advanceTimersByTimeAsync(15000)
    api.actions.mockResolvedValue(page([]))
    await closeTop(wrapper)
    expect(wrapper.find(testID('action-32')).exists()).toBe(false)
    expect(document.activeElement).toBe(wrapper.get(testID('scroll-actions')).element)
    expect(api.actions).toHaveBeenLastCalledWith({ status: 'unresolved', page: 1, page_size: 10 }, expect.any(AbortSignal))
  })

  it('leaves focus with an operator who starts a different search during the return read', async () => {
    const wrapper = await open({ tab: 'actions' })
    api.action.mockResolvedValue(restored)
    const detail = wrapper.get<HTMLButtonElement>(testID('action-32'))
    detail.element.focus()
    await detail.trigger('click')
    await flushPromises()
    let finish!: (value: ReturnType<typeof page<MonitorAction>>) => void
    api.actions.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await closeTop(wrapper)
    const search = wrapper.get<HTMLInputElement>(testID('search-actions'))
    search.element.focus()
    await search.setValue('Search')
    finish(page([]))
    await flushPromises()
    expect(document.activeElement).toBe(search.element)
    expect(search.element.value).toBe('Search')
  })

  it('clears the previous rows if the return refresh is denied and does not retry the denied read on a timer', async () => {
    const wrapper = await open({ tab: 'actions' })
    await wrapper.get(testID('action-32')).trigger('click')
    await flushPromises()
    api.action.mockResolvedValue(restored)
    await vi.advanceTimersByTimeAsync(15000)
    api.actions.mockRejectedValueOnce({ status: 403, message: 'private error' })
    await closeTop(wrapper)
    expect(wrapper.get('.history-panel [role="alert"]').text()).toContain('无权')
    expect(wrapper.find(testID('actions-row-32')).exists()).toBe(false)
    expect(wrapper.text()).not.toMatch(/Bravo|private error/)
    await vi.advanceTimersByTimeAsync(30000)
    expect(api.actions).toHaveBeenCalledTimes(2)
  })
})

describe('Preserving monitoring context across overlapping updates', () => {
  it('keeps a pinned second page when a late poll would evict its expanded last row', async () => {
    vi.useFakeTimers()
    const row = (id: number) => ({ ...run, id, status: 'completed', account_name: 'Pinned' })
    const second = (start: number) => ({
      ...page(Array.from({ length: 10 }, (_, i) => row(start - i))), page: 2, total: 25
    })
    api.runs.mockResolvedValueOnce({ ...page([row(30)]), total: 25 }).mockResolvedValueOnce(second(20))
    api.run.mockImplementation(async id => row(id))
    const wrapper = await open({ tab: 'runs' })
    await wrapper.get(testID('next-runs')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('runs-account-11')).trigger('click')
    let late!: (result: ReturnType<typeof second>) => void
    api.runs.mockReturnValueOnce(new Promise(resolve => { late = resolve }))
    await vi.advanceTimersByTimeAsync(15000)
    const signal = api.runs.mock.calls.at(-1)?.[1]
    expect(signal?.aborted).toBe(false)
    await wrapper.get(testID('run-11')).trigger('click')
    expect(signal?.aborted).toBe(true)
    late(second(21))
    await flushPromises()
    expect(wrapper.get(testID('run-previous')).attributes('disabled')).toBeUndefined()
    expect(wrapper.get(testID('run-next')).attributes('disabled')).toBeDefined()
    await wrapper.get('[role="dialog"] button[aria-label="关闭"]').trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('runs-context-11')).text()).toContain('Pinned')
    expect(wrapper.find(testID('run-21')).exists()).toBe(false)
    api.runs.mockResolvedValueOnce(second(21))
    await vi.advanceTimersByTimeAsync(15000)
    expect(wrapper.get(testID('run-21')).exists()).toBe(true)
  })

  it('preserves expanded targets and their location when a selected policy leaves the current page', async () => {
    vi.useFakeTimers()
    const many = {
      ...continuous,
      targets: Array.from({ length: 18 }, (_, i) => ({ ...target, account_id: i + 1, name: 'Team ' + (i + 1) }))
    }
    api.policies.mockResolvedValueOnce(page([many]))
    api.policy.mockResolvedValue(many)
    const wrapper = await open()
    await wrapper.get(testID('select-20')).trigger('click')
    await wrapper.get(testID('search-targets')).setValue('Team')
    await wrapper.get(testID('next-targets')).trigger('click')
    await wrapper.get(testID('expand-13')).trigger('click')
    const region = wrapper.get(testID('scroll-targets'))
    Object.defineProperty(region.element, 'clientHeight', { value: 240 })
    region.element.scrollTop = 222
    await region.trigger('scroll')
    await vi.advanceTimersByTimeAsync(15000)
    await flushPromises()
    expect(wrapper.find(testID('card-20')).exists()).toBe(false)
    expect(api.policy).toHaveBeenCalledWith(20, expect.any(AbortSignal))
    expect(wrapper.get<HTMLInputElement>(testID('search-targets')).element.value).toBe('Team')
    expect(wrapper.get(testID('expanded-13')).text()).toContain('Team 13')
    expect(wrapper.get(testID('scroll-targets')).element.scrollTop).toBe(222)
    await wrapper.get(testID('select-10')).trigger('click')
    await flushPromises()
    expect(wrapper.find(testID('expanded-13')).exists()).toBe(false)
    api.policies.mockResolvedValue(page([many, policy]))
    await wrapper.get(testID('refresh')).trigger('click')
    await flushPromises()
    await wrapper.get(testID('select-20')).trigger('click')
    await flushPromises()
    expect(wrapper.get(testID('expanded-13')).text()).toContain('Team 13')
    expect(wrapper.get(testID('scroll-targets')).element.scrollTop).toBe(222)
    await wrapper.get(testID('prev-targets')).trigger('click')
    const first = wrapper.get(testID('scroll-targets'))
    Object.defineProperty(first.element, 'clientHeight', { value: 240 })
    first.element.scrollTop = 193
    await first.trigger('scroll')
    await wrapper.get(testID('search-targets')).setValue('#3')
    await flushPromises()
    expect(wrapper.get(testID('target-3')).text()).toContain('Team 3')
    expect(first.element.scrollTop).toBe(0)
  })

  it('removes an old settings drawer on a confirmed change to an account deep link', async () => {
    // Use the real route guard and unmount the gateway page on navigation.
    // The monitor's mocked useRoute reads the destination query on mount.
    const { createMemoryHistory, createRouter, RouterView } = await vi.importActual<typeof import('vue-router')>('vue-router')
    const navigation = createRouter({
      history: createMemoryHistory(),
      routes: [
        { path: '/admin/settings', component: CandyMonitorSettings },
        { path: '/admin/candy-monitor', component: CandyMonitorView }
      ]
    })
    await navigation.push('/admin/settings')
    const wrapper = mount(RouterView, {
      attachTo: document.body,
      global: {
        stubs: { teleport: true, RouterLink: true },
        plugins: [navigation, createI18n({ legacy: false, locale: 'zh', messages: { en, zh } })]
      }
    })
    wrappers.push(wrapper)
    await flushPromises()
    await wrapper.get(testID('settings-edit')).trigger('click')
    await wrapper.get('[name="concurrency"]').setValue('4')
    route.query = { account_ids: '7', create: '1' }
    const leaving = navigation.push({ path: route.path, query: route.query })
    await flushPromises()
    expect(navigation.currentRoute.value.path).toBe('/admin/settings')
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(2)
    expect(wrapper.get<HTMLInputElement>('[name="concurrency"]').element.value).toBe('4')
    await wrapper.get(testID('discard')).trigger('click')
    await leaving
    await flushPromises()
    expect(navigation.currentRoute.value.path).toBe('/admin/candy-monitor')
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(1)
    expect(wrapper.get(testID('remove-account-7')).text()).toContain('#7')
    expect(wrapper.find('[name="concurrency"]').exists()).toBe(false)
    expect(wrapper.find(testID('settings-edit')).exists()).toBe(false)
    expect(api.settings).toHaveBeenCalledTimes(2)
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it('replaces a policy drawer on a confirmed change to an account deep link without carrying its draft', async () => {
    api.policies.mockResolvedValue(page([continuous]))
    const wrapper = await open()
    await wrapper.get(testID('policy-20')).trigger('click')
    await flushPromises()
    await wrapper.get('[name="interval_seconds"]').setValue('47')
    route.query = { account_ids: '7', create: '1' }
    await flushPromises()
    expect(wrapper.findAll('[role="dialog"]')).toHaveLength(1)
    expect(wrapper.get(testID('remove-account-7')).text()).toContain('#7')
    expect(wrapper.get<HTMLInputElement>('[name="interval_seconds"]').element.value).toBe('120')
    expect(api.settings).toHaveBeenCalledTimes(2)
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(api.updateSettings).not.toHaveBeenCalled()
  })

  it.each([{ sync: '', streak: 0 }, { sync: 'synced', streak: 4 }])('does not trust an invalid live recovery reading %o', async input => {
    api.actions.mockResolvedValue(page([{ ...action, control_kind: 'pause', policy_state: 'enabled', ...input }]))
    const wrapper = await open({ tab: 'actions' })
    expect(wrapper.get(testID('actions-row-32')).text()).toContain('复测条件待核对')
    expect(wrapper.get(testID('actions-row-32')).text()).not.toContain('复测连续通过')
  })
})
