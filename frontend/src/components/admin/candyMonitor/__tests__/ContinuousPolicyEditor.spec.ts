import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { DOMWrapper, enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createMemoryHistory, createRouter, type Router } from 'vue-router'
import { createI18n } from 'vue-i18n'
import { reactive } from 'vue'
import { fixtureToken } from '@/api/__tests__/candyEvaluationFixtures'
import { candyMonitorAPI, type MonitorConfig, type MonitorPolicy, type MonitorPreview, type MonitorSettings } from '@/api/admin/candyMonitor'
import { list as listAccounts } from '@/api/admin/accounts'
import { list as listGroups } from '@/api/admin/groups'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import ContinuousPolicyEditor from '../ContinuousPolicyEditor.vue'
import PolicyEditor from '../PolicyEditor.vue'
import { newContinuousConfig } from '../continuous'

const admin = { id: 45, role: 'admin', status: 'active' }
const auth = reactive({ isAuthenticated: true, isAdmin: true, user: { ...admin } })
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/components/auth/TotpStepUpDialog.vue', () => ({
  default: { props: ['controller'], template: '<button v-if="controller.visible.value" data-verify @click="controller.onVerified()" />' }
}))
vi.mock('@/api/admin/accounts', () => ({ list: vi.fn() }))
vi.mock('@/api/admin/groups', () => ({ list: vi.fn(async () => ({
  items: [{ id: 3, name: 'Group A', account_count: 2 }, { id: 4, name: 'Group B', account_count: 0 }]
})) }))
vi.mock('@/api/admin/candyEvaluation', () => ({ candyEvaluationAPI: { options: vi.fn() } }))
vi.mock('@/api/admin/candyMonitor', () => ({
  monitorOperationID: vi.fn(() => 'fixture-op'),
  candyMonitorAPI: {
    settings: vi.fn(), policy: vi.fn(), preview: vi.fn(), save: vi.fn(), previewContinuous: vi.fn(), saveContinuous: vi.fn(),
    effortOptions: vi.fn()
  }
}))

const api = vi.mocked(candyMonitorAPI)
const accounts = vi.mocked(listAccounts)
const time = '2026-12-20T13:00:00Z'
const site: MonitorSettings = {
  version: 5, enabled: true, fleet_ready: true, guard_ready: false, guard_reason: '', allow_auto_restore: false,
  allow_removal: false, daily_budget: 10, account_budget: 5, concurrency: 1, used: 0, reserved: 0, uncertain: 0,
  running: 0, unresolved: 0, mode: 'standard', as_of: time
}
const policy: MonitorPolicy = {
  id: 9, version: 1, state: 'enabled', created_at: time, updated_at: time, targets: [],
  config: { ...newContinuousConfig(), name: 'Alpha', group_id: 3 }
}
function preview(config: MonitorConfig, version = site.version): MonitorPreview {
  return {
    config, site_version: version, preview_id: 'reviewed', expires_at: '2099-01-01T00:00:00Z',
    eligible: 0, targets: [], warnings: [], planned_24h: 0, available_24h: 0, estimated_7d: 0, removal_block: ''
  }
}
function page(ids: number[], number = 1, pages = 1) {
  return {
    page: number, page_size: 20, pages, total: ids.length,
    items: ids.map(id => ({ id, name: 'Account ' + id, type: 'oauth', platform: 'openai' }))
  } as Awaited<ReturnType<typeof listAccounts>>
}
function globals(router?: Router, locale = 'zh') {
  return {
    stubs: { teleport: true },
    plugins: [createI18n({ legacy: false, locale, messages: { zh, en } }), ...(router ? [router] : [])]
  }
}
async function open(props: { existing?: MonitorPolicy, accounts?: number[], group?: number, settings?: MonitorSettings } = {}, router?: Router, locale?: string) {
  const wrapper = mount(ContinuousPolicyEditor, {
    attachTo: document.body, props: { settings: site, ...props }, global: globals(router, locale)
  })
  await flushPromises()
  return wrapper
}
async function escape() {
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
  await flushPromises()
}
function unloading() {
  const event = new Event('beforeunload', { cancelable: true })
  window.dispatchEvent(event)
  return event.defaultPrevented
}
const id = (name: string) => '[data-testid="monitor-' + name + '"]'
const check = (account: number) => '[name="selected_account"][value="' + account + '"]'
const failureRadio = (value: string) => 'input[type="radio"][name="failure_action"][value="' + value + '"]'
async function chooseAction(wrapper: Awaited<ReturnType<typeof open>>, value: 'none' | 'pause' | 'move') {
  const radio = wrapper.get<HTMLInputElement>(failureRadio(value))
  expect(radio.element.disabled).toBe(false)
  await radio.setValue(true)
  expect(radio.element.checked).toBe(true)
}
enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.clearAllMocks()
  for (const operation of Object.values(api)) vi.mocked(operation).mockReset()
  accounts.mockReset()
  auth.user = { ...admin }
  localStorage.setItem('auth_user', JSON.stringify(admin))
  localStorage.setItem('auth_token', fixtureToken(admin.id))
  accounts.mockResolvedValue(page([7, 11]))
  api.settings.mockResolvedValue(site)
  api.effortOptions.mockImplementation(async ({ model }) => ({
    model, members: 2, sampled: 2, available: 2, efforts: { medium: 2, high: 2, max: 1 }
  }))
  api.policy.mockResolvedValue(policy)
  api.previewContinuous.mockImplementation(async config => preview(config))
  api.saveContinuous.mockImplementation(async (data, enabled) => ({
    ...policy, version: 2, state: enabled ? 'enabled' : 'paused', config: data.config
  }))
})
afterEach(() => {
  vi.useRealTimers()
  localStorage.removeItem('auth_user')
  localStorage.removeItem('auth_token')
})

describe('按策略设置思考强度', () => {
  const select = 'select[name="effort"]'
  const note = '#monitor-effort-hint'
  it.each(['zh', 'en'])('保留五档选择，仅修改强度也触发未保存保护及暂停保存 (%s)', async locale => {
    const wrapper = await open({ existing: policy }, undefined, locale)
    const field = wrapper.get<HTMLSelectElement>(select)
    expect(field.element.value).toBe('medium')
    expect(field.findAll('option').map(item => item.attributes('value'))).toEqual(['low', 'medium', 'high', 'xhigh', 'max'])
    expect(field.text()).toContain(locale === 'zh' ? '超高 (xhigh)' : 'Extra high')
    expect(unloading()).toBe(false)
    await field.setValue('xhigh')
    expect(unloading()).toBe(true)
    await escape()
    expect(wrapper.get(id('discard')).isVisible()).toBe(true)
    await escape()
    expect(field.element.value).toBe('xhigh')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledWith({ ...policy.config, effort: 'xhigh' }, false, expect.any(AbortSignal), policy)
    expect(api.saveContinuous.mock.calls[0][0].config.effort).toBe('xhigh')
    expect(unloading()).toBe(false)
  })

  it('已选账号统一读取，切换强度无需重复查询，部分支持不改写所选值', async () => {
    vi.useFakeTimers()
    const wrapper = await open({ accounts: [7, 11] })
    await vi.advanceTimersByTimeAsync(300)
    expect(api.effortOptions).toHaveBeenCalledWith(expect.objectContaining({ account_ids: [7, 11], group_id: 0 }),
      expect.any(AbortSignal), undefined)
    const field = wrapper.get<HTMLSelectElement>(select)
    expect(field.get('[value="max"]').text()).toContain('1/2')
    expect(field.attributes('aria-describedby')).toBe('monitor-effort-coverage')
    await field.setValue('max')
    expect(field.get('[value="max"]').text()).toBe('最大 (max)')
    expect(field.attributes('aria-describedby')).toBe('monitor-effort-hint')
    expect(wrapper.get(note).text()).toContain('1/2')
    await field.setValue('low')
    expect(field.get('[value="max"]').text()).toContain('1/2')
    expect(wrapper.get(note).text()).toContain('0/2')
    expect(field.element.value).toBe('low')
    await wrapper.get('[name="interval_seconds"]').setValue(55)
    await wrapper.get('[name="name"]').setValue('renamed')
    await wrapper.get(id('question-fixed')).setValue(true)
    await vi.advanceTimersByTimeAsync(300)
    expect(api.effortOptions).toHaveBeenCalledOnce()
    expect(api.previewContinuous).not.toHaveBeenCalled()
    await field.setValue('high')
    expect(wrapper.find(note).exists()).toBe(false)
    expect(wrapper.get('#monitor-effort-coverage').text()).toContain('2 个均支持')
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.saveContinuous.mock.calls[0][0].config).toMatchObject({ account_ids: [7, 11], mode: 'fixed', effort: 'high' })
  })

  it('更换分组类型或模型立即废弃旧响应，大组标注抽样，离开时取消未完成读取', async () => {
    vi.useFakeTimers()
    let finish!: (value: Awaited<ReturnType<typeof api.effortOptions>>) => void
    api.effortOptions.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    const wrapper = await open({ group: 3 })
    const field = wrapper.get<HTMLSelectElement>(select)
    await field.setValue('max')
    await vi.advanceTimersByTimeAsync(300)
    const first = api.effortOptions.mock.calls[0][1]
    await wrapper.get(id('group-account-type')).setValue('apikey')
    expect(first?.aborted).toBe(true)
    await wrapper.get('[name="model"]').setValue('gpt-5')
    await wrapper.get('[name="model"]').setValue('gpt-5.4')
    api.effortOptions.mockResolvedValueOnce({ model: 'gpt-5.4', members: 123, sampled: 100, available: 90, efforts: { high: 90 } })
    await vi.advanceTimersByTimeAsync(300)
    expect(api.effortOptions).toHaveBeenCalledTimes(2)
    expect(api.effortOptions.mock.calls[1][0]).toMatchObject({ account_ids: [], group_id: 3, model: 'gpt-5.4', account_type: 'apikey' })
    finish({ model: 'gpt-6.1-sol', members: 1, sampled: 1, available: 1, efforts: { max: 1 } })
    await flushPromises()
    for (const part of ['123', '100', '0/90']) expect(wrapper.get(note).text()).toContain(part)
    expect(field.element.value).toBe('max')
    await wrapper.get('[name="group_id"]').setValue('4')
    expect(wrapper.find(note).exists()).toBe(false)
    api.effortOptions.mockImplementationOnce(() => new Promise(() => {}))
    await vi.advanceTimersByTimeAsync(300)
    const last = api.effortOptions.mock.calls[2][1]
    wrapper.unmount()
    expect(last?.aborted).toBe(true)
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })

  it('能力查询失败可单独重试，空组保留自定义档位并由正式预检把关', async () => {
    vi.useFakeTimers()
    api.effortOptions.mockRejectedValueOnce({ status: 503 })
      .mockResolvedValueOnce({ model: policy.config.model, members: 0, sampled: 0, available: 0, efforts: {} })
    const wrapper = await open({ group: 4 })
    await wrapper.get(select).setValue('max')
    await vi.advanceTimersByTimeAsync(300)
    expect(wrapper.get(note).text()).toContain('保存时会重新预检')
    await wrapper.get(note + ' button').trigger('click')
    await flushPromises()
    expect(wrapper.get(note).text()).toContain('来源组目前为空')
    expect(api.effortOptions).toHaveBeenCalledTimes(2)
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledOnce()
    expect(api.saveContinuous.mock.calls[0][0].config).toMatchObject({ group_id: 4, account_ids: [], effort: 'max' })
  })

  it('另一管理员只改动强度也需核对新版，替换前保留本地档位', async () => {
    vi.useFakeTimers()
    api.previewContinuous.mockRejectedValueOnce({ status: 409 })
    api.policy.mockResolvedValueOnce({ ...policy, version: 2, config: { ...policy.config, effort: 'low' } })
    const wrapper = await open({ existing: policy })
    const field = wrapper.get<HTMLSelectElement>(select)
    await field.setValue('high')
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(350)
    expect(api.effortOptions).not.toHaveBeenCalled()
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    expect(wrapper.get<HTMLSelectElement>(select).element.value).toBe('high')
    expect(wrapper.get(id('server-revision')).text()).toContain('思考强度 low')
    await wrapper.get(id('replace-draft')).trigger('click')
    expect(wrapper.get<HTMLSelectElement>(select).element.value).toBe('low')
    expect(unloading()).toBe(false)
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })
})

describe('保存按钮的原因提示', () => {
  const hint = '#monitor-save-hint'

  it('校验提示可用键盘定位到当前缺失的字段，修正后恢复底栏范围摘要', async () => {
    const wrapper = await open()
    const jump = async (name: string) => {
      const button = wrapper.get(hint + ' button')
      expect(button.attributes('type')).toEqual('button')
      await button.trigger('click')
      expect(document.activeElement).toBe(wrapper.get('[name="' + name + '"]').element)
    }
    await jump('group_id')
    await wrapper.get('[name="group_id"]').setValue('3')
    await chooseAction(wrapper, 'move')
    await jump('target_group_id')
    await wrapper.get('[name="target_group_id"]').setValue('4')
    for (const [field, invalid, valid] of [
      ['interval_seconds', '0', '120'], ['model', 'wrong/model', 'gpt-6.1-sol'], ['failure_threshold', '101', '3']
    ]) {
      const input = wrapper.get('[name="' + field + '"]')
      await input.setValue(invalid)
      await jump(field)
      expect(input.attributes('aria-invalid')).toBe('true')
      expect(wrapper.get('#' + input.attributes('aria-describedby')).text()).toBeTruthy()
      await input.setValue(valid)
      expect(input.attributes('aria-describedby')).toBeUndefined()
    }
    expect(wrapper.get('.modal-footer').get(id('scope-summary')).text()).toContain('Group A')
    await wrapper.get(id('scope-accounts')).trigger('click')
    await flushPromises()
    await jump('account_search')
    await wrapper.get(check(7)).setValue(true)
    expect(wrapper.get('.modal-footer').get(id('scope-summary')).text()).toContain('Account 7')
    expect(wrapper.find(hint).exists()).toBe(false)
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('未选范围时提示所缺的分组或账号，选中后解除禁用并清除描述', async () => {
    const wrapper = await open()
    const save = wrapper.get(id('save'))
    expect(save.attributes('disabled')).toBeDefined()
    expect(save.attributes('aria-describedby')).toBe('monitor-save-hint')
    expect(wrapper.get(hint).text()).toContain('选择 OpenAI 来源组')
    expect(wrapper.find(id('scope-summary')).exists()).toBe(false)
    expect(wrapper.text()).not.toMatch(/预计用量|预算|每天最多|720 次/)
    await wrapper.get(id('scope-accounts')).trigger('click')
    await flushPromises()
    expect(wrapper.get(hint).text()).toContain('选择要添加的账号')
    await wrapper.get(check(7)).setValue(true)
    expect(wrapper.get(id('scope-summary')).text()).toContain('Account 7')
    expect(save.attributes('disabled')).toBeUndefined()
    expect(save.attributes('aria-describedby')).toBeUndefined()
    expect(wrapper.find(hint).exists()).toBe(false)
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })

  it('按当前范围与处理方式提示间隔、模型、阈值和移组目标', async () => {
    const wrapper = await open({ group: 3 })
    const change = (field: string, value: string) => wrapper.get('[name="' + field + '"]').setValue(value)
    await change('interval_seconds', '0')
    expect(wrapper.get(hint).text()).toContain('检测间隔')
    await change('interval_seconds', '120')
    await change('model', 'invalid/model')
    expect(wrapper.get(hint).text()).toContain('测试模型')
    await change('model', 'gpt-6.1-sol')
    await chooseAction(wrapper, 'move')
    await change('failure_threshold', '101')
    expect(wrapper.get(hint).text()).toContain('连续失败次数')
    await change('failure_threshold', '3')
    expect(wrapper.get(hint).text()).toContain('选择不同的目标分组')
    await change('target_group_id', '4')
    expect(wrapper.find(hint).exists()).toBe(false)
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })

  it('仅有来源组时提示定位到已选移组项，Tab 继续向下而非返回抽屉顶部', async () => {
    vi.mocked(listGroups).mockResolvedValueOnce({
      items: [{ id: 3, name: 'Group A', account_count: 2 }], page: 1, pages: 1, total: 1, page_size: 100
    } as Awaited<ReturnType<typeof listGroups>>)
    const wrapper = await open({ group: 3 })
    await chooseAction(wrapper, 'move')
    expect(wrapper.get(hint).text()).toContain('没有其他可用的 OpenAI 分组')
    await wrapper.get(hint + ' button').trigger('click')
    expect(document.activeElement).toBe(wrapper.get(failureRadio('move')).element)
    const tab = new KeyboardEvent('keydown', { key: 'Tab', bubbles: true, cancelable: true })
    document.dispatchEvent(tab)
    expect(tab.defaultPrevented).toBe(false)
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })

  it('分组失败引导重新读取并保留选中来源组，重试成功后恢复保存', async () => {
    vi.mocked(listGroups).mockRejectedValueOnce({ status: 503 })
    const wrapper = await open({ group: 3 })
    expect(wrapper.get(hint).text()).toContain('刷新分组')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(wrapper.find(hint).exists()).toBe(false)
    expect(wrapper.get<HTMLSelectElement>('[name="group_id"]').element.value).toBe('3')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
  })

  it('编辑前显示未修改，重读站点后仍能识别无效的新输入', async () => {
    const wrapper = await open({ existing: policy })
    expect(wrapper.get(hint).text()).toContain('尚未修改策略')
    await wrapper.get('[name="name"]').setValue('Revised')
    expect(wrapper.find(hint).exists()).toBe(false)
    const stopped = { ...site, enabled: false, version: 6 }
    await wrapper.setProps({ settings: stopped })
    api.settings.mockResolvedValueOnce(stopped)
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    expect(wrapper.text()).toContain('草稿已保留')
    await wrapper.get('[name="interval_seconds"]').setValue(0)
    expect(wrapper.get(hint).text()).toContain('检测间隔')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
  })
})

describe('策略抽屉的编辑保护', () => {
  it('关闭未修改的表单不会因异步回显名称触发放弃确认', async () => {
    const wrapper = await open({ accounts: [7] })
    expect(wrapper.get('.drawer-wide').text()).toContain('Account 7')
    expect(unloading()).toBe(false)
    await wrapper.get('[name="account_type"]').setValue('oauth')
    await flushPromises()
    await escape()
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(wrapper.find(id('discard')).exists()).toBe(false)
  })

  it('遮罩与 Escape 统一确认，取消后可继续编辑，恢复原值后直接关闭', async () => {
    const wrapper = await open({ group: 3 })
    const field = wrapper.get<HTMLInputElement>('[name="interval_seconds"]')
    await field.setValue(45)
    expect(unloading()).toBe(true)
    await wrapper.get('.drawer-overlay').trigger('click')
    await flushPromises()
    expect(wrapper.get('.modal-overlay:not(.drawer-overlay)').text()).toContain('继续编辑')
    expect(wrapper.emitted('close')).toBeUndefined()
    await escape()
    expect(wrapper.find(id('discard')).exists()).toBe(false)
    expect(field.element.value).toBe('45')
    await field.setValue(120)
    expect(unloading()).toBe(false)
    await escape()
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })

  it('显式放弃才退出，期间不允许保存或写入', async () => {
    const wrapper = await open({ group: 3 })
    await wrapper.get('[name="interval_seconds"]').setValue(45)
    await wrapper.get('.drawer-content .modal-footer button.btn-secondary').trigger('click')
    await flushPromises()
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get(id('discard')).trigger('click')
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it.each(['/monitor?account_ids=4', '/elsewhere'])('拦截未保存的路由切换 %s，允许明确放弃', async destination => {
    const router = createRouter({
      history: createMemoryHistory(), routes: ['/monitor', '/elsewhere'].map(path => ({ path, component: { template: '<main />' } }))
    })
    await router.push('/monitor')
    const wrapper = await open({ group: 3 }, router)
    await wrapper.get('[name="name"]').setValue('Draft')
    const cancelled = router.push(destination)
    await flushPromises()
    await escape()
    await cancelled
    expect(router.currentRoute.value.fullPath).toBe('/monitor')
    expect(wrapper.get<HTMLInputElement>('[name="name"]').element.value).toBe('Draft')
    const leaving = router.push(destination)
    await flushPromises()
    await wrapper.get(id('discard')).trigger('click')
    await leaving
    expect(router.currentRoute.value.fullPath).toBe(destination)
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })

  it('会话失效直接销毁放弃提示，不展示已有账号', async () => {
    const wrapper = await open({ accounts: [7] })
    await wrapper.get('[name="model"]').setValue('another')
    await escape()
    expect(wrapper.find(id('discard')).exists()).toBe(true)
    auth.user = { ...admin, id: 48 }
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('Account 7')
    expect(unloading()).toBe(false)
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })

  it('旧版保留预检与保存两阶段，并对未保存的预检输入执行同样保护', async () => {
    api.preview.mockImplementationOnce(async config => ({
      ...preview(config), eligible: 1, estimated_7d: 10, targets: [{
        account_id: 7, name: 'Account 7', upstream_model: config.model, eligible: true, reason: '', removal_block: '',
        remaining_group_ids: [], alternatives: 0, decision: 'none', streak: 0, membership: 'bound', sync: 'synced'
      }]
    }))
    const wrapper = mount(PolicyEditor, {
      attachTo: document.body, props: { show: true, accounts: [7] }, global: globals()
    })
    await flushPromises()
    expect(unloading()).toBe(false)
    await wrapper.get('[name="name"]').setValue('old')
    await wrapper.get('[name="model"]').setValue('legacy')
    await wrapper.get(id('preview')).trigger('click')
    await flushPromises()
    expect(wrapper.get('.drawer-wide').text()).toContain('核对检测范围与预算')
    expect(wrapper.find(id('save')).exists()).toBe(true)
    expect(api.save).not.toHaveBeenCalled()
    await escape()
    expect(wrapper.get(id('discard')).text()).toContain('放弃更改')
    expect(api.previewContinuous).not.toHaveBeenCalled()
  })
})

describe('账号多选和范围', () => {
  it('筛选和翻页均保留选择，选本页自动跳过重复的账号，删除标签同步取消勾选', async () => {
    accounts.mockResolvedValueOnce(page([7, 11], 1, 2)).mockResolvedValueOnce(page([11, 22, 22], 2, 2))
    const wrapper = await open({ accounts: [7] })
    await wrapper.get(check(11)).setValue(true)
    await wrapper.get(id('next-page')).trigger('click')
    await flushPromises()
    expect(accounts).toHaveBeenLastCalledWith(2, 20, expect.objectContaining({ sort_by: 'id', sort_order: 'asc' }), expect.any(Object))
    expect(wrapper.get<HTMLInputElement>(check(11)).element.checked).toBe(true)
    expect(wrapper.findAll(check(22))).toHaveLength(1)
    await wrapper.get(id('select-page')).trigger('click')
    expect(wrapper.get(id('account-count')).text()).toContain('3 / 100')
    expect(wrapper.get(id('remove-account-7')).text()).toContain('Account 7')
    await wrapper.get('[name="account_group"]').setValue('ungrouped')
    await flushPromises()
    await wrapper.get('[name="account_type"]').setValue('apikey')
    await flushPromises()
    expect(accounts).toHaveBeenLastCalledWith(1, 20, expect.objectContaining({ group: 'ungrouped', type: 'apikey' }), expect.any(Object))
    expect(wrapper.get(id('remove-account-22')).text()).toContain('Account 22')
    await wrapper.get(id('remove-account-11')).trigger('click')
    expect(wrapper.get<HTMLInputElement>(check(11)).element.checked).toBe(false)
    const scope = wrapper.get(id('scope-summary')).text()
    expect(scope).toContain('2 个账号')
    expect(scope).toContain('Account 7')
    expect(scope).toContain('Account 22')
    expect(scope).not.toContain('Account 11')
    expect(wrapper.text()).not.toMatch(/1440|720 次|预算|预计用量|每天最多/)
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous.mock.calls[0][0]).toMatchObject({ group_id: 0, account_ids: [7, 22] })
  })

  it('只展示支持巡检的账号，包含无可选账号时的翻页提示', async () => {
    const result = page([1, 2, 3], 1, 2)
    Object.assign(result.items[0], { parent_account_id: 7 })
    Object.assign(result.items[1], { type: 'upstream' })
    Object.assign(result.items[2], { platform: 'gemini' })
    accounts.mockResolvedValueOnce(result)
    const wrapper = await open({ accounts: [7] })
    expect(wrapper.get(id('account-options')).text()).toContain('本页没有可选账号')
    expect(wrapper.get(id('select-page')).attributes('disabled')).toBeDefined()
    await wrapper.get(id('next-page')).trigger('click')
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>(check(7)).element.checked).toBe(true)
    expect(unloading()).toBe(false)
  })

  it('整页加入会超出上限时允许单选到 100 个，清空选择后禁止空名单保存', async () => {
    const wrapper = await open({ accounts: Array.from({ length: 99 }, (_, index) => index + 100) })
    expect(wrapper.get(id('select-page')).attributes('disabled')).toBeDefined()
    expect(wrapper.text()).toContain('选中本页会超过 100')
    await wrapper.get(check(7)).setValue(true)
    expect(wrapper.get(id('account-count')).text()).toContain('100 / 100')
    expect(wrapper.get(check(11)).attributes('disabled')).toBeDefined()
    expect(wrapper.get(check(7)).attributes('disabled')).toBeUndefined()
    await wrapper.get(id('clear-accounts')).trigger('click')
    expect(wrapper.get(id('account-count')).text()).toContain('0 / 100')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get(id('select-page')).trigger('click')
    expect(wrapper.get(id('account-count')).text()).toContain('2 / 100')
  })

  it('输入搜索词立即取消上一次查询，无视乱序返回，按回车不会再发一次防抖请求', async () => {
    const wrapper = await open({ accounts: [7] })
    let finish!: (result: ReturnType<typeof page>) => void
    accounts.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    vi.useFakeTimers()
    const input = wrapper.get('[name="account_search"]')
    await input.setValue('old')
    await vi.advanceTimersByTimeAsync(250)
    expect(accounts).toHaveBeenCalledTimes(2)
    const previous = accounts.mock.calls[1][3]?.signal
    await input.setValue('latest')
    expect(previous?.aborted).toBe(true)
    accounts.mockResolvedValueOnce(page([30]))
    await input.trigger('keydown.enter')
    await vi.advanceTimersByTimeAsync(300)
    finish(page([20]))
    await flushPromises()
    expect(accounts).toHaveBeenCalledTimes(3)
    expect(wrapper.find(check(20)).exists()).toBe(false)
    expect(wrapper.find(check(30)).exists()).toBe(true)
    expect(wrapper.get(id('remove-account-7')).text()).toContain('Account 7')
    expect(unloading()).toBe(false)
  })

  it('切回动态分组不固化已选账号，空组也能保存，新加入成员由后续巡检读取', async () => {
    const wrapper = await open({ group: 3 })
    expect(wrapper.get(id('scope-summary')).text()).toContain('Group A · #3')
    expect(wrapper.get(id('scope-summary')).text()).toContain('全部类型')
    expect(wrapper.text()).not.toMatch(/目前 2 个成员|1440|预计用量|每天最多/)
    await chooseAction(wrapper, 'move')
    await wrapper.get('[name="target_group_id"]').setValue('4')
    await wrapper.get(id('scope-accounts')).trigger('click')
    await flushPromises()
    await wrapper.get(check(7)).setValue(true)
    expect(wrapper.get<HTMLInputElement>(failureRadio('none')).element.checked).toBe(true)
    expect(wrapper.get<HTMLInputElement>(failureRadio('move')).element.checked).toBe(false)
    expect(wrapper.get<HTMLInputElement>(failureRadio('move')).element.disabled).toBe(true)
    expect(wrapper.find('[name="target_group_id"]').exists()).toBe(false)
    await wrapper.get(id('scope-group')).trigger('click')
    await wrapper.get('[name="group_id"]').setValue('4')
    expect(wrapper.get(id('scope-summary')).text()).toContain('Group B · #4')
    expect(wrapper.get(id('scope-summary')).text()).not.toContain('Account 7')
    expect(wrapper.text()).toContain('后续新加入的账号也会纳入巡检')
    expect(wrapper.find(id('policy-enabled')).exists()).toBe(false)
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous.mock.calls[0][0]).toMatchObject({
      group_id: 4, account_ids: [], failure_action: 'none', target_group_id: 0
    })
    expect(api.previewContinuous.mock.calls[0][1]).toBe(false)
    expect(api.saveContinuous.mock.calls[0][1]).toBe(false)
    expect(unloading()).toBe(false)
  })
})

describe('并发编辑和保存边界', () => {
  it('重新读取只查询站点和策略，较新版本须明确放弃本地修改才生效', async () => {
    const latest = { ...policy, version: 3, config: { ...policy.config, name: 'Server', interval_seconds: 90 } }
    api.saveContinuous.mockRejectedValueOnce({ status: 409 })
    api.policy.mockResolvedValueOnce(latest)
    const wrapper = await open({ existing: policy })
    const field = () => wrapper.get<HTMLInputElement>('[name="name"]')
    const save = () => wrapper.get(id('save'))
    expect(save().attributes('disabled')).toBeDefined()
    await field().setValue('Draft')
    await save().trigger('click')
    await flushPromises()
    expect(save().attributes('disabled')).toBeDefined()
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    expect(api.settings).toHaveBeenCalledTimes(1)
    expect(api.policy).toHaveBeenCalledWith(9, expect.any(AbortSignal))
    expect(wrapper.text()).toContain('Server')
    expect(wrapper.text()).toContain('版本 3')
    expect(field().element.value).toBe('Draft')
    expect(save().attributes('disabled')).toBeDefined()
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(wrapper.emitted('refreshed')).toHaveLength(1)
    await wrapper.get(id('replace-draft')).trigger('click')
    expect(field().element.value).toBe('Server')
    expect(wrapper.get<HTMLInputElement>('[name="interval_seconds"]').element.value).toBe('90')
    expect(unloading()).toBe(false)
    expect(save().attributes('disabled')).toBeDefined()
    await field().setValue('Reviewed')
    await save().trigger('click')
    await flushPromises()
    expect(api.saveContinuous).toHaveBeenCalledTimes(2)
    expect(api.saveContinuous.mock.calls[1][2]).toEqual(latest)
    expect(api.saveContinuous.mock.calls[1][0].config.name).toBe('Reviewed')
  })

  it('冲突摘要列出服务器上的来源组、目标组、阈值和恢复条件，不覆盖本地输入', async () => {
    const wrapper = await open({ existing: policy })
    api.previewContinuous.mockRejectedValueOnce({ status: 409 })
    api.policy.mockResolvedValueOnce({
      ...policy, version: 2, group_name: 'Group B', target_group_name: 'Group A',
      config: {
        ...policy.config, group_id: 4, account_type: 'oauth', failure_action: 'move',
        failure_threshold: 5, target_group_id: 3, recovery_mode: 'next_pass'
      }
    })
    await wrapper.get('[name="interval_seconds"]').setValue('41')
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    const message = wrapper.get(id('server-revision')).text()
    for (const label of ['Group B #4', 'OAuth', '连续答错 5 次', '移动分组', 'Group A #3', '整轮通过 1 次']) {
      expect(message).toContain(label)
    }
    expect(wrapper.get<HTMLInputElement>('[name="interval_seconds"]').element.value).toBe('41')
    expect(wrapper.get<HTMLSelectElement>('[name="group_id"]').element.value).toBe('3')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('指定账号冲突只比较两份已保存的名单，不把本地勾选误算为服务器更新', async () => {
    const original = { ...policy, config: { ...policy.config, group_id: 0, account_ids: [7, 11] } }
    const wrapper = await open({ existing: original })
    api.previewContinuous.mockRejectedValueOnce({ status: 409 })
    api.policy.mockResolvedValueOnce({ ...original, version: 2, config: { ...original.config, account_ids: [7, 19] } })
    await wrapper.get(check(7)).setValue(false)
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    const diff = wrapper.get(id('server-revision')).get('details')
    expect(diff.get('summary').text()).toContain('新增 1 个，移除 1 个')
    expect(diff.text()).toContain('新增账号 · #19')
    expect(diff.text()).toContain('移除账号 · #11')
    expect(diff.text()).toContain('指定账号 · #7, #19')
    expect(wrapper.get<HTMLInputElement>(check(7)).element.checked).toBe(false)
    expect(wrapper.get<HTMLInputElement>(check(11)).element.checked).toBe(true)
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it.each([undefined, 0])('编辑运行中策略时站点版本为 %s，重新读取并核实前不允许预检', async version => {
    const wrapper = await open({ existing: policy, settings: version === undefined ? undefined : { ...site, version } })
    await wrapper.get('[name="interval_seconds"]').setValue(35)
    expect(wrapper.get('[role="alert"]').text()).toContain('已阻止保存')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get(id('save')).trigger('click')
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>('[name="interval_seconds"]').element.value).toBe('35')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('站点紧急停止后阻止保存，重新读取保留草稿且显式保存也不会重新开启', async () => {
    api.previewContinuous.mockImplementation(async config => preview(config, 6))
    api.settings.mockResolvedValueOnce({ ...site, version: 6, enabled: false })
    const wrapper = await open({ existing: policy })
    await wrapper.get('[name="interval_seconds"]').setValue(35)
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('已阻止保存')
    expect(wrapper.get('[role="alert"]').text()).toContain('紧急停止')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    expect(wrapper.find(id('policy-enabled')).exists()).toBe(false)
    expect(wrapper.get<HTMLInputElement>('[name="interval_seconds"]').element.value).toBe('35')
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).not.toHaveBeenCalled()
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous.mock.calls.map(call => call[1])).toEqual([false, false])
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous.mock.calls[0][1]).toBe(false)
    expect(api.saveContinuous.mock.calls[0][0].config.interval_seconds).toBe(35)
  })

  it('重新读取不接受倒退的站点版本，原草稿继续保留', async () => {
    const wrapper = await open({ existing: policy })
    await wrapper.get('[name="name"]').setValue('Keep')
    await wrapper.setProps({ settings: { ...site, version: 6, enabled: false } })
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    expect(api.policy).not.toHaveBeenCalled()
    expect(wrapper.emitted('refreshed')).toBeUndefined()
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(wrapper.get<HTMLInputElement>('[name="name"]').element.value).toBe('Keep')
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('急停同时更新站点和策略时保留草稿，显示服务器上的暂停状态，替换后仅保存配置', async () => {
    const wrapper = await open({ existing: policy })
    await wrapper.get('[name="name"]').setValue('Keep')
    const stopped = { ...site, version: 6, enabled: false }
    await wrapper.setProps({ settings: stopped })
    api.settings.mockResolvedValueOnce(stopped)
    api.policy.mockResolvedValueOnce({ ...policy, state: 'paused', version: 2 })
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    expect(wrapper.find(id('policy-enabled')).exists()).toBe(false)
    expect(wrapper.get('[role="status"]').text()).toContain('已暂停')
    expect(wrapper.get<HTMLInputElement>('[name="name"]').element.value).toBe('Keep')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get(id('replace-draft')).trigger('click')
    expect(wrapper.find(id('policy-enabled')).exists()).toBe(false)
    expect(wrapper.get(id('save')).text()).toBe('保存策略')
    expect(wrapper.text()).not.toContain('需在策略卡片重新启动')
    expect(wrapper.get<HTMLInputElement>('[name="name"]').element.value).toBe('Alpha')
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('策略仍有未结处置时禁用修改，解除后可重新读取再编辑', async () => {
    const wrapper = await open({ existing: {
      ...policy, targets: [{
        account_id: 7, name: 'Account 7', upstream_model: policy.config.model, eligible: true, reason: '', removal_block: '',
        remaining_group_ids: [], alternatives: 0, decision: 'none', streak: 0, membership: 'removed', sync: 'synced'
      }]
    } })
    expect(wrapper.get('[role="alert"]').text()).toContain('未结处置')
    await wrapper.get('[name="name"]').setValue('Edited')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('提交结果不明时保持禁止重试，即使收到站点变更也不能用重读解锁', async () => {
    api.saveContinuous.mockRejectedValueOnce(new Error('timeout'))
    const wrapper = await open({ existing: policy })
    await wrapper.get('[name="interval_seconds"]').setValue(80)
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    await wrapper.setProps({ settings: { ...site, version: 6 } })
    await wrapper.get('[name="name"]').setValue('Edited')
    expect(wrapper.get('[role="alert"]').text()).toContain('尚未确认操作结果')
    expect(wrapper.find(id('reload-draft')).exists()).toBe(false)
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(api.settings).not.toHaveBeenCalled()
  })
})

describe('正在写入与界面反馈', () => {
  it('写入时不能通过遮罩、Esc 或路由离开，不重复提交', async () => {
    const router = createRouter({
      history: createMemoryHistory(), routes: ['/monitor', '/other'].map(path => ({ path, component: { template: '<main />' } }))
    })
    await router.push('/monitor')
    let finish!: (value: MonitorPolicy) => void
    api.saveContinuous.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    const wrapper = await open({ group: 3 }, router)
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(unloading()).toBe(true)
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(wrapper.get('fieldset').attributes('disabled')).toBeDefined()
    await escape()
    await wrapper.get('.drawer-overlay').trigger('click')
    await router.push('/other')
    expect(router.currentRoute.value.path).toBe('/monitor')
    expect(wrapper.find(id('discard')).exists()).toBe(false)
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    finish(policy)
    await flushPromises()
    expect(wrapper.emitted('saved')).toHaveLength(1)
    expect(unloading()).toBe(false)
    await router.push('/other')
    expect(router.currentRoute.value.path).toBe('/other')
  })

  it('禁用自动处理时不提交隐藏参数，英文界面没有遗漏的翻译', async () => {
    const wrapper = await open({ group: 3 }, undefined, 'en')
    expect(wrapper.get(id('scope-summary')).text()).toContain('Group A · #3')
    expect(wrapper.get(id('scope-summary')).text()).toContain('All types')
    expect(wrapper.text()).not.toMatch(/current members|estimated usage|calls per|per day|budget/i)
    expect(wrapper.text()).toContain('Regular requests take priority')
    await chooseAction(wrapper, 'move')
    await wrapper.get('[name="failure_threshold"]').setValue(7)
    await wrapper.get('[name="target_group_id"]').setValue('4')
    expect(wrapper.text()).toContain('Three consecutive passes')
    expect(wrapper.text()).not.toMatch(/admin\.candy|[\u3400-\u9fff]/)
    await chooseAction(wrapper, 'none')
    await wrapper.get(id('scope-accounts')).trigger('click')
    await flushPromises()
    await wrapper.get(id('select-page')).trigger('click')
    await escape()
    expect(wrapper.get(id('discard')).text()).toBe('Discard changes')
    expect(wrapper.text()).not.toMatch(/admin\.candy|[\u3400-\u9fff]/)
    await escape()
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.saveContinuous.mock.calls[0][0].config).toMatchObject({
      group_id: 0, account_ids: [7, 11], failure_threshold: 1, target_group_id: 0, failure_action: 'none'
    })
  })

  it('预检失败后保留账号选择和筛选条件', async () => {
    mount(ContinuousPolicyEditor, {
      attachTo: document.body, props: { settings: site, accounts: [7] },
      global: { ...globals(), stubs: { teleport: false, transition: false } }
    })
    await flushPromises()
    const wrapper = new DOMWrapper(document.body)
    await wrapper.get('[name="account_group"]').setValue('3')
    await flushPromises()
    await wrapper.get(check(11)).setValue(true)
    expect(wrapper.get<HTMLSelectElement>('[name="account_group"]').element.value).toBe('3')
    api.previewContinuous.mockRejectedValueOnce({ status: 422 })
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('检测范围')
    expect(wrapper.get('[role="alert"]').text()).not.toContain('预算')
    expect(wrapper.get(id('account-count')).text()).toContain('2 / 100')
    expect(accounts).toHaveBeenCalledTimes(2)
    expect(wrapper.get<HTMLSelectElement>('[name="account_group"]').element.value).toBe('3')
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('搜索等待期间打开弃稿确认，继续编辑后再查询，所选账号仍保留', async () => {
    mount(ContinuousPolicyEditor, {
      attachTo: document.body, props: { settings: site, accounts: [7] },
      global: { ...globals(), stubs: { teleport: false } }
    })
    await flushPromises()
    const wrapper = new DOMWrapper(document.body)
    await wrapper.get('[name="name"]').setValue('Draft')
    vi.useFakeTimers()
    await wrapper.get('[name="account_search"]').setValue('Account 11')
    await escape()
    expect(wrapper.find(id('discard')).exists()).toBe(true)
    await vi.advanceTimersByTimeAsync(300)
    expect(accounts).toHaveBeenCalledTimes(1)
    accounts.mockResolvedValueOnce(page([11]))
    await escape()
    expect(accounts).toHaveBeenCalledTimes(2)
    expect(accounts.mock.calls[1][2]).toMatchObject({ search: 'Account 11' })
    expect(wrapper.get(id('account-options')).text()).toContain('Account 11')
    expect(wrapper.get(id('remove-account-7')).text()).toContain('Account 7')
  })
})

describe('区分预检失败和保存结果不明', () => {
  it.each([
    { status: 0, code: 'ERR_NETWORK' },
    { status: 503, message: 'private response' },
    { status: 408 },
    new Error('timeout')
  ])('预检发生 $status 时保留草稿，只有手动重试才重新预检并保存一次', async error => {
    api.previewContinuous.mockRejectedValueOnce(error)
    const wrapper = await open({ existing: policy })
    await wrapper.get('[name="interval_seconds"]').setValue(35)
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('策略预检失败，未提交保存请求。草稿已保留')
    expect(wrapper.text()).not.toMatch(/尚未确认操作结果|private response/)
    expect(wrapper.get<HTMLInputElement>('[name="interval_seconds"]').element.value).toBe('35')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
    expect(wrapper.find(id('reload-draft')).exists()).toBe(false)
    expect(unloading()).toBe(true)
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).not.toHaveBeenCalled()
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledTimes(2)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous.mock.calls[0][0].config.interval_seconds).toBe(35)
    expect(wrapper.emitted('saved')).toHaveLength(1)
    expect(unloading()).toBe(false)
  })

  it('正式保存的 503 即便返回同名字段也不能再发起预检或保存', async () => {
    api.saveContinuous.mockRejectedValueOnce({ status: 503, name: 'ContinuousPreviewError', reason: 'previewFailed' })
    const wrapper = await open({ group: 3 })
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('尚未确认操作结果')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get('[name="name"]').setValue('Edited')
    await wrapper.get(id('save')).trigger('click')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
  })

  it.each([
    [{ status: 409 }, '配置、授权或成员关系已变化'],
    [{ status: 409, reason: 'MONITOR_SITE_CHANGED' }, '已阻止保存'],
    [{ reason: 'invalid_snapshot' }, '配置、授权或成员关系已变化'],
    [{ code: 'ERR_CANCELED' }, '当前身份无权执行此操作'],
    [{ status: 403 }, '当前身份无权执行此操作']
  ] as const)('预检已明确拒绝时继续保留冲突或权限提示 %o', async (error, expected) => {
    api.previewContinuous.mockRejectedValueOnce(error)
    const wrapper = await open({ group: 3 })
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain(expected)
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('预检要求二次验证时等待验证，验证后预检失败仍不发送保存请求', async () => {
    api.previewContinuous.mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' }).mockRejectedValueOnce({ status: 503 })
    const wrapper = await open({ group: 3 }, undefined, 'en')
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get('[data-verify]').trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledTimes(2)
    expect(api.saveContinuous).not.toHaveBeenCalled()
    expect(wrapper.get('[role="alert"]').text()).toContain('No save request was sent. Your draft is intact.')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
  })

  it('正式保存要求二次验证后超时，不能重新预检或提交第三次', async () => {
    api.saveContinuous.mockRejectedValueOnce({ status: 403, reason: 'STEP_UP_REQUIRED' }).mockRejectedValueOnce({ status: 0 })
    const wrapper = await open({ group: 3 })
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    await wrapper.get('[data-verify]').trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('尚未确认操作结果')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous.mock.calls[0]).toEqual(api.saveContinuous.mock.calls[1])
    expect(api.saveContinuous).toHaveBeenCalledTimes(2)
  })
})

describe('预检目标已失效', () => {
  it('新建策略时已选账号被删除，允许删除失效选择后手动提交剩余账号', async () => {
    api.previewContinuous.mockRejectedValueOnce({ status: 404 })
    const wrapper = await open({ accounts: [7, 11] })
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('核对账号或分组后重新保存')
    expect(api.saveContinuous).not.toHaveBeenCalled()
    await wrapper.get(id('remove-account-7')).trigger('click')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeUndefined()
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledTimes(2)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous.mock.calls[0][0].config.account_ids).toEqual([11])
  })

  it('已有策略预检 404 要求先重读，重读 404 不解除锁定，成功重读保留草稿', async () => {
    api.previewContinuous.mockRejectedValueOnce({ status: 404 })
    api.policy.mockRejectedValueOnce({ status: 404 })
    const wrapper = await open({ existing: policy })
    await wrapper.get('[name="name"]').setValue('Kept')
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('记录已失效')
    await wrapper.get('[name="group_id"]').setValue('4')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.saveContinuous).not.toHaveBeenCalled()
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>('[name="name"]').element.value).toBe('Kept')
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).not.toHaveBeenCalled()
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    expect(api.previewContinuous).toHaveBeenCalledTimes(2)
    expect(api.saveContinuous.mock.calls[0][0].config.group_id).toBe(4)
  })

  it('在站点版本更新后重读策略 404，更改间隔也不能绕过重读', async () => {
    const wrapper = await open({ existing: policy })
    await wrapper.setProps({ settings: { ...site, version: 6 } })
    api.settings.mockResolvedValueOnce({ ...site, version: 6 })
    api.policy.mockRejectedValueOnce({ status: 404 })
    await wrapper.get(id('reload-draft')).trigger('click')
    await flushPromises()
    await wrapper.get('[name="interval_seconds"]').setValue(36)
    expect(wrapper.find(id('reload-draft')).exists()).toBe(true)
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.previewContinuous).not.toHaveBeenCalled()
    expect(api.saveContinuous).not.toHaveBeenCalled()
  })

  it('正式保存返回 404 时不自动重试，也不通过更改所选分组解锁', async () => {
    api.saveContinuous.mockRejectedValueOnce({ status: 404 })
    const wrapper = await open({ group: 3 })
    await wrapper.get(id('save')).trigger('click')
    await flushPromises()
    await wrapper.setProps({ settings: { ...site, version: 6 } })
    expect(wrapper.get('[role="alert"]').text()).toContain('记录已失效')
    expect(wrapper.find(id('reload-draft')).exists()).toBe(false)
    await wrapper.get('[name="group_id"]').setValue('4')
    expect(wrapper.get(id('save')).attributes('disabled')).toBeDefined()
    expect(api.previewContinuous).toHaveBeenCalledTimes(1)
    expect(api.saveContinuous).toHaveBeenCalledTimes(1)
  })
})
