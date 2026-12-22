import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent, h, ref } from 'vue'
import { createI18n } from 'vue-i18n'
import { candyMonitorAPI, type MonitorAction, type MonitorPolicy, type MonitorSettings } from '@/api/admin/candyMonitor'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import ActionDialog from '../ActionDialog.vue'
import MonitorHistory from '../MonitorHistory.vue'
import { newContinuousConfig } from '../continuous'
import { useMonitorSession } from '../useMonitor'
import { useMonitorBoard, type MonitorBoard } from '../useMonitorBoard'

vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({
  user: { id: 1, role: 'admin', status: 'active' }, isAuthenticated: true, isAdmin: true
}) }))
vi.mock('@/api/admin/candyEvaluationSession', () => ({ candyAdminID: () => 1 }))
vi.mock('@/components/auth/TotpStepUpDialog.vue', () => ({ default: { template: '<span />' } }))
vi.mock('@/api/admin/candyMonitor', () => ({
  candyMonitorAPI: { policy: vi.fn(), policies: vi.fn(), actions: vi.fn(), action: vi.fn(), runs: vi.fn() }
}))

enableAutoUnmount(afterEach)
afterEach(() => { vi.resetAllMocks() })
const api = vi.mocked(candyMonitorAPI)
const at = '2026-12-20T10:00:00Z'
const site: MonitorSettings = {
  version: 5, enabled: true, fleet_ready: true, guard_ready: true, guard_reason: '', mode: 'standard',
  allow_removal: false, allow_auto_restore: false, daily_budget: 80, account_budget: 10,
  concurrency: 2, used: 0, reserved: 0, uncertain: 0, running: 0, unresolved: 1, as_of: at
}
const action: MonitorAction = {
  id: 41, version: 1, policy_id: 3, policy_state: 'enabled', policy_name: 'Checks', group_id: 2,
  account_id: 7, account_name: 'North', state: 'removed', reason: '', original_priority: 1,
  original_created_at: at, removed_at: at, control_kind: 'pause', sync: 'synced', projection: 'confirmed',
  decision: 'none', streak: 1, can_restore: false, evidence_run_ids: [12], recovery_run_ids: [21],
  retained_group_ids: [2], current_group_ids: [2]
}
function policy(...rows: MonitorAction[]): MonitorPolicy {
  return {
    id: 3, version: 1, state: 'enabled', created_at: at, updated_at: at,
    config: { ...newContinuousConfig(), group_id: 2, name: 'Checks', failure_action: 'pause' },
    targets: rows.map(row => ({
      account_id: row.account_id, name: row.account_name!, eligible: true, reason: row.reason,
      action_id: row.id, membership: row.state, control_kind: row.control_kind, sync: row.sync,
      next_due: '2099-01-01T00:00:00Z', streak: row.streak, decision: row.decision,
      removal_block: '', remaining_group_ids: [2], alternatives: 0, upstream_model: 'gpt-6.1-sol'
    }))
  }
}
const testID = (name: string) => '[data-testid="monitor-' + name + '"]'

async function open(rows: MonitorAction[], locale = 'zh') {
  api.policy.mockResolvedValue(policy(...rows))
  api.actions.mockResolvedValue({ items: rows, total: rows.length, page: 1, page_size: 10 })
  let board!: MonitorBoard
  const view = mount(defineComponent({
    setup() {
      board = useMonitorBoard(useMonitorSession())
      const id = ref<number>()
      return () => h('main', [
        h(MonitorHistory, { board, settings: site, onAction: (value: number) => { id.value = value } }),
        h(ActionDialog, { id: id.value, settings: site })
      ])
    }
  }), {
    attachTo: document.body,
    global: {
      stubs: { teleport: true },
      plugins: [createI18n({ legacy: false, locale, messages: { en, zh } })]
    }
  })
  // The selected policy is not on the current policy page.
  board.select(3)
  await flushPromises()
  return { board, view }
}

describe('Selected policy snapshots', () => {
  it('keeps a stale warning and hides live claims until a retry has actually succeeded', async () => {
    const { board, view } = await open([action])
    await view.get(testID('expand-7')).trigger('click')
    const target = () => view.get(testID('target-7')).text()
    expect(target()).toContain('2099')
    expect(target()).toContain('复测连续通过 1 / 3')
    expect(target()).toContain('网关保护已生效')
    api.policy.mockRejectedValueOnce({ status: 503 })
    await board.resolveSelected(true)
    await flushPromises()
    expect(view.get('[role="alert"]').text()).toContain('保留上次读取的数据')
    expect(target()).toContain('North')
    expect(target()).not.toMatch(/下次计划|复测连续通过|网关保护已生效/)

    let finish!: (value: MonitorPolicy) => void
    api.policy.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
    await view.get('[role="alert"] button').trigger('click')
    expect(view.text()).toContain('保留上次读取的数据')
    expect(target()).not.toMatch(/下次计划|复测连续通过|网关保护已生效/)
    finish(policy({ ...action, streak: 2 }))
    await flushPromises()
    expect(view.text()).not.toContain('保留上次读取的数据')
    expect(target()).toContain('复测连续通过 2 / 3')
    expect(target()).toContain('2099')
    expect(target()).toContain('网关保护已生效')
  })

  it('drops the stale row and its warning on denial instead of retaining the previous scope', async () => {
    const { board, view } = await open([action])
    api.policy.mockRejectedValueOnce({ status: 429 }).mockRejectedValueOnce({ status: 403 })
    await board.resolveSelected(true)
    await flushPromises()
    expect(view.get('[role="alert"]').text()).toContain('保留上次读取的数据')
    await view.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(view.get('[role="alert"]').text()).toContain('无权')
    expect(view.text()).not.toMatch(/North|保留上次读取的数据/)
  })

  it('discards a delayed retry after moving to another policy', async () => {
    const { board, view } = await open([action])
    api.policy.mockRejectedValueOnce({ status: 503 })
    await board.resolveSelected(true)
    await flushPromises()
    let finish!: (value: MonitorPolicy) => void
    const replacement = policy({ ...action, id: 42, account_id: 8, account_name: 'South', streak: 2 })
    api.policy.mockReturnValueOnce(new Promise(resolve => { finish = resolve }))
      .mockResolvedValueOnce({ ...replacement, id: 4 })
    await view.get('[role="alert"] button').trigger('click')
    const retry = api.policy.mock.calls.at(-1)?.[1]
    board.select(4)
    await flushPromises()
    expect(retry?.aborted).toBe(true)
    expect(view.get(testID('target-8')).text()).toContain('复测连续通过 2 / 3')
    finish(policy(action))
    await flushPromises()
    expect(view.get(testID('target-8')).text()).toContain('South')
    expect(view.text()).not.toMatch(/North|保留上次读取的数据/)
  })

  it('keeps a confirmed historical row visible without a stale current-account comparison', async () => {
    const prior: MonitorAction = { ...action, id: 40, state: 'restored', streak: 0 }
    const { board, view } = await open([action])
    api.actions.mockResolvedValue({ items: [prior], total: 1, page: 1, page_size: 10 })
    board.show('actions')
    await flushPromises()
    await view.get(testID('actions-account-40')).trigger('click')
    expect(view.get(testID('actions-context-40')).text()).toContain('当前账号状态')
    api.policy.mockRejectedValueOnce({ status: 503 })
    await board.resolveSelected(true)
    await flushPromises()
    expect(view.get(testID('actions-row-40')).text()).toContain('已恢复')
    expect(view.get(testID('actions-context-40')).text()).not.toContain('当前账号状态')
    expect(view.get('[role="alert"]').text()).toContain('保留上次读取的数据')
  })
})

describe('Scheduling safeguard wording', () => {
  it.each(['restored', 'taken_over', 'conflict'] as const)('distinguishes %s from a live hold for a sibling account', async state => {
    const prior: MonitorAction = {
      ...action, id: 42, state, account_id: 8, account_name: 'South', streak: 0, projection: 'superseded'
    }
    const { board, view } = await open([action, prior])
    await view.get(testID('expand-7')).trigger('click')
    await view.get(testID('expand-8')).trigger('click')
    expect(view.get(testID('target-7')).text()).toContain('网关保护已生效')
    expect(view.get(testID('target-8')).text()).toContain('处置时已启用网关保护')
    expect(view.get(testID('target-8')).text()).not.toContain('网关保护已生效')
    board.show('actions')
    await flushPromises()
    expect(view.get(testID('actions-row-41')).text()).toContain('网关保护已生效')
    expect(view.get(testID('actions-row-42')).text()).toContain('处置时已启用网关保护')
    expect(view.get(testID('actions-row-42')).text()).not.toContain('网关保护已生效')
    api.action.mockResolvedValue(prior)
    await view.get(testID('action-42')).trigger('click')
    await flushPromises()
    const detail = view.get('[role="dialog"]').text()
    expect(detail).toContain('处置时已启用网关保护')
    expect(detail).not.toContain('网关保护已生效')
    expect(detail).toContain('已有更新的变更')
  })

  it('keeps legacy and unconfirmed sync separate from historical safeguards in English', async () => {
    const { board, view } = await open([
      { ...action, state: 'restored', streak: 0 },
      { ...action, id: 42, account_id: 8, control_kind: undefined },
      { ...action, id: 43, account_id: 9, sync: 'sync_pending' }
    ], 'en')
    board.show('actions')
    await flushPromises()
    expect(view.get(testID('actions-row-41')).text()).toContain('Gateway safeguards were active')
    expect(view.get(testID('actions-row-42')).text()).toContain('Sync confirmed')
    expect(view.get(testID('actions-row-43')).text()).toContain('Sync pending')
    expect(view.text()).not.toMatch(/Gateway guard active|admin\.candy/)
  })
})
