import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { fixtureToken } from '@/api/__tests__/candyEvaluationFixtures'
import { candyMonitorAPI, type MonitorConfig, type MonitorPolicy, type MonitorSettings } from '@/api/admin/candyMonitor'
import { list as listAccounts } from '@/api/admin/accounts'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import ContinuousPolicyEditor from '../ContinuousPolicyEditor.vue'
import { newContinuousConfig } from '../continuous'

const user = { id: 47, role: 'admin', status: 'active' }
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isAuthenticated: true, isAdmin: true, user }) }))
vi.mock('@/components/auth/TotpStepUpDialog.vue', () => ({ default: { template: '<span />' } }))
vi.mock('@/api/admin/accounts', () => ({ list: vi.fn() }))
vi.mock('@/api/admin/groups', () => ({ list: vi.fn(async () => ({
  items: [{ id: 3, name: 'Alpha', account_count: 5 }, { id: 8, name: 'Beta', account_count: 1 }]
})) }))
vi.mock('@/api/admin/candyMonitor', () => ({
  monitorOperationID: () => 'local-op',
  candyMonitorAPI: { settings: vi.fn(), policy: vi.fn(), previewContinuous: vi.fn(), saveContinuous: vi.fn(), effortOptions: vi.fn() }
}))

const api = vi.mocked(candyMonitorAPI)
const accounts = vi.mocked(listAccounts)
const time = '2026-12-21T01:00:00Z'
const settings: MonitorSettings = {
  version: 8, enabled: true, fleet_ready: true, guard_ready: true, guard_reason: '', allow_auto_restore: false,
  allow_removal: false, daily_budget: 50, account_budget: 5, concurrency: 1, used: 0, reserved: 0, uncertain: 0,
  running: 0, unresolved: 0, mode: 'standard', as_of: time
}
function existing(patch: Partial<MonitorConfig> = {}): MonitorPolicy {
  return {
    id: 10, version: 1, state: 'paused', created_at: time, updated_at: time, targets: [],
    config: { ...newContinuousConfig(), name: 'Live', group_id: 3, failure_action: 'pause', failure_threshold: 3, ...patch }
  }
}
const id = (key: string) => '[data-testid="monitor-' + key + '"]'
const field = (key: string) => '[name="' + key + '"]'
const select = (key: string) => '[name="selected_account"][value="' + key + '"]'
const groups = id('group-account-type')
const recovery = id('recovery-mode')
const restore = id('auto-restore')
const actions = 'input[type="radio"]' + field('failure_action')
const conditions = recovery + ' input[type="radio"]' + field('recovery_mode')

async function open(props: { existing?: MonitorPolicy, group?: number, accounts?: number[] } = { group: 3 }, locale = 'zh') {
  const wrapper = mount(ContinuousPolicyEditor, {
    attachTo: document.body,
    props: { settings, ...props },
    global: {
      stubs: { teleport: true },
      plugins: [createI18n({ legacy: false, locale, messages: { zh, en } })]
    }
  })
  await flushPromises()
  return wrapper
}

type Editor = Awaited<ReturnType<typeof open>>

function restoreCheckbox(wrapper: Editor) {
  const checkbox = wrapper.get<HTMLInputElement>(restore)
  expect(checkbox.element).toBeInstanceOf(HTMLInputElement)
  expect(checkbox.element.type).toBe('checkbox')
  expect(checkbox.attributes('role')).not.toBe('switch')
  expect(checkbox.attributes('aria-describedby')).toContain('monitor-restore-help')
  return checkbox
}

function expectChecked(wrapper: Editor, group: string, value: string) {
  const selected = wrapper.findAll<HTMLInputElement>(group).filter(radio => radio.element.checked)
  expect(selected.map(radio => radio.element.value)).toEqual([value])
}

function expectGroupControls(wrapper: Editor, action: 'none' | 'pause' | 'move', autoRestore = action !== 'none') {
  const inactive = action === 'none'
  expectChecked(wrapper, actions, action)
  const checkbox = restoreCheckbox(wrapper)
  expect(checkbox.element.checked).toBe(autoRestore)
  expect(wrapper.get(id('recovery')).isVisible()).toBe(!inactive)
  for (const [row, hidden] of [
    ['.threshold-line', inactive], ['.destination', action !== 'move'],
    ['.recovery', inactive], ['.passes-line', !autoRestore]
  ] as const) {
    const slot = wrapper.get<HTMLElement>(row)
    expect(slot.element.hasAttribute('inert')).toBe(hidden)
    expect(slot.element.style.visibility).toBe(hidden ? 'hidden' : '')
    expect(slot.element.style.display).not.toBe('none')
    expect(slot.isVisible()).toBe(!hidden)
  }
  for (const [name, disabled] of [
    ['failure_threshold', inactive],
    ['target_group_id', action !== 'move'],
    ['auto_restore', inactive],
    ['recovery_passes', !autoRestore]
  ] as const) {
    const control = wrapper.get(field(name))
    expect(control.isVisible()).toBe(!disabled)
    expect(control.element.matches(':disabled')).toBe(disabled)
  }
  const presets = wrapper.findAll<HTMLInputElement>(conditions)
  expect(presets.map(option => option.element.value)).toEqual(['next_pass', 'three_passes'])
  for (const preset of presets) {
    expect(preset.isVisible()).toBe(autoRestore)
    expect(preset.element.matches(':disabled')).toBe(!autoRestore)
  }
  if (!autoRestore) {
    const steps = wrapper.findAll(inactive ? '.stepper button, .pass-stepper button' : '.pass-stepper button')
    expect(steps).toHaveLength(inactive ? 4 : 2)
    for (const step of steps) {
      expect(step.isVisible()).toBe(false)
      expect(step.element.matches(':disabled')).toBe(true)
    }
  }
}

async function choose(wrapper: Editor, group: string, value: string) {
  const radio = wrapper.get<HTMLInputElement>(group + '[value="' + value + '"]')
  expect(radio.element.disabled).toBe(false)
  await radio.setValue(true)
  expectChecked(wrapper, group, value)
}

async function save(wrapper: Editor) {
  await wrapper.get(id('save')).trigger('click')
  await flushPromises()
  expect(api.previewContinuous).toHaveBeenCalledTimes(1)
  expect(api.saveContinuous).toHaveBeenCalledTimes(1)
  expect(api.previewContinuous.mock.calls[0][1]).toBe(false)
  expect(api.saveContinuous.mock.calls[0][1]).toBe(false)
  const sent = api.saveContinuous.mock.calls[0][0].config
  expect(api.previewContinuous.mock.calls[0][0]).toEqual(sent)
  return sent
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.clearAllMocks()
  localStorage.setItem('auth_user', JSON.stringify(user))
  localStorage.setItem('auth_token', fixtureToken(user.id))
  accounts.mockImplementation(async (_page, _size, filters) => {
    const items = [
      { id: 11, name: 'One', platform: 'openai', type: 'oauth' },
      { id: 20, name: 'Two', platform: 'openai', type: 'apikey' }
    ].filter(row => !filters?.type || row.type === filters.type)
    return { page: 1, pages: 1, total: items.length, page_size: 20, items } as Awaited<ReturnType<typeof listAccounts>>
  })
  api.settings.mockResolvedValue(settings)
  api.effortOptions.mockImplementation(async ({ model }) => ({ model, members: 0, sampled: 0, available: 0, efforts: {} }))
  api.previewContinuous.mockImplementation(async config => ({
    config, site_version: 8, preview_id: 'reviewed', expires_at: '2099-01-01T00:00:00Z',
    eligible: 0, targets: [], warnings: [], planned_24h: 0, available_24h: 0, estimated_7d: 0, removal_block: ''
  }))
  api.saveContinuous.mockImplementation(async (preview, enabled) => ({
    ...existing(), version: 2, state: enabled ? 'enabled' : 'paused', config: preview.config
  }))
})
afterEach(() => {
  localStorage.removeItem('auth_user')
  localStorage.removeItem('auth_token')
})

describe('巡检题型', () => {
  const modes = 'input[type="radio"]' + field('mode')
  it.each(['zh', 'en'])('%s 新建分组策略默认为随机题，可按固定题保存', async locale => {
    const wrapper = await open({ group: 3 }, locale)
    expect(wrapper.findAll<HTMLInputElement>(modes).map(item => item.element.value)).toEqual(['random', 'fixed'])
    expectChecked(wrapper, modes, 'random')
    const hint = () => wrapper.get('#monitor-question-hint [aria-hidden="false"]').text()
    expect(hint()).toContain(locale === 'zh' ? '每轮随机 1 题' : 'one random question')
    await choose(wrapper, modes, 'fixed')
    expect(hint()).toContain(locale === 'zh' ? '同一道固定题' : 'same fixed question')
    await choose(wrapper, actions, 'move')
    await wrapper.get(field('target_group_id')).setValue('8')
    await choose(wrapper, conditions, 'three_passes')
    expect(await save(wrapper)).toMatchObject({
      mode: 'fixed', rounds: 1, effort: 'medium', group_id: 3, account_ids: [], recovery_mode: 'three_passes'
    })
  })

  it('仅切换题型也会保护草稿，切回原题型不保存，已有账号策略保留其余字段', async () => {
    const policy = existing({ group_id: 0, account_ids: [11], mode: 'fixed', recovery_mode: 'after_4_passes' })
    const wrapper = await open({ existing: policy })
    expectChecked(wrapper, modes, 'fixed')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await choose(wrapper, modes, 'random')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
    await choose(wrapper, modes, 'fixed')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await choose(wrapper, modes, 'random')
    expect(await save(wrapper)).toEqual({ ...policy.config, mode: 'random' })
  })

  it('仅修改题型后关闭需要确认放弃', async () => {
    const wrapper = await open({ existing: existing() })
    await choose(wrapper, modes, 'fixed')
    await wrapper.get('.drawer-overlay').trigger('click')
    expect(wrapper.get(id('discard')).isVisible()).toBe(true)
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })
})

describe('动态分组和手动账号的类型选择', () => {
  it('查看成员跟随分组和类型，预览结果不写进策略名单', async () => {
    const wrapper = await open({})
    expect(wrapper.find(id('show-members')).exists()).toBe(false)
    await wrapper.get(field('group_id')).setValue('3')
    expect(accounts).not.toHaveBeenCalled()
    await wrapper.get(id('show-members')).trigger('click')
    await flushPromises()
    expect(wrapper.get(id('group-members')).findAll('li')).toHaveLength(2)
    await wrapper.get(groups).setValue('oauth')
    await flushPromises()
    expect(wrapper.get(id('group-members')).findAll('li')).toHaveLength(1)
    expect(wrapper.get(id('group-members')).text()).toContain('One')
    expect(wrapper.get(id('group-members')).text()).not.toContain('Two')
    await wrapper.get(field('group_id')).setValue('8')
    await flushPromises()
    expect(accounts.mock.calls.at(-1)?.[2]).toMatchObject({ group: '8', type: 'oauth' })
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(await save(wrapper)).toMatchObject({ group_id: 8, account_type: 'oauth', account_ids: [] })
  })

  it('仅展开分组名单不会标记为编辑，也不会触发预检', async () => {
    const wrapper = await open({ existing: existing() })
    await wrapper.get(id('show-members')).trigger('click')
    await flushPromises()
    expect(wrapper.get(id('group-members')).text()).toContain('当前匹配 2 个账号')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get('.modal-header button').trigger('click')
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(wrapper.find(id('discard')).exists()).toBe(false)
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })

  it.each([['oauth', 'OAuth'], ['apikey', 'API Key']])('动态分组只提交所选的 %s 类型，摘要显示范围和类型', async (value, label) => {
    const wrapper = await open()
    expect(wrapper.get<HTMLSelectElement>(groups).element.value).toBe('')
    expect(wrapper.get(groups).element.closest('label')?.textContent).toContain('账号类型')
    expect(wrapper.get(id('scope-summary')).text()).toContain('Alpha · #3')
    expect(wrapper.get(id('scope-summary')).text()).toContain('全部类型')
    expect(wrapper.text()).not.toMatch(/3600|720 次|预算|预计用量|每天最多/)
    await wrapper.get(groups).setValue(value)
    expect(wrapper.get(id('dynamic-scope')).text()).toContain(label)
    expect(wrapper.get(id('dynamic-scope')).text()).toContain('后续新加入')
    expect(wrapper.get(id('scope-summary')).text()).toContain(label)
    expect(wrapper.get(id('scope-summary')).text()).not.toContain('全部类型')
    expect(wrapper.text()).not.toMatch(/3600|720 次|预算|预计用量|每天最多/)
    expect(accounts).not.toHaveBeenCalled()
    const config = await save(wrapper)
    expect(config).toMatchObject({ group_id: 3, account_ids: [], account_type: value })
    expect(config).not.toHaveProperty('recovery_mode')
  })

  it('取消已保存的类型限制时省略字段并启用保存，改回原类型无需保存', async () => {
    const wrapper = await open({ existing: existing({ account_type: 'oauth' }) })
    expect(wrapper.get<HTMLSelectElement>(groups).element.value).toBe('oauth')
    await wrapper.get(groups).setValue('apikey')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
    await wrapper.get(groups).setValue('oauth')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get(groups).setValue('')
    expect(await save(wrapper)).not.toHaveProperty('account_type')
  })

  it('手动模式的类型筛选不改变已选账号，不写入动态分组条件', async () => {
    const wrapper = await open()
    await wrapper.get(groups).setValue('oauth')
    await wrapper.get(id('scope-accounts')).trigger('click')
    await flushPromises()
    const filter = wrapper.get<HTMLSelectElement>(id('account-type-filter'))
    expect(filter.element.value).toBe('')
    expect(filter.element.closest('label')?.textContent).toContain('账号类型')
    expect(wrapper.get(field('account_group')).element.closest('label')?.textContent).toContain('账号分组')
    await filter.setValue('oauth')
    await flushPromises()
    await wrapper.get(select('11')).setValue(true)
    await filter.setValue('apikey')
    await flushPromises()
    expect(wrapper.find(select('11')).exists()).toBe(false)
    expect(wrapper.get(id('remove-account-11')).text()).toContain('One')
    expect(wrapper.get(id('remove-account-11')).text()).toContain('OAuth')
    expect(wrapper.get(id('remove-account-11')).attributes('aria-label')).toContain('OAuth')
    expect(wrapper.get(id('scope-summary')).text()).toContain('OAuth')
    expect(wrapper.get(id('scope-summary')).text()).not.toContain('API Key')
    await wrapper.get(select('20')).setValue(true)
    expect(wrapper.get(id('remove-account-20')).text()).toContain('API Key')
    expect(wrapper.get(id('scope-summary')).text()).toContain('OAuth + API Key')
    await wrapper.get(id('scope-group')).trigger('click')
    expect(wrapper.get<HTMLSelectElement>(groups).element.value).toBe('oauth')
    await wrapper.get(id('scope-accounts')).trigger('click')
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>(select('11')).element.checked).toBe(true)
    expect(wrapper.get<HTMLInputElement>(select('20')).element.checked).toBe(true)
    const config = await save(wrapper)
    expect(config).toMatchObject({ group_id: 0, account_ids: [11, 20] })
    expect(config).not.toHaveProperty('account_type')
  })

  it('深链有尚未读取的账号时仍显示其 ID，不能用已加载的部分账号推断全部类型', async () => {
    const wrapper = await open({ accounts: [11, 33] })
    const scope = wrapper.get(id('scope-summary')).text()
    expect(scope).toContain('One · #11')
    expect(scope).toContain('#33')
    expect(scope).not.toMatch(/OAuth|API Key/)
    expect((await save(wrapper)).account_ids).toEqual([11, 33])
  })

  it('新建策略底栏仅保存配置，不提供开启入口或推算用量', async () => {
    const wrapper = await open()
    await wrapper.setProps({ settings: { ...settings, version: settings.version + 1, enabled: false } })
    const footer = wrapper.get('.modal-footer')
    expect(footer.get(id('save')).text()).toBe('保存策略')
    expect(wrapper.find(id('policy-enabled')).exists()).toBe(false)
    expect(wrapper.find('#monitor-enable-hint').exists()).toBe(false)
    expect(wrapper.find('#monitor-risk').exists()).toBe(false)
    expect(wrapper.text()).not.toMatch(/保存并开启|同时开启站点巡检|上游费用|需在策略卡片重新启动/)
    await wrapper.get(field('interval_seconds')).setValue(1)
    expect(wrapper.text()).not.toMatch(/预计用量|预算|上限|86400|每天最多/)
    expect(wrapper.text()).toContain('可能顺延或跳过')
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect((await save(wrapper)).interval_seconds).toBe(1)
  })

  it.each(['draft', 'paused', 'enabled'] as const)('编辑 %s 策略都只保存配置，运行中明确提示暂停和重启方式', async state => {
    const original = { ...existing(), state }
    const wrapper = await open({ existing: original })
    expect(wrapper.find(id('policy-enabled')).exists()).toBe(false)
    await wrapper.get(field('interval_seconds')).setValue(45)
    const submit = wrapper.get(id('save'))
    if (state === 'enabled') {
      expect(submit.text()).toBe('保存并暂停')
      expect(submit.attributes('aria-describedby')).toContain('monitor-save-warning')
      const note = wrapper.get('#monitor-save-warning').text()
      expect(note).toContain('取消在途任务并重置连续计数')
      expect(note).toContain('需在策略卡片重新启动')
    } else {
      expect(submit.text()).toBe('保存策略')
      expect(wrapper.text()).not.toContain('需在策略卡片重新启动')
    }
    expect((await save(wrapper)).interval_seconds).toBe(45)
    expect(api.previewContinuous.mock.calls[0][3]).toEqual(original)
    expect(api.saveContinuous.mock.calls[0][2]).toEqual(original)
  })
})

describe('策略恢复条件', () => {
  it.each(['zh', 'en'])('%s 分行设置保留控件焦点，读屏名称和描述对应可见字段', async locale => {
    const wrapper = await open({ group: 3 }, locale)
    const recoveryTitle = wrapper.get(id('recovery')).attributes('aria-labelledby')
    expect(wrapper.get('#' + recoveryTitle).text()).toBe(locale === 'zh' ? '恢复方式' : 'Recovery')
    const target = wrapper.get(field('target_group_id'))
    const passes = wrapper.get(field('recovery_passes'))
    const trigger = wrapper.get(field('failure_threshold'))
    for (const control of [trigger, passes]) {
      const label = wrapper.get('label[for="' + control.attributes('id') + '"]').text()
      expect(control.attributes('aria-label')).toContain(label)
    }
    expect(wrapper.get('.stepper').attributes('aria-describedby')).toBe('monitor-technical')
    expect(wrapper.get('#monitor-technical').text()).toContain(locale === 'zh' ? '超时' : 'Timeouts')
    expect(wrapper.get('.pass-stepper').attributes('aria-describedby')).toBe('monitor-restore-help')
    for (const action of ['move', 'none', 'pause', 'move']) {
      const radio = wrapper.get<HTMLInputElement>(actions + '[value="' + action + '"]')
      radio.element.focus()
      await choose(wrapper, actions, action)
      expect(document.activeElement).toBe(radio.element)
      const note = wrapper.get('#' + radio.attributes('aria-describedby'))
      expect(note.isVisible()).toBe(true)
      expect(wrapper.get(field('target_group_id')).element).toBe(target.element)
      expect(wrapper.get(field('recovery_passes')).element).toBe(passes.element)
      expect(wrapper.get(field('failure_threshold')).element).toBe(trigger.element)
      if (action === 'move') {
        expect(target.attributes('aria-describedby')).toBe('monitor-move-source handling-note-move')
        expect(wrapper.get('#monitor-move-source').text()).toContain('Alpha')
      } else {
        expect(target.attributes('aria-describedby')).toBeUndefined()
      }
    }
  })

  it('选中处理方式后显示对应影响，移组路线按来源组更新，不能移入来源组', async () => {
    const wrapper = await open()
    expect(wrapper.get('#handling-note-none').isVisible()).toBe(true)
    expect(wrapper.get('#handling-note-move').isVisible()).toBe(false)
    await choose(wrapper, actions, 'pause')
    expect(wrapper.get('#handling-note-pause').text()).toContain('全站暂停')
    expect(wrapper.get('#handling-note-pause').isVisible()).toBe(true)
    await choose(wrapper, actions, 'move')
    expect(wrapper.get('#handling-note-move').isVisible()).toBe(true)
    expect(wrapper.get('#handling-note-pause').isVisible()).toBe(false)
    expect(wrapper.get(id('move-source')).text()).toContain('Alpha')
    await wrapper.get(field('target_group_id')).setValue('8')
    await wrapper.get(field('group_id')).setValue('8')
    expect(wrapper.get(id('move-source')).text()).toContain('Beta')
    expect(wrapper.get<HTMLSelectElement>(field('target_group_id')).element.value).toBe('0')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })

  it('快捷间隔和自定义输入同步，保存实际输入的秒数', async () => {
    const wrapper = await open()
    const interval = wrapper.get<HTMLInputElement>(field('interval_seconds'))
    const shortcut = (seconds: number) => wrapper.get(id('seconds-' + seconds))
    expect(interval.element.value).toBe('120')
    expect(shortcut(120).attributes('aria-pressed')).toBe('true')
    for (const seconds of [60, 300, 120]) {
      await shortcut(seconds).trigger('click')
      expect(interval.element.value).toBe(String(seconds))
      expect(shortcut(seconds).attributes('aria-pressed')).toBe('true')
    }
    await interval.setValue('431')
    for (const seconds of [60, 120, 300]) expect(shortcut(seconds).attributes('aria-pressed')).toBe('false')
    expect((await save(wrapper)).interval_seconds).toBe(431)
  })

  it('调整失败次数保留手填值，越界或清空时阻止步进和提交', async () => {
    const wrapper = await open()
    await choose(wrapper, actions, 'pause')
    const value = wrapper.get<HTMLInputElement>(field('failure_threshold'))
    const decrease = wrapper.get<HTMLButtonElement>('[aria-label="减少连续答错次数"]')
    const increase = wrapper.get<HTMLButtonElement>('[aria-label="增加连续答错次数"]')
    expect(value.element.value).toBe('1')
    expect(decrease.element.disabled).toBe(true)
    await increase.trigger('click')
    expect(value.element.value).toBe('2')
    await value.setValue('3')
    await increase.trigger('click')
    expect(value.element.value).toBe('4')
    await decrease.trigger('click')
    expect(value.element.value).toBe('3')
    await value.setValue('1')
    expect(decrease.element.disabled).toBe(true)
    await value.setValue('100')
    expect(increase.element.disabled).toBe(true)
    for (const bad of ['0', '101', '1.5', '']) {
      await value.setValue(bad)
      expect(value.attributes('aria-invalid')).toBe('true')
      expect(increase.element.disabled && decrease.element.disabled).toBe(true)
      expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    }
    await value.setValue('7')
    await choose(wrapper, actions, 'none')
    await choose(wrapper, actions, 'pause')
    expect(wrapper.get<HTMLInputElement>(field('failure_threshold')).element.value).toBe('7')
    expect((await save(wrapper)).failure_threshold).toBe(7)
  })

  it.each([2, 5, 100])('自定义连续通过 %i 轮，预检与保存使用同一阈值', async count => {
    const wrapper = await open()
    await choose(wrapper, actions, 'move')
    await wrapper.get(field('target_group_id')).setValue('8')
    const passes = wrapper.get<HTMLInputElement>(field('recovery_passes'))
    expect(passes.element.value).toBe('1')
    await passes.setValue(String(count))
    expect(wrapper.find(conditions + ':checked').exists()).toBe(false)
    expect(wrapper.get('#monitor-restore-help').text()).toContain('连续 ' + count + ' 轮通过')
    await restoreCheckbox(wrapper).setValue(false)
    expectGroupControls(wrapper, 'move', false)
    await restoreCheckbox(wrapper).setValue(true)
    expect(wrapper.get<HTMLInputElement>(field('recovery_passes')).element.value).toBe(String(count))
    expect(await save(wrapper)).toMatchObject({
      recovery_mode: 'after_' + count + '_passes', failure_threshold: 1, failure_action: 'move', target_group_id: 8
    })
  })

  it('恢复轮数可手填、步进或快捷选择，清空、小数及越界时禁用提交并能定位输入框', async () => {
    const wrapper = await open()
    await choose(wrapper, actions, 'pause')
    const passes = wrapper.get<HTMLInputElement>(field('recovery_passes'))
    const [minus, plus] = wrapper.findAll<HTMLButtonElement>('.pass-stepper button')
    expect(minus.element.disabled).toBe(true)
    await plus.trigger('click')
    expect(passes.element.value).toBe('2')
    expect(wrapper.find(conditions + ':checked').exists()).toBe(false)
    await plus.trigger('click')
    expectChecked(wrapper, conditions, 'three_passes')
    await minus.trigger('click')
    expect(passes.element.value).toBe('2')
    await choose(wrapper, conditions, 'next_pass')
    expect(passes.element.value).toBe('1')
    await choose(wrapper, conditions, 'three_passes')
    expect(passes.element.value).toBe('3')
    await passes.setValue('100')
    expect(plus.element.disabled).toBe(true)
    for (const value of ['0', '101', '2.5', '']) {
      await passes.setValue(value)
      expect(passes.attributes('aria-invalid')).toBe('true')
      expect(minus.element.disabled && plus.element.disabled).toBe(true)
      expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
      await wrapper.get('#monitor-save-hint button').trigger('click')
      expect(document.activeElement).toBe(passes.element)
      await wrapper.get(id('save')).trigger('click')
    }
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    await choose(wrapper, actions, 'none')
    expect(await save(wrapper)).not.toHaveProperty('recovery_mode')
  })

  it('编辑自定义策略时保留原轮数，预检返回不同的轮数时保留草稿且拒绝保存', async () => {
    const wrapper = await open({ existing: existing({ recovery_mode: 'after_5_passes' }) })
    const passes = wrapper.get<HTMLInputElement>(field('recovery_passes'))
    expect(passes.element.value).toBe('5')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await passes.setValue('2')
    const preview = api.previewContinuous.getMockImplementation()!
    api.previewContinuous.mockImplementationOnce(async (...args) => {
      const reviewed = await preview(...args)
      return { ...reviewed, config: { ...reviewed.config, recovery_mode: 'after_4_passes' } }
    })
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous.mock.calls[0][0].recovery_mode).toBe('after_2_passes')
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(passes.element.value).toBe('2')
    await wrapper.get('.drawer-overlay').trigger('click')
    expect(wrapper.get(id('discard')).isVisible()).toBe(true)
  })

  it('切换失败处理时保留行位置，只显示和启用当前方式所需的字段', async () => {
    const wrapper = await open()
    const visible = wrapper.findAll<HTMLInputElement>(actions).filter(radio => radio.isVisible())
    expect(visible.map(radio => radio.element.value)).toEqual(['none', 'pause', 'move'])
    expectGroupControls(wrapper, 'none')

    await choose(wrapper, actions, 'pause')
    expectGroupControls(wrapper, 'pause')
    expect(wrapper.get<HTMLInputElement>(field('failure_threshold')).element.value).toBe('1')
    expectChecked(wrapper, conditions, 'next_pass')
    await choose(wrapper, conditions, 'three_passes')
    expectChecked(wrapper, actions, 'pause')
    await choose(wrapper, conditions, 'next_pass')
    await choose(wrapper, actions, 'move')
    expectGroupControls(wrapper, 'move')
    expectChecked(wrapper, conditions, 'next_pass')
    await choose(wrapper, actions, 'none')
    expectGroupControls(wrapper, 'none')
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('切换移组、停止调用和不处理时保留目标组、自定义次数与自动恢复选择', async () => {
    const wrapper = await open()
    await choose(wrapper, actions, 'move')
    await wrapper.get(field('target_group_id')).setValue('8')
    await wrapper.get(field('failure_threshold')).setValue('7')
    await wrapper.get(field('recovery_passes')).setValue('5')
    await choose(wrapper, actions, 'none')
    expectGroupControls(wrapper, 'none')
    await choose(wrapper, actions, 'pause')
    expectGroupControls(wrapper, 'pause')
    expect(wrapper.get<HTMLInputElement>(field('recovery_passes')).element.value).toBe('5')
    await restoreCheckbox(wrapper).setValue(false)
    await choose(wrapper, actions, 'none')
    await choose(wrapper, actions, 'move')
    expectGroupControls(wrapper, 'move', false)
    expect(wrapper.get<HTMLSelectElement>(field('target_group_id')).element.value).toBe('8')
    expect(wrapper.get<HTMLInputElement>(field('failure_threshold')).element.value).toBe('7')
    await restoreCheckbox(wrapper).setValue(true)
    expect(wrapper.get<HTMLInputElement>(field('recovery_passes')).element.value).toBe('5')
    expect(await save(wrapper)).toMatchObject({
      failure_action: 'move', target_group_id: 8, failure_threshold: 7, recovery_mode: 'after_5_passes'
    })
  })

  it('禁用后不再显示无效次数的错误，重新选择时保留原输入，不处理时仅提交默认值', async () => {
    const wrapper = await open()
    await choose(wrapper, actions, 'move')
    await wrapper.get(field('target_group_id')).setValue('8')
    await wrapper.get(field('failure_threshold')).setValue('101')
    await wrapper.get(field('recovery_passes')).setValue('0')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await choose(wrapper, actions, 'none')
    expectGroupControls(wrapper, 'none')
    expect(wrapper.find('#monitor-threshold-error').exists()).toBe(false)
    expect(wrapper.find('#monitor-passes-error').exists()).toBe(false)
    for (const name of ['failure_threshold', 'recovery_passes']) {
      expect(wrapper.get(field(name)).attributes('aria-invalid')).not.toBe('true')
    }
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
    await choose(wrapper, actions, 'move')
    expect(wrapper.get<HTMLInputElement>(field('failure_threshold')).element.value).toBe('101')
    expect(wrapper.get<HTMLInputElement>(field('recovery_passes')).element.value).toBe('0')
    expect(wrapper.get('#monitor-threshold-error').isVisible()).toBe(true)
    expect(wrapper.get('#monitor-passes-error').isVisible()).toBe(true)
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await choose(wrapper, actions, 'none')
    const config = await save(wrapper)
    expect(config).toMatchObject({ failure_action: 'none', target_group_id: 0, failure_threshold: 1 })
    expect(config).not.toHaveProperty('recovery_mode')
  })

  it('移组目标已失效时改为停止调用，关闭自动恢复后忽略无效轮数', async () => {
    const wrapper = await open({ existing: existing({ failure_action: 'move', target_group_id: 99, recovery_mode: 'next_pass' }) })
    const destination = wrapper.get(field('target_group_id'))
    expect(destination.attributes('aria-invalid')).toBe('true')
    expect(wrapper.text()).toContain('原分组已不可用')
    await choose(wrapper, actions, 'pause')
    expectGroupControls(wrapper, 'pause')
    expect(wrapper.get(field('target_group_id')).attributes('aria-invalid')).not.toBe('true')
    expect(wrapper.text()).not.toContain('原分组已不可用')
    await wrapper.get(field('recovery_passes')).setValue('')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await restoreCheckbox(wrapper).setValue(false)
    expectGroupControls(wrapper, 'pause', false)
    expect(wrapper.find('#monitor-passes-error').exists()).toBe(false)
    expect(wrapper.get(field('recovery_passes')).attributes('aria-invalid')).not.toBe('true')
    expect(await save(wrapper)).toMatchObject({
      failure_action: 'pause', target_group_id: 0, failure_threshold: 3, recovery_mode: 'manual'
    })
  })

  it.each([{ account_type: 'apikey' }, { recovery_mode: 'manual' }] as const)('预检篡改选择 %o 时禁止发出保存请求', async change => {
    const wrapper = await open()
    await wrapper.get(groups).setValue('oauth')
    await choose(wrapper, actions, 'pause')
    const normalPreview = api.previewContinuous.getMockImplementation()!
    api.previewContinuous.mockImplementationOnce(async (...args) => {
      const preview = await normalPreview(...args)
      return { ...preview, config: { ...preview.config, ...change } }
    })
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(wrapper.get<HTMLSelectElement>(groups).element.value).toBe('oauth')
    expectChecked(wrapper, conditions, 'next_pass')
  })

  it.each(['pause', 'move'])('新建 %s 默认开启后续整轮通过自动恢复，可修改为三轮', async action => {
    const wrapper = await open()
    expectGroupControls(wrapper, 'none')
    await choose(wrapper, actions, action)
    if (action === 'move') await wrapper.get(field('target_group_id')).setValue('8')
    expect(restoreCheckbox(wrapper).element.checked).toBe(true)
    expectChecked(wrapper, conditions, 'next_pass')
    expect(wrapper.get(id('recovery')).text()).toContain('后续整轮测试通过时自动恢复')
    expect(wrapper.get(id('recovery')).text()).toContain('保留管理员手动改动')
    if (action === 'move') {
      await choose(wrapper, conditions, 'three_passes')
      expect(wrapper.get('#monitor-restore-help').text()).toContain('连续 3 轮通过')
      expect(wrapper.get('#monitor-restore-help').text()).toContain('保留管理员手动改动')
      expect(wrapper.get('#monitor-restore-help').text()).not.toContain('后续整轮测试通过时自动恢复')
    }
    expect(await save(wrapper)).toMatchObject({
      failure_action: action, failure_threshold: 1, recovery_mode: action === 'move' ? 'three_passes' : 'next_pass'
    })
  })

  it('关闭自动恢复后原位隐藏并禁用轮数和预设，照常复测，保存为人工恢复', async () => {
    const wrapper = await open()
    await choose(wrapper, actions, 'pause')
    await restoreCheckbox(wrapper).setValue(false)
    expectGroupControls(wrapper, 'pause', false)
    expect(wrapper.get(id('recovery')).text()).toContain('继续按原间隔复测')
    expect(wrapper.get(id('recovery')).text()).toContain('仍需人工恢复')
    expect(await save(wrapper)).toMatchObject({ recovery_mode: 'manual', failure_action: 'pause' })
  })

  it('不处理时清理全部恢复相关参数，切回已选条件不会产生多余写入', async () => {
    const wrapper = await open({ existing: existing({ recovery_mode: 'three_passes' }) })
    await restoreCheckbox(wrapper).setValue(false)
    await restoreCheckbox(wrapper).setValue(true)
    expectChecked(wrapper, conditions, 'three_passes')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await choose(wrapper, actions, 'none')
    expectGroupControls(wrapper, 'none')
    const config = await save(wrapper)
    expect(config.failure_action).toBe('none')
    expect(config).not.toHaveProperty('recovery_mode')
  })

  it.each([
    ['none', 3], ['none', 8], ['pause', 3], ['pause', 8]
  ] as const)('编辑旧策略 %s 并仅修改间隔时保留原答错阈值 %i', async (action, threshold) => {
    const wrapper = await open({ existing: existing({ failure_action: action, failure_threshold: threshold }) })
    const counter = wrapper.get<HTMLInputElement>(field('failure_threshold'))
    expect(counter.element.value).toBe(String(threshold))
    expect(counter.element.disabled).toBe(action === 'none')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get(field('interval_seconds')).setValue(90)
    expect(await save(wrapper)).toMatchObject({ failure_action: action, failure_threshold: threshold })
  })

  it('旧策略未传恢复设置时回显三轮，修改检测间隔仍保留旧签名字段', async () => {
    const wrapper = await open({ existing: existing() })
    expect(restoreCheckbox(wrapper).element.checked).toBe(true)
    expectChecked(wrapper, conditions, 'three_passes')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get(field('interval_seconds')).setValue(50)
    expect(await save(wrapper)).not.toHaveProperty('recovery_mode')
  })

  it('只修改恢复模式也需要弃稿确认，英文回显模式正常', async () => {
    const wrapper = await open({ existing: existing({ recovery_mode: 'manual' }) }, 'en')
    expect(restoreCheckbox(wrapper).element.checked).toBe(false)
    await restoreCheckbox(wrapper).setValue(true)
    expect(wrapper.get<HTMLInputElement>(field('recovery_passes')).element.value).toBe('3')
    expectChecked(wrapper, conditions, 'three_passes')
    await choose(wrapper, conditions, 'next_pass')
    expect(wrapper.text()).not.toMatch(/admin\.candy|[\u3400-\u9fff]/)
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
    await wrapper.get('.drawer-overlay').trigger('click')
    await flushPromises()
    expect(wrapper.get(id('discard')).text()).toBe('Discard changes')
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })

  it('冲突后显式替换草稿才载入新类型和恢复模式', async () => {
    const wrapper = await open({ existing: existing({ account_type: 'oauth', recovery_mode: 'next_pass' }) })
    api.policy.mockResolvedValueOnce({ ...existing({ account_type: 'apikey', recovery_mode: 'manual' }), version: 2 })
    api.previewContinuous.mockRejectedValueOnce({ status: 409 })
    await wrapper.get(field('name')).setValue('Changed')
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    expect(wrapper.get<HTMLSelectElement>(groups).element.value).toBe('oauth')
    expectChecked(wrapper, conditions, 'next_pass')
    expect(wrapper.get('.modal-footer').text()).toContain('人工恢复')
    await wrapper.get(id('replace-draft')).trigger('click')
    expect(wrapper.get<HTMLSelectElement>(groups).element.value).toBe('apikey')
    expect(restoreCheckbox(wrapper).element.checked).toBe(false)
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })
})
