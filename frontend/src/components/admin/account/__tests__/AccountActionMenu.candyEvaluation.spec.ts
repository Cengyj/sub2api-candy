import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import type { Account } from '@/types'
import AccountActionMenu from '../AccountActionMenu.vue'

vi.mock('vue-i18n', () => ({ useI18n: () => ({ t: (key: string) => key }) }))

enableAutoUnmount(afterEach)

function mountMenu(account: Partial<Account>) {
  return mount(AccountActionMenu, {
    props: {
      show: true,
      account: { id: 42, platform: 'openai', type: 'apikey', ...account } as Account,
      anchorRect: new DOMRect(15, 50, 28, 30)
    },
    global: { stubs: { teleport: true, Icon: true } }
  })
}

const title = 'admin.candyEvaluation.title'

describe('AccountActionMenu candy evaluation', () => {
  it('reserves More for manual evaluation and never exposes a separate summary action', async () => {
    const wrapper = mountMenu({})
    await wrapper.setProps({ canMonitorCandy: true })
    expect(wrapper.find('[data-testid="candy-summary-menu"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="candy-evaluation-menu"]').exists()).toBe(true)
    await wrapper.setProps({ canMonitorCandy: false })
    expect(wrapper.find('[data-testid="candy-evaluation-menu"]').exists()).toBe(false)
    expect(wrapper.find('[data-testid="candy-summary-menu"]').exists()).toBe(false)
    expect(wrapper.get('button').text()).toBe('admin.accounts.testConnection')
  })

  it.each(['oauth', 'apikey'] as const)('opens an independent evaluation for an OpenAI %s account', async type => {
    const wrapper = mountMenu({ type })
    const buttons = wrapper.findAll('button')
    expect(buttons.slice(0, 2).map(button => button.text())).toEqual(['admin.accounts.testConnection', title])
    await buttons[1].trigger('click')
    expect(wrapper.emitted('candy-evaluation')).toEqual([[wrapper.props('account')]])
    expect(wrapper.emitted('close')).toHaveLength(1)
    expect(wrapper.emitted('test')).toBeUndefined()
  })

  it('keeps history reachable on a temporarily disabled account', () => {
    const wrapper = mountMenu({ schedulable: false, status: 'error' })
    expect(wrapper.text()).toContain(title)
  })

  it('re-evaluates availability and dispatches only the account selected after reopening', async () => {
    const wrapper = mountMenu({ platform: 'anthropic' })
    expect(wrapper.text()).not.toContain(title)
    await wrapper.setProps({ show: false })
    const next = { id: 93, platform: 'openai', type: 'apikey' } as Account
    await wrapper.setProps({ show: true, account: next })
    await wrapper.findAll('button').find(button => button.text() === title)!.trigger('click')
    expect(wrapper.emitted('candy-evaluation')).toEqual([[next]])
  })

  it.each([
    { platform: 'anthropic' }, { platform: 'gemini' }, { type: 'setup-token' },
    { type: 'oauth', parent_account_id: 1 }, { type: 'upstream' },
    { type: 'oauth', credentials: { auth_mode: 'personalAccessToken' } },
    { type: 'oauth', credentials: { openai_auth_mode: 'personal_access_token' } },
    { type: 'oauth', credentials: { auth_mode: 'agentIdentity' } },
    { extra: { synthetic_ui_test: true } }
  ] as Partial<Account>[])('hides evaluation but preserves connectivity testing for %o', async account => {
    const wrapper = mountMenu(account)
    expect(wrapper.text()).not.toContain(title)
    const test = wrapper.get('button')
    expect(test.text()).toBe('admin.accounts.testConnection')
    await test.trigger('click')
    expect(wrapper.emitted('test')).toEqual([[wrapper.props('account')]])
    expect(wrapper.emitted('candy-evaluation')).toBeUndefined()
    expect(wrapper.emitted('close')).toHaveLength(1)
  })
})
