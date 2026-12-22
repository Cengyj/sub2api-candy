import { CanceledError, type AxiosRequestHeaders } from 'axios'
import { apiClient } from '../client'
import { candyAdminID, matchesCandyAdmin } from './candyEvaluationSession'
import { candyAccept, type CandyRateLimit } from './candyRateLimit'
import type { PaginatedResponse } from '@/types'
import {
  checkOptions, checkPage, checkReport, checkSettings, InvalidSnapshot, validID, validRounds
} from './candyEvaluationValidation'

export type CandyMode = 'fixed' | 'random' | 'mixed'

export interface CandyModel {
  id: string
  upstream_model: string
  efforts: string[]
  source?: 'account' | 'catalog' | 'builtin'
  default_effort?: string
}

export interface CandyOptions {
  models: CandyModel[]
  unavailable_reason?: string
}

export interface CandyCreateRequest {
  report_id: string
  model: string
  effort: string
  mode: CandyMode
  rounds: number
}

export interface CandyStats {
  calls: number
  dispatch_uncertain: number
  completed: number
  scored: number
  correct: number
  incorrect: number
  ungradable: number
  failed: number
  cancelled: number
  accuracy: number | null
}

export interface CandyRound {
  number: number
  kind: 'fixed' | 'random'
  numbers: number[]
  version: string
  prompt: string
  status: 'running' | 'correct' | 'incorrect' | 'ungradable' | 'failed' | 'cancelled'
  called: boolean
  dispatch_uncertain: boolean
  expected: number
  circles: number
  stars: number
  answer: string | null
  output: string
  error_code?: string | null
  rate_limit?: CandyRateLimit
  model?: string | null
  effort?: string | null
  elapsed_ms?: number | null
  input_tokens?: number | null
  output_tokens?: number | null
  reasoning_tokens?: number | null
}

export interface CandyReport {
  rate_limit_schema?: 1
  id: string
  account_id: number
  model: string
  upstream_model: string
  effort: string
  mode: CandyMode
  planned: number
  status: 'running' | 'cancelling' | 'cancelled' | 'completed' | 'expired'
  created_at: string
  updated_at: string
  stats: CandyStats
  fixed: CandyStats
  random: CandyStats
  rounds?: CandyRound[]
}

function evaluationsPath(accountId: number): string {
  if (!Number.isSafeInteger(accountId) || accountId <= 0) throw new Error('Invalid account ID')
  return `/admin/accounts/${accountId}/candy-evaluations`
}

function reportPath(accountId: number, reportId: string): string {
  if (!validID(reportId)) throw new Error('Invalid report ID')
  return `${evaluationsPath(accountId)}/${reportId}`
}

// Axios runs request transforms again on its one local 401 replay. Preserve
// the shared encoders and guard even a detached creation/cancellation against
// a storage change between requesting, refreshing and sending.
function requestConfig(signal?: AbortSignal) {
  const admin = candyAdminID()
  const transforms = apiClient.defaults.transformRequest ?? []
  return {
    signal,
    headers: { Accept: candyAccept },
    transformRequest: [
      ...(Array.isArray(transforms) ? transforms : [transforms]),
      (body: unknown, headers: AxiosRequestHeaders) => {
        if (!matchesCandyAdmin(admin, headers.get('Authorization'))) throw new CanceledError()
        return body
      }
    ]
  }
}

// An ordinary XHR can be discarded while the browser is replacing the
// document. Keep only this bodyless same-origin cancel alive. It still
// passes through the normal client interceptors and administrator checks.
function pageHideTransport() {
  try {
    if (typeof fetch !== 'function' || typeof Request === 'undefined' ||
        !('keepalive' in Request.prototype)) return {}
    const base = new URL(apiClient.defaults.baseURL || '/', window.location.href)
    if (base.origin !== window.location.origin || !['http:', 'https:'].includes(base.protocol)) return {}
    return {
      adapter: 'fetch',
      fetchOptions: { keepalive: true, mode: 'same-origin', redirect: 'error' }
    } as const
  } catch {
    return {}
  }
}

export const candyEvaluationAPI = {
  async options(accountId: number, signal?: AbortSignal): Promise<CandyOptions> {
    const { data } = await apiClient.get<CandyOptions>(`${evaluationsPath(accountId)}/options`, requestConfig(signal))
    checkOptions(data)
    return data
  },

  async create(accountId: number, request: CandyCreateRequest, signal?: AbortSignal): Promise<CandyReport> {
    // Keep the same client-generated ID on retries. Only settings go over the wire.
    const { report_id, model, effort, mode, rounds } = request
    checkSettings(request)
    const { data } = await apiClient.post<CandyReport>(
      evaluationsPath(accountId), { report_id, model, effort, mode, rounds }, requestConfig(signal)
    )
    return checkReport(data, accountId, report_id, request)
  },

  async runRound(accountId: number, reportId: string, round: number, signal?: AbortSignal): Promise<CandyReport> {
    if (!validRounds(round)) throw new Error('Invalid evaluation round')
    // The server allows 90s for one upstream call. Leave time to persist and return the result.
    const { data } = await apiClient.post<CandyReport>(
      `${reportPath(accountId, reportId)}/rounds/${round}`, undefined, { ...requestConfig(signal), timeout: 120_000 }
    )
    checkReport(data, accountId, reportId)
    const saved = data.rounds?.[round - 1]
    if (!saved || saved.status === 'running') throw new InvalidSnapshot()
    return data
  },

  async cancel(accountId: number, reportId: string, signal?: AbortSignal, reason?: 'pagehide'): Promise<CandyReport> {
    const { data } = await apiClient.post<CandyReport>(`${reportPath(accountId, reportId)}/cancel`, undefined, {
      ...requestConfig(signal),
      ...(reason === 'pagehide' ? pageHideTransport() : {})
    })
    return checkReport(data, accountId, reportId)
  },

  async list(accountId: number, page = 1, pageSize = 10, signal?: AbortSignal): Promise<PaginatedResponse<CandyReport>> {
    if (!Number.isSafeInteger(page) || page < 1 || !Number.isInteger(pageSize) || pageSize < 1 || pageSize > 100) {
      throw new Error('Invalid history page')
    }
    const { data } = await apiClient.get<PaginatedResponse<CandyReport>>(evaluationsPath(accountId), {
      ...requestConfig(signal), params: { page, page_size: pageSize }
    })
    checkPage(data, accountId, page, pageSize)
    return data
  },

  async get(accountId: number, reportId: string, signal?: AbortSignal): Promise<CandyReport> {
    const { data } = await apiClient.get<CandyReport>(reportPath(accountId, reportId), requestConfig(signal))
    return checkReport(data, accountId, reportId)
  },

  async exportJSON(accountId: number, reportId: string, signal?: AbortSignal): Promise<CandyReport> {
    const { data } = await apiClient.get<CandyReport>(`${reportPath(accountId, reportId)}/export`, requestConfig(signal))
    return checkReport(data, accountId, reportId)
  }
}
