import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { apiClient } from '@/api/client'
import { candyMonitorAPI as api } from '@/api/admin/candyMonitor'
import { validID } from '@/api/admin/candyEvaluationValidation'
import { fixtureToken } from './candyEvaluationFixtures'

vi.mock('@/i18n', () => ({ getLocale: () => 'zh-CN' }))

const originalAdapter = apiClient.defaults.adapter
const adapter = vi.fn()
const policy = { id: 13, version: 7 }
const operation = '5eaa4dbd-5569-4e5a-b9ae-fa68b6d39039'
const deleted = { id: 13, version: 8, deleted: true }
const success = (data: unknown) => ({ data: { code: 0, data }, status: 200, headers: {} })
const invalid = { reason: 'invalid_snapshot' }

function selectAdmin(id: number) {
  localStorage.setItem('auth_user', JSON.stringify({ id }))
  localStorage.setItem('auth_token', fixtureToken(id))
}

describe('delete a candy policy', () => {
  beforeEach(() => {
    selectAdmin(7)
    adapter.mockReset()
    apiClient.defaults.adapter = adapter
  })

  afterEach(() => {
    apiClient.defaults.adapter = originalAdapter
    for (const key of ['auth_user', 'auth_token', 'refresh_token', 'token_expires_at']) localStorage.removeItem(key)
  })

  it('binds the protected POST to the approved version and never sends policy details', async () => {
    const row = { ...policy, targets: [{ account_id: 17 }], config: { name: '旧策略' } }
    adapter.mockResolvedValueOnce(success({ ...deleted, extra: 'ignored' }))
    const pending = api.deletePolicy(row, operation)
    row.id++
    row.version++
    await expect(pending).resolves.toEqual(deleted)
    expect(adapter).toHaveBeenCalledOnce()
    const [request] = adapter.mock.calls[0]
    expect(request.method).toBe('post')
    expect(request.url).toBe('/admin/candy-monitor/policies/13/delete')
    expect(request.headers.get('X-Admin-UI-Request')).toBe('1')
    expect(JSON.parse(request.data)).toEqual({ operation_id: operation, version: policy.version })
  })

  it('generates an operation ID when the caller does not supply one', async () => {
    adapter.mockResolvedValueOnce(success(deleted))
    await api.deletePolicy(policy)
    expect(validID(JSON.parse(adapter.mock.calls[0][0].data).operation_id)).toBe(true)
  })

  it('rejects invalid IDs and revisions before dispatch, including unsafe revision increments', async () => {
    for (const value of [-1, 0, 1.5, Number.NaN, 2 ** 53]) {
      await expect(api.deletePolicy({ ...policy, id: value }, operation)).rejects.toMatchObject(invalid)
      await expect(api.deletePolicy({ ...policy, version: value }, operation)).rejects.toMatchObject(invalid)
    }
    await expect(api.deletePolicy({ ...policy, version: Number.MAX_SAFE_INTEGER }, operation)).rejects.toMatchObject(invalid)
    await expect(api.deletePolicy(policy, 'invalid')).rejects.toMatchObject(invalid)
    expect(adapter).not.toHaveBeenCalled()
  })

  it.each([
    { id: 14 }, { id: '13' }, { version: 7 }, { version: 9 }, { version: '8' },
    { deleted: false }, { deleted: 1 }, { deleted: undefined }
  ])('rejects a mismatched confirmation without retrying %o', async change => {
    adapter.mockResolvedValueOnce(success({ ...deleted, ...change }))
    await expect(api.deletePolicy(policy, operation)).rejects.toMatchObject(invalid)
    expect(adapter).toHaveBeenCalledOnce()
  })

  it('drops a queued deletion if the administrator changes before dispatch', async () => {
    const pending = api.deletePolicy(policy, operation)
    selectAdmin(8)
    await expect(pending).rejects.toMatchObject({ code: 'ERR_CANCELED' })
    expect(adapter).not.toHaveBeenCalled()
  })

  it('discards a successful response received after the administrator switched', async () => {
    adapter.mockImplementationOnce(async () => {
      selectAdmin(8)
      return success(deleted)
    })
    await expect(api.deletePolicy(policy, operation)).rejects.toMatchObject({ code: 'ERR_CANCELED' })
    expect(adapter).toHaveBeenCalledOnce()
  })
})
