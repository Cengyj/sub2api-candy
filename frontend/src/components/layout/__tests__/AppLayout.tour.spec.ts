import { mount } from '@vue/test-utils'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import AppLayout from '../AppLayout.vue'

const tour = vi.hoisted(() => ({
  setup: vi.fn(),
  register: vi.fn(),
  replay: vi.fn()
}))
vi.mock('@/stores', () => ({ useAppStore: () => ({ sidebarCollapsed: false }) }))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => ({ user: { role: 'admin' } }) }))
vi.mock('@/stores/onboarding', () => ({ useOnboardingStore: () => ({ setReplayCallback: tour.register }) }))
vi.mock('@/composables/useOnboardingTour', () => ({ useOnboardingTour: tour.setup }))
vi.mock('../AppSidebar.vue', () => ({ default: { template: '<aside />' } }))
vi.mock('../AppHeader.vue', () => ({ default: { template: '<header />' } }))

describe('AppLayout onboarding', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    tour.setup.mockReturnValue({ replayTour: tour.replay })
  })
  it.each([true, false])('keeps manual replay and defers automatic onboarding only when opted in (%s)', defer => {
    const view = mount(AppLayout, { props: defer ? { deferTour: true } : {} })
    expect(tour.setup).toHaveBeenCalledWith({ storageKey: 'admin_guide', autoStart: !defer })
    expect(tour.register).toHaveBeenCalledWith(tour.replay)
    expect(tour.replay).not.toHaveBeenCalled()
    view.unmount()
  })
})
