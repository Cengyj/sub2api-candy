import { flushPromises } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import type { CandyReport } from '@/api/admin/candyEvaluation'
import { fixtureToken } from '@/api/__tests__/candyEvaluationFixtures'
import { account, api, openModal, pending, report, reportID, round, stats } from './candyFixtures'

const start = '[data-testid="candy-start"]'
const cancel = '[data-testid="candy-cancel"]'
const status = '[data-testid="candy-status"]'
const refresh = '[data-testid="candy-refresh-report"]'
const estimate = '[data-testid="candy-estimate"]'
const quickModels = '[data-testid="candy-quick-models"]'
const modelOption = (id: string, efforts = ['medium']) => ({ id, upstream_model: id, efforts })

async function openMixedPlan(rounds = 5) {
  const wrapper = await openModal()
  await wrapper.get('input[value="mixed"]').setValue(true)
  await wrapper.get('[name="rounds"]').setValue(String(rounds))
  return wrapper
}

describe('CandyEvaluationModal', () => {
  it('独立挂载且未绑定账号页时，关闭后允许新管理员重新打开', async () => {
    const wrapper = await openModal()
    await wrapper.setProps({ show: false })
    localStorage.setItem('auth_token', fixtureToken(46))
    localStorage.setItem('auth_user', JSON.stringify({ id: 46, role: 'admin' }))
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(api.options).toHaveBeenCalledTimes(2)
    expect(wrapper.get(start).attributes('disabled')).toBeUndefined()
    expect(api.create).not.toHaveBeenCalled()
  })

  it('打开只读取本地模型选项，默认固定题一轮，拒绝小数和越界轮次', async () => {
    const wrapper = await openModal('zh', false)
    expect(api.options).not.toHaveBeenCalled()
    await wrapper.setProps({ show: true })
    await flushPromises()
    expect(api.options).toHaveBeenCalledWith(account.id, expect.any(AbortSignal))
    expect(wrapper.get(estimate).text()).toBe('本次预计调用 1 次')
    expect(wrapper.text()).toContain('轮数（1–20）')
    expect(wrapper.text()).toContain('每轮调用一次模型')
    expect(wrapper.text()).toContain('已发送的请求仍可能计费或扣减额度')
    expect(wrapper.text()).not.toContain('最多 1 次上游请求')
    expect(wrapper.get<HTMLSelectElement>('[name="model"]').element.value).toBe('gpt-5.4')
    expect(wrapper.text()).toContain('此账号未提供默认模型 gpt-6.1-sol，当前选择为 gpt-5.4。')
    expect(wrapper.find(quickModels).exists()).toBe(false)
    expect(wrapper.get<HTMLSelectElement>('[name="effort"]').element.value).toBe('medium')
    expect(wrapper.get<HTMLInputElement>('[value="fixed"]').element.checked).toBe(true)
    const rounds = wrapper.get<HTMLInputElement>('[name="rounds"]')
    expect(rounds.element.value).toBe('1')
    expect(rounds.attributes('aria-describedby')).toBe(wrapper.get(estimate).attributes('id'))
    await rounds.setValue('5')
    expect(wrapper.get(estimate).text()).toBe('本次预计调用 5 次')
    await wrapper.get('input[value="random"]').setValue(true)
    expect(wrapper.get(estimate).text()).toBe('本次预计调用 5 次')
    await wrapper.get('input[value="mixed"]').setValue(true)
    for (const invalid of ['', '0', '-1', '1.5', '21']) {
      await rounds.setValue(invalid)
      expect(wrapper.get(estimate).text()).toBe('')
      expect(rounds.attributes('aria-describedby')).toBe(wrapper.get('[role="alert"]').attributes('id'))
      expect(wrapper.get(start).attributes('disabled')).toBeDefined()
    }
    await rounds.setValue('1')
    expect(wrapper.text()).toContain('仅运行固定题')
    await rounds.setValue('20')
    expect(wrapper.get(start).attributes('disabled')).toBeUndefined()
    expect(wrapper.get(estimate).text()).toBe('本次预计调用 20 次')
    expect(rounds.attributes('aria-describedby')).toBe(wrapper.get(estimate).attributes('id'))
    expect(api.create).not.toHaveBeenCalled()
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('英文请求提示区分默认单轮和自定义多轮', async () => {
    const wrapper = await openModal('en')
    expect(wrapper.get(estimate).text()).toBe('1 call planned')
    await wrapper.get('[name="rounds"]').setValue('3')
    expect(wrapper.get(estimate).text()).toBe('3 calls planned')
  })

  it('不改表单直接开始时只执行一轮固定题', async () => {
    const wrapper = await openModal()
    const plan = { mode: 'fixed' as const, planned: 1 }
    api.create.mockResolvedValueOnce(report(plan))
    api.runRound.mockResolvedValueOnce(report({ ...plan, status: 'completed', rounds: [round(1)] }))
    await wrapper.get(start).trigger('click')
    await flushPromises()
    expect(api.create).toHaveBeenCalledWith(account.id, {
      report_id: reportID, model: 'gpt-5.4', effort: 'medium', mode: 'fixed', rounds: 1
    })
    expect(api.runRound).toHaveBeenCalledTimes(1)
    expect(api.runRound).toHaveBeenCalledWith(account.id, reportID, 1, expect.any(AbortSignal))
    expect(wrapper.get(status).text()).toBe('已完成')
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it.each(['reopen', 'switch'])('%s 后不沿用上一次自定义的题型和轮数', async action => {
    const wrapper = await openMixedPlan()
    if (action === 'reopen') {
      await wrapper.setProps({ show: false })
      await wrapper.setProps({ show: true })
    } else {
      await wrapper.setProps({ account: { ...account, id: 11 } })
    }
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>('[name="candy-mode"]:checked').element.value).toBe('fixed')
    expect(wrapper.get<HTMLInputElement>('[name="rounds"]').element.value).toBe('1')
    expect(api.create).not.toHaveBeenCalled()
  })

  it('优先选用默认模型，从账号列表切换模型时同步校验思考强度', async () => {
    api.options.mockResolvedValueOnce({
      models: [
        modelOption('gpt-5.4'), modelOption('gpt-6.2-sol'), modelOption('gpt-6.3-astra', ['high']),
        modelOption('gpt-6-astra'), modelOption('gpt-6.1-sol', ['low', 'medium'])
      ]
    })
    const wrapper = await openModal()
    const model = wrapper.get<HTMLSelectElement>('[name="model"]')
    const effort = wrapper.get<HTMLSelectElement>('[name="effort"]')
    expect(wrapper.find(quickModels).exists()).toBe(false)
    expect(model.findAll('option').map(item => item.element.value)).toEqual([
      '', 'gpt-5.4', 'gpt-6.2-sol', 'gpt-6.3-astra', 'gpt-6-astra', 'gpt-6.1-sol'
    ])
    expect(model.element.value).toBe('gpt-6.1-sol')
    expect(effort.element.value).toBe('medium')
    expect(model.element.selectedOptions[0].text).toBe('gpt-6.1-sol')
    expect(wrapper.text()).not.toContain('未提供默认模型')
    await model.setValue('gpt-6-astra')
    expect(model.element.value).toBe('gpt-6-astra')
    expect(effort.element.value).toBe('medium')
    expect(model.element.selectedOptions[0].text).toBe('gpt-6-astra')
    expect(model.element.selectedOptions).toHaveLength(1)
    await model.setValue('gpt-6.3-astra')
    expect(model.element.value).toBe('gpt-6.3-astra')
    expect(effort.element.value).toBe('')
    expect(wrapper.get(start).attributes('disabled')).toBeDefined()
    expect(api.options).toHaveBeenCalledTimes(1)
    expect(api.create).not.toHaveBeenCalled()
    expect(api.runRound).not.toHaveBeenCalled()
    await effort.setValue('high')
    expect(wrapper.get<HTMLInputElement>('[name="rounds"]').element.value).toBe('1')
    const config = { model: 'gpt-6.3-astra', effort: 'high', mode: 'fixed' as const, planned: 1 }
    api.create.mockResolvedValueOnce(report(config))
    api.runRound.mockResolvedValueOnce(report({ ...config, status: 'completed', rounds: [round(1)] }))
    await wrapper.get(start).trigger('click')
    await flushPromises()
    expect(api.create).toHaveBeenCalledWith(7, {
      report_id: reportID, model: 'gpt-6.3-astra', effort: 'high', mode: 'fixed', rounds: 1
    })
    expect(api.runRound).toHaveBeenCalledTimes(1)
  })

  it('默认模型不可用时仅列出账号可用的模型，保留普通模型和明确的映射目标', async () => {
    api.options.mockResolvedValueOnce({ models: [
      modelOption('gpt-5.4'), modelOption('gpt-6.2-sol'),
      { id: 'local-alias', upstream_model: 'gpt-6.1-sol', efforts: ['medium'] }
    ] })
    const wrapper = await openModal('en')
    expect(wrapper.find(quickModels).exists()).toBe(false)
    expect(wrapper.text()).not.toContain('Quick picks')
    expect(wrapper.get('[data-testid="candy-input-toggle"]').text()).toBe('Enter model ID')
    expect(wrapper.text()).toContain('The default model gpt-6.1-sol is unavailable for this account')
    const model = wrapper.get<HTMLSelectElement>('[name="model"]')
    expect(model.element.value).toBe('gpt-6.2-sol')
    expect(model.findAll('option').map(option => option.element.value)).toEqual(['', 'gpt-5.4', 'gpt-6.2-sol', 'local-alias'])
    await model.setValue('local-alias')
    expect(wrapper.text()).toContain('Current selection is local-alias.')
    expect(wrapper.text()).toContain('Upstream model · gpt-6.1-sol')
    expect(model.element.selectedOptions[0].text).toBe('local-alias → gpt-6.1-sol')
    expect(api.options).toHaveBeenCalledTimes(1)
    expect(api.create).not.toHaveBeenCalled()
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('切换账号后丢弃旧模型和强度，空选项时禁用开始且可读历史', async () => {
    api.options.mockResolvedValueOnce({ models: [modelOption('gpt-6.1-sol')] })
      .mockResolvedValueOnce({ models: [] })
    const wrapper = await openModal()
    expect(wrapper.get<HTMLSelectElement>('[name="model"]').element.value).toBe('gpt-6.1-sol')
    await wrapper.get('[data-testid="candy-input-toggle"]').trigger('click')
    expect(wrapper.get<HTMLInputElement>('input[name="model"]').element.value).toBe('gpt-6.1-sol')
    await wrapper.setProps({ account: { ...account, id: 11, name: 'Other' } })
    await flushPromises()
    expect(wrapper.find(quickModels).exists()).toBe(false)
    expect(wrapper.find('[name="model"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('gpt-6.1-sol')
    expect(wrapper.get(start).attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="candy-history"]').attributes('disabled')).toBeUndefined()
    expect(api.create).not.toHaveBeenCalled()
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it.each(['fixed', 'random'] as const)('模型切换后必须明确选择适用强度，支持 %s 模式', async mode => {
    const wrapper = await openModal('en')
    expect(wrapper.text()).not.toContain('admin.candyEvaluation.')
    expect(wrapper.text()).not.toMatch(/[\u3400-\u9fff]/)
    await wrapper.get('[name="model"]').setValue('gpt-5.5')
    expect(wrapper.get(start).attributes('disabled')).toBeDefined()
    await wrapper.get('[name="effort"]').setValue('high')
    await wrapper.get('[name="rounds"]').setValue('1')
    await wrapper.get(`input[value="${mode}"]`).setValue(true)
    const config = { model: 'gpt-5.5', effort: 'high', mode, planned: 1 }
    api.create.mockResolvedValueOnce(report(config))
    api.runRound.mockResolvedValueOnce(report({ ...config, status: 'completed', rounds: [round(1, { kind: mode })] }))
    await wrapper.get(start).trigger('click')
    await flushPromises()
    expect(api.create).toHaveBeenCalledWith(7, {
      report_id: reportID, model: 'gpt-5.5', effort: 'high', mode, rounds: 1
    })
    expect(api.runRound).toHaveBeenCalledTimes(1)
  })

  it('展示账号模型来源，手动输入只接受候选 ID，支持上游推荐档位与显式改选', async () => {
    api.options.mockResolvedValueOnce({ models: [
      { ...modelOption('gpt-6.1-sol', ['low', 'medium', 'high']), source: 'catalog', default_effort: 'high' },
      { ...modelOption('mapped', ['medium', 'xhigh', 'max']), upstream_model: 'gpt-6-astra', source: 'account', default_effort: 'xhigh' }
    ] })
    const wrapper = await openModal()
    const toggle = wrapper.get('[data-testid="candy-input-toggle"]')
    const effort = wrapper.get<HTMLSelectElement>('[name="effort"]')
    expect(wrapper.text()).toContain('上游目录快照')
    expect(wrapper.text()).toContain('上游模型同名')
    expect(wrapper.text()).not.toContain('快捷选择')
    expect(effort.element.value).toBe('high')
    expect(effort.element.selectedOptions[0].text).toBe('高 (high) · 默认')
    await toggle.trigger('click')
    const input = wrapper.get<HTMLInputElement>('input[name="model"]')
    expect(wrapper.findAll('datalist option').map(o => o.attributes('value'))).toEqual(['gpt-6.1-sol', 'mapped'])
    for (const invalid of ['gpt-6-astra', 'unknown', 'map', '']) {
      await input.setValue(invalid)
      expect(input.attributes('aria-invalid')).toBe('true')
      expect(effort.element.disabled).toBe(true)
      expect(wrapper.get(start).attributes('disabled')).toBeDefined()
    }
    await input.setValue(' mapped ')
    expect(wrapper.text()).toContain('账号配置')
    expect(wrapper.text()).toContain('上游模型 · gpt-6-astra')
    expect(effort.element.value).toBe('')
    expect(effort.findAll('option').slice(1).map(o => o.text())).toEqual(['中 (medium)', '超高 (xhigh) · 默认', '最大 (max)'])
    expect(wrapper.get(start).attributes('disabled')).toBeDefined()
    await effort.setValue('max')
    await toggle.trigger('click')
    expect(wrapper.get<HTMLSelectElement>('select[name="model"]').element.value).toBe('mapped')
    expect(effort.element.value).toBe('max')
    expect(wrapper.get(start).attributes('disabled')).toBeUndefined()
    expect(api.options).toHaveBeenCalledTimes(1)
    expect(api.create).not.toHaveBeenCalled()
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('同一事件循环内的双击只创建一份报告，等待每轮结束才继续', async () => {
    const first = pending<CandyReport>()
    const rounds = [
      round(1), round(2), round(3, { status: 'incorrect', answer: '29' }),
      round(4, { status: 'ungradable', answer: null }),
      round(5, { status: 'failed', answer: null, output: '', error_code: 'rate_limited' })
    ]
    api.runRound.mockReturnValueOnce(first.promise).mockImplementation(async (_, __, index) =>
      report({
        status: index === 5 ? 'completed' : 'running', rounds: rounds.slice(0, index),
        stats: stats({ calls: 5, completed: 5, scored: 3, correct: 2, incorrect: 1, ungradable: 1, failed: 1, accuracy: 2 / 3 }),
        fixed: stats({ calls: 1, completed: 1, scored: 1, correct: 1, accuracy: 1 }),
        random: stats({ calls: 4, completed: 4, scored: 2, correct: 1, incorrect: 1, ungradable: 1, failed: 1, accuracy: 0.5 })
      })
    )
    const wrapper = await openMixedPlan()
    const button = wrapper.get(start)
    await Promise.all([button.trigger('click'), button.trigger('click')])
    await flushPromises()
    expect(api.create).toHaveBeenCalledTimes(1)
    expect(api.create.mock.calls[0][1]).toEqual({
      report_id: reportID, model: 'gpt-5.4', effort: 'medium', mode: 'mixed', rounds: 5
    })
    expect(api.runRound).toHaveBeenCalledTimes(1)
    vi.useFakeTimers()
    first.resolve(report({ rounds: [round(1)] }))
    await vi.advanceTimersByTimeAsync(1600)
    expect(api.runRound.mock.calls.map(([id, key, index]) => [id, key, index]))
      .toEqual([1, 2, 3, 4, 5].map(index => [7, reportID, index]))
    expect(wrapper.findAll('details')).toHaveLength(5)
    for (const text of ['66.67%', '2 / 3', '100.00%', '50.00%', '正确', '错误', '无法判分', '请求失败', '限流']) {
      expect(wrapper.text()).toContain(text)
    }
    expect(api.cancel).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="candy-new"]').trigger('click')
    await flushPromises()
    expect(wrapper.get<HTMLInputElement>('[name="candy-mode"]:checked').element.value).toBe('fixed')
    expect(wrapper.get<HTMLInputElement>('[name="rounds"]').element.value).toBe('1')
    expect(api.create).toHaveBeenCalledTimes(1)
  })

  it('取消在途请求，确认最终状态，丢弃迟到的结果', async () => {
    const first = pending<CandyReport>()
    api.runRound.mockReturnValueOnce(first.promise)
    api.cancel.mockResolvedValueOnce(report({ status: 'cancelling' }))
    api.get.mockResolvedValueOnce(report({ status: 'cancelled', rounds: [round(1, { status: 'cancelled' })] }))
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await flushPromises()
    const signal = api.runRound.mock.calls[0][3]
    vi.useFakeTimers()
    await wrapper.get(cancel).trigger('click')
    await vi.advanceTimersByTimeAsync(2500)
    expect(signal?.aborted).toBe(true)
    expect(api.cancel.mock.calls[0].slice(0, 2)).toEqual([7, reportID])
    expect(api.get).toHaveBeenCalledTimes(1)
    first.resolve(report({ rounds: [round(1, { output: 'late response' })] }))
    await vi.runAllTimersAsync()
    expect(wrapper.get(status).text()).toBe('已取消')
    expect(wrapper.text()).not.toContain('late response')
    expect(api.runRound).toHaveBeenCalledTimes(1)
  })

  it.each(['close', 'switch', 'unmount'])('%s 中止原账号的请求和后续轮次', async action => {
    const first = pending<CandyReport>()
    api.runRound.mockReturnValueOnce(first.promise)
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await flushPromises()
    if (action === 'close') {
      await wrapper.get('button[aria-label="Close modal"]').trigger('click')
      expect(wrapper.emitted('close')).toHaveLength(1)
      await wrapper.setProps({ show: false })
      await wrapper.setProps({ show: true })
    } else if (action === 'switch') {
      await wrapper.setProps({ account: { ...account, id: 9, name: 'Other' } })
    } else {
      wrapper.unmount()
    }
    first.resolve(report({ rounds: [round(1, { output: 'old account' })] }))
    await flushPromises()
    expect(api.runRound.mock.calls[0][3]?.aborted).toBe(true)
    expect(api.runRound).toHaveBeenCalledTimes(1)
    expect(api.cancel).toHaveBeenCalledTimes(1)
    expect(api.cancel.mock.calls[0].slice(0, 2)).toEqual([7, reportID])
    if (action !== 'unmount') {
      expect(wrapper.text()).not.toContain('old account')
      expect(wrapper.get(start).attributes('disabled')).toBeUndefined()
    }
  })

  it.each([
    { key: 'auth_user', newValue: JSON.stringify({ id: 46 }) },
    { key: 'auth_user', newValue: null },
    { key: 'auth_token', newValue: fixtureToken(46) },
    { key: 'auth_token', newValue: 'malformed' },
    { key: 'auth_token', newValue: null },
    { key: null, newValue: null }
  ])('管理员会话变化后中止原轮次，禁止使用新身份续跑或取消 %#', async change => {
    const first = pending<CandyReport>()
    api.runRound.mockReturnValueOnce(first.promise)
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await flushPromises()
    const signal = api.runRound.mock.calls[0][3]
    for (const [key, newValue] of [['auth_token', fixtureToken(45, 2)], ['auth_user', JSON.stringify({ id: 45, name: 'updated' })]]) {
      window.dispatchEvent(new StorageEvent('storage', { key, newValue }))
    }
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(signal?.aborted).toBe(false)
    window.dispatchEvent(new StorageEvent('storage', change))
    first.resolve(report({ rounds: [round(1, { output: 'old administrator' })] }))
    await flushPromises()
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(signal?.aborted).toBe(true)
    expect(wrapper.text()).not.toContain('old administrator')
    expect(wrapper.text()).not.toContain(reportID)
    expect(api.runRound).toHaveBeenCalledTimes(1)
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it('JWT 已切换但 /auth/me 尚未更新资料时，不为旧弹窗发起首个请求', async () => {
    localStorage.setItem('auth_token', fixtureToken(46))
    const wrapper = await openModal()
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(api.options).not.toHaveBeenCalled()
    expect(api.create).not.toHaveBeenCalled()
  })

  it('轮次间隔内先切换 JWT，存储事件抵达前也不会续跑旧计划', async () => {
    api.runRound.mockResolvedValueOnce(report({ rounds: [round(1)] }))
    const wrapper = await openMixedPlan()
    vi.useFakeTimers()
    await wrapper.get(start).trigger('click')
    await vi.advanceTimersByTimeAsync(100)
    localStorage.setItem('auth_token', fixtureToken(46))
    await vi.advanceTimersByTimeAsync(500)
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(api.runRound).toHaveBeenCalledTimes(1)
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it.each(['auth_user', 'auth_token'])('创建后取消尚未发出时 %s 变化，不能向新会话转交取消', async key => {
    const creating = pending<CandyReport>()
    api.create.mockReturnValueOnce(creating.promise)
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await wrapper.get(cancel).trigger('click')
    await wrapper.setProps({ show: false })
    localStorage.setItem(key, key === 'auth_user' ? JSON.stringify({ id: 46 }) : fixtureToken(46))
    creating.resolve(report())
    await flushPromises()
    expect(api.runRound).not.toHaveBeenCalled()
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it('创建未返回时切号仍按原账号和原 UUID 撤销，避免后续调用', async () => {
    const creating = pending<CandyReport>()
    api.create.mockReturnValueOnce(creating.promise)
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await wrapper.setProps({ account: { ...account, id: 12 } })
    expect(api.cancel).not.toHaveBeenCalled()
    creating.resolve(report())
    await flushPromises()
    expect(api.cancel).toHaveBeenCalledTimes(1)
    expect(api.cancel.mock.calls[0].slice(0, 2)).toEqual([7, reportID])
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('创建冲突与网络中断不会暴露原始错误或重复调用', async () => {
    api.create.mockRejectedValueOnce({ status: 409, message: 'private payload' })
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).not.toContain('private payload')
    expect(api.runRound).not.toHaveBeenCalled()
    expect(api.get).toHaveBeenCalledWith(7, reportID, expect.any(AbortSignal))
    api.get.mockResolvedValueOnce(report({ rounds: [round(1)] }))
    api.runRound.mockRejectedValueOnce({ status: 0, message: 'private payload' })
    await wrapper.get(start).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).not.toContain('private payload')
    expect(api.runRound).toHaveBeenCalledTimes(1)
    expect(api.get).toHaveBeenCalledTimes(2)
    expect(api.get).toHaveBeenLastCalledWith(7, reportID, expect.any(AbortSignal))
    // A broken connection is not evidence of an administrator cancellation.
    expect(api.cancel).not.toHaveBeenCalled()
    expect(wrapper.findAll('details')).toHaveLength(1)
    expect(wrapper.get(cancel).attributes('disabled')).toBeUndefined()
  })

  it('不支持的账号禁用开始按钮，仍可查看历史', async () => {
    api.options.mockResolvedValueOnce({ models: [], unavailable_reason: 'unsupported_account' })
    const wrapper = await openModal()
    expect(wrapper.get('[role="alert"]').text()).toContain('OpenAI')
    expect(wrapper.get(start).attributes('disabled')).toBeDefined()
    expect(wrapper.get('[data-testid="candy-history"]').attributes('disabled')).toBeUndefined()
  })
  it('展示映射目标，创建时映射变化须终止并释放预约', async () => {
    api.options.mockResolvedValueOnce({ models: [{ id: 'gpt-5.4', upstream_model: 'gpt-5.5', efforts: ['medium'] }] })
    api.create.mockResolvedValueOnce(report({ upstream_model: 'gpt-5.6' }))
    const wrapper = await openMixedPlan()
    expect(wrapper.text()).toContain('上游模型 · gpt-5.5')
    await wrapper.get(start).trigger('click')
    await flushPromises()
    expect(api.runRound).not.toHaveBeenCalled()
    expect(api.cancel).toHaveBeenCalledWith(7, reportID)
    expect(wrapper.get('[role="alert"]').text()).toContain('停止后续轮次')
  })

  it('创建请求未返回时立即取消，再关闭弹窗仍保留独立取消请求', async () => {
    const creating = pending<CandyReport>()
    const stopping = pending<CandyReport>()
    api.create.mockReturnValueOnce(creating.promise)
    api.cancel.mockReturnValueOnce(stopping.promise)
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await wrapper.get(cancel).trigger('click')
    expect(api.cancel).not.toHaveBeenCalled()
    await wrapper.setProps({ show: false })
    creating.resolve(report())
    await flushPromises()
    expect(api.cancel).toHaveBeenCalledWith(7, reportID)
    expect(api.cancel.mock.calls[0][2]).toBeUndefined()
    await wrapper.setProps({ show: true })
    stopping.resolve(report({ status: 'cancelled' }))
    await flushPromises()
    expect(wrapper.find(status).exists()).toBe(false)
    expect(api.cancel).toHaveBeenCalledTimes(1)
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('创建响应丢失且取消先到时，只在回读确认预约后再次取消', async () => {
    const creating = pending<CandyReport>()
    api.create.mockReturnValueOnce(creating.promise)
    api.cancel.mockRejectedValueOnce({ status: 404 })
    api.get.mockRejectedValueOnce({ status: 404 }).mockResolvedValueOnce(report())
    const wrapper = await openMixedPlan()
    vi.useFakeTimers()
    await wrapper.get(start).trigger('click')
    await wrapper.get(cancel).trigger('click')
    creating.reject({ status: 0 })
    await vi.advanceTimersByTimeAsync(500)
    expect(api.cancel).toHaveBeenCalledTimes(1)
    await vi.advanceTimersByTimeAsync(500)
    expect(api.cancel).toHaveBeenCalledTimes(2)
    expect(api.get).toHaveBeenCalledTimes(2)
    expect(api.cancel).toHaveBeenLastCalledWith(7, reportID)
    expect(wrapper.get(status).text()).toBe('已取消')
    expect(api.create).toHaveBeenCalledTimes(1)
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('取消超过回查窗口仍只显示取消中，手动刷新按原 ID 读取终态', async () => {
    const pendingRound = pending<CandyReport>()
    api.runRound.mockReturnValueOnce(pendingRound.promise)
    api.cancel.mockResolvedValueOnce(report({ status: 'cancelling' }))
    api.get.mockResolvedValue(report({ status: 'cancelling' }))
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await flushPromises()
    vi.useFakeTimers()
    await wrapper.get(cancel).trigger('click')
    await vi.advanceTimersByTimeAsync(1800)
    expect(wrapper.get(status).text()).toBe('正在取消')
    expect(wrapper.find(refresh).exists()).toBe(false)
    await vi.advanceTimersByTimeAsync(30_000)
    expect(api.get.mock.calls.length).toBeGreaterThan(3)
    expect(api.get.mock.calls.length).toBeLessThanOrEqual(10)
    expect(wrapper.get(status).text()).toBe('正在取消')
    api.get.mockResolvedValueOnce(report({ status: 'cancelled' }))
    await wrapper.get(refresh).trigger('click')
    await flushPromises()
    expect(api.get).toHaveBeenLastCalledWith(7, reportID, expect.any(AbortSignal))
    expect(wrapper.get(status).text()).toBe('已取消')
    expect(api.runRound).toHaveBeenCalledTimes(1)
    pendingRound.resolve(report())
  })

  it('轮间主动取消保留已经完成的结果且不会发起下一轮', async () => {
    api.runRound.mockResolvedValueOnce(report({ rounds: [round(1)] }))
    api.cancel.mockResolvedValueOnce(report({ status: 'cancelled', rounds: [round(1)] }))
    const wrapper = await openMixedPlan()
    vi.useFakeTimers()
    await wrapper.get(start).trigger('click')
    await vi.advanceTimersByTimeAsync(50)
    expect(wrapper.findAll('details')).toHaveLength(1)
    await wrapper.get(cancel).trigger('click')
    await vi.advanceTimersByTimeAsync(3000)
    expect(api.cancel).toHaveBeenCalledTimes(1)
    expect(api.runRound).toHaveBeenCalledTimes(1)
    expect(wrapper.findAll('details')).toHaveLength(1)
    expect(wrapper.get(status).text()).toBe('已取消')
  })

  it.each(['create', 'round'] as const)('%s 在途冲突只回读，不重发、续跑或取消', async step => {
    const conflict = { status: 409, reason: 'CANDY_CONFLICT' }
    if (step === 'create') api.create.mockRejectedValueOnce(conflict)
    else api.runRound.mockRejectedValueOnce(conflict)
    api.get.mockResolvedValueOnce(report({ rounds: [round(1, { status: 'running', output: '', answer: null })] }))
      .mockResolvedValueOnce(report({ rounds: [round(1)] }))
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await flushPromises()
    expect(api.get).toHaveBeenCalledWith(7, reportID, expect.any(AbortSignal))
    expect(wrapper.get('[role="alert"]').text()).toBe('账号已有评测，或本轮仍在处理。请刷新报告或查看历史记录。')
    await wrapper.get(refresh).trigger('click')
    await flushPromises()
    expect(api.get).toHaveBeenCalledTimes(2)
    expect(api.create).toHaveBeenCalledTimes(1)
    expect(api.runRound).toHaveBeenCalledTimes(step === 'create' ? 0 : 1)
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it('创建响应与回查都丢失后可按原 ID 再查，不能自动新建或续跑', async () => {
    api.create.mockRejectedValueOnce({ status: 0 })
    api.get.mockRejectedValueOnce({ status: 0 }).mockResolvedValueOnce(report())
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await flushPromises()
    expect(wrapper.find(start).exists()).toBe(false)
    expect(wrapper.text()).toContain(reportID)
    await wrapper.get(refresh).trigger('click')
    await flushPromises()
    expect(api.get).toHaveBeenCalledTimes(2)
    expect(api.create).toHaveBeenCalledTimes(1)
    expect(api.runRound).not.toHaveBeenCalled()
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it.each([refresh, cancel])('创建和回查均无响应后，%s 仍严格核对原配置', async action => {
    api.create.mockRejectedValueOnce({ status: 0 })
    api.get.mockRejectedValueOnce({ status: 0 }).mockResolvedValueOnce(report({ effort: 'high' }))
    api.cancel.mockResolvedValueOnce(report({ status: 'cancelled', upstream_model: 'gpt-5.6' }))
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await flushPromises()
    await wrapper.get(action).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).toContain('与计划不符')
    expect(wrapper.find(status).exists()).toBe(false)
    expect(wrapper.find(refresh).exists()).toBe(true)
    expect(wrapper.text()).toContain(reportID)
    expect(api.create).toHaveBeenCalledTimes(1)
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('上游 503 是一次请求失败，后续合法轮次仍可独立执行', async () => {
    const failure = round(1, { status: 'failed', answer: null, output: '', error_code: 'upstream_error' })
    const failed = stats({ calls: 1, completed: 1, failed: 1 })
    const correct = stats({ calls: 1, completed: 1, scored: 1, correct: 1, accuracy: 1 })
    api.create.mockResolvedValueOnce(report({ planned: 2 }))
    api.runRound.mockResolvedValueOnce(report({ planned: 2, rounds: [failure], stats: failed, fixed: failed }))
      .mockResolvedValueOnce(report({
        planned: 2, status: 'completed', rounds: [failure, round(2)], fixed: failed, random: correct,
        stats: { ...correct, failed: 1, calls: 2, completed: 2 }
      }))
    const wrapper = await openMixedPlan(2)
    vi.useFakeTimers()
    await wrapper.get(start).trigger('click')
    await vi.advanceTimersByTimeAsync(1000)
    expect(wrapper.get(status).text()).toBe('已完成')
    expect(wrapper.text()).toContain('上游服务异常')
    expect(wrapper.get('[data-testid="candy-count-failed"]').text()).toBe('1')
    expect(wrapper.get('[data-testid="candy-count-incorrect"]').text()).toBe('0')
    expect(wrapper.get('[data-testid="candy-count-calls"]').text()).toBe('2')
    expect(wrapper.text()).toContain('100.00%')
    expect(api.runRound).toHaveBeenCalledTimes(2)
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it.each([
    { id: '16387c38-9e29-41fc-b57c-86bf35c07fb8' }, { account_id: 84 }, { effort: 'high' },
    { upstream_model: 'gpt-5.6' }, { rounds: [] }, { rounds: [round(2)] },
    { rounds: [round(1, { status: 'running' })] }
  ])('异常轮次快照阻止后续调用并按原 UUID 收尾 %#', async snapshot => {
    api.runRound.mockResolvedValueOnce(report({ rounds: [round(1)], ...snapshot }))
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await flushPromises()
    expect(api.runRound).toHaveBeenCalledTimes(1)
    expect(api.cancel).toHaveBeenCalledWith(7, reportID)
    expect(wrapper.get('[role="alert"]').text()).toContain('停止后续轮次')
  })

  it('慢请求单次读取派发状态，迟到的进度快照不会覆盖完成报告', async () => {
    const pendingRound = pending<CandyReport>()
    const progress = pending<CandyReport>()
    api.create.mockResolvedValueOnce(report({ planned: 1 }))
    api.runRound.mockReturnValueOnce(pendingRound.promise)
    api.get.mockReturnValueOnce(progress.promise)
    const wrapper = await openMixedPlan(1)
    vi.useFakeTimers()
    await wrapper.get(start).trigger('click')
    await vi.advanceTimersByTimeAsync(2000)
    expect(api.get).toHaveBeenCalledTimes(1)
    pendingRound.resolve(report({ status: 'completed', planned: 1, rounds: [round(1)] }))
    await vi.advanceTimersByTimeAsync(10)
    expect(api.get.mock.calls[0][2]?.aborted).toBe(true)
    progress.resolve(report({ planned: 1 }))
    await flushPromises()
    expect(wrapper.get(status).text()).toBe('已完成')
    expect(wrapper.findAll('details')).toHaveLength(1)
  })

  it('创建未返回时取消，焦点从正文按 Tab 或 Shift+Tab 均停在关闭按钮', async () => {
    const creating = pending<CandyReport>()
    api.create.mockReturnValueOnce(creating.promise)
    const wrapper = await openMixedPlan()
    vi.spyOn(HTMLElement.prototype, 'getClientRects').mockReturnValue([new DOMRect()] as unknown as DOMRectList)
    await wrapper.get(start).trigger('click')
    await wrapper.get(cancel).trigger('click')
    const close = wrapper.get<HTMLButtonElement>('button[aria-label="Close modal"]')
    const body = wrapper.get<HTMLElement>('[tabindex="-1"]')
    expect(wrapper.findAll('button:enabled')).toHaveLength(1)
    for (const shiftKey of [false, true]) {
      body.element.focus()
      await body.trigger('keydown', { key: 'Tab', shiftKey })
      expect(document.activeElement).toBe(close.element)
      // A disabled cancel button can asynchronously hand focus to the page.
      close.element.blur()
      expect(document.activeElement).toBe(document.body)
      const tab = new KeyboardEvent('keydown', { key: 'Tab', shiftKey, bubbles: true, cancelable: true })
      document.body.dispatchEvent(tab)
      expect(tab.defaultPrevented).toBe(true)
      expect(document.activeElement).toBe(close.element)
    }
    creating.resolve(report())
    await flushPromises()
    expect(api.cancel).toHaveBeenCalledWith(7, reportID)
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('焦点在弹窗内循环，Esc 关闭且中止在途请求', async () => {
    const pendingRound = pending<CandyReport>()
    api.runRound.mockReturnValueOnce(pendingRound.promise)
    const wrapper = await openMixedPlan()
    vi.spyOn(HTMLElement.prototype, 'getClientRects').mockReturnValue([new DOMRect()] as unknown as DOMRectList)
    const first = wrapper.get('button[aria-label="Close modal"]')
    const last = wrapper.get(start)
    expect(document.activeElement).toBe(first.element)
    await first.trigger('keydown', { key: 'Tab', shiftKey: true })
    expect(document.activeElement).toBe(last.element)
    await last.trigger('keydown', { key: 'Tab' })
    expect(document.activeElement).toBe(first.element)
    await last.trigger('click')
    await flushPromises()
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(api.runRound.mock.calls[0][3]?.aborted).toBe(true)
    expect(api.cancel).toHaveBeenCalledWith(7, reportID)
    pendingRound.resolve(report())
  })
  it('预检拒绝且未调用时停止推进，保留可刷新和取消的入口', async () => {
    const rejected = round(1, {
      status: 'failed', error_code: 'concurrency_unavailable', called: false, output: '', answer: null
    })
    api.runRound.mockResolvedValueOnce(report({ rounds: [rejected] }))
    const wrapper = await openMixedPlan()
    vi.useFakeTimers()
    await wrapper.get(start).trigger('click')
    await vi.advanceTimersByTimeAsync(3000)
    expect(wrapper.text()).toContain('账号暂无可用并发名额')
    expect(wrapper.text()).toContain('未发起')
    expect(wrapper.get(cancel).attributes('disabled')).toBeUndefined()
    expect(wrapper.get(refresh).attributes('disabled')).toBeUndefined()
    expect(api.runRound).toHaveBeenCalledTimes(1)
  })

  it('重放创建只读取已有的报告，不自动重新开始', async () => {
    api.create.mockResolvedValueOnce(report({ rounds: [round(1)] }))
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    await flushPromises()
    expect(wrapper.findAll('details')).toHaveLength(1)
    expect(api.runRound).not.toHaveBeenCalled()
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it('后续回包不能改写历史轮次', async () => {
    api.runRound.mockResolvedValueOnce(report({ rounds: [round(1)] }))
      .mockResolvedValueOnce(report({ rounds: [round(1, { output: 'changed' }), round(2)] }))
    const wrapper = await openMixedPlan()
    vi.useFakeTimers()
    await wrapper.get(start).trigger('click')
    await vi.advanceTimersByTimeAsync(1000)
    expect(api.runRound).toHaveBeenCalledTimes(2)
    expect(api.cancel).toHaveBeenCalledWith(7, reportID)
    expect(wrapper.get('[role="alert"]').text()).toContain('停止后续轮次')
    expect(wrapper.text()).not.toContain('changed')
  })

  it('无模型时可刷新选项，无需关闭或创建计划', async () => {
    api.options.mockResolvedValueOnce({ models: [], unavailable_reason: 'responses_unconfirmed' })
    const wrapper = await openModal()
    expect(wrapper.get('[role="alert"]').text()).toContain('Responses')
    expect(wrapper.get(start).attributes('disabled')).toBeDefined()
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(api.options).toHaveBeenCalledTimes(2)
    expect(wrapper.get(start).attributes('disabled')).toBeUndefined()
    expect(api.create).not.toHaveBeenCalled()
  })
  it('轮次上限可完整执行，固定题重复 20 次且绝不发出第 21 次请求', async () => {
    const plan = { mode: 'fixed' as const, planned: 20 }
    api.create.mockResolvedValueOnce(report(plan))
    api.runRound.mockImplementation(async (_, __, n) => {
      const correct = stats({ correct: n, scored: n, accuracy: 1, completed: n, calls: n })
      return report({
        ...plan, status: n === 20 ? 'completed' : 'running', stats: correct, fixed: correct,
        rounds: Array.from({ length: n }, (_, i) => ({ ...round(1), number: i + 1 }))
      })
    })
    const wrapper = await openModal()
    await wrapper.get('[name="rounds"]').setValue('20')
    await wrapper.get('input[value="fixed"]').setValue(true)
    vi.useFakeTimers()
    await wrapper.get(start).trigger('click')
    await vi.advanceTimersByTimeAsync(10_000)
    expect(api.create).toHaveBeenCalledTimes(1)
    expect(api.runRound.mock.calls.map(call => call[2])).toEqual(Array.from({ length: 20 }, (_, i) => i + 1))
    expect(wrapper.get(status).text()).toBe('已完成')
    expect(wrapper.findAll('details')).toHaveLength(20)
    expect(wrapper.get('[data-testid="candy-count-calls"]').text()).toBe('20')
    expect(api.cancel).not.toHaveBeenCalled()
  })

  it('慢请求显示已确认的调用，页面离开时中止执行并独立取消', async () => {
    const waiting = pending<CandyReport>()
    api.runRound.mockReturnValueOnce(waiting.promise)
    api.get.mockResolvedValueOnce(report({
      rounds: [round(1, { status: 'running', output: '', answer: null })],
      stats: stats({ calls: 1 }), fixed: stats({ calls: 1 })
    }))
    const wrapper = await openMixedPlan()
    vi.useFakeTimers()
    await wrapper.get(start).trigger('click')
    await vi.advanceTimersByTimeAsync(2000)
    expect(wrapper.get('[data-testid="candy-count-calls"]').text()).toBe('1')
    expect(wrapper.get('[data-testid="candy-count-completed"]').text()).toBe('0')
    window.dispatchEvent(new Event('pagehide'))
    waiting.resolve(report({ rounds: [round(1)] }))
    await vi.advanceTimersByTimeAsync(2000)
    expect(api.runRound.mock.calls[0][3]?.aborted).toBe(true)
    expect(api.runRound).toHaveBeenCalledTimes(1)
    expect(api.cancel).toHaveBeenCalledTimes(1)
    expect(api.cancel).toHaveBeenCalledWith(7, reportID, undefined, 'pagehide')
  })

  it('页面离开遇到未落库的计划，先等待创建且不派发，账号变更后不转发旧请求', async () => {
    const creation = pending<CandyReport>()
    api.create.mockReturnValueOnce(creation.promise)
    const wrapper = await openMixedPlan()
    await wrapper.get(start).trigger('click')
    window.dispatchEvent(new Event('pagehide'))
    expect(api.cancel).not.toHaveBeenCalled()
    localStorage.setItem('auth_user', JSON.stringify({ id: 52, role: 'admin' }))
    localStorage.setItem('auth_token', fixtureToken(52))
    creation.resolve(report())
    await flushPromises()
    expect(api.cancel).not.toHaveBeenCalled()
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('取消回查的总时长有上限，超时后保留手动刷新', async () => {
    const waiting = pending<CandyReport>()
    api.runRound.mockReturnValueOnce(waiting.promise)
    api.cancel.mockResolvedValueOnce(report({ status: 'cancelling' }))
    api.get.mockImplementationOnce((_, __, signal) => new Promise((_, reject) =>
      signal?.addEventListener('abort', () => reject({ code: 'ERR_CANCELED' }), { once: true })))
    const wrapper = await openMixedPlan()
    vi.useFakeTimers()
    await wrapper.get(start).trigger('click')
    await vi.advanceTimersByTimeAsync(100)
    await wrapper.get(cancel).trigger('click')
    await vi.advanceTimersByTimeAsync(21_000)
    expect(api.get.mock.calls[0][2]?.aborted).toBe(true)
    expect(wrapper.get(status).text()).toBe('正在取消')
    expect(wrapper.get(refresh).attributes('disabled')).toBeUndefined()
    expect(api.runRound).toHaveBeenCalledTimes(1)
    waiting.resolve(report())
  })
})
