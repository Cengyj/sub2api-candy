import { flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { afterEach, beforeEach, vi } from 'vitest'
import type { Account } from '@/types'
import type { CandyReport, CandyRound, CandyStats } from '@/api/admin/candyEvaluation'
import { candyEvaluationAPI } from '@/api/admin/candyEvaluation'
import { fixturePrompt, fixtureToken } from '@/api/__tests__/candyEvaluationFixtures'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import CandyEvaluationModal from '../CandyEvaluationModal.vue'

vi.mock('@/api/admin/candyEvaluation', () => ({
  candyEvaluationAPI: {
    options: vi.fn(),
    create: vi.fn(),
    runRound: vi.fn(),
    cancel: vi.fn(),
    list: vi.fn(),
    get: vi.fn(),
    exportJSON: vi.fn()
  }
}))
vi.mock('file-saver', () => ({ saveAs: vi.fn() }))

export const api = vi.mocked(candyEvaluationAPI)
export const reportID = '16387c38-9e29-41fc-b57c-86bf35c07fb7'
export const account = { id: 7, name: 'Demo', type: 'apikey', platform: 'openai' } as Account

export function pending<T>() {
  let resolve!: (value: T) => void
  let reject!: (reason: unknown) => void
  const promise = new Promise<T>((done, fail) => {
    resolve = done
    reject = fail
  })
  return { promise, resolve, reject }
}

export function stats(values: Partial<CandyStats> = {}): CandyStats {
  return {
    calls: 0, dispatch_uncertain: 0, completed: 0, scored: 0, correct: 0, incorrect: 0, ungradable: 0,
    failed: 0, cancelled: 0, accuracy: null, ...values
  }
}

export function round(number: number, values: Partial<CandyRound> = {}): CandyRound {
  const numbers = values.numbers ?? [number === 1 ? 7 : 6 + number, 9, 8, 7, 6, 4]
  return {
    number, kind: number === 1 ? 'fixed' : 'random',
    numbers, version: 'candy-v1', prompt: fixturePrompt(numbers),
    status: 'correct', called: true, dispatch_uncertain: false, expected: 21, circles: 9, stars: 12,
    answer: '21', output: 'FINAL_ANSWER: 21', ...values
  }
}

export function report(values: Partial<CandyReport> = {}): CandyReport {
  return {
    id: reportID, account_id: account.id, model: 'gpt-5.4', upstream_model: values.model ?? 'gpt-5.4', effort: 'medium', mode: 'mixed',
    planned: 5, status: 'running', created_at: '2026-12-20T05:00:00Z', updated_at: '2026-12-20T05:00:01Z',
    stats: stats(), fixed: stats(), random: stats(), rounds: [], ...values
  }
}

const wrappers: ReturnType<typeof mount>[] = []
beforeEach(() => {
  vi.resetAllMocks()
  localStorage.setItem('auth_user', JSON.stringify({ id: 45 }))
  localStorage.setItem('auth_token', fixtureToken(45))
  vi.spyOn(globalThis.crypto, 'randomUUID').mockReturnValue(reportID)
  api.options.mockResolvedValue({
    models: [
      { id: 'gpt-5.5', upstream_model: 'gpt-5.5', efforts: ['high'] },
      { id: 'gpt-5.4', upstream_model: 'gpt-5.4', efforts: ['low', 'medium'] }
    ]
  })
  api.create.mockResolvedValue(report())
  api.cancel.mockResolvedValue(report({ status: 'cancelled' }))
})
afterEach(() => {
  wrappers.splice(0).forEach(wrapper => wrapper.unmount())
  localStorage.removeItem('auth_user')
  localStorage.removeItem('auth_token')
  vi.restoreAllMocks()
  vi.useRealTimers()
})

export async function openModal(locale: 'zh' | 'en' = 'zh', show = true) {
  const i18n = createI18n({ legacy: false, locale, messages: { zh, en } })
  const wrapper = mount(CandyEvaluationModal, {
    attachTo: document.body,
    props: { show, account },
    global: { plugins: [i18n], stubs: { teleport: true } }
  })
  wrappers.push(wrapper)
  await flushPromises()
  return wrapper
}
