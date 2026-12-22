import { afterEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import type { MonitorAction, MonitorPolicy, MonitorResult, MonitorRun } from '@/api/admin/candyMonitor'
import { i18n } from '@/i18n'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'
import MonitorRecordTable from '../MonitorRecordTable.vue'
import { newContinuousConfig } from '../continuous'
import { eventDate, eventTime } from '../usePolicySignals'

enableAutoUnmount(afterEach)
const at = '2026-12-20T05:10:00Z'
const identity = { account_id: 7, account_name: 'North', group_id: 4, group_name: 'Source', policy_id: 3, policy_name: 'Demo' }
const result: MonitorResult = {
  status: 'completed', reason: '', at, model: 'gpt-6.1-sol', upstream_model: 'gpt-6.2-sol', effort: 'medium',
  planned: 1, calls: 1, scored: 1, correct: 0, incorrect: 1, failed: 0, cancelled: 0, ungradable: 0,
  dispatch_uncertain: 0, mode: 'random'
}
const run: MonitorRun = {
  ...identity, id: 13, status: 'completed', scheduled_for: at, origin: 'scheduled', result,
  interval_seconds: 120, failure_threshold: 3, reason: 'threshold_met', decision: 'none', streak: 0,
  recorded_decision: 'suggest_removal', recorded_streak: 3
}
const action: MonitorAction = {
  ...identity, id: 42, version: 1, state: 'removed', control_kind: 'move', target_group_id: 8, target_group_name: 'East',
  original_created_at: at, original_priority: 1, removed_at: at, reason: '', sync: 'timeout', projection: 'pending',
  decision: 'none', streak: 0, evidence_run_ids: [13], current_group_ids: [8], retained_group_ids: [], can_restore: false
}

function table(runs: MonitorRun[], actions: MonitorAction[] = [], locale = 'zh') {
  return mount(MonitorRecordTable, {
    props: { list: actions.length ? 'actions' : 'runs', runs, actions, expanded: new Set<number>() },
    global: { plugins: [createI18n({ legacy: false, locale, messages: { zh, en } })] }
  })
}

describe('巡检记录表', () => {
  it.each(['zh', 'en'] as const)('%s 计划时间按本地日期显示完整年份，保留秒数和原始顺序', locale => {
    const previous = i18n.global.locale.value
    try {
      i18n.global.locale.value = locale
      const year = new Date().getFullYear()
      const start = new Date(year, 0, 1, 0, 1, 2).toISOString()
      const end = new Date(year - 1, 11, 31, 23, 59, 58).toISOString()
      const view = table([{ ...run, scheduled_for: start }, { ...run, id: 14, scheduled_for: end }], [], locale)
      const cells = view.findAll('.time-cell time')
      expect(cells.map(cell => cell.attributes('datetime'))).toEqual([start, end])
      expect(cells.map(cell => cell.get('strong').text())).toEqual(['00:01:02', '23:59:58'])
      expect(cells.map(cell => cell.get('.secondary').text())).toEqual(locale === 'zh'
        ? [year + '/01/01', (year - 1) + '/12/31']
        : ['01/01/' + year, '12/31/' + (year - 1)])
      expect(cells[0].attributes('title')).toContain(String(year))
      expect(cells[0].attributes('title')).toContain('00:01:02')
    } finally {
      i18n.global.locale.value = previous
    }
  })

  it('没有有效计划时间时显示占位，不借用报告时间', () => {
    const view = table([{ ...run, scheduled_for: '' }, { ...run, id: 14, scheduled_for: 'invalid' }])
    expect(view.findAll('.time-cell').map(cell => cell.text())).toEqual(['—', '—'])
    expect(view.find('.time-cell time').exists()).toBe(false)
  })

  it('处置记录沿用简短日期', () => {
    const removed_at = new Date().toISOString()
    const view = table([], [{ ...action, removed_at }])
    expect(view.get('.time-cell .secondary').text()).toBe(eventDate(removed_at))
  })

  it('展开后才显示来源组、模型、调用次数与判定，当前账号的其他处置不会代替本条关联', async () => {
    const view = table([run])
    expect(view.get('.check-cell').text()).toContain('正确 0 / 可判分 1')
    expect(view.get('.decision-cell').text()).toBe('无关联处置')
    expect(view.text()).not.toMatch(/Source|gpt-|调用|已达失败门槛|当前有效计数/)
    const policy: MonitorPolicy = {
      id: 3, version: 1, state: 'enabled', created_at: at, updated_at: at, config: newContinuousConfig(),
      targets: [{
        account_id: 7, name: 'North', upstream_model: result.upstream_model, action_id: 99,
        eligible: true, reason: '', removal_block: '', remaining_group_ids: [], alternatives: 2,
        decision: 'none', streak: 0, membership: 'removed', control_kind: 'pause', sync: 'synced'
      }]
    }
    await view.get('.who-link').trigger('click')
    expect(view.emitted('toggle')).toEqual([[13]])
    await view.setProps({ expanded: new Set([13]), policy })
    expect(view.get('.who-link').attributes('aria-expanded')).toBe('true')
    const context = view.get('.record-context').text()
    for (const text of ['Source #4', '定时巡检', 'gpt-6.1-sol', 'gpt-6.2-sol', '调用 1 / 1', '已达失败门槛', '当前有效计数 · 0', '已暂停调度']) {
      expect(context).toContain(text)
    }
    expect(view.get('.decision-cell').text()).toBe('无关联处置')
    expect(view.find('.linked-action').exists()).toBe(false)
  })

  it.each([
    ['removed', 'pause', '已暂停调度'], ['removed', 'move', '已移组'], ['removed', undefined, '已移出'],
    ['conflict', 'move', '待人工核对'], ['restored', 'move', '已恢复'], ['taken_over', 'pause', '已人工接管']
  ] as const)('按关联处置自身的 %s / %s 状态显示 %s', async (action_state, action_control_kind, text) => {
    const view = table([{ ...run, action_id: 42, action_state, action_control_kind, action_sync: 'synced' }])
    expect(view.get('.check-cell').text()).toContain('未通过')
    const link = view.get('[data-testid="monitor-linked-action-13"]')
    expect(link.text()).toBe(text)
    expect(link.attributes('aria-label')).toContain('关联处置 #42')
    await link.trigger('click')
    expect(view.emitted('action')).toEqual([[42]])
  })

  it('旧记录有 ID 无状态仍能查看，孤立状态不能生成处置链接', async () => {
    const view = table([{ ...run, action_id: 42, policy_deleted: true }])
    expect(view.get('.linked-action').text()).toBe('关联处置 #42')
    expect(view.text()).toContain('策略已删除')
    expect(view.get('.archived').text()).toContain(run.policy_name)
    expect(view.find('.policy-link').exists()).toBe(false)
    await view.setProps({ runs: [{ ...run, action_state: 'restored', action_sync: 'timeout' }] })
    expect(view.find('.linked-action').exists()).toBe(false)
    expect(view.get('.decision-cell').text()).toBe('无关联处置')
  })

  it('仅在已有可信判定时突出得分，执行中或结果状态不一致时保留运行状态', () => {
    const passed = { ...result, correct: 1, incorrect: 0 }
    const view = table([
      { ...run, reason: '', result: passed },
      { ...run, id: 14 },
      { ...run, id: 15, status: 'running', result: passed },
      { ...run, id: 16, status: 'running', result: { ...passed, status: 'running' } }
    ])
    const cells = view.findAll('.check-cell')
    expect(cells[0].get('.mark').text()).toBe('1 / 1')
    expect(cells[0].get('.secondary').text()).toBe('通过')
    expect(cells[1].get('.mark').text()).toBe('0 / 1')
    expect(cells[1].get('.secondary').text()).toBe('未通过')
    expect(cells[1].get('.sr-only').text()).toBe('正确 0 / 可判分 1')
    for (const cell of cells.slice(2)) {
      expect(cell.get('.mark').text()).not.toMatch(/1 \/ 1|通过/)
      expect(cell.find('.badge-success, .miss').exists()).toBe(false)
    }
  })

  it('技术异常和关联处置同步风险分别可见', async () => {
    const failed = { ...result, status: 'failed', failed: 1, scored: 0, incorrect: 0, reason: 'rate_limited' }
    const view = table([{
      ...run, status: 'failed', reason: failed.reason, result: failed,
      action_id: 42, action_state: 'removed', action_control_kind: 'pause', action_sync: 'timeout'
    }])
    expect(view.get('.check-cell').text()).toContain('请求受到限流，原因未确认')
    expect(view.get('.check-cell').text()).not.toMatch(/未通过|正确/)
    expect(view.get('.decision-cell').text()).toContain('同步超时')
    await view.setProps({ expanded: new Set([13]) })
    expect(view.get('.record-context').text()).toContain('不触发自动处理')
  })

  it.each(['zh', 'en'] as const)('%s 保留每个窗口的重置证据，不推断未知重置或策略等待', async locale => {
    const reset_at = '2026-12-20T05:30:00Z'
    const failed: MonitorResult = {
      ...result, status: 'failed', failed: 1, scored: 0, incorrect: 0, reason: 'rate_limited',
      rate_limit: { kind: 'window', source: 'http_429', windows: [{ minutes: 300, reset_at }, { minutes: 10080 }] }
    }
    const view = table([{ ...run, status: 'failed', reason: failed.reason, result: failed }], [], locale)
    const cell = view.get('.check-cell')
    expect(cell.text()).toContain(locale === 'zh' ? '5 小时 / 7 天额度用尽' : '5h / 7d quota reached')
    expect(cell.get('.note').attributes('title')).toContain('HTTP 429')
    expect(cell.text()).not.toMatch(/未通过|正确|Did not pass|admin\./)
    await view.setProps({ expanded: new Set([13]) })
    const details = view.get('[data-testid="candy-limit-details"]')
    expect(details.findAll('time').map(node => node.attributes('datetime'))).toEqual([reset_at])
    expect(details.text()).toContain(locale === 'zh' ? '未知' : 'Unknown')
    expect(details.text()).toContain(locale === 'zh' ? '不触发自动处理' : 'no automatic action')
    expect(details.text()).not.toMatch(/等待至|下次计划|on hold|Next check|admin\./)
  })

  it('未知 HTTP 429 只给通用提示，不从重试时间猜测额度、余额或恢复', async () => {
    const failed: MonitorResult = {
      ...result, status: 'failed', failed: 1, scored: 0, incorrect: 0, reason: 'rate_limited',
      rate_limit: { kind: 'unknown', source: 'http_429', retry_at: '2026-12-20T05:10:10Z' }
    }
    const view = table([{ ...run, status: 'failed', reason: failed.reason, result: failed }])
    await view.setProps({ expanded: new Set([13]) })
    expect(view.get('.check-cell').text()).toContain('请求受到限流，原因未确认')
    const details = view.get('[data-testid="candy-limit-details"]')
    expect(details.text()).toContain('HTTP 429')
    expect(details.text()).toContain('上游建议重试')
    expect(details.text()).not.toMatch(/欠费|余额|额度|预计重置|已恢复|等待至/)
  })

  it('处置记录同时保留移组方向、同步与缓存异常', () => {
    const view = table([], [action])
    expect(view.text()).toContain('#4 → East #8')
    expect(view.text()).toContain('同步超时')
    expect(view.text()).toContain('等待缓存确认')
    expect(view.text()).not.toContain('网关保护已生效')
  })

  it('同日恢复显示时分秒，跨日恢复还标明日期', () => {
    const start = new Date(2026, 10, 16, 23, 10).toISOString()
    const sameDay = new Date(2026, 10, 16, 23, 11, 29).toISOString()
    const nextDay = new Date(2026, 10, 17, 1, 13).toISOString()
    const view = table([], [sameDay, nextDay].map((restored_at, i) => ({
      ...action, state: 'restored', id: 42 + i, removed_at: start, restored_at
    })))
    const [same, next] = view.findAll('.decision-cell time')
    expect(same.text()).toBe('恢复于 ' + eventTime(sameDay))
    expect(next.text()).toContain('恢复于 ' + eventDate(nextDay))
    expect(next.text()).toContain('01:13')
    expect(next.attributes('datetime')).toBe(nextDay)
    expect(next.attributes('title')).toContain('01:13:00')
  })

  it('英文缺少关联时保持中性', () => {
    const view = table([run], [], 'en')
    expect(view.get('.decision-cell').text()).toBe('No linked action')
    expect(view.text()).not.toMatch(/admin\.candy|Restored|Suspended/)
  })
})
