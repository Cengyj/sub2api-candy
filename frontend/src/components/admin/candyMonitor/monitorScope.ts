import type { MonitorScope, MonitorList } from './useMonitorPage'
import { singleID } from './useMonitor'

export const statusCodes = {
  policies: ['enabled', 'paused', 'expired'],
  runs: ['abnormal', 'failed', 'skipped', 'pending', 'running', 'cancelling', 'completed', 'cancelled', 'expired'],
  actions: ['unresolved', 'conflict', 'sync_pending', 'removed', 'restored', 'taken_over']
}
export const dimensions = ['policy', 'account', 'group'] as const
export type Dimension = typeof dimensions[number]
type Criteria = Record<Dimension | 'status', string>
export const searchKey = (list: MonitorList) => list === 'policies' ? 'policy' : 'account'

export function displayTerm(scope: MonitorScope, key: Dimension) {
  const id = scope[`${key}_id`]
  const name = scope[`${key}_name`]
  if (id) return '#' + id
  // Force a literal name for numeric names and names beginning with "#" or "=".
  return name ? (/^(?:\d+$|[#=])/u.test(name) ? '=' + name : name) : ''
}

export function criteria(scope: MonitorScope): Criteria {
  return {
    policy: displayTerm(scope, 'policy'),
    account: displayTerm(scope, 'account'),
    group: displayTerm(scope, 'group'),
    status: scope.status || ''
  }
}

// A malformed ID is never silently discarded or interpreted as a broader query.
export function parseCriteria(fields: Criteria, list: MonitorList): MonitorScope | null {
  const next: MonitorScope = {}
  for (const key of dimensions) {
    const value = fields[key].trim()
    if (!value) continue
    if (/^(?:\d+$|#)/u.test(value)) {
      const id = singleID(value.replace(/^#/, ''))
      if (!id) return null
      next[`${key}_id`] = id
    } else {
      const name = value.replace(/^=/, '').trim()
      if (!name || /\p{Cc}/u.test(name) || Array.from(name).length > (key === 'policy' ? 64 : 100)) return null
      next[`${key}_name`] = name
    }
  }
  if (fields.status) {
    if (!statusCodes[list].includes(fields.status)) return null
    next.status = fields.status
  }
  return next
}

export function withoutPolicy(scope: MonitorScope) {
  const next = { ...scope }
  delete next.policy_id
  delete next.policy_name
  return next
}
