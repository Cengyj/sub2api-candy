import { InvalidSnapshot } from './candyEvaluationValidation'

// This is the account column window, independent of the manual report limit.
export const candyTrendSize = 10
const outcomes = ['correct', 'incorrect', 'failed', 'ungradable', 'uncertain', 'unverified', 'cancelled', 'running'] as const
export type CandyOutcome = typeof outcomes[number]

export interface MonitorTrend {
  account_id: number
  recent_rounds: CandyOutcome[]
  manual_busy: boolean
  control_version: string
}

export interface MonitorTrendPage {
  as_of: string
  enabled: boolean
  items: MonitorTrend[]
}

export function checkTrendPage(data: MonitorTrendPage, requested: ReadonlySet<number>) {
  if (typeof data.as_of !== 'string' || !Number.isFinite(Date.parse(data.as_of)) ||
      typeof data.enabled !== 'boolean' || !Array.isArray(data.items) || data.items.length > requested.size) {
    throw new InvalidSnapshot()
  }
  const seen = new Set<number>()
  for (const item of data.items) {
    if (!item || !requested.has(item.account_id) || seen.has(item.account_id) ||
        typeof item.manual_busy !== 'boolean' || typeof item.control_version !== 'string' ||
        !/^(0|[1-9]\d{0,18}):[01]$/.test(item.control_version) ||
        !Array.isArray(item.recent_rounds) || item.recent_rounds.length > candyTrendSize ||
        !item.recent_rounds.every(value => outcomes.includes(value))) {
      throw new InvalidSnapshot()
    }
    seen.add(item.account_id)
  }
  return data
}
