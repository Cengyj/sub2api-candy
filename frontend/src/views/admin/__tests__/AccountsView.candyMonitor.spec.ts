import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount, RouterLinkStub } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { defineComponent } from 'vue'
import { fixtureToken } from '@/api/__tests__/candyEvaluationFixtures'
import type { candyMonitorAPI } from '@/api/admin/candyMonitor'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import AccountsView from '../AccountsView.vue'

const { summaries, trends, list, etag, full, history, options, create, run, cancel, showError, remove, batchRemove, setSchedulable, bulkUpdate } = vi.hoisted(() => ({
  setSchedulable: vi.fn(), bulkUpdate: vi.fn(),
  summaries: vi.fn(), trends: vi.fn(), list: vi.fn(), etag: vi.fn(), full: vi.fn(), history: vi.fn(),
  options: vi.fn(), create: vi.fn(), run: vi.fn(), cancel: vi.fn(), showError: vi.fn(), remove: vi.fn(), batchRemove: vi.fn()
}))
vi.mock('@/api/admin/candyMonitor', () => ({ candyMonitorAPI: { summaries, trends } }))
vi.mock('@/api/admin/candyEvaluation', () => ({
  candyEvaluationAPI: { list: history, options, create, runRound: run, cancel }
}))
vi.mock('@/api/admin', () => ({
  adminAPI: {
    accounts: {
      list, listWithEtag: etag, getById: full, delete: remove, batchDelete: batchRemove, setSchedulable, bulkUpdate,
      getBatchTodayStats: async () => ({ stats: {} }),
      getUpstreamBillingProbeSettings: async () => ({ enabled: false })
    },
    proxies: { getAllWithCount: async () => [] },
    groups: { getAll: async () => [] }
  }
}))
const mode = vi.hoisted(() => ({ simple: false }))
vi.mock('@/stores/auth', () => ({
  useAuthStore: () => ({ isAuthenticated: true, isAdmin: true, user: { id: 45, role: 'admin', status: 'active' }, isSimpleMode: mode.simple })
}))
vi.mock('@/stores/app', () => ({ useAppStore: () => ({ showError, showSuccess: vi.fn() }) }))

const table = defineComponent({
  props: ['data', 'columns'],
  template: `<div>
    <slot name="header-select" />
    <div v-for="row in data" :key="row.id" :data-row="row.id">
      <slot name="cell-select" :row="row" />
      <div data-test="identity"><slot name="cell-name" :row="row" :value="row.name" /></div>
      <div v-if="columns.some(c => c.key === 'candy_summary')" data-test="checks">
        <slot name="cell-candy_summary" :row="row" />
      </div>
      <div data-test="schedule"><slot name="cell-schedulable" :row="row" /></div>
      <slot name="cell-actions" :row="row" />
    </div>
  </div>`
})

const refresh = '[data-test="reload"]'
const trendAt = (id: number) => `[data-testid="candy-trend-${id}"]`
const trend = trendAt(1)
const moreTools = 'button[aria-expanded]'
const manualMenu = '[data-testid="candy-evaluation-menu"]'
const rowMenu = '[data-row="1"] button[data-account-more]'
const toggle = '[data-column="candy_summary"]'
const schedule = '[data-row="1"] [data-test="schedule"] button'
const created = '2026-12-20T05:00:00Z'
const updated = '2026-12-20T08:00:00Z'
type Trend = Awaited<ReturnType<typeof candyMonitorAPI.trends>>['items'][number]
function snapshot(ids: number[], values: Partial<Omit<Trend, 'account_id'>> = {}, enabled = false) {
  return {
    as_of: updated, enabled,
    items: ids.map((account_id): Trend => ({
      account_id, manual_busy: false, control_version: '0:1',
      recent_rounds: ['correct', 'incorrect', 'correct'], ...values
    }))
  }
}
function page(count = 1, from = 1) {
  const items = Array.from({ length: count }, (_, i) => ({
    id: from + i, name: 'account-' + (from + i), platform: 'openai', type: 'apikey', status: 'active',
    credentials: {}, extra: {}, group_ids: [], schedulable: true
  }))
  return { items, page: from, pages: 2, page_size: count, total: count * 2 }
}
function pending() {
  let resolve!: (value: ReturnType<typeof snapshot>) => void
  const promise = new Promise<ReturnType<typeof snapshot>>(done => { resolve = done })
  return { promise, resolve }
}
async function open(locale: 'zh' | 'en' = 'zh') {
  const wrapper = mount(AccountsView, {
    attachTo: document.body,
    global: {
      plugins: [createI18n({ legacy: false, locale, messages: { zh, en } })],
      stubs: {
        AppLayout: { template: '<div><slot /></div>' },
        TablePageLayout: { template: '<div><slot name="filters" /><slot name="table" /><slot name="pagination" /></div>' },
        AccountTableActions: { template: '<div><button data-test="reload" @click="$emit(\'refresh\')" /><slot name="after" /></div>' },
        DataTable: table, RouterLink: RouterLinkStub, teleport: true,
        AccountTableFilters: true, AccountBulkActionsBar: true, Pagination: true, ConfirmDialog: true,
        CreateAccountModal: true, EditAccountModal: true, ReAuthAccountModal: true, AccountTestModal: true,
        AccountStatsModal: true, ScheduledTestsPanel: true, SyncFromCrsModal: true, ImportDataModal: true,
        BulkEditAccountModal: true, TempUnschedStatusModal: true, ErrorPassthroughRulesModal: true,
        TLSFingerprintProfilesModal: true, TotpStepUpDialog: true, Icon: true
      }
    }
  })
  await flushPromises()
  return wrapper
}
type View = Awaited<ReturnType<typeof open>>

function expectBlank(wrapper: View, id = 1) {
  const cell = wrapper.get(trendAt(id))
  expect(cell.attributes('role')).toBe('img')
  expect(cell.attributes('aria-label')).toBeTruthy()
  expect(cell.attributes('aria-label')).not.toContain('%')
  expect(cell.text()).toBe('—')
  expect(cell.findAll('[data-round="empty"]')).toHaveLength(10)
}

async function openHistory(wrapper: View) {
  await wrapper.get(rowMenu).trigger('click')
  await wrapper.get(manualMenu).trigger('click')
  await flushPromises()
  expect(history).not.toHaveBeenCalled()
  await wrapper.get('[data-testid="candy-history"]').trigger('click')
  await flushPromises()
}

function autoRefresh() {
  vi.useFakeTimers()
  localStorage.setItem('account-auto-refresh', JSON.stringify({ enabled: true, interval_seconds: 5 }))
}
function changeAdmin() {
  const newValue = JSON.stringify({ id: 46, role: 'admin', status: 'active' })
  localStorage.setItem('auth_user', newValue)
  localStorage.setItem('auth_token', fixtureToken(46))
  return new StorageEvent('storage', { key: 'auth_user', newValue })
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  vi.resetAllMocks()
  mode.simple = false
  vi.spyOn(document, 'hidden', 'get').mockReturnValue(false)
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
  localStorage.clear()
  localStorage.setItem('auth_user', JSON.stringify({ id: 45, role: 'admin' }))
  localStorage.setItem('auth_token', fixtureToken(45))
  list.mockResolvedValue(page())
  etag.mockResolvedValue({ notModified: true, etag: 'same', data: null })
  trends.mockImplementation(async ids => snapshot(ids))
  options.mockResolvedValue({ models: [{ id: 'gpt-5.4', upstream_model: 'gpt-5.4', efforts: ['medium'] }] })
  history.mockResolvedValue({ page: 1, page_size: 10, pages: 1, total: 0, items: [] })
})
afterEach(() => {
  expect(summaries).not.toHaveBeenCalled()
  vi.restoreAllMocks()
  vi.useRealTimers()
  localStorage.clear()
})

describe('Account list candy trends', () => {
  it.each([
    { locale: 'zh', simple: false, label: '糖果检测' }, { locale: 'zh', simple: true, label: '糖果检测' },
    { locale: 'en', simple: false, label: 'Candy check' }, { locale: 'en', simple: true, label: 'Candy check' }
  ] as const)('keeps Candy check immediately before Status ($locale, simple=$simple)', async ({ locale, simple, label }) => {
    mode.simple = simple
    const wrapper = await open(locale)
    const columns = () => wrapper.getComponent(table).props('columns') as Array<{ key: string; label: string; sortable: boolean }>
    const keys = () => columns().map(col => col.key)
    const original = keys()
    expect(original.slice(0, 8)).toEqual(['select', 'name', 'id', 'platform_type', 'capacity', 'candy_summary', 'status', 'schedulable'])
    expect(original.includes('groups')).toBe(!simple)
    expect(original.at(-1)).toBe('actions')
    expect(columns().filter(col => col.key === 'candy_summary')).toEqual([expect.objectContaining({ label, sortable: false })])
    expect(columns().find(col => col.key === 'status')?.sortable).toBe(true)
    expect(wrapper.get('[data-test="identity"]').find(trend).exists()).toBe(false)
    const cell = wrapper.get('[data-test="checks"]').get(trend)
    expect(cell.text()).toBe('66.67%')
    expect(cell.attributes('role')).toBe('img')
    expect(cell.attributes('aria-label')).toBeTruthy()
    expect(cell.attributes('aria-haspopup')).toBeUndefined()
    expect(cell.element.closest('button, a, [role="button"]')).toBeNull()
    expect(cell.find('button, a, [role="button"]').exists()).toBe(false)
    expect(cell.findAll('[data-round]').map(dot => dot.attributes('data-round'))).toEqual([
      ...Array(7).fill('empty'), 'correct', 'incorrect', 'correct'
    ])
    await cell.trigger('click')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid^="candy-summary-"]').exists()).toBe(false)
    for (const api of [options, history, full, create, run]) expect(api).not.toHaveBeenCalled()
    await wrapper.get(moreTools).trigger('click')
    expect(wrapper.get(toggle).text()).toContain(label)
    const choices = wrapper.findAll('button[data-column]').map(button => button.attributes('data-column'))
    expect(choices.slice(0, 6)).toEqual(['id', 'platform_type', 'capacity', 'candy_summary', 'status', 'schedulable'])
    await wrapper.get(toggle).trigger('click')
    expect(wrapper.find(trend).exists()).toBe(false)
    expect(keys()).toEqual(original.filter(key => key !== 'candy_summary'))
    await wrapper.get(toggle).trigger('click')
    await flushPromises()
    expect(keys()).toEqual(original)
    expect(wrapper.get(trend).findAll('[data-round]')).toHaveLength(10)
  })

  it('keeps saved hidden neighbors independent when Status is restored', async () => {
    localStorage.setItem('account-hidden-columns', '["capacity","status","notes"]')
    const wrapper = await open()
    const keys = () => (wrapper.getComponent(table).props('columns') as Array<{ key: string }>).map(col => col.key)
    expect(keys().slice(0, 6)).toEqual(['select', 'name', 'id', 'platform_type', 'candy_summary', 'schedulable'])
    await wrapper.get(moreTools).trigger('click')
    await wrapper.get('[data-column="status"]').trigger('click')
    expect(keys().slice(0, 7)).toEqual(['select', 'name', 'id', 'platform_type', 'candy_summary', 'status', 'schedulable'])
    expect(keys()).not.toContain('notes')
    expect(keys().at(-1)).toBe('actions')
    expect(trends).toHaveBeenCalledOnce()
  })

  it('hides both monitor entry points and skips reads without an administrator JWT', async () => {
    localStorage.setItem('auth_token', 'test-admin-key')
    const wrapper = await open()
    await wrapper.get(moreTools).trigger('click')
    expect(wrapper.find('[data-testid="candy-monitor-manage"]').exists()).toBe(false)
    await wrapper.get(moreTools).trigger('click')
    await wrapper.get('[data-row="1"] button[data-account-more]').trigger('click')
    expect(wrapper.find('[data-testid="candy-summary-menu"]').exists()).toBe(false)
    expect(wrapper.find(manualMenu).exists()).toBe(false)
    expectBlank(wrapper)
    expect(trends).not.toHaveBeenCalled()
  })

  it('revokes the manual action in an open row menu and ignores queued manual events', async () => {
    const wrapper = await open()
    await wrapper.get(rowMenu).trigger('click')
    expect(wrapper.find(manualMenu).exists()).toBe(true)
    window.dispatchEvent(changeAdmin())
    await flushPromises()
    expect(wrapper.find(manualMenu).exists()).toBe(false)
    expect(wrapper.find('[data-testid="candy-summary-menu"]').exists()).toBe(false)
    const menu = wrapper.getComponent({ name: 'AccountActionMenu' })
    expect(menu.text()).toContain('测试')
    menu.vm.$emit('candy-evaluation', page().items[0])
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    for (const api of [options, history, create, run]) expect(api).not.toHaveBeenCalled()
  })

  it.each(['before click', 'before initialization'])('blocks a full identity switch %s without a storage event', async timing => {
    const wrapper = await open()
    await wrapper.get(rowMenu).trigger('click')
    if (timing === 'before click') changeAdmin()
    const opening = wrapper.get(manualMenu).trigger('click')
    if (timing === 'before initialization') changeAdmin()
    await opening
    await flushPromises()
    expectBlank(wrapper)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    for (const api of [options, history, create, run]) expect(api).not.toHaveBeenCalled()
  })

  it('drops pending options and closes the manual modal on a same-ID role downgrade', async () => {
    let resolve!: (value: unknown) => void
    options.mockImplementationOnce(() => new Promise(done => { resolve = done }))
    const wrapper = await open()
    await wrapper.get(rowMenu).trigger('click')
    await wrapper.get(manualMenu).trigger('click')
    await flushPromises()
    expect(options).toHaveBeenCalledOnce()
    localStorage.setItem('auth_user', JSON.stringify({ id: 45, role: 'user' }))
    resolve({ models: [{ id: 'late-model', upstream_model: 'late-model', efforts: ['medium'] }] })
    await flushPromises()
    expect(options.mock.calls[0][1].aborted).toBe(true)
    expectBlank(wrapper)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('late-model')
    for (const api of [history, create, run]) expect(api).not.toHaveBeenCalled()
  })

  it.each(['candy-start', 'candy-history'])('revalidates an already visible %s before dispatch', async action => {
    const wrapper = await open()
    await wrapper.get(rowMenu).trigger('click')
    await wrapper.get(manualMenu).trigger('click')
    await flushPromises()
    expect(options).toHaveBeenCalledOnce()
    changeAdmin()
    await wrapper.get(`[data-testid="${action}"]`).trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expectBlank(wrapper)
    for (const api of [history, create, run, cancel]) expect(api).not.toHaveBeenCalled()
  })

  it('allows a token refresh, then suppresses a delayed cancel after a role change', async () => {
    let finish!: (value: unknown) => void
    create.mockImplementationOnce(() => new Promise(done => { finish = done }))
    const wrapper = await open()
    localStorage.setItem('auth_token', fixtureToken(45, 2))
    await wrapper.get(rowMenu).trigger('click')
    await wrapper.get(manualMenu).trigger('click')
    await flushPromises()
    await wrapper.get('[data-testid="candy-start"]').trigger('click')
    expect(create).toHaveBeenCalledOnce()
    await wrapper.get('button[aria-label="Close modal"]').trigger('click')
    const newValue = JSON.stringify({ id: 45, role: 'user' })
    localStorage.setItem('auth_user', newValue)
    window.dispatchEvent(new StorageEvent('storage', { key: 'auth_user', newValue }))
    finish({})
    await flushPromises()
    expectBlank(wrapper)
    for (const api of [history, run, cancel]) expect(api).not.toHaveBeenCalled()
  })

  it.each([{ role: 'user' }, { status: 'disabled' }, { deleted_at: updated }])(
    'clears already rendered private manual history after a same-ID revocation %o',
    async change => {
      history.mockResolvedValueOnce({
        page: 1, page_size: 10, pages: 1, total: 1,
        items: [{
          id: 'private', model: 'private-model', upstream_model: 'private-model', effort: 'medium',
          created_at: created, mode: 'mixed', status: 'completed', planned: 1,
          stats: { scored: 1, completed: 1, accuracy: 1, correct: 1 }
        }]
      })
      const wrapper = await open()
      await openHistory(wrapper)
      expect(options).toHaveBeenCalledOnce()
      expect(wrapper.text()).toContain('private-model')
      const newValue = JSON.stringify({ id: 45, role: 'admin', status: 'active', ...change })
      localStorage.setItem('auth_user', newValue)
      window.dispatchEvent(new StorageEvent('storage', { key: 'auth_user', newValue }))
      await flushPromises()
      expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
      expect(wrapper.text()).not.toContain('private-model')
      expectBlank(wrapper)
      expect(history).toHaveBeenCalledOnce()
      expect(trends).toHaveBeenCalledOnce()
      for (const api of [create, run, cancel]) expect(api).not.toHaveBeenCalled()
    }
  )

  it.each([1, 50, 100, 201])('uses bounded reads for %i rows, with no detailed account or report fetch', async count => {
    list.mockResolvedValue(page(count))
    const wrapper = await open()
    expect(list).toHaveBeenCalledWith(1, 20, expect.objectContaining({ lite: '1' }), expect.anything())
    expect(trends).toHaveBeenCalledTimes(Math.ceil(count / 100))
    expect(trends.mock.calls.every(([ids, signal]) => ids.length <= 100 && signal instanceof AbortSignal)).toBe(true)
    expect(trends.mock.calls.flatMap(([ids]) => ids)).toEqual(page(count).items.map(row => row.id))
    expect(wrapper.get(trend).text()).toBe('66.67%')
    for (const api of [history, full, create, run]) expect(api).not.toHaveBeenCalled()
  })

  it('shows status on older custom layouts, preserves an explicit opt-out and keeps More for manual testing', async () => {
    localStorage.setItem('account-hidden-columns', '["notes"]')
    list.mockResolvedValue(page(2))
    const wrapper = await open()
    expect(wrapper.get(trend).text()).toBe('66.67%')
    expect(trends).toHaveBeenCalledWith([1, 2], expect.any(AbortSignal))
    await wrapper.get('[data-row="2"] button[data-account-more]').trigger('click')
    expect(wrapper.find('[data-testid="candy-summary-menu"]').exists()).toBe(false)
    expect(wrapper.get(manualMenu).text()).toContain('糖果')
    wrapper.getComponent({ name: 'AccountActionMenu' }).vm.$emit('close')
    await wrapper.get(moreTools).trigger('click')
    await wrapper.get(toggle).trigger('click')
    await flushPromises()
    expect(wrapper.find(trend).exists()).toBe(false)
    wrapper.unmount()
    const reopened = await open()
    expect(reopened.find(trend).exists()).toBe(false)
    expect(trends).toHaveBeenCalledOnce()
    await reopened.get(moreTools).trigger('click')
    await reopened.get(toggle).trigger('click')
    await flushPromises()
    expect(reopened.get(trend).text()).toBe('66.67%')
    expect(trends).toHaveBeenCalledTimes(2)
    expect(trends).toHaveBeenLastCalledWith([1, 2], expect.any(AbortSignal))
    expect(JSON.parse(localStorage.getItem('account-hidden-columns')!)).toContain('notes')
  })

  it.each([false, true])('repairs an auto-hidden column without reviving an explicit choice (explicit=%s)', async explicit => {
    localStorage.setItem('account-hidden-columns', '["notes","scheduler_score","candy_summary"]')
    localStorage.setItem('account-hidden-columns-version', 'scheduler-score-hidden-by-default')
    if (explicit) localStorage.setItem('account-candy-summary-column-configured', '1')
    const wrapper = await open()
    expect(wrapper.find(trend).exists()).toBe(!explicit)
    expect(trends).toHaveBeenCalledTimes(explicit ? 0 : 1)
    const keys = (wrapper.getComponent(table).props('columns') as Array<{ key: string }>).map(col => col.key)
    expect(keys).not.toContain('notes')
    expect(keys).not.toContain('scheduler_score')
  })

  it('cancels work when the column is hidden and issues no reads on hidden 304 refreshes', async () => {
    autoRefresh()
    const old = pending()
    trends.mockReturnValueOnce(old.promise)
    const wrapper = await open()
    await wrapper.get(moreTools).trigger('click')
    await wrapper.get(toggle).trigger('click')
    await wrapper.get(moreTools).trigger('click')
    expect(trends.mock.calls[0][1].aborted).toBe(true)
    old.resolve(snapshot([1]))
    await vi.advanceTimersByTimeAsync(6100)
    expect(etag).toHaveBeenCalledOnce()
    expect(trends).toHaveBeenCalledOnce()
    expect(wrapper.find(trend).exists()).toBe(false)
  })

  it('keeps manual history accessible while the independent column is hidden without starting a trend query', async () => {
    localStorage.setItem('account-hidden-columns', '["candy_summary"]')
    localStorage.setItem('account-candy-summary-column-configured', '1')
    const wrapper = await open()
    expect(wrapper.find(trend).exists()).toBe(false)
    await openHistory(wrapper)
    expect(history).toHaveBeenCalledWith(1, 1, 10, expect.any(AbortSignal))
    await wrapper.get('button[aria-label="Close modal"]').trigger('click')
    await flushPromises()
    expect(wrapper.find(trend).exists()).toBe(false)
    for (const api of [trends, full, create, run]) expect(api).not.toHaveBeenCalled()
  })

  it('binds reordered responses to their accounts and keeps transport and unverified rounds out of the percentage', async () => {
    const rounds: Trend['recent_rounds'] = [
      'failed', 'ungradable', 'uncertain', 'unverified', 'cancelled', 'running'
    ]
    list.mockResolvedValue(page(3))
    const data = snapshot([3], { recent_rounds: ['incorrect'] })
    data.items.push(...snapshot([1], { recent_rounds: ['incorrect', ...rounds, 'correct'] }).items)
    data.items.push(...snapshot([2], { recent_rounds: rounds }).items)
    trends.mockResolvedValueOnce(data)
    const wrapper = await open()
    const cells = [1, 2, 3].map(id => wrapper.get(trendAt(id)))
    expect(cells.map(cell => cell.text())).toEqual(['50%', '—', '0%'])
    expect(cells[0].findAll('[data-round]').map(dot => dot.attributes('data-round'))).toEqual([
      ...Array(2).fill('empty'), 'incorrect', ...rounds, 'correct'
    ])
    expect(cells[1].findAll('[data-round]').map(dot => dot.attributes('data-round'))).toEqual([
      ...Array(4).fill('empty'), ...rounds
    ])
    expect(wrapper.get('[data-test="identity"]').text()).not.toContain('糖果')
    expect(etag).not.toHaveBeenCalled()
  })

  it('uses the same compact presentation for a full ten rounds and no rounds', async () => {
    list.mockResolvedValue(page(2))
    const rounds: Trend['recent_rounds'] = [...Array(9).fill('correct'), 'incorrect']
    const data = snapshot([1], { recent_rounds: rounds })
    data.items.push(...snapshot([2], { recent_rounds: [] }).items)
    trends.mockResolvedValueOnce(data)
    const wrapper = await open()
    expect(wrapper.get(trend).text()).toBe('90%')
    expect(wrapper.get(trend).findAll('[data-round]').map(dot => dot.attributes('data-round'))).toEqual(rounds)
    expectBlank(wrapper, 2)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('polls only the visible page batch without list auto-refresh and pauses during interaction', async () => {
    vi.useFakeTimers()
    list.mockResolvedValue(page(2))
    trends.mockImplementation(async ids => snapshot(ids, { recent_rounds: ['correct'] }, true))
    const wrapper = await open()
    const pendingBatch = pending()
    trends.mockReturnValueOnce(pendingBatch.promise)
    await vi.advanceTimersByTimeAsync(15_000)
    expect(trends).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(30_000)
    expect(trends).toHaveBeenCalledTimes(2)
    pendingBatch.resolve(snapshot([1, 2], {}, true))
    await flushPromises()
    expect(wrapper.get(trend).text()).toBe('66.67%')
    await wrapper.get(rowMenu).trigger('click')
    await vi.advanceTimersByTimeAsync(15_000)
    expect(trends).toHaveBeenCalledTimes(2)
    await wrapper.get(manualMenu).trigger('click')
    await flushPromises()
    await vi.advanceTimersByTimeAsync(15_000)
    expect(trends).toHaveBeenCalledTimes(2)
    await wrapper.get('button[aria-label="Close modal"]').trigger('click')
    await flushPromises()
    expect(trends).toHaveBeenCalledTimes(3)
    await vi.advanceTimersByTimeAsync(15_000)
    expect(trends.mock.calls.map(([ids]) => ids)).toEqual([[1, 2], [1, 2], [1, 2], [1, 2]])
    expect(wrapper.get(trend).text()).toBe('100%')
    await wrapper.get(moreTools).trigger('click')
    await wrapper.get(toggle).trigger('click')
    await wrapper.get(moreTools).trigger('click')
    await vi.advanceTimersByTimeAsync(60_000)
    expect(trends).toHaveBeenCalledTimes(4)
    expect(list).toHaveBeenCalledOnce()
    expect(options).toHaveBeenCalledOnce()
    for (const api of [create, run, history, full, etag]) expect(api).not.toHaveBeenCalled()
  })

  it('keeps the same page steady during polling and removes stale scores immediately on failure', async () => {
    vi.useFakeTimers()
    trends.mockResolvedValueOnce(snapshot([1], {}, true))
    const wrapper = await open()
    const delayed = pending()
    trends.mockReturnValueOnce(delayed.promise)
    await vi.advanceTimersByTimeAsync(15_000)
    expect(trends).toHaveBeenCalledTimes(2)
    expect(wrapper.get(trend).text()).toBe('66.67%')
    delayed.resolve(snapshot([1], { recent_rounds: ['incorrect'] }, true))
    await flushPromises()
    expect(wrapper.get(trend).text()).toBe('0%')
    trends.mockRejectedValueOnce({ status: 403 })
    await vi.advanceTimersByTimeAsync(15_000)
    expectBlank(wrapper)
  })

  it('checks for a newly enabled policy at low frequency and stops on permission loss', async () => {
    vi.useFakeTimers()
    const wrapper = await open()
    trends.mockResolvedValueOnce(snapshot([1], { recent_rounds: ['correct'] }, true))
      .mockRejectedValueOnce({ status: 403 })
    await vi.advanceTimersByTimeAsync(44_999)
    expect(trends).toHaveBeenCalledOnce()
    await vi.advanceTimersByTimeAsync(1)
    expect(wrapper.get(trend).text()).toBe('100%')
    await vi.advanceTimersByTimeAsync(15_000)
    expectBlank(wrapper)
    await vi.advanceTimersByTimeAsync(90_000)
    expect(trends).toHaveBeenCalledTimes(3)
    expect(list).toHaveBeenCalledOnce()
  })

  describe('account reconciliation after a monitoring action', () => {
    const pause = { control_version: '3:0' }

    it.each(['single', 'bulk', 'edit'])('detects a remote reversal of a local %s switch even when the original version returns', async mode => {
      vi.useFakeTimers()
      const initial = page(2)
      const current = { ...initial, items: initial.items.map(row => ({ ...row, membership_version: 3 })) }
      list.mockResolvedValue(initial)
      trends.mockResolvedValue(snapshot([1, 2], { control_version: '3:1' }, true))
      // Treat the old list validator as unchanged once the other admin has
      // restored the original state. It no longer represents the local rows.
      etag.mockImplementation(async (_page, _size, _params, { etag }) => etag === 'original'
        ? { notModified: true, etag, data: null }
        : { notModified: false, etag: 'original', data: current })
      const wrapper = await open()
      expect(etag).toHaveBeenCalledOnce()
      if (mode === 'single') {
        setSchedulable.mockResolvedValueOnce({ schedulable: false })
        await wrapper.get(schedule).trigger('click')
        expect(setSchedulable).toHaveBeenCalledWith(1, false)
      } else if (mode === 'bulk') {
        bulkUpdate.mockResolvedValueOnce({ success_ids: [1, 2], failed_ids: [] })
        await wrapper.get('input[type="checkbox"]').setValue(true)
        wrapper.getComponent({ name: 'AccountBulkActionsBar' }).vm.$emit('toggle-schedulable', false)
        expect(bulkUpdate).toHaveBeenCalledWith([1, 2], { schedulable: false })
      } else {
        wrapper.getComponent({ name: 'EditAccountModal' }).vm.$emit('updated', { ...current.items[0], schedulable: false })
      }
      await flushPromises()
      const flags = () => wrapper.getComponent(table).props('data').map((row: { schedulable: boolean }) => row.schedulable)
      expect(flags()).toEqual([false, mode !== 'bulk'])
      expect(etag).toHaveBeenCalledOnce()
      await vi.advanceTimersByTimeAsync(15_000)
      expect(flags()).toEqual([true, true])
      expect(etag).toHaveBeenCalledTimes(2)
      expect(etag).toHaveBeenLastCalledWith(1, 20, expect.objectContaining({ lite: '1' }),
        expect.objectContaining({ etag: null }))
      await vi.advanceTimersByTimeAsync(30_000)
      expect(etag).toHaveBeenCalledTimes(2)
      expect(list).toHaveBeenCalledOnce()
      expect(trends).toHaveBeenCalledTimes(4)
      expect(showError).not.toHaveBeenCalled()
      for (const api of [full, history, options, create, run, cancel]) expect(api).not.toHaveBeenCalled()
    })

    it('avoids an extra list read when a successful local switch is confirmed, even after hiding the column', async () => {
      vi.useFakeTimers()
      trends.mockResolvedValueOnce(snapshot([1], {}, true))
      setSchedulable.mockResolvedValueOnce({ schedulable: false })
      const wrapper = await open()
      await wrapper.get(moreTools).trigger('click')
      await wrapper.get(toggle).trigger('click')
      await wrapper.get(moreTools).trigger('click')
      await wrapper.get(schedule).trigger('click')
      await flushPromises()
      await vi.advanceTimersByTimeAsync(45_000)
      expect(trends).toHaveBeenCalledOnce()
      expect(etag).not.toHaveBeenCalled()
      trends.mockResolvedValue(snapshot([1], { control_version: '0:0' }, true))
      await wrapper.get(moreTools).trigger('click')
      await wrapper.get(toggle).trigger('click')
      await wrapper.get(moreTools).trigger('click')
      await flushPromises()
      await vi.advanceTimersByTimeAsync(15_000)
      expect(trends).toHaveBeenCalledTimes(3)
      expect(etag).not.toHaveBeenCalled()
      expect(wrapper.get(schedule).classes()).not.toContain('bg-primary-500')
    })

    it('ignores a trend started before the local switch and reconciles against the next observation', async () => {
      vi.useFakeTimers()
      const earlier = pending()
      trends.mockResolvedValueOnce(snapshot([1], {}, true)).mockReturnValueOnce(earlier.promise)
        .mockResolvedValue(snapshot([1], { control_version: '0:0' }, true))
      setSchedulable.mockResolvedValueOnce({ schedulable: false })
      const wrapper = await open()
      await vi.advanceTimersByTimeAsync(15_000)
      await wrapper.get(schedule).trigger('click')
      await flushPromises()
      earlier.resolve(snapshot([1], {}, true))
      await flushPromises()
      await vi.advanceTimersByTimeAsync(15_000)
      expect(trends).toHaveBeenCalledTimes(3)
      expect(etag).not.toHaveBeenCalled()
      expect(wrapper.get(schedule).classes()).not.toContain('bg-primary-500')
    })

    it('drops an older automatic list response after a local switch and expires without new reads', async () => {
      autoRefresh()
      let finish!: (result: unknown) => void
      etag.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
      setSchedulable.mockResolvedValueOnce({ schedulable: false })
      const wrapper = await open()
      await vi.advanceTimersByTimeAsync(6100)
      await wrapper.get(schedule).trigger('click')
      await flushPromises()
      expect(etag.mock.calls[0][3].signal.aborted).toBe(true)
      finish({ notModified: false, etag: 'stale', data: page() })
      await flushPromises()
      expect(wrapper.get(schedule).classes()).not.toContain('bg-primary-500')
      window.dispatchEvent(changeAdmin())
      await vi.advanceTimersByTimeAsync(10_000)
      expectBlank(wrapper)
      expect(trends).toHaveBeenCalledOnce()
      expect(etag).toHaveBeenCalledOnce()
    })

    it('keeps old observations for failed bulk rows while confirming the successful switch', async () => {
      vi.useFakeTimers()
      list.mockResolvedValue(page(2))
      trends.mockResolvedValueOnce(snapshot([1, 2], {}, true))
      bulkUpdate.mockResolvedValueOnce({ success_ids: [1], failed_ids: [2] })
      const wrapper = await open()
      await wrapper.get('input[type="checkbox"]').setValue(true)
      wrapper.getComponent({ name: 'AccountBulkActionsBar' }).vm.$emit('toggle-schedulable', false)
      await flushPromises()
      const next = snapshot([1], { control_version: '0:0' }, true)
      next.items.push(...snapshot([2]).items)
      trends.mockResolvedValue(next)
      await vi.advanceTimersByTimeAsync(15_000)
      expect(etag).not.toHaveBeenCalled()
      expect(wrapper.getComponent(table).props('data')).toMatchObject([{ schedulable: false }, { schedulable: true }])
      expect(wrapper.findAll<HTMLInputElement>('[data-row] input').map(input => input.element.checked)).toEqual([false, true])
      expect(showError).toHaveBeenCalledOnce()
    })

    it('coalesces a pause and move into a single authoritative lite read with table refresh off', async () => {
      vi.useFakeTimers()
      list.mockResolvedValue(page(2))
      trends.mockResolvedValueOnce(snapshot([1, 2], {}, true))
      const wrapper = await open()
      const active = snapshot([1], pause, true)
      active.items.push(...snapshot([2], {
        control_version: '4:1'
      }).items)
      trends.mockResolvedValue(active)
      let finish!: (result: unknown) => void
      etag.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
      await vi.advanceTimersByTimeAsync(15_000)
      expect(etag).toHaveBeenCalledOnce()
      expect(etag).toHaveBeenCalledWith(1, 20, expect.objectContaining({ lite: '1' }),
        expect.objectContaining({ signal: expect.any(AbortSignal) }))
      const rows = () => wrapper.getComponent(table).props('data')
      expect(rows()).toMatchObject([{ schedulable: true }, { group_ids: [] }])
      expect(wrapper.get(schedule).attributes('disabled')).toBeDefined()
      await wrapper.get(schedule).trigger('click')
      await wrapper.get('[data-row="1"] input').setValue(true)
      wrapper.getComponent({ name: 'AccountBulkActionsBar' }).vm.$emit('toggle-schedulable', false)
      await vi.advanceTimersByTimeAsync(30_000)
      expect(showError).toHaveBeenCalledWith(expect.stringContaining('正在核对账号'))
      expect(etag).toHaveBeenCalledOnce()
      expect(trends).toHaveBeenCalledTimes(2)
      const [first, second] = page(2).items
      finish({ notModified: false, etag: 'read-1', data: { ...page(2), items: [
        { ...first, schedulable: false }, { ...second, group_ids: [8, 12], membership_version: 7 }
      ] } })
      await flushPromises()
      expect(rows()).toMatchObject([{ schedulable: false }, { group_ids: [8, 12], membership_version: 7 }])
      expect(wrapper.get(schedule).attributes('disabled')).toBeUndefined()
      expect(wrapper.get(schedule).classes()).not.toContain('bg-primary-500')
      expect(trends).toHaveBeenCalledTimes(2)
      await vi.advanceTimersByTimeAsync(30_000)
      expect(trends).toHaveBeenCalledTimes(4)
      expect(etag).toHaveBeenCalledOnce()
      expect(list).toHaveBeenCalledOnce()
      for (const api of [setSchedulable, bulkUpdate, full, history, create, run]) expect(api).not.toHaveBeenCalled()
    })

    it('reconciles changes to the control version and its return to the initial state, ignoring score changes alone', async () => {
      vi.useFakeTimers()
      trends.mockResolvedValueOnce(snapshot([1], pause, true))
      const wrapper = await open()
      expect(etag).toHaveBeenCalledOnce()
      expect(wrapper.get(schedule).classes()).toContain('bg-primary-500')
      for (const [control_version, count] of [['3:0', 1], ['3:1', 2], ['4:1', 3], ['0:1', 4], ['0:1', 4]] as const) {
        trends.mockResolvedValueOnce(snapshot([1], { control_version, recent_rounds: ['correct'] }, true))
        await vi.advanceTimersByTimeAsync(15_000)
        expect(etag).toHaveBeenCalledTimes(count)
      }
      expect(etag).toHaveBeenLastCalledWith(1, 20, expect.objectContaining({ lite: '1' }),
        expect.objectContaining({ etag: 'same' }))
      expect(trends).toHaveBeenCalledTimes(6)
    })

    it('waits for the modal to close and the tab to become visible before reconciling', async () => {
      vi.useFakeTimers()
      const first = pending()
      trends.mockReturnValueOnce(first.promise).mockResolvedValue(snapshot([1], pause, true))
      const wrapper = await open()
      await wrapper.get(rowMenu).trigger('click')
      await wrapper.get(manualMenu).trigger('click')
      await flushPromises()
      first.resolve(snapshot([1], pause, true))
      await flushPromises()
      expect(etag).not.toHaveBeenCalled()
      const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
      const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(true)
      document.dispatchEvent(new Event('visibilitychange'))
      await wrapper.get('button[aria-label="Close modal"]').trigger('click')
      await vi.advanceTimersByTimeAsync(30_000)
      expect(etag).not.toHaveBeenCalled()
      visibility.mockReturnValue('visible')
      hidden.mockReturnValue(false)
      document.dispatchEvent(new Event('visibilitychange'))
      await flushPromises()
      expect(etag).toHaveBeenCalledOnce()
      expect(wrapper.get(schedule).attributes('disabled')).toBeUndefined()
    })

    it('waits for every batch and ignores a delayed response after administrator revocation', async () => {
      vi.useFakeTimers()
      list.mockResolvedValue(page(101))
      const second = pending()
      trends.mockImplementationOnce(async ids => snapshot(ids, pause, true)).mockReturnValueOnce(second.promise)
      let late!: (result: unknown) => void
      etag.mockImplementationOnce(() => new Promise(resolve => { late = resolve }))
      const wrapper = await open()
      expect(etag).not.toHaveBeenCalled()
      second.resolve(snapshot([101], { control_version: '4:1' }, true))
      await flushPromises()
      expect(etag).toHaveBeenCalledOnce()
      window.dispatchEvent(changeAdmin())
      late({ notModified: false, etag: 'obsolete', data: page(1, 500) })
      await flushPromises()
      expect(wrapper.find('[data-row="500"]').exists()).toBe(false)
      expectBlank(wrapper)
      await vi.advanceTimersByTimeAsync(45_000)
      expect(etag).toHaveBeenCalledOnce()
    })

    it('queues a change arriving during another ETag request, and discards the old page after navigation', async () => {
      autoRefresh()
      const first = pending()
      trends.mockReturnValueOnce(first.promise).mockResolvedValue(snapshot([1], pause, true))
      let previous!: (result: unknown) => void
      let late!: (result: unknown) => void
      etag.mockImplementationOnce(() => new Promise(resolve => { previous = resolve }))
        .mockImplementationOnce(() => new Promise(resolve => { late = resolve }))
      const wrapper = await open()
      await vi.advanceTimersByTimeAsync(6100)
      first.resolve(snapshot([1], pause, true))
      await flushPromises()
      expect(etag).toHaveBeenCalledOnce()
      previous({ notModified: true, etag: 'previous', data: null })
      await flushPromises()
      expect(etag).toHaveBeenCalledTimes(2)
      expect(etag.mock.calls[1][3].etag).toBe('previous')
      list.mockResolvedValueOnce(page(1, 2))
      trends.mockResolvedValueOnce(snapshot([2]))
      wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
      await flushPromises()
      expect(etag.mock.calls[1][3].signal.aborted).toBe(true)
      late({ notModified: false, etag: 'obsolete', data: page() })
      await flushPromises()
      expect(wrapper.find('[data-row="1"]').exists()).toBe(false)
      expect(wrapper.find('[data-row="2"]').exists()).toBe(true)
      expect(etag).toHaveBeenCalledTimes(2)
    })

    it('does not re-read the list when its membership and scheduling state are already current', async () => {
      vi.useFakeTimers()
      const account = { ...page().items[0], membership_version: 3, schedulable: false }
      list.mockResolvedValue({ ...page(), items: [account] })
      trends.mockResolvedValue(snapshot([1], pause, true))
      const wrapper = await open()
      expect(wrapper.get(schedule).classes()).not.toContain('bg-primary-500')
      await vi.advanceTimersByTimeAsync(30_000)
      expect(trends).toHaveBeenCalledTimes(3)
      expect(etag).not.toHaveBeenCalled()
      expect(wrapper.get(schedule).attributes('disabled')).toBeUndefined()
    })

    it('stops retries when hidden and clears the pending switch only after the list is reloaded', async () => {
      vi.useFakeTimers()
      vi.spyOn(console, 'error').mockImplementation(() => {})
      trends.mockResolvedValue(snapshot([1], pause, true))
      etag.mockRejectedValueOnce(new Error('offline'))
      const wrapper = await open()
      expect(etag).toHaveBeenCalledOnce()
      expect(wrapper.get(schedule).attributes('disabled')).toBeDefined()
      await wrapper.get(moreTools).trigger('click')
      await wrapper.get(toggle).trigger('click')
      await wrapper.get(moreTools).trigger('click')
      await vi.advanceTimersByTimeAsync(60_000)
      expect(etag).toHaveBeenCalledOnce()
      expect(trends).toHaveBeenCalledOnce()
      expect(wrapper.get(schedule).attributes('disabled')).toBeDefined()
      const account = { ...page().items[0], membership_version: 3, schedulable: false }
      list.mockResolvedValueOnce({ ...page(), items: [account] })
      await wrapper.get(refresh).trigger('click')
      await flushPromises()
      expect(wrapper.get(schedule).attributes('disabled')).toBeUndefined()
      expect(wrapper.get(schedule).classes()).not.toContain('bg-primary-500')
      expect(trends).toHaveBeenCalledOnce()
      expect(setSchedulable).not.toHaveBeenCalled()
    })

    it('backs off after a failed reconciliation and never infers the actual switch state from a trend', async () => {
      vi.useFakeTimers()
      vi.spyOn(console, 'error').mockImplementation(() => {})
      trends.mockResolvedValue(snapshot([1], pause, true))
      etag.mockRejectedValueOnce(new Error('offline'))
      const wrapper = await open()
      await vi.advanceTimersByTimeAsync(14_999)
      expect(etag).toHaveBeenCalledOnce()
      expect(wrapper.get(schedule).attributes('disabled')).toBeDefined()
      expect(wrapper.get(schedule).classes()).toContain('bg-primary-500')
      await vi.advanceTimersByTimeAsync(1)
      expect(etag).toHaveBeenCalledTimes(2)
      expect(wrapper.get(schedule).attributes('disabled')).toBeUndefined()
      expect(wrapper.get(schedule).classes()).toContain('bg-primary-500')
    })
  })

  it('refreshes the independent trend on a 304 without loading detailed account or history data', async () => {
    autoRefresh()
    const wrapper = await open()
    trends.mockResolvedValueOnce(snapshot([1], { recent_rounds: ['incorrect', 'failed', 'correct'] }, true))
    await vi.advanceTimersByTimeAsync(6100)
    expect(list).toHaveBeenCalledOnce()
    expect(etag).toHaveBeenCalledOnce()
    expect(trends).toHaveBeenCalledTimes(2)
    expect(wrapper.get(trend).text()).toBe('50%')
    for (const api of [history, options, full, create, run]) expect(api).not.toHaveBeenCalled()
  })

  it('keeps private history inside the manual evaluation and returns focus to the row More button', async () => {
    const wrapper = await open()
    const trigger = wrapper.get<HTMLButtonElement>(rowMenu)
    expect(trigger.element.closest('[inert]')).toBeNull()
    trigger.element.focus()
    await openHistory(wrapper)
    expect(options).toHaveBeenCalledOnce()
    expect(history).toHaveBeenCalledWith(1, 1, 10, expect.any(AbortSignal))
    expect(wrapper.find('[data-testid^="candy-summary-"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('此账号暂无评测记录')
    for (const api of [create, run, full]) expect(api).not.toHaveBeenCalled()
    document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(document.activeElement).toBe(trigger.element)
    expect(trends).toHaveBeenCalledTimes(2)
  })

  describe('manual dialog close racing a detached cancel', () => {
    const running = { manual_busy: true, recent_rounds: ['running'] } satisfies Partial<Trend>
    const cancelled = { manual_busy: false, recent_rounds: ['cancelled'] } satisfies Partial<Trend>
    async function closeDuringCreate() {
      vi.useFakeTimers()
      list.mockResolvedValue(page(2))
      const wrapper = await open()
      let finish!: (value: unknown) => void
      create.mockImplementationOnce(() => new Promise(done => { finish = done }))
      await wrapper.get(rowMenu).trigger('click')
      await wrapper.get(manualMenu).trigger('click')
      await flushPromises()
      await wrapper.get('[data-testid="candy-start"]').trigger('click')
      trends.mockImplementation(async ids => snapshot(ids, running))
      await wrapper.get('button[aria-label="Close modal"]').trigger('click')
      await flushPromises()
      expect(wrapper.get(trend).find('[data-round="running"]').exists()).toBe(true)
      finish({})
      await flushPromises()
      expect(cancel).toHaveBeenCalledOnce()
      return wrapper
    }

    it.each(['no-history', 'older-completed', 'cancel-first'])('waits for a creating report to settle after close (%s)', async scenario => {
      vi.useFakeTimers()
      const wrapper = await open()
      let finish!: (value: unknown) => void
      create.mockImplementationOnce(() => new Promise(done => { finish = done }))
      await wrapper.get(rowMenu).trigger('click')
      await wrapper.get(manualMenu).trigger('click')
      await flushPromises()
      await wrapper.get('[data-testid="candy-start"]').trigger('click')
      if (scenario === 'cancel-first') await wrapper.get('[data-testid="candy-cancel"]').trigger('click')
      if (scenario === 'no-history') trends.mockResolvedValueOnce(snapshot([1], { recent_rounds: [] }))
      await wrapper.get('button[aria-label="Close modal"]').trigger('click')
      await vi.advanceTimersByTimeAsync(5000)
      expect(trends).toHaveBeenCalledTimes(2)
      expect(cancel).not.toHaveBeenCalled()
      trends.mockResolvedValueOnce(snapshot([1], cancelled))
      finish({})
      await flushPromises()
      await vi.advanceTimersByTimeAsync(5000)
      expect(trends).toHaveBeenCalledTimes(3)
      expect(wrapper.get(trend).find('[data-round="cancelled"]').exists()).toBe(true)
      expect(cancel).toHaveBeenCalledOnce()
      expect(run).not.toHaveBeenCalled()
    })

    it('keeps other accounts current while the detached cancellation is waiting for creation', async () => {
      vi.useFakeTimers()
      list.mockResolvedValue(page(2))
      const wrapper = await open()
      let finish!: (value: unknown) => void
      create.mockImplementationOnce(() => new Promise(done => { finish = done }))
      await wrapper.get(rowMenu).trigger('click')
      await wrapper.get(manualMenu).trigger('click')
      await flushPromises()
      await wrapper.get('[data-testid="candy-start"]').trigger('click')
      await wrapper.get('button[aria-label="Close modal"]').trigger('click')
      await flushPromises()
      const next = snapshot([1], running, true)
      next.items.push(...snapshot([2], { recent_rounds: ['incorrect'], control_version: '2:0' }).items)
      trends.mockResolvedValueOnce(next)
      await vi.advanceTimersByTimeAsync(15_000)
      expect(trends.mock.calls.map(([ids]) => ids)).toEqual([[1, 2], [1, 2], [1, 2]])
      expect(etag).toHaveBeenCalledOnce()
      expect(wrapper.get(trendAt(2)).text()).toBe('0%')
      expect(cancel).not.toHaveBeenCalled()
      trends.mockResolvedValueOnce(snapshot([1], cancelled, true))
      finish({})
      await flushPromises()
      await vi.advanceTimersByTimeAsync(300)
      expect(cancel).toHaveBeenCalledOnce()
      expect(trends).toHaveBeenLastCalledWith([1], expect.any(AbortSignal))
      expect(wrapper.get(trend).find('[data-round="cancelled"]').exists()).toBe(true)
      expect(wrapper.get(trendAt(2)).text()).toBe('0%')
      expect(run).not.toHaveBeenCalled()
    })

    it('rechecks only the closed row until cancellation settles without automatic refresh', async () => {
      const wrapper = await closeDuringCreate()
      trends.mockResolvedValueOnce(snapshot([1], { ...cancelled, manual_busy: true }))
        .mockResolvedValueOnce(snapshot([1], cancelled))
      await vi.advanceTimersByTimeAsync(300)
      // Only manual_busy controls the follow-up, even if the latest visible round has already ended.
      expect(wrapper.get(trend).find('[data-round="cancelled"]').exists()).toBe(true)
      expect(trends).toHaveBeenCalledTimes(3)
      await vi.advanceTimersByTimeAsync(900)
      expect(wrapper.get(trend).find('[data-round="cancelled"]').exists()).toBe(true)
      await vi.advanceTimersByTimeAsync(30_000)
      expect(trends.mock.calls.map(([ids]) => ids)).toEqual([[1, 2], [1, 2], [1], [1]])
      expect(wrapper.get(trendAt(2)).find('[data-round="running"]').exists()).toBe(true)
      trends.mockResolvedValueOnce(snapshot([1, 2], { recent_rounds: ['correct'] }))
      await vi.advanceTimersByTimeAsync(30_000)
      expect(trends).toHaveBeenCalledTimes(5)
      expect(trends).toHaveBeenLastCalledWith([1, 2], expect.any(AbortSignal))
      expect(wrapper.get(trend).text()).toBe('100%')
      expect(list).toHaveBeenCalledOnce()
      expect(create).toHaveBeenCalledOnce()
      for (const api of [etag, full, history, run]) expect(api).not.toHaveBeenCalled()
    })

    it('limits single-row checks even when the report never reaches a terminal state', async () => {
      const wrapper = await closeDuringCreate()
      await vi.advanceTimersByTimeAsync(3299)
      expect(trends).toHaveBeenCalledTimes(4)
      await vi.advanceTimersByTimeAsync(30_000)
      expect(trends.mock.calls.map(([ids]) => ids)).toEqual([[1, 2], [1, 2], [1], [1], [1]])
      expect(wrapper.get(trend).find('[data-round="running"]').exists()).toBe(true)
    })

    it.each(['hidden', 'unmount', 'identity', 'reopen', 'filter'])('drops the delayed read on %s', async action => {
      const wrapper = await closeDuringCreate()
      if (action === 'hidden') {
        await wrapper.get(moreTools).trigger('click')
        await wrapper.get(toggle).trigger('click')
      } else if (action === 'unmount') wrapper.unmount()
      else if (action === 'identity') changeAdmin()
      else if (action === 'reopen') {
        await wrapper.get('[data-row="2"] button[data-account-more]').trigger('click')
        await wrapper.get(manualMenu).trigger('click')
      } else wrapper.getComponent({ name: 'AccountTableFilters' }).vm.$emit('update:searchQuery', 'find')
      await vi.advanceTimersByTimeAsync(4000)
      expect(trends.mock.calls.some(([ids]) => ids.length === 1)).toBe(false)
    })

    it('does not overlap reads or apply a response received after a page change', async () => {
      const wrapper = await closeDuringCreate()
      const late = pending()
      trends.mockReturnValueOnce(late.promise)
      await vi.advanceTimersByTimeAsync(5000)
      expect(trends).toHaveBeenCalledTimes(3)
      list.mockResolvedValueOnce(page(1, 2))
      wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
      await flushPromises()
      expect(trends.mock.calls[2][1].aborted).toBe(true)
      late.resolve(snapshot([1], cancelled))
      await vi.advanceTimersByTimeAsync(5000)
      expect(wrapper.find(trend).exists()).toBe(false)
      expect(trends.mock.calls.map(([ids]) => ids)).toEqual([[1, 2], [1, 2], [1], [2]])
    })

    it('stops after a rate limit and honors the cooldown across subsequent reads', async () => {
      const wrapper = await closeDuringCreate()
      trends.mockRejectedValueOnce({ status: 429, retry_after_seconds: 10 })
      await vi.advanceTimersByTimeAsync(4000)
      expect(trends.mock.calls.map(([ids]) => ids)).toEqual([[1, 2], [1, 2], [1]])
      expectBlank(wrapper)
      await wrapper.get(refresh).trigger('click')
      await flushPromises()
      expect(trends).toHaveBeenCalledTimes(3)
      expectBlank(wrapper)
    })

    it('clears the whole page if the single row read loses permission', async () => {
      const wrapper = await closeDuringCreate()
      trends.mockRejectedValueOnce({ status: 403 })
      await vi.advanceTimersByTimeAsync(4000)
      expect(trends).toHaveBeenCalledTimes(3)
      for (const id of [1, 2]) {
        expectBlank(wrapper, id)
      }
    })
  })

  it('keeps previous rounds when monitoring is off but does not expose scores on unsupported accounts', async () => {
    const rows = page(2)
    rows.items[1].platform = 'anthropic'
    list.mockResolvedValue(rows)
    const previous = snapshot([1], { recent_rounds: ['correct', 'correct'] })
    // A historical result must not leak through a currently unsupported row.
    previous.items.push(...snapshot([2], { recent_rounds: ['correct'] }).items)
    trends.mockResolvedValueOnce(previous)
    const wrapper = await open()
    expect(wrapper.get(trend).text()).toBe('100%')
    expectBlank(wrapper, 2)
    expect(wrapper.get('[data-row="2"]').text()).not.toContain('当前不支持')
  })

  it('localizes the column and keeps monitoring links limited to the toolbar and bounded selection', async () => {
    list.mockResolvedValue(page(2))
    const wrapper = await open('en')
    const columns = wrapper.getComponent(table).props('columns') as Array<{ key: string; label: string }>
    expect(columns.find(col => col.key === 'candy_summary')?.label).toBe('Candy check')
    expect(wrapper.get(trend).attributes('aria-label')).toBeTruthy()
    expect(wrapper.get(trend).attributes('aria-label')).not.toMatch(/[\u3400-\u9fff]|admin\./)
    expect(wrapper.get(trend).text()).toBe('66.67%')
    const routes = () => wrapper.findAllComponents(RouterLinkStub).map(link => link.props('to'))
    await wrapper.get(trend).trigger('click')
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expect(routes()).not.toContainEqual({ path: '/admin/candy-monitor', query: { create: '1', account_ids: '1' } })
    expect(routes()).not.toContainEqual({ path: '/admin/candy-monitor', query: { tab: 'runs', account_ids: '1' } })
    await wrapper.get('[data-row="1"] input').setValue(true)
    await wrapper.get('[data-row="2"] input').setValue(true)
    await wrapper.get(moreTools).trigger('click')
    expect(routes()).toContain('/admin/candy-monitor')
    expect(routes()).toContainEqual({ path: '/admin/candy-monitor', query: { create: '1', account_ids: '1,2' } })
    expect(create).not.toHaveBeenCalled()
  })

  it('does not truncate or submit a selection of more than 100 accounts', async () => {
    list.mockResolvedValue(page(101))
    const wrapper = await open()
    await wrapper.get('input[type="checkbox"]').setValue(true)
    await wrapper.get(moreTools).trigger('click')
    expect(wrapper.find('[data-testid="candy-monitor-selected"]').exists()).toBe(false)
    expect(wrapper.text()).toContain('最多选择 100 个账号')
  })

  it('discards a stale previous page and does not query during debounced filtering', async () => {
    vi.useFakeTimers()
    const first = pending()
    trends.mockReturnValueOnce(first.promise)
    const wrapper = await open()
    list.mockResolvedValueOnce(page(1, 2))
    wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
    await flushPromises()
    expect(trends.mock.calls[0][1].aborted).toBe(true)
    expect(trends).toHaveBeenLastCalledWith([2], expect.any(AbortSignal))
    first.resolve(snapshot([1], { recent_rounds: ['cancelled'] }))
    await flushPromises()
    expect(wrapper.find(trend).exists()).toBe(false)
    expect(wrapper.get(trendAt(2)).text()).toBe('66.67%')
    wrapper.getComponent({ name: 'AccountTableFilters' }).vm.$emit('update:searchQuery', 'find')
    await vi.advanceTimersByTimeAsync(299)
    expect(trends).toHaveBeenCalledTimes(2)
    await vi.advanceTimersByTimeAsync(10)
    expect(trends).toHaveBeenLastCalledWith([1], expect.any(AbortSignal))
    expect(trends).toHaveBeenCalledTimes(3)
  })

  it('cancels hidden document reads, refetches the visible page and ignores late results', async () => {
    const first = pending()
    trends.mockReturnValueOnce(first.promise)
    const wrapper = await open()
    const state = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden')
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    expect(trends.mock.calls[0][1].aborted).toBe(true)
    state.mockReturnValue('visible')
    document.dispatchEvent(new Event('visibilitychange'))
    await flushPromises()
    first.resolve(snapshot([1], { recent_rounds: ['cancelled'] }))
    await flushPromises()
    expect(trends).toHaveBeenCalledTimes(2)
    expect(wrapper.get(trend).text()).toBe('66.67%')
    expect(wrapper.get(trend).find('[data-round="cancelled"]').exists()).toBe(false)
  })

  it('does not allow a delayed ETag response to replace another page or its trend batch', async () => {
    autoRefresh()
    let finish!: (value: unknown) => void
    etag.mockImplementationOnce(() => new Promise(resolve => { finish = resolve }))
    const wrapper = await open()
    await vi.advanceTimersByTimeAsync(6100)
    list.mockResolvedValueOnce(page(1, 2))
    wrapper.getComponent({ name: 'Pagination' }).vm.$emit('update:page', 2)
    await flushPromises()
    expect(etag.mock.calls[0][3].signal.aborted).toBe(true)
    finish({ notModified: false, etag: 'old', data: page() })
    await flushPromises()
    expect(trends.mock.calls.map(([ids]) => ids)).toEqual([[1], [2]])
    expect(wrapper.find('[data-row="2"]').exists()).toBe(true)
    expect(wrapper.find(trend).exists()).toBe(false)
  })

  it('rejects older snapshots and missing rows without revealing a past score or a stale control version', async () => {
    const wrapper = await open()
    expect(wrapper.get(trend).text()).toBe('66.67%')
    trends.mockResolvedValueOnce({
      ...snapshot([1], { recent_rounds: ['correct'], control_version: '7:0' }), as_of: created
    }).mockResolvedValueOnce(snapshot([]))
    for (let i = 0; i < 2; i++) {
      await wrapper.get(refresh).trigger('click')
      await flushPromises()
      expectBlank(wrapper)
      expect(etag).not.toHaveBeenCalled()
    }
    expect(trends).toHaveBeenCalledTimes(3)
  })

  it('honors Retry-After across automatic and manual refreshes without clearing the account list', async () => {
    autoRefresh()
    trends.mockRejectedValueOnce({ status: 429, retry_after_seconds: 16 })
    const wrapper = await open()
    await vi.advanceTimersByTimeAsync(6100)
    await wrapper.get(refresh).trigger('click')
    await flushPromises()
    expectBlank(wrapper)
    expect(trends).toHaveBeenCalledOnce()
    await vi.advanceTimersByTimeAsync(10_000)
    expect(trends).toHaveBeenCalledOnce()
    await wrapper.get(refresh).trigger('click')
    await flushPromises()
    expect(trends).toHaveBeenCalledTimes(2)
    expect(wrapper.get(trend).text()).toBe('66.67%')
  })

  it('removes stale scores while loading and on network errors, then recovers on the next successful read', async () => {
    const wrapper = await open()
    const delayed = pending()
    trends.mockReturnValueOnce(delayed.promise).mockRejectedValueOnce(new Error('sensitive error'))
    await wrapper.get(refresh).trigger('click')
    await flushPromises()
    expectBlank(wrapper)
    delayed.resolve(snapshot([1], { recent_rounds: ['incorrect'] }))
    await flushPromises()
    expect(wrapper.get(trend).text()).toBe('0%')
    await wrapper.get(refresh).trigger('click')
    await flushPromises()
    expectBlank(wrapper)
    expect(wrapper.html()).not.toContain('sensitive error')
    expect(wrapper.find('[data-row="1"]').exists()).toBe(true)
    expect(showError).not.toHaveBeenCalled()
    await wrapper.get(refresh).trigger('click')
    await flushPromises()
    expect(wrapper.get(trend).text()).toBe('66.67%')
  })

  it.each([401, 403, 423])('clears earlier batches after a later read loses permission (%i)', async status => {
    list.mockResolvedValue(page(201))
    trends.mockResolvedValueOnce(snapshot(page(100).items.map(row => row.id)))
      .mockRejectedValueOnce({ status })
    const wrapper = await open()
    expect(trends).toHaveBeenCalledTimes(2)
    for (const id of [1, 100, 101, 201]) expectBlank(wrapper, id)
    expect(wrapper.findAll('[data-row]')).toHaveLength(201)
    expect(showError).not.toHaveBeenCalled()
  })

  it.each(['auth_user', 'auth_token'])('revokes the open manual dialog and pending trend read on %s changes', async key => {
    const later = pending()
    const wrapper = await open()
    trends.mockReturnValueOnce(later.promise)
    await wrapper.get(refresh).trigger('click')
    await flushPromises()
    await wrapper.get(rowMenu).trigger('click')
    await wrapper.get(manualMenu).trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="dialog"]').exists()).toBe(true)
    const newValue = key === 'auth_user' ? JSON.stringify({ id: 46, role: 'admin' }) : fixtureToken(46)
    localStorage.setItem(key, newValue)
    window.dispatchEvent(new StorageEvent('storage', { key, newValue }))
    later.resolve(snapshot([1]))
    await flushPromises()
    expect(trends.mock.calls[1][1].aborted).toBe(true)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
    expectBlank(wrapper)
    for (const api of [history, create, run, cancel]) expect(api).not.toHaveBeenCalled()
  })

  it('never renders a response after a role downgrade, even before the storage event', async () => {
    const waiting = pending()
    trends.mockReturnValueOnce(waiting.promise)
    const wrapper = await open()
    localStorage.setItem('auth_user', JSON.stringify({ id: 45, role: 'user' }))
    waiting.resolve(snapshot([1]))
    await flushPromises()
    expectBlank(wrapper)
    expect(wrapper.find('[role="dialog"]').exists()).toBe(false)
  })

  it('blocks selected-account creation before the delayed storage event and clears private trends', async () => {
    const wrapper = await open()
    await wrapper.get('[data-row="1"] input').setValue(true)
    await wrapper.get(moreTools).trigger('click')
    localStorage.setItem('auth_token', fixtureToken(46))
    const event = new MouseEvent('click', { cancelable: true, bubbles: true })
    wrapper.get('[data-testid="candy-monitor-selected"]').element.dispatchEvent(event)
    expect(event.defaultPrevented).toBe(true)
    await flushPromises()
    expectBlank(wrapper)
    expect(wrapper.find('[data-testid="candy-monitor-selected"]').exists()).toBe(false)
    expect(trends).toHaveBeenCalledOnce()
    expect(history).not.toHaveBeenCalled()
  })
})

describe('Account membership versions', () => {
  it('explains protected partial batch failures once and keeps failed rows selected', async () => {
    list.mockResolvedValue(page(4))
    batchRemove.mockResolvedValueOnce({
      success: 1, failed: 3, failed_ids: [2, 3, 4],
      errors: [
        { account_id: 2, reason: 'MEMBERSHIP_MANAGED', error: 'backend detail' },
        { account_id: 3, reason: 'MEMBERSHIP_MANAGED', error: 'backend detail' },
        { account_id: 4, reason: 'MEMBERSHIP_VERSION_CONFLICT', error: 'backend detail' }
      ]
    })
    vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = await open()
    await wrapper.get('input[type="checkbox"]').setValue(true)
    wrapper.getComponent({ name: 'AccountBulkActionsBar' }).vm.$emit('delete')
    await flushPromises()
    expect(showError).toHaveBeenCalledOnce()
    const message = showError.mock.calls[0][0]
    expect(message).not.toContain('backend detail')
    expect(message.match(/糖果巡检正在托管/g)).toHaveLength(1)
    expect(message).toContain('分组关系已变化')
    expect(wrapper.findAll<HTMLInputElement>('[data-row] input').map(input => input.element.checked))
      .toEqual([false, true, true, true])
  })

  it('keeps the original deletion version while a local patch arrives and surfaces the conflict', async () => {
    const first = page().items[0]
    list.mockResolvedValue({ ...page(), items: [{ ...first, membership_version: 0 }] })
    remove.mockRejectedValueOnce({ reason: 'MEMBERSHIP_VERSION_CONFLICT', message: 'raw backend error' })
    const wrapper = await open()
    const button = wrapper.get('[data-row="1"]').findAll('button').find(button => button.text() === '删除')!
    await button.trigger('click')
    wrapper.getComponent({ name: 'EditAccountModal' }).vm.$emit('updated', { ...first, membership_version: 8 })
    await flushPromises()
    wrapper.getComponent({ name: 'ConfirmDialog' }).vm.$emit('confirm')
    await flushPromises()
    expect(remove).toHaveBeenCalledWith(1, 0)
    expect(showError).toHaveBeenCalledWith(expect.stringContaining('分组关系已变化'))
    expect(list).toHaveBeenCalledOnce()
  })

  it('sends only selected versions for bulk edits and deletion and warns about unloaded rows', async () => {
    const [first, second, third] = page(3).items
    list.mockResolvedValue({ ...page(3), items: [
      { ...first, membership_version: 2 }, second, { ...third, membership_version: 7 }
    ] })
    batchRemove.mockRejectedValueOnce({ reason: 'MEMBERSHIP_MANAGED' })
    const confirm = vi.spyOn(window, 'confirm').mockReturnValue(true)
    const wrapper = await open()
    await wrapper.get('[data-row="1"] input').setValue(true)
    await wrapper.get('[data-row="2"] input').setValue(true)
    const bulk = wrapper.getComponent({ name: 'AccountBulkActionsBar' })
    bulk.vm.$emit('edit-selected')
    await flushPromises()
    const editor = wrapper.getComponent({ name: 'BulkEditAccountModal' })
    expect(editor.props('target')).toMatchObject({ mode: 'selected', accountIds: [1, 2], membershipVersions: { 1: 2 } })
    editor.vm.$emit('close')
    bulk.vm.$emit('delete')
    await flushPromises()
    expect(confirm).toHaveBeenCalledWith(expect.stringContaining('部分账号未加载分组版本'))
    expect(batchRemove).toHaveBeenCalledWith([1, 2], { 1: 2 })
    expect(showError).toHaveBeenCalledOnce()
    expect(showError).not.toHaveBeenCalledWith('[object Object]')
    bulk.vm.$emit('edit-filtered')
    await flushPromises()
    expect(editor.props('target')).toMatchObject({ mode: 'filtered', membershipVersions: { 1: 2, 3: 7 } })
  })
})
