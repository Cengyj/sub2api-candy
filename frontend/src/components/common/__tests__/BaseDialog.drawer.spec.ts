import { afterEach, describe, expect, it } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import BaseDialog from '../BaseDialog.vue'

enableAutoUnmount(afterEach)

function key(value: string, options: KeyboardEventInit = {}) {
  const event = new KeyboardEvent('keydown', { key: value, cancelable: true, ...options })
  document.dispatchEvent(event)
  return event
}

describe('BaseDialog 可选抽屉', () => {
  it('未指定位置时保留原有居中宽度、遮罩和 Tab 行为', async () => {
    const wrapper = mount(BaseDialog, { props: { show: true, title: '原弹窗', width: 'wide' } })
    await flushPromises()
    const overlay = document.querySelector<HTMLElement>('.modal-overlay')!
    expect(overlay.classList.contains('drawer-overlay')).toBe(false)
    expect(overlay.querySelector('.modal-content')?.classList.contains('lg:max-w-4xl')).toBe(true)
    overlay.click()
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(key('Tab').defaultPrevented).toBe(false)
    await wrapper.setProps({ closeOnClickOutside: true })
    overlay.click()
    expect(wrapper.emitted('close')).toHaveLength(1)
  })

  it.each(['normal', 'wide', 'extra-wide'] as const)('右侧 %s 使用独立宽度，标题和操作留在滚动区外', async width => {
    const wrapper = mount(BaseDialog, {
      props: { show: true, placement: 'right', width, title: '抽屉' },
      slots: { default: '<p>正文</p>', footer: '<button>提交</button>' }
    })
    await flushPromises()
    const overlay = document.querySelector<HTMLElement>('.modal-overlay.drawer-overlay')!
    const panel = overlay.querySelector<HTMLElement>('.modal-content.drawer-content')!
    expect(panel.classList.contains('drawer-' + width)).toBe(true)
    expect([...panel.children].map(child => child.className)).toEqual(['modal-header', 'modal-body', 'modal-footer'])
    panel.click()
    panel.dispatchEvent(new MouseEvent('mousedown', { bubbles: true }))
    overlay.dispatchEvent(new MouseEvent('mouseup'))
    overlay.click()
    expect(wrapper.emitted('close')).toBeUndefined()
    overlay.click()
    expect(wrapper.emitted('close')).toHaveLength(1)
    await wrapper.setProps({ closeOnClickOutside: false })
    overlay.click()
    expect(wrapper.emitted('close')).toHaveLength(1)
  })

  it('只在可见的可用控件间循环，忽略折叠、禁用或隐藏的输入', async () => {
    mount(BaseDialog, {
      props: { show: true, title: '编辑', placement: 'right', showCloseButton: false },
      slots: {
        default: `<input disabled><fieldset disabled><input></fieldset>
          <input type="radio" name="choice"><input type="radio" name="choice" checked>
          <details><summary>更多</summary><button>折叠内容</button></details>
          <div style="display:none"><button>隐藏</button></div><div inert><input></div>`
      }
    })
    await flushPromises()
    const first = document.querySelector('input:checked')!
    const last = document.querySelector('summary')!
    expect(document.activeElement).toBe(first)
    expect(key('Tab', { shiftKey: true }).defaultPrevented).toBe(true)
    expect(document.activeElement).toBe(last)
    expect(key('Tab').defaultPrevented).toBe(true)
    expect(document.activeElement).toBe(first)
  })

  it('没有可用按钮时焦点留在面板，输入法和已消费的 Escape 不关闭', async () => {
    const drawer = mount(BaseDialog, {
      props: { show: true, title: '写入中', placement: 'right', showCloseButton: false }
    })
    await flushPromises()
    const panel = document.querySelector('.drawer-content')!
    expect(document.activeElement).toBe(panel)
    expect(key('Tab').defaultPrevented).toBe(true)
    expect(document.activeElement).toBe(panel)
    key('Escape', { isComposing: true })
    key('Escape', { keyCode: 229 })
    const consumed = new KeyboardEvent('keydown', { key: 'Escape', cancelable: true })
    consumed.preventDefault()
    document.dispatchEvent(consumed)
    expect(drawer.emitted('close')).toBeUndefined()
    key('Escape')
    expect(drawer.emitted('close')).toHaveLength(1)
  })

  it('优先响应更高层级，后打开的底层面板不能抢焦点或响应遮罩', async () => {
    const upper = mount(BaseDialog, { props: { show: true, title: '确认', zIndex: 70 } })
    await flushPromises()
    const focus = document.activeElement
    const lower = mount(BaseDialog, { props: { show: true, title: '详情', placement: 'right' } })
    await flushPromises()
    const drawer = document.querySelector<HTMLElement>('.drawer-overlay')!
    drawer.click()
    expect(document.activeElement).toBe(focus)
    key('Escape')
    expect(upper.emitted('close')).toHaveLength(1)
    expect(lower.emitted('close')).toBeUndefined()
    await upper.setProps({ show: false })
    await flushPromises()
    expect(drawer.contains(document.activeElement)).toBe(true)
    key('Escape')
    expect(lower.emitted('close')).toHaveLength(1)
  })
})
