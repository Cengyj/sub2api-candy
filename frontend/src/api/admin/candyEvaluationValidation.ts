import type { PaginatedResponse } from '@/types'
import { validCandyEffort } from './candyEffort'
import { sameCandyRateLimit, validCandyRateLimit } from './candyRateLimit'
import type {
  CandyCreateRequest, CandyOptions, CandyReport, CandyRound, CandyStats
} from './candyEvaluation'

// Verify snapshots before using them to authorize the next POST or exporting
// them. In particular, never propagate arbitrary extra fields into a download.
export class InvalidSnapshot extends Error {
  readonly reason = 'invalid_snapshot'
}

const counts = [
  'calls', 'dispatch_uncertain', 'completed', 'scored', 'correct', 'incorrect', 'ungradable', 'failed', 'cancelled'
] as const
const reportFields = [
  'id', 'account_id', 'model', 'upstream_model', 'effort', 'mode', 'planned', 'status',
  'created_at', 'updated_at', 'stats', 'fixed', 'random', 'rounds', 'rate_limit_schema'
]
const roundFields = [
  'number', 'kind', 'numbers', 'version', 'prompt', 'status', 'called', 'dispatch_uncertain',
  'expected', 'circles', 'stars', 'answer', 'output', 'error_code', 'model', 'effort',
  'elapsed_ms', 'input_tokens', 'output_tokens', 'reasoning_tokens', 'rate_limit'
] as const
const modes = ['mixed', 'fixed', 'random']
const uuidV4 = /^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/

export const validID = (value: string) => typeof value === 'string' && uuidV4.test(value)
export const validRounds = (n: number) => Number.isInteger(n) && n >= 1 && n <= 20
const validModel = (id: string) => typeof id === 'string' && /^[a-zA-Z0-9][a-zA-Z0-9._-]{0,127}$/.test(id)
const validCount = (value: number) => Number.isSafeInteger(value) && value >= 0
const validCode = (value: string) => typeof value === 'string' && /^[a-z0-9_]{1,48}$/.test(value)
const validText = (value: string, max: number) => typeof value === 'string' && value.length <= max &&
  !value.includes('\0') && new TextEncoder().encode(value).length <= max
const validAnswer = (value: string | null) => typeof value === 'string' &&
  /^(0|[1-9][0-9]{0,18})$/.test(value) && (value.length < 19 || value <= '9223372036854775807')

function ensure(condition: unknown): asserts condition {
  if (!condition) throw new InvalidSnapshot()
}

function onlyFields(value: object, keys: readonly string[]) {
  ensure(value && typeof value === 'object' && !Array.isArray(value) && Object.keys(value).every(k => keys.includes(k)))
}

export function checkSettings(request: CandyCreateRequest) {
  ensure(validID(request.report_id) && validModel(request.model) && validCandyEffort(request.effort) &&
    modes.includes(request.mode) && validRounds(request.rounds))
}

export function checkOptions(data: CandyOptions) {
  ensure(Array.isArray(data?.models) && (data.unavailable_reason == null || validCode(data.unavailable_reason)))
  const seen = new Set<string>()
  for (const model of data.models) {
    ensure(validModel(model?.id) && validModel(model.upstream_model) && !seen.has(model.id) &&
      Array.isArray(model.efforts) && model.efforts.length && model.efforts.every(validCandyEffort) &&
      new Set(model.efforts).size === model.efforts.length &&
      (model.source === undefined || ['account', 'catalog', 'builtin'].includes(model.source)) &&
      (model.default_effort === undefined || (validCandyEffort(model.default_effort) && model.efforts.includes(model.default_effort))))
    seen.add(model.id)
  }
}

function checkStats(s: CandyStats, planned: number, rows?: CandyRound[]) {
  onlyFields(s, [...counts, 'accuracy'])
  ensure(counts.every(key => validCount(s[key]) && s[key] <= planned))
  ensure(s.scored === s.correct + s.incorrect && s.completed === s.scored + s.ungradable + s.failed &&
    s.completed + s.cancelled <= planned && s.calls >= s.scored + s.ungradable &&
    s.calls + s.dispatch_uncertain <= planned)
  ensure(s.scored === 0 ? s.accuracy === null : s.accuracy === s.correct / s.scored)
  if (rows) {
    ensure(s.calls === rows.filter(r => r.called).length &&
      s.dispatch_uncertain === rows.filter(r => r.dispatch_uncertain).length)
    for (const verdict of ['correct', 'incorrect', 'ungradable', 'failed', 'cancelled'] as const) {
      ensure(s[verdict] === rows.filter(r => r.status === verdict).length)
    }
  }
}

function validDate(suffix: string) {
  if (!/^\d{4}-\d{2}-\d{2}$/.test(suffix)) return false
  const date = new Date(suffix)
  return Number.isFinite(date.getTime()) && date.toISOString().slice(0, 10) === suffix
}

function matchesModel(model: string, upstream: string) {
  if (!validModel(model)) return false
  if (model === upstream) return true
  if (!model.startsWith(upstream + '-') ||
      (upstream.slice(-11, -10) === '-' && validDate(upstream.slice(-10)))) return false
  const suffix = model.slice(upstream.length + 1)
  return !suffix.startsWith('0000') && validDate(suffix)
}

// Keep the server's int64 answer as a decimal string throughout. Checking
// the stored visible line must not turn a rounded JS Number into a match.
function finalAnswer(output: string) {
  if (output.indexOf('FINAL_ANSWER:') !== output.lastIndexOf('FINAL_ANSWER:')) return null
  const text = output.replace(/\r\n/g, '\n')
  if (text.includes('\r')) return null
  const lines = text.split('\n')
  while (lines.length && /^[ \t]*$/.test(lines[lines.length - 1])) lines.pop()
  const match = /^[ \t]*FINAL_ANSWER:[ \t]*([0-9]+)[ \t]*$/.exec(lines.pop() ?? '')
  return match && validAnswer(match[1]) ? match[1] : null
}

function checkRound(row: CandyRound, number: number, report: CandyReport, used: Set<string>) {
  onlyFields(row, roundFields)
  const fixed = report.mode === 'fixed' || (report.mode === 'mixed' && number === 1)
  ensure(row.number === number && row.kind === (fixed ? 'fixed' : 'random') && row.version === 'candy-v1')
  ensure(Array.isArray(row.numbers) && row.numbers.length === 6 &&
    row.numbers.every(n => Number.isInteger(n) && n >= 3 && n <= 14))
  const key = row.numbers.join(',')
  ensure(fixed ? key === '7,9,8,7,6,4' : !used.has(key))
  used.add(key)
  const [a, b, c, d, e, f] = row.numbers
  // The version fixes the complete wording and the order of the six counts.
  ensure(row.prompt ===
    `袋中有苹果、桃子、西瓜三种口味的糖果。按这一口味顺序，圆形分别有 ${a}、${b}、${c} 颗，五角星形分别有 ${d}、${e}、${f} 颗。` +
    '你能凭触感选择形状，取出前无法辨认口味。取后不放回，必须事先确定两种形状各取多少颗。' +
    '最少共取多少颗，才能保证有两颗形状不同的糖果，其中一颗是苹果味，另一颗是桃子味？' +
    '请说明取法及为什么不能更少。最后一行仅写 FINAL_ANSWER: 后接一个十进制整数，全文只出现一次该标记。')
  // Independently check the closed-form minimum and the reported allocation.
  const { circles, stars, expected } = row
  ensure(validCount(circles) && circles > c && circles <= a + b + c &&
    validCount(stars) && stars > f && stars <= d + e + f &&
    (circles > b + c || stars > e + f) && (circles > a + c || stars > d + f) &&
    circles + stars === expected && expected === c + f + 2 + Math.min(Math.max(a, b), Math.max(d, e), a + e, b + d))
  ensure(['running', 'correct', 'incorrect', 'ungradable', 'failed', 'cancelled'].includes(row.status))
  ensure(typeof row.called === 'boolean' && typeof row.dispatch_uncertain === 'boolean' &&
    !(row.called && row.dispatch_uncertain))
  if (row.rate_limit !== undefined) {
    ensure(row.status === 'failed' && row.called && !row.dispatch_uncertain &&
      row.error_code === 'rate_limited' && validCandyRateLimit(row.rate_limit))
  }
  ensure(validText(row.output, 32768))
  const graded = row.status === 'correct' || row.status === 'incorrect'
  if (graded || row.status === 'ungradable') {
    ensure(row.called && /[^\p{White_Space}]/u.test(row.output) && !row.error_code && finalAnswer(row.output) === row.answer)
  } else ensure(!row.output)
  if (graded) {
    ensure(validAnswer(row.answer) && (row.answer === String(row.expected)) === (row.status === 'correct'))
  } else {
    ensure(row.answer === null)
  }
  ensure((row.error_code == null || validCode(row.error_code)) &&
    (row.model == null || matchesModel(row.model, report.upstream_model)) &&
    (row.effort == null || row.effort === report.effort))
  ensure([row.elapsed_ms, row.input_tokens, row.output_tokens, row.reasoning_tokens]
    .every(n => n == null || validCount(n)))
  if (row.status === 'running' || row.status === 'cancelled') ensure(number === report.rounds?.length)
}

export function checkReport(report: CandyReport, accountId: number, reportId?: string, settings?: CandyCreateRequest) {
  onlyFields(report, reportFields)
  ensure(report.rate_limit_schema === undefined || report.rate_limit_schema === 1)
  ensure(report.account_id === accountId && validID(report.id) && (!reportId || report.id === reportId))
  ensure(validModel(report.model) && validModel(report.upstream_model) && validCandyEffort(report.effort) &&
    modes.includes(report.mode) && validRounds(report.planned))
  if (settings) {
    ensure(report.model === settings.model && report.mode === settings.mode &&
      report.effort === settings.effort && report.planned === settings.rounds)
  }
  ensure(typeof report.created_at === 'string' && typeof report.updated_at === 'string' &&
    Date.parse(report.updated_at) >= Date.parse(report.created_at))
  ensure(['running', 'cancelling', 'cancelled', 'completed', 'expired'].includes(report.status))
  const rows = report.rounds
  // Only the paginated summary may omit rounds.
  if (reportId || rows !== undefined) {
    ensure(Array.isArray(rows) && rows.length <= report.planned)
    const used = new Set<string>()
    rows.forEach((row, index) => checkRound(row, index + 1, report, used))
    const inFlight = rows.some(row => row.status === 'running')
    if (inFlight) ensure(report.status === 'running' || report.status === 'cancelling')
    if (report.status === 'cancelling') ensure(inFlight)
  }
  const fixedCount = report.mode === 'fixed' ? report.planned : report.mode === 'mixed' ? 1 : 0
  checkStats(report.stats, report.planned, rows)
  checkStats(report.fixed, fixedCount, rows?.filter(row => row.kind === 'fixed'))
  checkStats(report.random, report.planned - fixedCount, rows?.filter(row => row.kind === 'random'))
  ensure(counts.every(k => report.stats[k] === report.fixed[k] + report.random[k]))
  const { completed, cancelled, calls, dispatch_uncertain } = report.stats
  ensure(cancelled <= 1 && (cancelled === 0 || report.status === 'cancelled'))
  // Expiry while the last request was in flight records one failed round.
  if (report.status === 'completed') ensure(completed === report.planned)
  else if (completed === report.planned) ensure(report.status === 'expired' && report.stats.failed > 0)
  const active = report.status === 'running' || report.status === 'cancelling'
  ensure(calls + dispatch_uncertain <= completed + cancelled + (active ? 1 : 0))
  return report
}

// Refreshes, delayed progress snapshots and exports must refer to the same
// plan. Finished rows are immutable. An in-flight row can finish, but its
// question and confirmed call cannot change.
export function checkContinuation(previous: CandyReport | undefined, next: CandyReport) {
  if (!previous) return
  for (const key of ['id', 'account_id', 'model', 'upstream_model', 'mode', 'effort', 'planned', 'created_at'] as const) {
    ensure(previous[key] === next[key])
  }
  if (previous.status === 'cancelling') ensure(next.status === 'cancelling' || next.status === 'cancelled')
  if (previous.status !== 'running' && previous.status !== 'cancelling') {
    ensure(next.status === previous.status)
    for (const kind of ['stats', 'fixed', 'random'] as const) {
      ensure(counts.every(key => previous[kind][key] === next[kind][key]))
    }
  }
  previous.rounds?.forEach((row, index) => {
    const current = next.rounds?.[index]
    ensure(current && row.numbers.every((n, i) => n === current.numbers[i]))
    const fields = row.status === 'running'
      ? ['number', 'kind', 'prompt', 'version', 'expected', 'circles', 'stars'] as const
      : roundFields
    // During a rolling upgrade only a pre-negotiation server may omit
    // diagnostics. All other fields and any shared diagnostics stay immutable.
    const legacyOmission = (previous.rate_limit_schema === 1 && next.rate_limit_schema === undefined && !current.rate_limit) ||
      (next.rate_limit_schema === 1 && previous.rate_limit_schema === undefined && !row.rate_limit)
    ensure(fields.every(key => key === 'numbers' || (key === 'rate_limit'
      ? legacyOmission || sameCandyRateLimit(row.rate_limit, current.rate_limit)
      : row[key] === current[key])))
    ensure(!row.called || current.called)
  })
}

export function checkPage(data: PaginatedResponse<CandyReport>, accountId: number, page: number, size: number) {
  ensure(Array.isArray(data?.items) && data.page === page && data.page_size === size && validCount(data.total) &&
    data.pages === Math.max(1, Math.ceil(data.total / size)) &&
    data.items.length === Math.max(0, Math.min(size, data.total - (page - 1) * size)))
  const seen = new Set<string>()
  for (const item of data.items) {
    checkReport(item, accountId)
    ensure(!seen.has(item.id))
    seen.add(item.id)
  }
}
