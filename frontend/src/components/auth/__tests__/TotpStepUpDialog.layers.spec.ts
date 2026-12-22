import { afterEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, flushPromises, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { totpAPI } from '@/api'
import { useStepUp } from '@/composables/useStepUp'
import BaseDialog from '@/components/common/BaseDialog.vue'
import TotpStepUpDialog from '../TotpStepUpDialog.vue'

vi.mock('@/stores', () => ({ useAppStore: () => ({ showError: vi.fn() }) }))
vi.mock('@/api', () => ({ totpAPI: { stepUp: vi.fn() } }))
enableAutoUnmount(afterEach)
afterEach(() => { vi.resetAllMocks() })

function press(key: string, shiftKey = false) {
  document.dispatchEvent(new KeyboardEvent('keydown', { key, shiftKey, cancelable: true }))
}

function verification() {
  const controller = useStepUp()
  const i18n = createI18n({ legacy: false, locale: 'zh', messages: {
    zh: { stepUp: { title: '二次验证', hint: '输入验证码' }, common: { cancel: '取消', verifying: '验证中' } }
  } })
  mount(TotpStepUpDialog, { props: { controller }, global: { plugins: [i18n] } })
  return controller
}

function panel() {
  return document.querySelector<HTMLElement>('[role="dialog"][aria-label="二次验证"]')!
}

function digits() {
  return [...panel().querySelectorAll<HTMLInputElement>('input[maxlength="1"]')]
}

describe('二次验证弹层', () => {
  it('优先于抽屉接收键盘操作，取消后只关闭验证层并还原焦点', async () => {
    const controller = verification()
    const drawer = mount(BaseDialog, {
      props: { show: true, placement: 'right', title: '保存策略' },
      slots: { default: '<button data-submit>提交</button>' }
    })
    await flushPromises()
    const submit = document.querySelector<HTMLButtonElement>('[data-submit]')!
    submit.focus()
    const result = controller.prompt()
    await flushPromises()
    expect(document.activeElement).toBe(digits()[0])
    press('Tab', true)
    expect(document.activeElement).toBe(panel().querySelector('button'))
    press('Tab')
    expect(document.activeElement).toBe(digits()[0])
    press('Escape')
    expect(await result).toBe(false)
    await flushPromises()
    expect(panel()).toBeNull()
    expect(document.activeElement).toBe(submit)
    expect(drawer.emitted('close')).toBeUndefined()
    expect(totpAPI.stepUp).not.toHaveBeenCalled()
    expect(document.body.classList.contains('modal-open')).toBe(true)
    press('Escape')
    expect(drawer.emitted('close')).toHaveLength(1)
  })

  it.each(['success', 'failure'])('旧验证的迟到响应 %s 不影响新一轮操作', async outcome => {
    const controller = verification()
    let settle!: () => void
    vi.mocked(totpAPI.stepUp).mockImplementationOnce(() => new Promise((resolve, reject) => {
      settle = () => outcome === 'failure' ? reject(new Error('old')) : resolve({} as Awaited<ReturnType<typeof totpAPI.stepUp>>)
    }))
    const original = controller.prompt()
    await flushPromises()
    for (const input of digits()) {
      input.value = '2'
      input.dispatchEvent(new Event('input', { bubbles: true }))
    }
    await flushPromises()
    expect(digits()[0].disabled).toBe(true)
    controller.onCancel()
    const current = controller.prompt()
    expect(await original).toBe(false)
    await flushPromises()
    expect(digits().every(input => !input.disabled && input.value === '')).toBe(true)
    digits()[0].value = '4'
    digits()[0].dispatchEvent(new Event('input', { bubbles: true }))
    settle()
    await flushPromises()
    expect(controller.visible.value).toBe(true)
    expect(digits()[0].value).toBe('4')
    expect(document.activeElement).toBe(digits()[1])
    expect(totpAPI.stepUp).toHaveBeenCalledTimes(1)
    press('Escape')
    expect(await current).toBe(false)
  })

  it('独立打开时输入六位触发一次验证，提交期间不响应退出，成功后仅重试一次', async () => {
    const controller = verification()
    const action = vi.fn().mockRejectedValueOnce({ reason: 'STEP_UP_REQUIRED' }).mockResolvedValueOnce('ok')
    let finish!: () => void
    vi.mocked(totpAPI.stepUp).mockImplementationOnce(() => new Promise(resolve => {
      finish = () => resolve({} as Awaited<ReturnType<typeof totpAPI.stepUp>>)
    }))
    const result = controller.run(action)
    await flushPromises()
    expect(document.activeElement).toBe(digits()[0])
    for (const input of digits()) {
      input.value = '2'
      input.dispatchEvent(new Event('input', { bubbles: true }))
    }
    await flushPromises()
    expect(totpAPI.stepUp).toHaveBeenCalledTimes(1)
    expect(totpAPI.stepUp).toHaveBeenCalledWith('222222')
    expect(panel().querySelector('button')?.disabled).toBe(true)
    press('Escape')
    panel().previousElementSibling?.dispatchEvent(new MouseEvent('click'))
    press('Tab')
    expect(document.activeElement).toBe(panel())
    expect(controller.visible.value).toBe(true)
    expect(action).toHaveBeenCalledTimes(1)
    finish()
    expect(await result).toBe('ok')
    await flushPromises()
    expect(action).toHaveBeenCalledTimes(2)
    expect(panel()).toBeNull()
    expect(document.body.classList.contains('modal-open')).toBe(false)
  })
})
