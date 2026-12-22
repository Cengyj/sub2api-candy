// Older clients reject additional keys on a report round. Only the candy
// endpoints negotiate this representation, including on history and export.
export const candyAccept = 'application/json; candy-rate-limit=1'

const resetKinds = [
  'usage_organization', 'usage', 'requests', 'tokens', 'requests_tokens', 'rate', 'concurrency', 'model'
] as const
const kinds = [
  ...resetKinds, 'unknown', 'quota', 'credit', 'spend_key', 'spend_project', 'spend_organization', 'window', 'capacity'
] as const
const sources = ['http_429', 'json', 'sse'] as const

export interface CandyRateLimit {
  kind: typeof kinds[number]
  source: typeof sources[number]
  windows?: { minutes: 300 | 10080, reset_at?: string }[]
  reset_at?: string
  retry_at?: string
}

// Historical limits remain readable after their reset. Require exact UTC
// seconds and reject impossible dates that Date.parse would normalize.
export function validCandyLimitTime(at: unknown): at is string {
  if (typeof at !== 'string' || !/^20\d{2}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}Z$/.test(at)) return false
  const ms = Date.parse(at)
  return Number.isFinite(ms) && new Date(ms).toISOString() === at.slice(0, -1) + '.000Z'
}

function fields(value: unknown, allowed: readonly string[]): value is Record<string, unknown> {
  if (!value || typeof value !== 'object' || Array.isArray(value)) return false
  const prototype = Object.getPrototypeOf(value)
  return (prototype === null || prototype === Object.prototype) && Object.keys(value).every(key => allowed.includes(key))
}

export function validCandyRateLimit(value: unknown): value is CandyRateLimit {
  if (!fields(value, ['kind', 'source', 'windows', 'reset_at', 'retry_at']) ||
      !kinds.some(kind => kind === value.kind) || !sources.some(source => source === value.source) ||
      ('retry_at' in value && !validCandyLimitTime(value.retry_at)) ||
      ('reset_at' in value && !validCandyLimitTime(value.reset_at))) return false
  if (!('windows' in value)) {
    return value.kind !== 'window' && (!('reset_at' in value) || resetKinds.some(kind => kind === value.kind))
  }
  if (value.source !== 'http_429' || (value.kind !== 'window' && value.kind !== 'model') ||
      !Array.isArray(value.windows) || value.windows.length < 1 || value.windows.length > 2) return false
  let previous = 0
  let latest = ''
  let complete = true
  for (const window of value.windows) {
    if (!fields(window, ['minutes', 'reset_at']) || (window.minutes !== 300 && window.minutes !== 10080) ||
        window.minutes <= previous) return false
    previous = window.minutes
    if (!('reset_at' in window)) complete = false
    else if (!validCandyLimitTime(window.reset_at)) return false
    else if (window.reset_at > latest) latest = window.reset_at
  }
  // An earlier known reset is not the reset of a partially known set.
  return value.reset_at === (complete ? latest : undefined)
}

export function sameCandyRateLimit(a?: CandyRateLimit, b?: CandyRateLimit): boolean {
  if (!a || !b) return a === b
  return a.kind === b.kind && a.source === b.source && a.retry_at === b.retry_at && a.reset_at === b.reset_at &&
    a.windows?.length === b.windows?.length && (a.windows ?? []).every((w, i) => {
      const other = b.windows?.[i]
      return other?.minutes === w.minutes && other.reset_at === w.reset_at
    })
}
