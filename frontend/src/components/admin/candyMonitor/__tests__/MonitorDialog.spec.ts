import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { defineComponent } from 'vue'
import { createI18n } from 'vue-i18n'
import MonitorDialog from '../MonitorDialog.vue'
import PolicyDiscardDialog from '../PolicyDiscardDialog.vue'

enableAutoUnmount(afterEach)
afterEach(() => { vi.restoreAllMocks() })

const Host = defineComponent({
  components: { MonitorDialog },
  data: () => ({ open: false, nested: false, leaving: false }),
  template: `<div>
    <button v-if="!leaving" data-open @click="open = true">新建策略</button>
    <MonitorDialog v-if="open" show title="新建策略" @close="open = false">
      <label><input type="radio" name="failure_action" value="none" checked>不自动处理</label>
      <label><input type="radio" name="failure_action" value="pause">停止调用</label>
      <label><input type="radio" name="failure_action" value="move">移动分组</label>
      <button data-child @click="nested = true">详情</button>
    </MonitorDialog>
    <MonitorDialog v-if="nested" show title="详情" @close="nested = false">
      <input data-details>
    </MonitorDialog>
  </div>`
})

async function openEditor() {
  const wrapper = mount(Host, {
    attachTo: document.body,
    global: {
      plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { common: { close: '关闭' } } } })]
    }
  })
  const trigger = wrapper.get<HTMLButtonElement>('[data-open]').element
  trigger.focus()
  trigger.click()
  await flushPromises()
  const pause = document.querySelector<HTMLInputElement>('input[type="radio"][name="failure_action"][value="pause"]')!
  pause.focus()
  pause.click()
  expect(pause.checked).toBe(true)
  expect(document.activeElement).toBe(pause)
  return { wrapper, trigger }
}

async function escape() {
  document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' }))
  await flushPromises()
}

describe('巡检弹窗卸载时的焦点', () => {
  it('从处置单选项按 Escape 关闭后回到新建策略按钮', async () => {
    const { trigger } = await openEditor()
    await escape()
    expect(document.querySelector('[role="dialog"]')).toBeNull()
    expect(document.activeElement).toBe(trigger)
  })

  it('关闭内层只回到外层的触发按钮', async () => {
    const { trigger } = await openEditor()
    const child = document.querySelector<HTMLButtonElement>('[data-child]')!
    child.focus()
    child.click()
    await flushPromises()
    document.querySelector<HTMLInputElement>('[data-details]')!.focus()
    await escape()
    expect(document.activeElement).toBe(child)
    await escape()
    expect(document.activeElement).toBe(trigger)
  })

  it('离开页面后不再尝试聚焦已移除的按钮', async () => {
    const { wrapper, trigger } = await openEditor()
    const focus = vi.spyOn(trigger, 'focus')
    await wrapper.setData({ leaving: true, open: false })
    await flushPromises()
    expect(focus).not.toHaveBeenCalled()
  })

  it('同时关闭编辑器和确认层后回到页面入口', async () => {
    const { trigger, wrapper } = await openEditor()
    const child = document.querySelector<HTMLButtonElement>('[data-child]')!
    child.focus()
    child.click()
    await flushPromises()
    expect(child.closest('[role="dialog"]')?.hasAttribute('inert')).toBe(true)
    await wrapper.setData({ open: false, nested: false })
    await flushPromises()
    expect(document.activeElement).toBe(trigger)
    expect(document.body.classList.contains('modal-open')).toBe(false)
  })
})

describe('巡检抽屉与放弃确认', () => {
  it.each(['Escape', '遮罩'])('%s 导致焦点短暂落在 body 时，取消回输入，放弃回页面入口', async mode => {
    const editor = defineComponent({
      components: { MonitorDialog, PolicyDiscardDialog },
      data: () => ({ open: false, confirming: false }),
      methods: {
        requestClose() {
          // jsdom does not blur a focused control when its fieldset becomes disabled.
          const input = document.querySelector<HTMLInputElement>('input[name="model"]')!
          input.blur()
          this.confirming = true
        }
      },
      template: `<div>
        <button data-open @click="open = true">新建策略</button>
        <template v-if="open">
          <MonitorDialog placement="right" show title="编辑策略" @close="requestClose">
            <fieldset :disabled="confirming">
              <input name="name"><input name="model" value="未保存">
            </fieldset>
          </MonitorDialog>
          <PolicyDiscardDialog :show="confirming" @keep="confirming = false" @discard="open = false" />
        </template>
      </div>`
    })
    const wrapper = mount(editor, {
      attachTo: document.body,
      global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: {
        zh: { common: { close: '关闭' }, admin: { candyEditor: {
          discardTitle: '是否放弃修改', discardHint: '草稿未保存', discard: '放弃', keep: '继续编辑'
        } } }
      } })] }
    })
    const trigger = wrapper.get<HTMLButtonElement>('[data-open]').element
    trigger.focus()
    trigger.click()
    await flushPromises()
    const overlay = document.querySelector<HTMLElement>('.drawer-overlay')!
    const input = overlay.querySelector<HTMLInputElement>('input[name="model"]')!
    input.focus()
    const ask = async () => {
      if (mode === 'Escape') {
        input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true, cancelable: true }))
      } else {
        const down = new MouseEvent('mousedown', { bubbles: true, cancelable: true })
        if (overlay.dispatchEvent(down)) input.blur()
        overlay.dispatchEvent(new MouseEvent('mouseup', { bubbles: true }))
        overlay.click()
      }
      expect(document.activeElement).toBe(document.body)
      await flushPromises()
      expect(input.closest('fieldset')?.disabled).toBe(true)
      expect(document.querySelector('[data-testid="monitor-discard"]')).not.toBeNull()
    }
    await ask()
    if (mode === 'Escape') await escape()
    else document.querySelector<HTMLButtonElement>('.modal-overlay:not(.drawer-overlay) .modal-footer .btn-secondary')!.click()
    await flushPromises()
    expect(input.closest('fieldset')?.disabled).toBe(false)
    expect(document.activeElement).toBe(input)
    expect(input.value).toBe('未保存')
    await ask()
    const discard = document.querySelector<HTMLButtonElement>('[data-testid="monitor-discard"]')!
    discard.focus()
    discard.click()
    await flushPromises()
    expect(document.querySelector('[role="dialog"]')).toBeNull()
    expect(document.activeElement).toBe(trigger)
  })

  it('写入时锁定遮罩和退出控件，解除后所有关闭方式都由上层处理', async () => {
    const wrapper = mount(MonitorDialog, {
      props: { show: true, title: '编辑策略', placement: 'right', writing: true },
      global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { common: { close: '关闭' } } } })] }
    })
    await flushPromises()
    const overlay = document.querySelector<HTMLElement>('.drawer-overlay')!
    const footer = overlay.querySelector<HTMLButtonElement>('.modal-footer button')!
    expect(footer.disabled).toBe(true)
    expect(footer.textContent).toBe('关闭')
    expect(overlay.querySelector('.modal-header button')).toBeNull()
    overlay.click()
    await escape()
    expect(wrapper.emitted('close')).toBeUndefined()
    await wrapper.setProps({ writing: false })
    overlay.click()
    footer.click()
    await escape()
    expect(wrapper.emitted('close')).toHaveLength(3)
    expect(overlay.isConnected).toBe(true)
  })

  it('确认框显示“继续编辑”，关闭后保留外层输入、焦点和滚动位置', async () => {
    const wrapper = mount(MonitorDialog, {
      props: { show: true, title: '编辑策略', placement: 'right' },
      slots: { default: '<input value="未保存">' },
      global: { plugins: [createI18n({ legacy: false, locale: 'zh', messages: { zh: { common: { close: '关闭' } } } })] }
    })
    await flushPromises()
    const body = document.querySelector<HTMLElement>('.drawer-content .modal-body')!
    const input = body.querySelector<HTMLInputElement>('input')!
    input.focus()
    body.scrollTop = 80
    const confirm = mount(MonitorDialog, {
      props: { show: true, title: '是否放弃修改', closeLabel: '继续编辑', width: 'normal' },
      global: { plugins: [createI18n({ legacy: false })] }
    })
    await flushPromises()
    const prompt = document.querySelector<HTMLElement>('.modal-overlay:not(.drawer-overlay)')!
    expect(prompt.querySelector('.modal-header button')?.getAttribute('aria-label')).toBe('继续编辑')
    expect(prompt.querySelector('.modal-footer button')?.textContent).toBe('继续编辑')
    expect(Number(prompt.style.zIndex)).toBeGreaterThan(50)
    input.focus()
    expect(prompt.contains(document.activeElement)).toBe(true)
    await escape()
    expect(wrapper.emitted('close')).toBeUndefined()
    expect(confirm.emitted('close')).toHaveLength(1)
    await confirm.setProps({ show: false })
    await flushPromises()
    expect(document.activeElement).toBe(input)
    expect(body.scrollTop).toBe(80)
    expect(input.value).toBe('未保存')
    expect(document.body.classList.contains('modal-open')).toBe(true)
  })
})
