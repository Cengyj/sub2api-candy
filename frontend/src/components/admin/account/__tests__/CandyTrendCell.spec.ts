import { h } from 'vue'
import { createI18n } from 'vue-i18n'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import DataTable from '@/components/common/DataTable.vue'
import type { CandyOutcome } from '@/api/admin/candyTrend'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import CandyTrendCell from '../CandyTrendCell.vue'

enableAutoUnmount(afterEach)
afterEach(() => vi.restoreAllMocks())

function plugins(locale = 'zh') {
  return [createI18n({ legacy: false, locale, messages: { zh, en } })]
}

function props(rounds: CandyOutcome[]) {
  return {
    accountId: 17,
    supported: true,
    sessionExpired: false,
    state: { item: { account_id: 17, recent_rounds: rounds, control_version: '0:1', manual_busy: false } }
  }
}

describe('CandyTrendCell', () => {
  it.each([true, false])('stays in its own real table slot on desktop=%s', desktop => {
    const media = window.matchMedia('(min-width: 768px)')
    vi.spyOn(window, 'matchMedia').mockReturnValue({ ...media, matches: desktop,
      addEventListener: vi.fn(), removeEventListener: vi.fn() })
    const table = mount(DataTable, {
      props: {
        columns: [{ key: 'name', label: '名称' }, { key: 'candy_summary', label: '糖果检测', sortable: false }],
        data: [{ id: 17, name: '示例' }]
      },
      slots: { 'cell-candy_summary': () => h(CandyTrendCell, props(['incorrect', 'correct'])) },
      global: { plugins: plugins() }
    })
    const identity = table.get(desktop ? 'tbody td:first-child' : '[data-field="name"]')
    const checks = table.get(desktop ? 'tbody td:nth-child(2)' : '[data-field="candy_summary"]')
    expect(identity.text()).toContain('示例')
    expect(identity.find('[role="img"]').exists()).toBe(false)
    expect(checks.get('[role="img"]').text()).toBe('50%')
    expect(checks.findAll('[data-round]')).toHaveLength(10)
    expect(checks.find('button, a, [tabindex], dialog').exists()).toBe(false)
  })

  it.each(['zh', 'en'])('distinguishes all statuses in %s without showing more text', locale => {
    const rounds: CandyOutcome[] = [
      'correct', 'incorrect', 'cancelled', 'failed', 'ungradable', 'unverified', 'uncertain', 'running', 'correct'
    ]
    const view = mount(CandyTrendCell, { props: props(rounds), global: { plugins: plugins(locale) } })
    expect(view.text()).toBe('66.67%')
    expect(view.attributes('title')).toContain('66.67%')
    const desc = view.attributes('aria-label')
    expect(desc).not.toContain('admin.')
    const points = view.findAll('[data-round]')
    expect(points.map(p => p.attributes('data-round'))).toEqual(['empty', ...rounds])
    expect(points[0].attributes('title')).toBeUndefined()
    for (const point of points.slice(1)) {
      expect(point.attributes('title')).toBeTruthy()
      expect(desc).toContain(point.attributes('title'))
    }
    expect(new Set(points.slice(1, 9).map(p => p.attributes('title'))).size).toBe(8)
    expect(points[1].classes()).not.toEqual(points[2].classes())
    expect(points[2].classes()).not.toEqual(points[4].classes())
    expect(view.find('br, [aria-haspopup], [role="button"]').exists()).toBe(false)
  })

  it('removes all details during row recycling, loss of access or loss of support', async () => {
    const view = mount(CandyTrendCell, { props: props(['correct']), global: { plugins: plugins() } })
    expect(view.text()).toBe('100%')
    for (const change of [{ accountId: 18 }, { supported: false }, { sessionExpired: true }]) {
      await view.setProps({ ...props(['correct']), ...change })
      expect(view.text()).toBe('—')
      expect(view.attributes('title')).not.toContain('%')
      expect(view.attributes('aria-label')).not.toContain('%')
      expect(view.find('[data-round="correct"]').exists()).toBe(false)
    }
  })
})
