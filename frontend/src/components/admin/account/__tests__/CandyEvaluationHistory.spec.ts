import { flushPromises } from '@vue/test-utils'
import { describe, expect, it, vi } from 'vitest'
import { account, api, openModal, pending, report, reportID, round, stats } from './candyFixtures'
import { saveAs } from 'file-saver'
import type { CandyReport } from '@/api/admin/candyEvaluation'

const history = '[data-testid="candy-history"]'
const item = `[data-testid="candy-report-${reportID}"]`
const download = '[data-testid="candy-export"]'

function setHistory(data: CandyReport, total = 1) {
  api.list.mockImplementation(async (_, page = 1) => ({
    items: [{ ...data, rounds: undefined }], total, page, page_size: 10, pages: Math.ceil(total / 10)
  }))
  api.get.mockResolvedValue(data)
}

async function openHistory() {
  const wrapper = await openModal()
  await wrapper.get(history).trigger('click')
  await flushPromises()
  return wrapper
}

async function openDetails() {
  const wrapper = await openHistory()
  await wrapper.get(item).trigger('click')
  await flushPromises()
  return wrapper
}

describe('Candy evaluation history', () => {
  it('手动报告区分 HTTP 200 内嵌限流与管理接口 429，不把重试建议当作下次巡检', async () => {
    const retry_at = '2026-12-20T05:01:04Z'
    const failed = stats({ calls: 1, completed: 1, failed: 1 })
    setHistory(report({
      mode: 'fixed', planned: 1, status: 'completed', fixed: failed, stats: failed,
      rounds: [round(1, {
        status: 'failed', answer: null, output: '', error_code: 'rate_limited',
        rate_limit: { kind: 'tokens', source: 'sse', retry_at }
      })]
    }))
    const wrapper = await openDetails()
    expect(wrapper.get('summary').text()).toContain('上游受限')
    expect(wrapper.get('summary').text()).toContain('Token 用量受限')
    expect(wrapper.get('[data-testid="candy-count-incorrect"]').text()).toBe('0')
    expect(wrapper.get('[data-testid="candy-count-failed"]').text()).toBe('1')
    await wrapper.get('summary').trigger('click')
    const info = wrapper.get('[data-testid="candy-limit-details"]')
    expect(info.text()).toContain('HTTP 200 · SSE 错误')
    expect(info.text()).toContain('上游建议重试')
    expect(info.get('time').attributes('datetime')).toBe(retry_at)
    expect(info.text()).toContain('不计入正确率')
    expect(info.text()).not.toMatch(/429|等待至|预计重置|下次|恢复/)
    api.list.mockRejectedValueOnce({ status: 429, message: 'upstream-private-text' })
    await wrapper.get(history).trigger('click')
    await flushPromises()
    const alert = wrapper.get('[role="alert"]').text()
    expect(alert).toContain('管理接口')
    expect(alert).not.toMatch(/上游|请求受到限流|upstream-private-text/)
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('旧限流记录不推断来源和时间，调用前检查失败不归因为上游限流', async () => {
    const failed = stats({ calls: 1, completed: 1, failed: 1 })
    setHistory(report({
      status: 'completed', planned: 2, fixed: failed, random: { ...failed, calls: 0 },
      stats: { ...failed, completed: 2, failed: 2 },
      rounds: [
        round(1, { status: 'failed', answer: null, output: '', error_code: 'rate_limited' }),
        round(2, { status: 'failed', called: false, answer: null, output: '', error_code: 'account_unavailable' })
      ]
    }))
    const wrapper = await openDetails()
    const [old, blocked] = wrapper.findAll('details')
    expect(old.text()).toContain('请求受到限流，原因未确认')
    expect(old.text()).not.toMatch(/HTTP|预计重置|欠费|额度|等待/)
    expect(blocked.text()).toContain('未发起')
    expect(blocked.text()).toContain('账号当前不可用')
    expect(blocked.text()).not.toMatch(/限流|429|额度/)
    expect(wrapper.find('[data-testid="candy-limit-details"]').exists()).toBe(false)
  })

  it('翻页与返回保留页码，详情与导出只按原账号和报告标识请求', async () => {
    const saved = report({
      status: 'completed',
      rounds: [round(1, {
        output: '<img src=x onerror=bad()>\nFINAL_ANSWER: 21',
        model: 'gpt-5.4', effort: 'medium', elapsed_ms: 73,
        input_tokens: 201, output_tokens: 82, reasoning_tokens: 0
      })],
      stats: stats({ calls: 1, completed: 1, scored: 1, correct: 1, accuracy: 1 })
    })
    setHistory(saved, 11)
    const wrapper = await openHistory()
    await wrapper.get('nav button[aria-label="下一页"]').trigger('click')
    await flushPromises()
    expect(api.list).toHaveBeenLastCalledWith(7, 2, 10, expect.any(AbortSignal))
    await wrapper.get(item).trigger('click')
    await flushPromises()
    expect(api.get).toHaveBeenCalledWith(7, reportID, expect.any(AbortSignal))
    const details = wrapper.get('details')
    await details.get('summary').trigger('click')
    expect(details.find('img').exists()).toBe(false)
    for (const value of ['苹果', 'candy-v1', 'gpt-5.4', 'medium', '73 ms', '201', '82', '<img src=x onerror=bad()>']) {
      expect(details.text()).toContain(value)
    }
    expect(details.text()).not.toContain('未知')
    api.exportJSON.mockResolvedValueOnce(saved)
    await wrapper.get(download).trigger('click')
    await flushPromises()
    expect(api.exportJSON).toHaveBeenCalledWith(7, reportID, expect.any(AbortSignal))
    expect(saveAs).toHaveBeenCalledWith(expect.any(Blob), `candy-evaluation-7-${reportID}.json`)
    const reader = new FileReader()
    const text = new Promise<string>(resolve => { reader.onload = () => resolve(String(reader.result)) })
    reader.readAsText(vi.mocked(saveAs).mock.calls[0][0] as Blob)
    expect(JSON.parse(await text)).toEqual(saved)
    await wrapper.get(history).trigger('click')
    await flushPromises()
    expect(api.list).toHaveBeenLastCalledWith(7, 2, 10, expect.any(AbortSignal))
    expect(api.create).not.toHaveBeenCalled()
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('无有效样本显示暂无可判分结果，缺失的 Token、耗时和推理强度显示未知', async () => {
    setHistory(report({
      status: 'expired',
      rounds: [round(1, { status: 'failed', output: '', answer: null, error_code: 'unknown-private-data' })],
      stats: stats({ calls: 1, completed: 1, failed: 1 })
    }))
    const wrapper = await openDetails()
    expect(wrapper.text()).toContain('暂无可判分结果')
    expect(wrapper.text()).not.toMatch(/NaN|0\.00%|unknown-private-data/)
    expect(wrapper.get('details').text().match(/未知/g)?.length).toBeGreaterThanOrEqual(6)
    expect(wrapper.text()).toContain('已过期')
  })

  it('查看历史不会自动恢复运行，只有明确取消才发送请求', async () => {
    setHistory(report())
    const wrapper = await openDetails()
    expect(api.runRound).not.toHaveBeenCalled()
    expect(api.cancel).not.toHaveBeenCalled()
    await wrapper.get('[data-testid="candy-cancel"]').trigger('click')
    await flushPromises()
    expect(api.cancel.mock.calls[0].slice(0, 2)).toEqual([7, reportID])
    expect(wrapper.get('[data-testid="candy-status"]').text()).toBe('已取消')
  })

  it('读取或导出时切号中止在途请求，过期响应不得触发下载', async () => {
    setHistory(report({ status: 'completed' }))
    const waiting = pending<CandyReport>()
    api.exportJSON.mockReturnValueOnce(waiting.promise)
    const wrapper = await openDetails()
    await wrapper.get(download).trigger('click')
    await wrapper.setProps({ account: { ...account, id: 18 } })
    waiting.resolve(report({ status: 'completed' }))
    await flushPromises()
    expect(api.exportJSON.mock.calls[0][2]?.aborted).toBe(true)
    expect(saveAs).not.toHaveBeenCalled()
    expect(wrapper.text()).not.toContain(reportID)
  })

  it('管理员已变更但存储事件尚未到达时清空报告并禁止下载', async () => {
    const saved = report({ status: 'completed', planned: 1, rounds: [round(1)] })
    setHistory(saved)
    const waiting = pending<CandyReport>()
    api.exportJSON.mockReturnValueOnce(waiting.promise)
    const wrapper = await openDetails()
    expect(wrapper.text()).toContain(reportID)
    await wrapper.get(download).trigger('click')
    localStorage.setItem('auth_user', JSON.stringify({ id: 46 }))
    waiting.resolve(saved)
    await flushPromises()
    expect(api.exportJSON.mock.calls[0][2]?.aborted).toBe(true)
    expect(saveAs).not.toHaveBeenCalled()
    expect(wrapper.text()).not.toContain(reportID)
    expect(wrapper.emitted('close')).toHaveLength(1)
  })

  it('已完成摘要与详情总数相同也不可交换固定题和随机题的统计', async () => {
    const fixed = stats({ calls: 1, completed: 1, scored: 1, correct: 1, accuracy: 1 })
    const random = stats({ calls: 1, completed: 1, failed: 1 })
    const saved = report({
      status: 'completed', planned: 2, stats: { ...fixed, calls: 2, completed: 2, failed: 1 }, fixed, random,
      rounds: [round(1), round(2, { status: 'failed', answer: null, output: '', error_code: 'upstream_error' })]
    })
    setHistory({ ...saved, fixed: random, random: fixed })
    api.get.mockResolvedValueOnce(saved)
    const wrapper = await openDetails()
    expect(wrapper.get('[role="alert"]').text()).toContain('与计划不符')
    expect(wrapper.find('details').exists()).toBe(false)
    expect(wrapper.find(download).exists()).toBe(false)
  })

  it('历史、详情或导出失败时保留返回路径并隐藏原始错误', async () => {
    setHistory(report({ status: 'completed' }))
    const error = new Error('sensitive upstream error')
    api.list.mockRejectedValueOnce(error)
    const wrapper = await openHistory()
    expect(wrapper.get('[role="alert"]').text()).not.toContain(error.message)
    await wrapper.get('[data-testid="candy-refresh"]').trigger('click')
    await flushPromises()
    api.get.mockRejectedValueOnce(error)
    await wrapper.get(item).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).not.toContain(error.message)
    await wrapper.get(item).trigger('click')
    await flushPromises()
    api.exportJSON.mockRejectedValueOnce(error)
    await wrapper.get(download).trigger('click')
    await flushPromises()
    expect(wrapper.get('[role="alert"]').text()).not.toContain(error.message)
    expect(saveAs).not.toHaveBeenCalled()
  })
  it('不确定派发与已确认调用分开显示，零耗时和零 Token 不作为缺失', async () => {
    const counts = stats({ dispatch_uncertain: 1, failed: 1, completed: 1 })
    const saved = report({
      status: 'expired', planned: 1, stats: counts, fixed: counts,
      rounds: [round(1, { status: 'failed', called: false, dispatch_uncertain: true,
        answer: null, output: '', error_code: 'interrupted', elapsed_ms: 0, input_tokens: 0 })]
    })
    setHistory(saved)
    const wrapper = await openDetails()
    expect(wrapper.get('[data-testid="candy-count-calls"]').text()).toBe('0')
    expect(wrapper.get('[data-testid="candy-count-uncertain"]').text()).toBe('1')
    expect(wrapper.get('details').text()).toContain('派发待确认')
    expect(wrapper.get('details').text()).toContain('0 ms')
    expect(wrapper.get('details dl').text()).toContain('输入 Token0')
    expect(wrapper.text()).toContain('不会自动重发')
    expect(api.runRound).not.toHaveBeenCalled()
  })

  it('关闭后迟到的导出响应不得覆盖另一份报告的下载', async () => {
    const first = pending<CandyReport>()
    const old = report({ status: 'completed' })
    const next = report({ status: 'completed', id: '16387c38-9e29-41fc-b57c-86bf35c07fb8' })
    setHistory(old)
    api.exportJSON.mockReturnValueOnce(first.promise).mockResolvedValueOnce(next)
    const wrapper = await openDetails()
    await wrapper.get(download).trigger('click')
    await wrapper.setProps({ show: false })
    setHistory(next)
    await wrapper.setProps({ show: true })
    await flushPromises()
    await wrapper.get(history).trigger('click')
    await flushPromises()
    await wrapper.get(`[data-testid="candy-report-${next.id}"]`).trigger('click')
    await flushPromises()
    await wrapper.get(download).trigger('click')
    await flushPromises()
    first.resolve(old)
    await flushPromises()
    expect(saveAs).toHaveBeenCalledTimes(1)
    expect(saveAs).toHaveBeenCalledWith(expect.any(Blob), `candy-evaluation-7-${next.id}.json`)
    expect(wrapper.text()).toContain(next.id)
    expect(wrapper.text()).not.toContain(old.id)
  })

  it('空历史可直接新建配置，不会创建报告或执行轮次', async () => {
    api.list.mockResolvedValueOnce({ items: [], page: 1, page_size: 10, total: 0, pages: 1 })
    const wrapper = await openHistory()
    expect(wrapper.text()).toContain('暂无评测记录')
    await wrapper.get('[data-testid="candy-new"]').trigger('click')
    await flushPromises()
    expect(wrapper.find('[data-testid="candy-start"]').exists()).toBe(true)
    expect(api.options).toHaveBeenCalledTimes(2)
    expect(api.create).not.toHaveBeenCalled()
    expect(api.runRound).not.toHaveBeenCalled()
  })
  it('拒绝与当前报告配置或既有结果不一致的下载', async () => {
    const saved = report({ status: 'completed', planned: 1, rounds: [round(1)] })
    setHistory(saved)
    api.exportJSON.mockResolvedValueOnce({ ...saved, upstream_model: 'gpt-5.6' })
      .mockResolvedValueOnce({ ...saved, rounds: [round(1, { output: 'modified' })] })
    const wrapper = await openDetails()
    for (let i = 0; i < 2; i++) {
      await wrapper.get(download).trigger('click')
      await flushPromises()
      expect(wrapper.get('[role="alert"]').text()).toContain('与计划不符')
      expect(wrapper.text()).not.toContain('modified')
      expect(saveAs).not.toHaveBeenCalled()
    }
    expect(api.runRound).not.toHaveBeenCalled()
  })
})
