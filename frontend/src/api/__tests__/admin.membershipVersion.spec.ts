import { beforeEach, describe, expect, it, vi } from 'vitest'
import { batchDelete, deleteAccount } from '@/api/admin/accounts'
import { deleteGroup } from '@/api/admin/groups'
import { membershipConflictKey, membershipVersions } from '@/utils/membershipVersion'

const { post, remove } = vi.hoisted(() => ({ post: vi.fn(), remove: vi.fn() }))
vi.mock('@/api/client', () => ({ apiClient: { post, delete: remove } }))

describe('membership versions', () => {
  beforeEach(() => {
    post.mockReset().mockResolvedValue({ data: {} })
    remove.mockReset().mockResolvedValue({ data: {} })
  })

  it('sends even an initial zero version as a delete query parameter', async () => {
    await deleteAccount(1, 0)
    await deleteGroup(2, 9)
    expect(remove).toHaveBeenCalledWith('/admin/accounts/1', { params: { membership_version: 0 } })
    expect(remove).toHaveBeenCalledWith('/admin/groups/2', { params: { membership_version: 9 } })
  })

  it('snapshots loaded selections only, without inventing versions for off-page rows', async () => {
    const rows = [
      { id: 1, membership_version: 0 }, { id: 2, membership_version: 3 },
      { id: 3, membership_version: 5 }, { id: 4 }, { id: 5, membership_version: -1 }
    ]
    const ids = [1, 2, 4, 5, 7]
    const versions = membershipVersions(rows, ids)
    rows[1].membership_version = 7
    await batchDelete(ids, versions)
    expect(post).toHaveBeenCalledWith('/admin/accounts/batch-delete', {
      account_ids: ids, membership_versions: { 1: 0, 2: 3 }
    })
    await batchDelete(ids, {})
    expect(post).toHaveBeenLastCalledWith('/admin/accounts/batch-delete', { account_ids: ids })
  })

  it('leaves other conflict errors to the existing editor', () => {
    expect(membershipConflictKey({ status: 409, reason: 'GROUP_EXISTS' })).toBeUndefined()
    expect(membershipConflictKey({ status: 409, error: 'mixed_channel_warning' })).toBeUndefined()
  })
})
