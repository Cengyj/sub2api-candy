import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { enableAutoUnmount, mount } from '@vue/test-utils'
import { createI18n } from 'vue-i18n'
import { fixtureToken } from '@/api/__tests__/candyEvaluationFixtures'
import AppSidebar from '@/components/layout/AppSidebar.vue'
import zh from '@/i18n/locales/zh'
import en from '@/i18n/locales/en'
import router from '@/router'

const { auth, app, admin, fetchStatus } = vi.hoisted(() => ({
  auth: {
    checkAuth: vi.fn(), isAuthenticated: true, isAdmin: true, isSimpleMode: false,
    user: { id: 45, status: 'active', role: 'admin' }
  },
  app: { siteName: 'Sub2API', backendModeEnabled: false, cachedPublicSettings: null },
  admin: { customMenuItems: [], fetch: vi.fn() },
  fetchStatus: vi.fn()
}))
vi.mock('@/stores/auth', () => ({ useAuthStore: () => auth }))
vi.mock('@/stores/app', () => ({ useAppStore: () => app }))
vi.mock('@/stores/adminSettings', () => ({ useAdminSettingsStore: () => admin }))
vi.mock('@/stores/adminCompliance', () => ({ useAdminComplianceStore: () => ({ initialized: false, fetchStatus }) }))
vi.mock('@/stores', () => ({
  useAuthStore: () => auth, useAppStore: () => app, useAdminSettingsStore: () => admin, useOnboardingStore: () => ({})
}))
vi.mock('@/composables/useNavigationLoading', () => ({
  useNavigationLoadingState: () => ({ startNavigation: vi.fn(), endNavigation: vi.fn() })
}))
vi.mock('@/composables/useRoutePrefetch', () => ({ useRoutePrefetch: () => ({ triggerPrefetch: vi.fn() }) }))
vi.mock('@/composables/useBatchImageAccess', () => ({
  useBatchImageAccess: () => ({ canUseBatchImage: { value: false }, refreshBatchImageAccess: vi.fn() })
}))
vi.mock('@/views/auth/LoginView.vue', () => ({ default: { template: '<div>Login</div>' } }))
vi.mock('@/views/user/DashboardView.vue', () => ({ default: { template: '<div>Dashboard</div>' } }))
vi.mock('@/views/admin/DashboardView.vue', () => ({ default: { template: '<div>Admin</div>' } }))
vi.mock('@/views/admin/CandyMonitorView.vue', () => ({ default: { name: 'CandyMonitorView', template: '<div />' } }))
vi.mock('@/router/title', () => ({ resolveRouteDocumentTitle: () => 'Candy' }))

const path = '/admin/candy-monitor'
const link = 'a[href="/admin/candy-monitor"]'
function sidebar(locale: 'zh' | 'en' = 'zh') {
  return mount(AppSidebar, {
    global: {
      plugins: [router, createI18n({ legacy: false, locale, messages: { zh, en } })],
      stubs: { VersionBadge: true }
    }
  })
}

enableAutoUnmount(afterEach)
beforeEach(async () => {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  auth.user.status = 'active'
  auth.isAuthenticated = auth.isAdmin = true
  auth.isSimpleMode = false
  localStorage.setItem('theme', 'light')
  localStorage.setItem('auth_user', JSON.stringify(auth.user))
  localStorage.setItem('auth_token', fixtureToken(auth.user.id))
  await router.push('/admin/dashboard')
  fetchStatus.mockClear()
})
afterEach(() => {
  localStorage.clear()
  vi.restoreAllMocks()
})

describe('Candy monitor administration', () => {
  it('keeps the login redirect and excludes signed-in regular users', async () => {
    auth.isAuthenticated = auth.isAdmin = false
    const destination = path + '?tab=runs&account_ids=13'
    await router.push(destination)
    expect(router.currentRoute.value.path).toBe('/login')
    expect(router.currentRoute.value.query.redirect).toBe(destination)
    auth.isAuthenticated = true
    await router.push(path)
    expect(router.currentRoute.value.path).toBe('/dashboard')
    expect(sidebar().find(link).exists()).toBe(false)
    expect(fetchStatus).not.toHaveBeenCalled()
  })

  it.each(['key', 'changed', 'disabled'])('blocks an invalid administrator session (%s)', async kind => {
    if (kind === 'disabled') auth.user.status = 'disabled'
    else localStorage.setItem('auth_token', kind === 'key' ? 'test-admin-key' : fixtureToken(47))
    await router.push(path)
    expect(router.currentRoute.value.path).toBe('/admin/dashboard')
    expect(sidebar().find(link).exists()).toBe(false)
  })

  it.each([false, true])('uses the admin compliance guard and translated navigation (simple = %s)', async simple => {
    auth.isSimpleMode = simple
    await router.push(path + '?create=1&account_ids=1,2')
    const current = router.currentRoute.value
    expect(current.name).toBe('AdminCandyMonitor')
    expect(current.meta).toMatchObject({
      requiresAdmin: true, requiresAuth: true,
      titleKey: 'admin.candyMonitor.title', descriptionKey: 'admin.candyMonitor.description', compactHeader: true
    })
    expect(current.matched[0].components?.default).toMatchObject({ name: 'CandyMonitorView' })
    expect(current.query).toEqual({ create: '1', account_ids: '1,2' })
    expect(fetchStatus).toHaveBeenCalledOnce()
    const item = sidebar(simple ? 'en' : 'zh').get(link)
    expect(item.text()).toEqual(simple ? en.admin.candyMonitor.title : zh.admin.candyMonitor.title)
    expect(item.classes()).toContain('sidebar-link-active')
  })
})
