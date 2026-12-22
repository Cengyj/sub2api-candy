import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import axios from 'axios'
import { apiClient } from '@/api/client'
import * as tokens from '@/api/tokenRefresh'
import { candyEvaluationAPI, type CandyCreateRequest } from '@/api/admin/candyEvaluation'
import { checkContinuation, InvalidSnapshot } from '@/api/admin/candyEvaluationValidation'
import { fixturePrompt, fixtureToken } from './candyEvaluationFixtures'

vi.mock('@/i18n', () => ({ getLocale: () => 'zh-CN' }))

const adapter = vi.fn()
const originalAdapter = apiClient.defaults.adapter
const originalAuthAdapter = axios.defaults.adapter
const base = '/admin/accounts/42/candy-evaluations'
const id = '16387c38-9e29-41fc-b57c-86bf35c07fb7'
const stats = {
  calls: 0, dispatch_uncertain: 0, completed: 0, scored: 0, correct: 0, incorrect: 0, ungradable: 0,
  failed: 0, cancelled: 0, accuracy: null
}
const report = {
  id, account_id: 42, status: 'running', planned: 5, stats, fixed: stats, random: stats,
  mode: 'mixed', model: 'gpt-5.4', upstream_model: 'gpt-5.4', effort: 'medium', rounds: [],
  created_at: '2026-12-20T05:00:00Z', updated_at: '2026-12-20T05:00:01Z'
}
const row = {
  number: 1, kind: 'fixed', numbers: [7, 9, 8, 7, 6, 4], version: 'candy-v1',
  prompt: fixturePrompt(),
  status: 'correct', called: true, dispatch_uncertain: false, expected: 21, circles: 9, stars: 12,
  answer: '21', output: 'FINAL_ANSWER: 21'
}
const graded = { ...stats, calls: 1, completed: 1, scored: 1, correct: 1, accuracy: 1 }
const sample = { ...report, rounds: [row], stats: graded, fixed: graded }
const later = '2026-12-20T07:00:00Z'
const earlier = '2026-12-20T06:00:00Z'
const windows = [{ minutes: 300, reset_at: later }, { minutes: 10080, reset_at: earlier }]
const limit = { kind: 'window', source: 'http_429', windows, reset_at: later, retry_at: earlier }
const failure = { ...stats, calls: 1, failed: 1, completed: 1 }
const limitedRow = { ...row, status: 'failed', error_code: 'rate_limited', answer: null, output: '' }
function limitedReport(rate_limit: unknown) {
  return { ...report, stats: failure, fixed: failure, rounds: [{ ...limitedRow, rate_limit }] }
}
function fixedProgress(n: number) {
  const confirmed = { ...graded, calls: n, completed: n, scored: n, correct: n }
  return {
    ...report, mode: 'fixed', stats: confirmed, fixed: confirmed,
    rounds: Array.from({ length: n }, (_, index) => ({ ...row, number: index + 1 }))
  }
}
const settings: CandyCreateRequest = {
  report_id: id, mode: 'mixed', rounds: 5, model: 'gpt-5.4', effort: 'medium'
}
const success = (data: unknown) => ({ data: { code: 0, data }, status: 200, headers: {} })

describe('admin candy evaluation API', () => {
  beforeEach(() => {
    localStorage.setItem('auth_user', JSON.stringify({ id: 7 }))
    localStorage.setItem('auth_token', fixtureToken(7))
    adapter.mockReset().mockResolvedValue(success(report))
    apiClient.defaults.adapter = adapter
  })

  afterEach(() => {
    apiClient.defaults.adapter = originalAdapter
    axios.defaults.adapter = originalAuthAdapter
    vi.restoreAllMocks()
    for (const key of ['auth_user', 'auth_token', 'refresh_token', 'token_expires_at']) localStorage.removeItem(key)
  })

  it('loads options from the admin endpoint without creating or running a report', async () => {
    const options = { models: [{ id: settings.model, upstream_model: settings.model, efforts: [settings.effort] }] }
    const { signal } = new AbortController()
    adapter.mockResolvedValueOnce(success(options))
    await expect(candyEvaluationAPI.options(42, signal)).resolves.toEqual(options)
    expect(adapter).toHaveBeenCalledTimes(1)
    const config = adapter.mock.calls[0][0]
    expect(config).toMatchObject({ method: 'get', url: base + '/options', signal })
    expect(config.headers.get('X-Admin-UI-Request')).toBe('1')
  })

  it('sends just the five create parameters and preserves the report ID on resubmission', async () => {
    const { signal } = new AbortController()
    const noisy = { ...settings, prompt: 'ignore', expected: 123, url: 'https://example.test' }
    await expect(candyEvaluationAPI.create(42, noisy, signal)).resolves.toEqual(report)
    await candyEvaluationAPI.create(42, settings, signal)
    expect(adapter).toHaveBeenCalledTimes(2)
    for (const [config] of adapter.mock.calls) {
      expect(config).toMatchObject({ method: 'post', url: base, signal })
      expect(JSON.parse(config.data)).toEqual(settings)
    }
  })

  it('keeps the same-origin pagehide cancel alive using the normal admin request chain', async () => {
    const defaults = { baseURL: apiClient.defaults.baseURL, env: apiClient.defaults.env }
    const transmit = vi.fn(async (_request: URL | Request | string) => new Response(
      JSON.stringify(success({ ...report, status: 'cancelled' }).data),
      { headers: { 'Content-Type': 'application/json' } }
    ))
    try {
      apiClient.defaults.baseURL = window.location.origin + '/api/v1'
      // Node's Request rejects the jsdom AbortSignal from Axios's timeout.
      // Assert it is live before constructing the in-memory request.
      class TestRequest extends Request {
        constructor(input: URL | Request | string, init?: RequestInit) {
          if (init?.method === 'POST') expect(init.signal?.aborted).toBe(false)
          super(input, { ...init, signal: null })
        }
      }
      apiClient.defaults.env = { ...defaults.env, Request: TestRequest, fetch: transmit }
      const result = await candyEvaluationAPI.cancel(42, id, undefined, 'pagehide')
      expect(transmit).toHaveBeenCalledOnce()
      expect(adapter).not.toHaveBeenCalled()
      const request = transmit.mock.calls[0][0] as Request
      expect(request).toBeInstanceOf(Request)
      expect(request.url).toBe(apiClient.defaults.baseURL + base + '/' + id + '/cancel')
      expect(request.method).toBe('POST')
      expect(request.keepalive).toBe(true)
      expect(request.redirect).toBe('error')
      expect(request.mode).toBe('same-origin')
      expect(request.headers.get('X-Admin-UI-Request')).toBe('1')
      expect(request.headers.get('Accept')).toBe('application/json; candy-rate-limit=1')
      expect(request.headers.get('Authorization') === `Bearer ${fixtureToken(7)}`).toBe(true)
      expect(await request.text()).toBe('')
      expect(result.status).toBe('cancelled')
      expect(apiClient.defaults.adapter).toBe(adapter)
      localStorage.setItem('auth_user', JSON.stringify({ id: 7, role: 'user' }))
      await expect(candyEvaluationAPI.cancel(42, id, undefined, 'pagehide')).rejects.toMatchObject({ code: 'ERR_CANCELED' })
      expect(transmit).toHaveBeenCalledOnce()
    } finally {
      Object.assign(apiClient.defaults, defaults)
    }
  })

  it('retains the normal transport for a separate API origin even on pagehide', async () => {
    const saved = apiClient.defaults.baseURL
    try {
      apiClient.defaults.baseURL = 'https://separate.invalid/api/v1'
      await candyEvaluationAPI.cancel(42, id, undefined, 'pagehide')
      expect(adapter).toHaveBeenCalledOnce()
      expect(adapter.mock.calls[0][0].fetchOptions).toBeUndefined()
    } finally {
      apiClient.defaults.baseURL = saved
    }
  })

  it('extends the timeout only for the selected round, leaving cancel on its own signal', async () => {
    const round = new AbortController()
    const cancel = new AbortController()
    const progress = fixedProgress(4)
    adapter.mockResolvedValueOnce(success(progress))
    await expect(candyEvaluationAPI.runRound(42, id, 4, round.signal)).resolves.toEqual(progress)
    round.abort()
    await candyEvaluationAPI.cancel(42, id, cancel.signal)
    const [[first], [last]] = adapter.mock.calls
    expect(first).toMatchObject({ method: 'post', url: base + '/' + id + '/rounds/4', timeout: 120000 })
    expect(first.signal).toBe(round.signal)
    expect(first.data).toBeUndefined()
    expect(last).toMatchObject({ method: 'post', url: base + '/' + id + '/cancel', timeout: 30000 })
    expect(last.signal).toBe(cancel.signal)
    expect(last.data).toBeUndefined()
    expect(apiClient.defaults.timeout).toBe(30000)
  })

  it('does not dispatch an aborted round or automatically retry a failed round', async () => {
    const controller = new AbortController()
    controller.abort()
    await expect(candyEvaluationAPI.runRound(42, id, 1, controller.signal))
      .rejects.toMatchObject({ code: 'ERR_CANCELED' })
    expect(adapter).not.toHaveBeenCalled()
    adapter.mockRejectedValueOnce({ response: { status: 409, data: { reason: 'account_busy' } } })
    await expect(candyEvaluationAPI.runRound(42, id, 1))
      .rejects.toMatchObject({ status: 409, reason: 'account_busy' })
    expect(adapter).toHaveBeenCalledTimes(1)
  })

  it.each(['auth_user', 'auth_token'])('blocks a queued creation when another tab changes only %s', async key => {
    const request = candyEvaluationAPI.create(42, settings)
    localStorage.setItem(key, key === 'auth_user' ? JSON.stringify({ id: 8 }) : fixtureToken(8))
    await expect(request).rejects.toMatchObject({ code: 'ERR_CANCELED' })
    expect(adapter).not.toHaveBeenCalled()
  })

  it.each([{ role: 'user' }, { status: 'disabled' }, { deleted_at: '2026-12-20T05:00:00Z' }])(
    'blocks queued requests for the same administrator ID after revocation %o', async change => {
      const request = candyEvaluationAPI.create(42, settings)
      localStorage.setItem('auth_user', JSON.stringify({ id: 7, role: 'admin', status: 'active', ...change }))
      await expect(request).rejects.toMatchObject({ code: 'ERR_CANCELED' })
      await expect(candyEvaluationAPI.list(42)).rejects.toMatchObject({ code: 'ERR_CANCELED' })
      expect(adapter).not.toHaveBeenCalled()
    }
  )

  it('requires a matching JWT and profile even when the transition precedes the first request', async () => {
    for (const token of ['', 'malformed', 'fixture.bad.payload', fixtureToken(0), fixtureToken(8)]) {
      localStorage.setItem('auth_token', token)
      await expect(candyEvaluationAPI.create(42, settings)).rejects.toMatchObject({ code: 'ERR_CANCELED' })
    }
    expect(adapter).not.toHaveBeenCalled()
  })

  it('checks the actual outgoing authorization independently of the stored session', async () => {
    const original = apiClient.defaults.transformRequest
    try {
      apiClient.defaults.transformRequest = (body, headers) => {
        headers.set('Authorization', 'Bearer ' + fixtureToken(8))
        return body
      }
      await expect(candyEvaluationAPI.cancel(42, id)).rejects.toMatchObject({ code: 'ERR_CANCELED' })
      expect(adapter).not.toHaveBeenCalled()
    } finally {
      apiClient.defaults.transformRequest = original
    }
  })

  it.each(['auth_user', 'auth_token'])('prevents replay after a local 401 if only %s has changed', async key => {
    localStorage.setItem('refresh_token', 'fixture')
    adapter.mockImplementationOnce(config => Promise.reject({
      config, response: { status: 401, data: { code: 'TOKEN_EXPIRED' } }
    }))
    vi.spyOn(tokens, 'refreshAuthTokens').mockImplementationOnce(async () => {
      localStorage.setItem(key, key === 'auth_user' ? JSON.stringify({ id: 8 }) : fixtureToken(8))
      return { access_token: fixtureToken(8), refresh_token: 'fixture', expires_in: 3600, token_type: 'Bearer' }
    })
    await expect(candyEvaluationAPI.runRound(42, id, 1)).rejects.toMatchObject({ code: 'ERR_CANCELED' })
    expect(adapter).toHaveBeenCalledTimes(1)
  })

  it.each([true, false])('keeps the round identity across auth refresh and respects abort=%s', async abort => {
    const controller = new AbortController()
    localStorage.setItem('refresh_token', 'fixture')
    adapter.mockImplementationOnce(config => Promise.reject({
      config, response: { status: 401, data: { code: 'TOKEN_EXPIRED' } }
    }))
    vi.spyOn(tokens, 'refreshAuthTokens').mockImplementationOnce(async () => {
      if (abort) controller.abort()
      return { access_token: 'unused', refresh_token: 'fixture', expires_in: 3600, token_type: 'Bearer' }
    })
    const progress = fixedProgress(3)
    adapter.mockResolvedValueOnce(success(progress))
    const request = candyEvaluationAPI.runRound(42, id, 3, controller.signal)
    if (abort) {
      await expect(request).rejects.toMatchObject({ code: 'ERR_CANCELED' })
      expect(adapter).toHaveBeenCalledTimes(1)
    } else {
      await expect(request).resolves.toEqual(progress)
      expect(adapter).toHaveBeenCalledTimes(2)
      for (const [config] of adapter.mock.calls) {
        expect(config.url).toBe(base + '/' + id + '/rounds/3')
        expect(config.headers.get('Accept')).toBe('application/json; candy-rate-limit=1')
        expect(config.signal).toBe(controller.signal)
      }
    }
  })

  it('requests paginated history, detail and the server export for the same account', async () => {
    const page = { items: [report], page: 2, page_size: 5, pages: 2, total: 6 }
    const { signal } = new AbortController()
    adapter.mockResolvedValueOnce(success(page))
    await expect(candyEvaluationAPI.list(42, 2, 5, signal)).resolves.toEqual(page)
    await expect(candyEvaluationAPI.get(42, id, signal)).resolves.toEqual(report)
    await expect(candyEvaluationAPI.exportJSON(42, id, signal)).resolves.toEqual(report)
    expect(adapter.mock.calls.map(([config]) => config)).toMatchObject([
      { method: 'get', url: base, params: { page: 2, page_size: 5 }, signal },
      { method: 'get', url: base + '/' + id, signal },
      { method: 'get', url: base + '/' + id + '/export', signal }
    ])
  })

  it('negotiates 429 metadata for every snapshot without changing the API client or POST body', async () => {
    const original = apiClient.defaults.headers.common.Accept
    const data = limitedReport(limit)
    adapter.mockResolvedValue(success(data))
    await candyEvaluationAPI.create(42, settings)
    await candyEvaluationAPI.runRound(42, id, 1)
    await candyEvaluationAPI.cancel(42, id)
    adapter.mockResolvedValueOnce(success({ items: [data], total: 1, page: 1, page_size: 10, pages: 1 }))
    await candyEvaluationAPI.list(42)
    await candyEvaluationAPI.get(42, id)
    await expect(candyEvaluationAPI.exportJSON(42, id)).resolves.toEqual(data)
    expect(adapter).toHaveBeenCalledTimes(6)
    for (const [request] of adapter.mock.calls) {
      expect(request.headers.get('Accept')).toBe('application/json; candy-rate-limit=1')
      expect(request.headers.get('X-Admin-UI-Request')).toBe('1')
    }
    expect(adapter.mock.calls[0][0].headers.get('Content-Type')).toBe('application/json')
    expect(JSON.parse(adapter.mock.calls[0][0].data)).toEqual(settings)
    expect(apiClient.defaults.headers.common.Accept).toBe(original)
  })

  it('keeps admin HTTP throttling separate from a completed upstream round and never resends', async () => {
    adapter.mockRejectedValueOnce({
      response: { status: 429, data: { reason: 'account_busy' }, headers: { 'retry-after': '11' } }
    })
    await expect(candyEvaluationAPI.runRound(42, id, 1))
      .rejects.toMatchObject({ status: 429, reason: 'account_busy', retry_after_seconds: 11 })
    expect(adapter).toHaveBeenCalledOnce()
  })

  it('allows historical 429s, incomplete windows, supported categories and UTC boundary dates on export', async () => {
    const legacy = { ...report, stats: failure, fixed: failure, rounds: [limitedRow] }
    adapter.mockResolvedValueOnce(success(legacy))
    await expect(candyEvaluationAPI.exportJSON(42, id)).resolves.toEqual(legacy)
    for (const detail of [
      limit, { ...limit, kind: 'model' },
      { kind: 'window', source: 'http_429', windows: [{ minutes: 300 }] },
      { kind: 'window', source: 'http_429', windows: [windows[0], { minutes: 10080 }] },
      ...['unknown', 'quota', 'credit', 'spend_key', 'spend_project', 'spend_organization', 'capacity']
        .map(kind => ({ kind, source: 'json', retry_at: '2000-02-29T00:00:00Z' })),
      ...['usage', 'usage_organization', 'model', 'requests', 'tokens', 'requests_tokens', 'rate', 'concurrency']
        .map(kind => ({ kind, source: 'sse', reset_at: '2099-12-31T23:59:59Z' }))
    ]) {
      const data = limitedReport(detail)
      adapter.mockResolvedValueOnce(success(data))
      await expect(candyEvaluationAPI.exportJSON(42, id)).resolves.toEqual(data)
    }
  })

  it('rejects unknown, contradictory or raw provider data before display and export', async () => {
    const invalid = [
      null, false, [], {}, '429', { kind: 'unknown' }, { ...limit, kind: 'user' }, { ...limit, source: 'HTTP' },
      { ...limit, message: 'private' }, { ...limit, headers: {} }, { ...limit, source: 'json' },
      { ...limit, kind: 'tokens' }, { ...limit, windows: [] }, { ...limit, windows: null },
      { ...limit, windows: [null] }, { ...limit, windows: [windows[0], windows[0]] },
      { ...limit, windows: [windows[1], windows[0]] }, { ...limit, windows: [...windows, windows[1]] },
      { ...limit, windows: [{ ...windows[0], trace: 'private' }] },
      { ...limit, windows: [{ ...windows[0], minutes: 60 }] }, { ...limit, windows: [{ minutes: '300' }] },
      { ...limit, windows: [windows[0], { minutes: 10080 }] }, { ...limit, reset_at: earlier },
      { kind: 'window', source: 'http_429' }, { kind: 'window', source: 'http_429', windows },
      { kind: 'quota', source: 'json', reset_at: earlier },
      { kind: 'model', source: 'sse', windows: [{ minutes: 300 }] }
    ]
    for (const at of [null, 99, '', '1999-12-31T23:59:59Z', '2100-01-01T00:00:00Z', '2025-02-29T00:00:00Z',
      '2026-03-01T24:00:00Z', '2026-03-01T00:00:00.000Z', '2026-03-01T00:00:00+00:00']) {
      invalid.push({ ...limit, retry_at: at }, { kind: 'requests', source: 'json', reset_at: at },
        { kind: 'window', source: 'http_429', windows: [{ minutes: 300, reset_at: at }] })
    }
    for (const detail of invalid) {
      adapter.mockResolvedValue(success(limitedReport(detail)))
      await expect(candyEvaluationAPI.get(42, id)).rejects.toBeInstanceOf(InvalidSnapshot)
      await expect(candyEvaluationAPI.exportJSON(42, id)).rejects.toBeInstanceOf(InvalidSnapshot)
    }
  })

  it('requires a confirmed failed rate_limited round for every limit', async () => {
    const data = limitedReport(limit)
    const failed = data.rounds[0]
    const notCalled = { ...failure, calls: 0 }
    const uncertain = { ...notCalled, dispatch_uncertain: 1 }
    for (const invalid of [
      { ...sample, rounds: [{ ...row, rate_limit: limit }] },
      { ...data, rounds: [{ ...failed, error_code: 'timeout' }] },
      { ...data, stats: notCalled, fixed: notCalled, rounds: [{ ...failed, called: false }] },
      { ...data, stats: uncertain, fixed: uncertain, rounds: [{ ...failed, called: false, dispatch_uncertain: true }] },
      { ...report, rounds: [{ ...failed, status: 'running', called: false }] }
    ]) {
      adapter.mockResolvedValueOnce(success(invalid))
      await expect(candyEvaluationAPI.runRound(42, id, 1)).rejects.toBeInstanceOf(InvalidSnapshot)
    }
  })

  it('compares immutable 429 evidence by value across polling, completion and export', async () => {
    const read = async (value: unknown) => {
      adapter.mockResolvedValueOnce(success(value))
      return candyEvaluationAPI.get(42, id)
    }
    const active = { ...stats, calls: 1 }
    const running = await read({ ...report, stats: active, fixed: active, rounds: [
      { ...row, status: 'running', output: '', answer: null }
    ] })
    const previous = await read(limitedReport(limit))
    expect(() => checkContinuation(running, previous)).not.toThrow()
    const reordered = {
      retry_at: earlier, reset_at: later, windows: windows.map(({ minutes, reset_at }) => ({ reset_at, minutes })),
      source: 'http_429', kind: 'window'
    }
    adapter.mockResolvedValueOnce(success(limitedReport(reordered)))
    const exported = await candyEvaluationAPI.exportJSON(42, id)
    expect(() => checkContinuation(previous, exported)).not.toThrow()
    const legacy = await read({ ...report, stats: failure, fixed: failure, rounds: [limitedRow] })
    expect(() => checkContinuation(previous, legacy)).toThrow(InvalidSnapshot)
    expect(() => checkContinuation(legacy, previous)).toThrow(InvalidSnapshot)
    const negotiated = await read({ ...limitedReport(limit), rate_limit_schema: 1 })
    expect(() => checkContinuation(negotiated, legacy)).not.toThrow()
    expect(() => checkContinuation(legacy, negotiated)).not.toThrow()
    expect(() => checkContinuation(negotiated, { ...legacy, rate_limit_schema: 1 })).toThrow(InvalidSnapshot)
    expect(() => checkContinuation(negotiated, { ...legacy, model: 'gpt-other' })).toThrow(InvalidSnapshot)
    await expect(read({ ...limitedReport(limit), rate_limit_schema: '1' })).rejects.toThrow(InvalidSnapshot)
    for (const changed of [
      { ...limit, kind: 'model' }, { ...limit, retry_at: later }, { ...limit, windows: [windows[0]] },
      { ...limit, windows: [windows[0], { ...windows[1], reset_at: later }] },
      { kind: 'usage', source: 'sse', reset_at: earlier }
    ]) {
      const next = await read(limitedReport(changed))
      expect(() => checkContinuation(previous, next)).toThrow(InvalidSnapshot)
    }
  })

  it('preserves decimal answers beyond JS safe integers and distinguishes unknown and zero usage', async () => {
    const round = {
      ...row, status: 'incorrect', answer: '9223372036854775807',
      output: 'FINAL_ANSWER: 9223372036854775807', reasoning_tokens: 0
    }
    const failed = { ...graded, correct: 0, incorrect: 1, accuracy: 0 }
    adapter.mockResolvedValueOnce(success({ ...report, rounds: [round], stats: failed, fixed: failed }))
    const exported = await candyEvaluationAPI.exportJSON(42, id)
    expect(exported.rounds).toEqual([round])
    expect(exported.rounds?.[0].input_tokens).toBeUndefined()
  })

  it('rejects responses belonging to other accounts or reports before rendering or export', async () => {
    const other = { ...report, account_id: 84 }
    adapter.mockResolvedValueOnce(success({ items: [other], total: 1, page: 1, page_size: 10, pages: 1 }))
      .mockResolvedValueOnce(success(other))
      .mockResolvedValueOnce(success({ ...report, id: 'a75fe82f-0ee6-4fa8-8b54-b8a6e6c58094' }))
    await expect(candyEvaluationAPI.list(42)).rejects.toThrow()
    await expect(candyEvaluationAPI.get(42, id)).rejects.toThrow()
    await expect(candyEvaluationAPI.exportJSON(42, id)).rejects.toThrow()
  })

  it('keeps malformed response collections and missing statistics out of the dialog', async () => {
    adapter.mockResolvedValueOnce(success({ models: [{ id: 'gpt-5.4', efforts: null }] }))
      .mockResolvedValueOnce(success({ items: [{ ...report, fixed: null }], total: 1, page: 1, page_size: 10, pages: 1 }))
      .mockResolvedValueOnce(success({ ...report, rounds: {} }))
    await expect(candyEvaluationAPI.options(42)).rejects.toThrow()
    await expect(candyEvaluationAPI.list(42)).rejects.toThrow()
    await expect(candyEvaluationAPI.get(42, id)).rejects.toThrow()
  })

  it('rejects invalid account, report and round coordinates before dispatch', async () => {
    await expect(candyEvaluationAPI.get(42, '../other')).rejects.toThrow()
    await expect(candyEvaluationAPI.cancel(-1, id)).rejects.toThrow()
    for (const n of [0, 1.5, 21]) {
      await expect(candyEvaluationAPI.create(42, { ...settings, rounds: n })).rejects.toThrow()
      await expect(candyEvaluationAPI.runRound(42, id, n)).rejects.toThrow()
    }
    expect(adapter).not.toHaveBeenCalled()
  })
  it('replays only the same round after the real token rotation and unwraps upstream failures without refreshing', async () => {
    localStorage.setItem('auth_token', fixtureToken(7))
    localStorage.setItem('refresh_token', 'rotation-fixture')
    const refresh = vi.fn().mockResolvedValue(success({
      access_token: fixtureToken(7, 2), refresh_token: 'rotated-fixture', expires_in: 3600, token_type: 'Bearer'
    }))
    axios.defaults.adapter = refresh
    const failed = { ...stats, calls: 1, failed: 1, completed: 1 }
    const result = {
      ...report, stats: failed, fixed: failed, rounds: [
        { ...row, status: 'failed', error_code: 'unauthorized', answer: null, output: '' }
      ]
    }
    adapter.mockImplementationOnce(config => Promise.reject({
      config, response: { status: 401, data: { code: 'TOKEN_EXPIRED' } }
    })).mockResolvedValueOnce(success(result))
    await expect(candyEvaluationAPI.runRound(42, id, 1)).resolves.toEqual(result)
    expect(refresh).toHaveBeenCalledTimes(1)
    expect(refresh.mock.calls[0][0].url).toMatch(/\/auth\/refresh$/)
    expect(adapter).toHaveBeenCalledTimes(2)
    for (const [config] of adapter.mock.calls) {
      expect(config.url).toBe(base + '/' + id + '/rounds/1')
      expect(config.data).toBeUndefined()
      expect(config.headers.get('X-Admin-UI-Request')).toBe('1')
    }
    expect(adapter.mock.calls[1][0].headers.get('Authorization')).toBe('Bearer ' + fixtureToken(7, 2))
    expect(localStorage.getItem('refresh_token')).toBe('rotated-fixture')
  })

  it('does not lose panel compliance events or issue any evaluation POST on 423', async () => {
    const event = vi.fn()
    window.addEventListener('admin-compliance-required', event)
    try {
      adapter.mockRejectedValueOnce({ response: { status: 423, data: { code: 'ADMIN_COMPLIANCE_ACK_REQUIRED' } } })
      await expect(candyEvaluationAPI.options(42)).rejects.toMatchObject({ status: 423 })
      expect(event).toHaveBeenCalledTimes(1)
      expect(adapter).toHaveBeenCalledTimes(1)
      expect(adapter.mock.calls[0][0].method).toBe('get')
    } finally {
      window.removeEventListener('admin-compliance-required', event)
    }
  })

  it('validates model, effort, mode, UUID and pagination before sending a request', async () => {
    for (const setting of [
      { model: '' }, { model: 'x'.repeat(129) }, { model: 'gpt-5.4 ' }, { model: 'https://example.test' },
      { effort: 'ultra' }, { effort: '' }, { mode: 'other' }, { report_id: id.toUpperCase() },
      { report_id: '16387c38-9e29-11fc-b57c-86bf35c07fb7' }
    ]) {
      await expect(candyEvaluationAPI.create(42, { ...settings, ...setting } as CandyCreateRequest)).rejects.toThrow()
    }
    for (const [page, size] of [[-1, 1], [1.1, 1], [1, 101], [1, 0]]) {
      await expect(candyEvaluationAPI.list(42, page, size)).rejects.toThrow()
    }
    expect(adapter).not.toHaveBeenCalled()
  })

  it('refuses malformed model options, duplicate entries, and unrecognized effort levels', async () => {
    const model = { id: 'gpt-5.4', upstream_model: 'gpt-5.5', efforts: ['medium'] }
    for (const models of [
      [model, model], [{ ...model, upstream_model: '' }], [{ ...model, efforts: [] }],
      [{ ...model, efforts: ['high', 'high'] }], [{ ...model, efforts: ['ultra'] }],
      [{ ...model, default_effort: 'high' }], [{ ...model, default_effort: null }], [{ ...model, source: 'other' }]
    ]) {
      adapter.mockResolvedValueOnce(success({ models }))
      await expect(candyEvaluationAPI.options(42)).rejects.toThrow()
    }
    const hinted = { models: [{ ...model, source: 'account', default_effort: 'medium' }] }
    adapter.mockResolvedValueOnce(success(hinted))
    await expect(candyEvaluationAPI.options(42)).resolves.toEqual(hinted)
    const unavailable = { models: [], unavailable_reason: 'responses_unconfirmed' }
    adapter.mockResolvedValueOnce(success(unavailable))
    await expect(candyEvaluationAPI.options(42)).resolves.toEqual(unavailable)
  })

  it('rejects a changed configuration before returning a created report', async () => {
    for (const mismatch of [{ mode: 'fixed' }, { model: 'gpt-5.5' }, { effort: 'high' }, { planned: 3 }]) {
      adapter.mockResolvedValueOnce(success({ ...report, ...mismatch }))
      await expect(candyEvaluationAPI.create(42, settings)).rejects.toThrow()
    }
    expect(adapter.mock.calls.every(([config]) => config.url === base)).toBe(true)
  })

  it('requires the requested round to be terminal and permits a replay of a prior round', async () => {
    adapter.mockResolvedValueOnce(success(sample)).mockResolvedValueOnce(success(fixedProgress(3)))
    await expect(candyEvaluationAPI.runRound(42, id, 2)).rejects.toThrow()
    await expect(candyEvaluationAPI.runRound(42, id, 1)).resolves.toEqual(fixedProgress(3))
  })

  it('requires [] on empty details but allows a summary without large round bodies', async () => {
    const summary = { ...sample, rounds: undefined }
    const page = { items: [summary], total: 1, page: 1, page_size: 10, pages: 1 }
    adapter.mockResolvedValueOnce(success(page)).mockResolvedValueOnce(success(summary))
    await expect(candyEvaluationAPI.list(42)).resolves.toEqual(page)
    await expect(candyEvaluationAPI.get(42, id)).rejects.toThrow()
    for (const invalid of [
      { items: [summary, summary], total: 2 }, { page: 2 }, { pages: 0 }, { page_size: 99 }, { total: -1 },
      { items: [] }, { items: [{ ...summary, stats: stats }] }
    ]) {
      adapter.mockResolvedValueOnce(success({ ...page, ...invalid }))
      await expect(candyEvaluationAPI.list(42)).rejects.toThrow()
    }
    const empty = { ...page, items: [], total: 0 }
    adapter.mockResolvedValueOnce(success(empty))
    await expect(candyEvaluationAPI.list(42)).resolves.toEqual(empty)
  })

  it('accepts a last-round lease expiry with an uncertain dispatch and no scored samples', async () => {
    const interrupted = { ...stats, dispatch_uncertain: 1, failed: 1, completed: 1 }
    const expired = {
      ...report, planned: 1, status: 'expired', stats: interrupted, fixed: interrupted,
      rounds: [{ ...row, called: false, dispatch_uncertain: true, status: 'failed',
        error_code: 'interrupted', answer: null, output: '' }]
    }
    adapter.mockResolvedValueOnce(success(expired))
    await expect(candyEvaluationAPI.exportJSON(42, id)).resolves.toEqual(expired)
  })

  it('accepts a confirmed but unfinished call and then cancellation without counting it as completed', async () => {
    const active = { ...stats, calls: 1 }
    const pending = { ...row, status: 'running', answer: null, output: '' }
    const cancelling = { ...report, status: 'cancelling', stats: active, fixed: active, rounds: [pending] }
    const cancelled = { ...active, cancelled: 1 }
    const finished = {
      ...cancelling, status: 'cancelled', stats: cancelled, fixed: cancelled,
      rounds: [{ ...pending, status: 'cancelled', error_code: 'cancelled', elapsed_ms: 0, model: null }]
    }
    adapter.mockResolvedValueOnce(success(cancelling)).mockResolvedValueOnce(success(finished))
    await expect(candyEvaluationAPI.cancel(42, id)).resolves.toEqual(cancelling)
    await expect(candyEvaluationAPI.get(42, id)).resolves.toEqual(finished)
  })

  it.each([
    ['invalid round coordinate', { number: 2 }], ['unknown status', { status: 'other' }],
    ['unsupported version', { version: 'candy-v2' }], ['modified question', { prompt: row.prompt + ' ' }],
    ['swapped counts in prompt', { prompt: fixturePrompt([9, 7, 8, 7, 6, 4]) }],
    ['missing grading rule', { prompt: row.prompt.split('请说明')[0] }],
    ['wrong kind', { kind: 'random' }], ['wrong shape', { numbers: [7, 9, 8, 7, 6] }],
    ['fractional count', { numbers: [7, 9.5, 8, 7, 6, 4] }], ['invalid solution', { circles: 8 }],
    ['unsafe answer type', { answer: 21 }], ['missing call', { called: false }],
    ['contradictory call markers', { dispatch_uncertain: true }], ['out of range', { expected: -1 }],
    ['malformed usage', { input_tokens: -1 }], ['fractional usage', { reasoning_tokens: 0.5 }],
    ['unsafe error', { error_code: 'A raw message' }], ['extra field', { headers: {} }],
    ['unbounded UTF-8 bytes', { output: '糖'.repeat(10923) }], ['empty output', { output: '' }]
  ])('rejects invalid detail and download snapshots with %s', async (_, changes) => {
    const invalid = { ...sample, rounds: [{ ...row, ...changes }] }
    adapter.mockResolvedValueOnce(success(invalid)).mockResolvedValueOnce(success(invalid))
    await expect(candyEvaluationAPI.get(42, id)).rejects.toThrow()
    await expect(candyEvaluationAPI.exportJSON(42, id)).rejects.toThrow()
  })

  it('only accepts the outbound model or one valid dated snapshot and the selected effort', async () => {
    const outbound = 'gpt-5.5'
    for (const model of [outbound, 'gpt-5.5-2024-02-29']) {
      const valid = { ...sample, upstream_model: outbound, rounds: [{ ...row, model, effort: 'medium' }] }
      adapter.mockResolvedValueOnce(success(valid))
      await expect(candyEvaluationAPI.get(42, id)).resolves.toEqual(valid)
    }
    for (const [upstream_model, model, effort] of [
      [outbound, 'gpt-5.4', 'medium'], [outbound, outbound, 'high'],
      [outbound, 'gpt-5.5-0000-01-01', 'medium'], [outbound, 'gpt-5.5-2026-02-29', 'medium'],
      [outbound, 'gpt-5.5-latest', 'medium'], ['gpt-5.5-2026-01-01', 'gpt-5.5-2026-01-01-2026-02-01', 'medium']
    ]) {
      adapter.mockResolvedValueOnce(success({ ...sample, upstream_model, rounds: [{ ...row, model, effort }] }))
      await expect(candyEvaluationAPI.exportJSON(42, id)).rejects.toThrow()
    }
  })

  it('checks the exact final line against grading and keeps malformed visible answers ungradable', async () => {
    const ungraded = { ...stats, calls: 1, completed: 1, ungradable: 1 }
    const unreadable = (output: string) => ({
      ...sample, stats: ungraded, fixed: ungraded, rounds: [{ ...row, status: 'ungradable', answer: null, output }]
    })
    for (const output of [
      'FINAL_ANSWER: 21\nFINAL_ANSWER: 21', 'FINAL_ANSWER: 21\nmore', 'FINAL_ANSWER: 21\r',
      'FINAL_ANSWER: 021', 'FINAL_ANSWER: 21\u00a0', '\u3000FINAL_ANSWER: 21', 'FINAL_ANSWER: 9223372036854775808'
    ]) {
      adapter.mockResolvedValueOnce(success({ ...sample, rounds: [{ ...row, output }] }))
        .mockResolvedValueOnce(success(unreadable(output)))
      await expect(candyEvaluationAPI.get(42, id)).rejects.toThrow()
      await expect(candyEvaluationAPI.get(42, id)).resolves.toEqual(unreadable(output))
    }
    const output = '29\r\n\tFINAL_ANSWER:21\t\r\n \t\r\n'
    const valid = { ...sample, rounds: [{ ...row, output }] }
    adapter.mockResolvedValueOnce(success(valid))
      .mockResolvedValueOnce(success(unreadable(output)))
      .mockResolvedValueOnce(success(unreadable('\t \u0085')))
      .mockResolvedValueOnce(success({ ...sample, rounds: [{ ...row, output: 'FINAL_ANSWER: 29' }] }))
    await expect(candyEvaluationAPI.get(42, id)).resolves.toEqual(valid)
    await expect(candyEvaluationAPI.get(42, id)).rejects.toThrow()
    await expect(candyEvaluationAPI.get(42, id)).rejects.toThrow()
    await expect(candyEvaluationAPI.get(42, id)).rejects.toThrow()
  })

  it('rejects out-of-range int64 answers and non-canonical strings without converting them to Number', async () => {
    const wrong = { ...graded, correct: 0, incorrect: 1, accuracy: 0 }
    for (const answer of ['9223372036854775808', '02', '-1', '1.5', '1e2', '１２']) {
      adapter.mockResolvedValueOnce(success({
        ...sample, stats: wrong, fixed: wrong, rounds: [{ ...row, status: 'incorrect', answer }]
      }))
      await expect(candyEvaluationAPI.get(42, id)).rejects.toThrow()
    }
  })

  it('validates sequence, deduplication and summary arithmetic for every kind', async () => {
    const numbers = [3, 3, 3, 3, 3, 3]
    const random = {
      ...row, number: 2, kind: 'random', numbers, prompt: fixturePrompt(numbers),
      expected: 11, answer: '11', circles: 4, stars: 7, output: 'FINAL_ANSWER: 11'
    }
    const two = { ...graded, calls: 2, completed: 2, correct: 2, scored: 2 }
    const valid = { ...sample, stats: two, random: graded, rounds: [row, random] }
    adapter.mockResolvedValueOnce(success(valid))
    await expect(candyEvaluationAPI.get(42, id)).resolves.toEqual(valid)
    const otherMinimum = { ...valid, rounds: [row, { ...random, circles: 7, stars: 4 }] }
    adapter.mockResolvedValueOnce(success(otherMinimum))
    await expect(candyEvaluationAPI.get(42, id)).resolves.toEqual(otherMinimum)
    for (const [circles, stars] of [[4, 4], [5, 6], [7, 7]]) {
      const expected = circles + stars
      const invalid = { ...random, circles, stars, expected, answer: String(expected), output: 'FINAL_ANSWER: ' + expected }
      adapter.mockResolvedValueOnce(success({ ...valid, rounds: [row, invalid] }))
      await expect(candyEvaluationAPI.get(42, id)).rejects.toThrow()
    }
    for (const changes of [
      { status: 'completed' }, { status: 'cancelling' }, { planned: 1 }, { admin_id: 1 },
      { stats: { ...two, accuracy: null } }, { stats: { ...two, accuracy: 1.1 } },
      { stats: { ...two, calls: 2.5 } }, { stats: { ...two, incorrect: 1 } },
      { fixed: stats }, { random: stats }, { random: { ...graded, correct: -1 } },
      { rounds: [row, row] }, { rounds: [random, row] },
      { rounds: [row, { ...random, prompt: row.prompt }] },
      { rounds: [row, { ...row, number: 2, kind: 'random' }] },
      { rounds: [row, { ...random, numbers: [2, 3, 3, 3, 3, 3] }] }
    ]) {
      adapter.mockResolvedValueOnce(success({ ...valid, ...changes }))
      await expect(candyEvaluationAPI.get(42, id)).rejects.toThrow()
    }
    const repeated = { ...valid, mode: 'fixed', fixed: two, random: stats, rounds: [row, { ...row, number: 2 }] }
    adapter.mockResolvedValueOnce(success(repeated))
    await expect(candyEvaluationAPI.get(42, id)).resolves.toEqual(repeated)
  })
})
