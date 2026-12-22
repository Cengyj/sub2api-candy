import { reactive, shallowRef } from 'vue'
import type { MonitorFilter, MonitorPage } from '@/api/admin/candyMonitor'
import { useMonitorRequest, type MonitorSession } from './useMonitor'

export type MonitorList = 'policies' | 'runs' | 'actions'
export type MonitorPane = Exclude<MonitorList, 'policies'> | 'targets'
export type MonitorScope = Omit<MonitorFilter, 'page' | 'page_size'>
export const pageSize = 10

// Filters and pagination belong to the space shown in the panel. A read
// cannot cancel its neighbour, own a mutation, or move the other scrollbar.
export function useMonitorPage<T>(
  owner: MonitorSession,
  fetch: (filters: MonitorFilter, signal: AbortSignal) => Promise<MonitorPage<T>>
) {
  const { busy, failure, message, clear, request } = useMonitorRequest(owner)
  const polling = shallowRef(false)
  const data = shallowRef<MonitorPage<T>>()
  const applied = shallowRef<MonitorScope>({})
  const page = shallowRef(1)
  const scroll = shallowRef(0)
  const updated = shallowRef<Date>()
  const expanded = reactive(new Set<number>())
  function toggleRow(id: number) {
    if (expanded.has(id)) expanded.delete(id)
    else expanded.add(id)
  }
  const state = () => ({ filters: applied.value, page: page.value, scroll: scroll.value, expanded: [...expanded] })

  function reset(next: MonitorScope = {}, number = 1, offset = 0, open: number[] = []) {
    clear()
    expanded.clear()
    for (const id of open) expanded.add(id)
    data.value = undefined
    applied.value = { ...next }
    page.value = number
    scroll.value = offset
    updated.value = undefined
  }

  async function read(background = false) {
    if (owner.expired.value || (background && (busy.value || failure.value))) return
    polling.value = background
    const params = { ...applied.value, page: page.value, page_size: pageSize }
    await request(async signal => {
      const result = await fetch(params, signal)
      // Retention or deletion may empty the last page between two polls.
      const last = Math.max(1, Math.ceil(result.total / pageSize))
      if (result.page === params.page && !result.items.length && params.page > last && !signal.aborted) {
        return fetch({ ...params, page: last }, signal)
      }
      return result
    }, result => {
      if (result.page !== page.value) scroll.value = 0
      page.value = result.page
      updated.value = new Date()
      data.value = result
    })
    if (['forbidden', 'compliance', 'missing'].includes(failure.value)) {
      data.value = undefined
      updated.value = undefined
    }
  }

  function apply(filters: MonitorScope, number = 1, offset = 0) {
    reset(filters, number, offset)
    return read()
  }

  function go(number: number) {
    if (!busy.value && number !== page.value && number >= 1) return apply(applied.value, number)
  }

  return reactive({ data, applied, polling, page, scroll, expanded, toggleRow, busy, updated, failure, message, read, apply, go, reset, clear, state })
}
