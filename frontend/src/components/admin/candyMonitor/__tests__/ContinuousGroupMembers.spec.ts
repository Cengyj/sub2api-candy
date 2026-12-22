import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { fixtureToken } from '@/api/__tests__/candyEvaluationFixtures'
import { list as listAccounts } from '@/api/admin/accounts'
import en from '@/i18n/locales/en'
import zh from '@/i18n/locales/zh'
import ContinuousGroupMembers from '../ContinuousGroupMembers.vue'

const user = { id: 47, role: 'admin', status: 'active' }
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ isAuthenticated: true, isAdmin: true, user }) }))
vi.mock('@/api/admin/accounts', () => ({ list: vi.fn() }))

type Page = Awaited<ReturnType<typeof listAccounts>>
const accounts = vi.mocked(listAccounts)
const toggle = '[data-testid="monitor-show-members"]'
const panel = '[data-testid="monitor-group-members"]'
const previous = '[data-testid="monitor-members-prev"]'
const next = '[data-testid="monitor-members-next"]'

function row(id: number, type: Page['items'][number]['type'] = 'oauth') {
  return { id, name: 'Member ' + id, type, schedulable: false, notes: 'private-note' } as Page['items'][number]
}
function result(items: Page['items'], total = items.length, page = 1): Page {
  return { items, total, page, page_size: 10, pages: Math.ceil(total / 10) }
}
function pending() {
  let resolve!: (value: Page) => void
  accounts.mockReturnValueOnce(new Promise<Page>(done => { resolve = done }))
  return resolve
}
function render(locale = 'zh') {
  return mount(ContinuousGroupMembers, {
    attachTo: document.body,
    props: { group: 3, type: '', locked: false },
    global: { plugins: [createI18n({ legacy: false, locale, messages: { zh, en } })] }
  })
}

async function startPageChange() {
  accounts.mockResolvedValueOnce(result([row(13)], 11))
  const finish = pending()
  const wrapper = render()
  await wrapper.get(toggle).trigger('click')
  await flushPromises()
  const region = wrapper.get<HTMLElement>(panel).element
  Object.defineProperty(region, 'offsetHeight', { value: 308, configurable: true })
  const button = wrapper.get<HTMLButtonElement>(next)
  button.element.focus()
  await button.trigger('click')
  return { wrapper, region, finish }
}

enableAutoUnmount(afterEach)
beforeEach(() => {
  accounts.mockReset().mockResolvedValue(result([]))
  localStorage.setItem('auth_user', JSON.stringify(user))
  localStorage.setItem('auth_token', fixtureToken(user.id))
})
afterEach(() => {
  localStorage.removeItem('auth_user')
  localStorage.removeItem('auth_token')
})

describe('动态分组成员预览', () => {
  it.each(['zh', 'en'])('仅展开后读取匹配范围和总数，无可调度性过滤或账号勾选（%s）', async locale => {
    const resolve = pending()
    const wrapper = render(locale)
    await wrapper.setProps({ group: 8 })
    expect(accounts).not.toHaveBeenCalled()
    expect(wrapper.find(panel).exists()).toBe(false)
    const button = wrapper.get(toggle)
    expect(button.attributes('aria-expanded')).toBe('false')
    await button.trigger('click')
    expect(button.attributes('aria-expanded')).toBe('true')
    expect(button.attributes('aria-controls')).toBe(wrapper.get(panel).attributes('id'))
    expect(wrapper.get(panel).attributes('aria-busy')).toBe('true')
    expect(accounts).toHaveBeenCalledWith(1, 10, {
      group: '8', lite: '1', sort_by: 'id', sort_order: 'asc'
    }, { signal: expect.any(AbortSignal) })
    resolve(result([row(21), row(22, 'apikey'), row(23, 'setup-token')], 127))
    await flushPromises()
    const content = wrapper.get(panel)
    expect(content.get('[role="status"]').text()).toContain('127')
    expect(content.findAll('li').map(item => item.text())).toEqual([
      expect.stringMatching(/Member 21.*#21.*OAuth/),
      expect.stringMatching(/Member 22.*#22.*API Key/),
      expect.stringMatching(/Member 23.*#23.*Setup Token/)
    ])
    expect(content.find('input').exists()).toBe(false)
    expect(wrapper.html()).not.toMatch(/private-note|admin\.candy/)
    expect(wrapper.get<HTMLButtonElement>(previous).element.disabled).toBe(true)
    expect(content.text()).toContain('1 / 13')
  })

  it('切换分组或类型重置页码、清空旧成员，并丢弃晚到的旧结果', async () => {
    accounts.mockResolvedValueOnce(result([row(13)], 11))
    const latePage = pending()
    const lateType = pending()
    accounts.mockResolvedValueOnce(result([row(42, 'apikey')]))
    const wrapper = render()
    await wrapper.get(toggle).trigger('click')
    await flushPromises()
    await wrapper.get(next).trigger('click')
    expect(accounts.mock.calls[1][0]).toBe(2)
    await wrapper.setProps({ type: 'oauth' })
    expect(accounts.mock.calls[1][3]?.signal?.aborted).toBe(true)
    expect(accounts.mock.calls[2].slice(0, 3)).toEqual([1, 10, expect.objectContaining({ group: '3', type: 'oauth' })])
    expect(wrapper.find('li').exists()).toBe(false)
    await wrapper.setProps({ group: 9, type: 'apikey' })
    expect(accounts.mock.calls[2][3]?.signal?.aborted).toBe(true)
    expect(accounts.mock.calls[3].slice(0, 3)).toEqual([1, 10, expect.objectContaining({ group: '9', type: 'apikey' })])
    await flushPromises()
    latePage(result([row(88)], 11, 2))
    lateType(result([row(77)]))
    await flushPromises()
    expect(wrapper.get('li').text()).toContain('#42')
    expect(wrapper.find(next).exists()).toBe(false)
    await wrapper.setProps({ type: '' })
    expect(accounts.mock.calls[4][2]).not.toHaveProperty('type')
    await flushPromises()
    expect(wrapper.text()).not.toContain('#42')
  })

  it('收起或卸载立即取消，重新展开读取最新成员', async () => {
    const late = pending()
    const wrapper = render()
    await wrapper.get(toggle).trigger('click')
    await wrapper.get(toggle).trigger('click')
    expect(accounts.mock.calls[0][3]?.signal?.aborted).toBe(true)
    late(result([row(31)]))
    await wrapper.setProps({ type: 'apikey' })
    expect(wrapper.find(panel).exists()).toBe(false)
    expect(accounts).toHaveBeenCalledTimes(1)
    pending()
    await wrapper.get(toggle).trigger('click')
    expect(wrapper.text()).not.toContain('#31')
    expect(accounts).toHaveBeenCalledTimes(2)
    wrapper.unmount()
    expect(accounts.mock.calls[1][3]?.signal?.aborted).toBe(true)
  })

  it('读取失败时单独重试，空匹配与读取错误分开显示', async () => {
    accounts.mockRejectedValueOnce(new Error('private-failure'))
    const wrapper = render()
    await wrapper.setProps({ type: 'oauth' })
    await wrapper.get(toggle).trigger('click')
    await flushPromises()
    expect(wrapper.find('[role="status"]').exists()).toBe(false)
    expect(wrapper.text()).not.toContain('private-failure')
    await wrapper.get('[role="alert"] button').trigger('click')
    await flushPromises()
    expect(accounts).toHaveBeenCalledTimes(2)
    expect(wrapper.find('[role="alert"]').exists()).toBe(false)
    expect(wrapper.get('[role="status"]').text()).toContain('0')
    expect(wrapper.get(panel).text()).toContain('OAuth')
    expect(wrapper.find('li').exists()).toBe(false)
  })

  it('每页展示 10 条，支持键盘聚焦滚动和往返翻页', async () => {
    const first = result(Array.from({ length: 10 }, (_, index) => row(index + 1)), 11)
    accounts.mockResolvedValueOnce(first).mockResolvedValueOnce(result([row(11)], 11, 2)).mockResolvedValueOnce(first)
    const wrapper = render()
    await wrapper.get(toggle).trigger('click')
    await flushPromises()
    expect(wrapper.get('ul').attributes('tabindex')).toBe('0')
    expect(wrapper.get('ul').attributes('aria-label')).toContain('11')
    expect(wrapper.findAll('li')).toHaveLength(10)
    await wrapper.get(next).trigger('click')
    await flushPromises()
    expect(wrapper.get('li').text()).toContain('#11')
    expect(wrapper.get<HTMLButtonElement>(next).element.disabled).toBe(true)
    expect(wrapper.get(panel).text()).toContain('2 / 2')
    await wrapper.get(previous).trigger('click')
    await flushPromises()
    expect(wrapper.findAll('li')).toHaveLength(10)
    expect(accounts.mock.calls.map(call => call.slice(0, 2))).toEqual([[1, 10], [2, 10], [1, 10]])
  })

  it('键盘翻页时保留原高度、移除旧名单，焦点从加载位置转至新名单', async () => {
    const { wrapper, region, finish } = await startPageChange()
    expect(region.style.minHeight).toBe('308px')
    expect(wrapper.text()).not.toContain('Member 13')
    expect(document.activeElement).toBe(region)
    expect(region.tabIndex).toBe(0)
    finish(result([row(21)], 11, 2))
    await flushPromises()
    expect(region.style.minHeight).toBe('')
    expect(region.hasAttribute('tabindex')).toBe(false)
    expect(document.activeElement).toBe(wrapper.get('ul').element)
    expect(wrapper.get<HTMLButtonElement>(previous).element.disabled).toBe(false)
  })

  it('翻页失败时聚焦重试，再次失败保留重试入口，成功后允许从空态继续 Tab', async () => {
    accounts.mockResolvedValueOnce(result([row(13)], 11))
      .mockRejectedValueOnce(new Error('page')).mockRejectedValueOnce(new Error('retry'))
    const wrapper = render()
    await wrapper.get(toggle).trigger('click')
    await flushPromises()
    const button = wrapper.get<HTMLButtonElement>(next)
    button.element.focus()
    await button.trigger('click')
    await flushPromises()
    const retry = '[role="alert"] button'
    expect(document.activeElement).toBe(wrapper.get(retry).element)
    await wrapper.get(retry).trigger('click')
    await flushPromises()
    expect(document.activeElement).toBe(wrapper.get(retry).element)
    await wrapper.get(retry).trigger('click')
    await flushPromises()
    expect(document.activeElement).toBe(wrapper.get('p[tabindex="0"]').element)
  })

  it('用户已在加载期间移动焦点或翻页按钮原本未聚焦时，不接管焦点', async () => {
    const { wrapper, finish } = await startPageChange()
    const other = wrapper.get<HTMLButtonElement>(toggle).element
    other.focus()
    finish(result([row(21)], 11, 2))
    await flushPromises()
    expect(document.activeElement).toBe(other)
    other.blur()
    accounts.mockResolvedValueOnce(result([row(13)], 11))
    await wrapper.get(previous).trigger('click')
    await flushPromises()
    expect(document.activeElement).toBe(document.body)
  })

  it.each(['lock', 'scope', 'hide', 'expire'])('翻页被 %s 打断后，后续结果不得夺回焦点', async reason => {
    const { wrapper, finish } = await startPageChange()
    accounts.mockResolvedValueOnce(reason === 'lock' ? result([row(91)], 11, 2) : result([row(91)]))
    if (reason === 'lock') {
      await wrapper.setProps({ locked: true })
      await wrapper.setProps({ locked: false })
    } else if (reason === 'scope') {
      await wrapper.setProps({ group: 8, type: 'oauth' })
    } else if (reason === 'hide') {
      await wrapper.get(toggle).trigger('click')
      await wrapper.get(toggle).trigger('click')
    } else {
      localStorage.removeItem('auth_user')
      window.dispatchEvent(new StorageEvent('storage', { key: 'auth_user' }))
    }
    finish(result([row(21)], 11, 2))
    await flushPromises()
    expect(wrapper.text()).not.toContain('Member 21')
    if (reason === 'expire') expect(wrapper.find(panel).exists()).toBe(false)
    else expect(document.activeElement).not.toBe(wrapper.get('ul').element)
  })

  it('分页遵循只读锁，分组缩小导致当前页消失时回到首页', async () => {
    const wrapper = render()
    accounts.mockResolvedValueOnce(result([row(11)], 11)).mockResolvedValueOnce(result([], 1, 2)).mockResolvedValueOnce(result([row(12)]))
    await wrapper.get(toggle).trigger('click')
    await flushPromises()
    await wrapper.setProps({ locked: true })
    expect(wrapper.get<HTMLButtonElement>(toggle).element.disabled).toBe(true)
    expect(wrapper.get<HTMLButtonElement>(next).element.disabled).toBe(true)
    await wrapper.setProps({ locked: false })
    await wrapper.get(next).trigger('click')
    await flushPromises()
    expect(accounts.mock.calls.map(call => call[0])).toEqual([1, 2, 1])
    expect(wrapper.get('li').text()).toContain('#12')
    expect(wrapper.find(next).exists()).toBe(false)
  })

  it('在无效分组和锁定期间不查询，解锁后只请求新的有效分组', async () => {
    const wrapper = render()
    await wrapper.setProps({ group: 0 })
    expect(wrapper.get<HTMLButtonElement>(toggle).element.disabled).toBe(true)
    await wrapper.setProps({ group: 3 })
    pending()
    await wrapper.get(toggle).trigger('click')
    await wrapper.setProps({ locked: true })
    expect(accounts.mock.calls[0][3]?.signal?.aborted).toBe(true)
    await wrapper.setProps({ group: 9 })
    expect(accounts).toHaveBeenCalledTimes(1)
    await wrapper.setProps({ locked: false })
    expect(accounts.mock.calls[1][2]?.group).toBe('9')
    await wrapper.setProps({ group: -1 })
    expect(wrapper.find(panel).exists()).toBe(false)
    expect(accounts).toHaveBeenCalledTimes(2)
  })

  it('管理员会话失效后移除已显示的成员且无法继续查询', async () => {
    accounts.mockResolvedValueOnce(result([row(17)]))
    const wrapper = render()
    await wrapper.get(toggle).trigger('click')
    await flushPromises()
    expect(wrapper.get('li').text()).toContain('#17')
    localStorage.removeItem('auth_user')
    window.dispatchEvent(new StorageEvent('storage', { key: 'auth_user' }))
    await flushPromises()
    expect(wrapper.find(panel).exists()).toBe(false)
    expect(wrapper.get<HTMLButtonElement>(toggle).element.disabled).toBe(true)
    expect(accounts).toHaveBeenCalledTimes(1)
  })
})
