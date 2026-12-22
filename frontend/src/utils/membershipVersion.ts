import { extractApiErrorCode } from './apiError'

export function isMembershipVersion(version: unknown): version is number {
  return typeof version === 'number' && Number.isSafeInteger(version) && version >= 0
}

// Snapshot loaded rows only. Never replace a missing or stale version with a
// newer one at submit time. The server checks protected rows across all pages.
export function membershipVersions(
  rows: readonly { id: number; membership_version?: number }[],
  ids?: readonly number[]
): Record<string, number> {
  const selected = ids && new Set(ids)
  const versions: Record<string, number> = {}
  for (const { id, membership_version } of rows) {
    if ((!selected || selected.has(id)) && isMembershipVersion(membership_version)) {
      versions[id] = membership_version
    }
  }
  return versions
}

export function membershipConflictKey(error: unknown): string | undefined {
  switch (extractApiErrorCode(error)) {
    case 'MEMBERSHIP_MANAGED':
      return 'admin.groups.membershipManaged'
    case 'MEMBERSHIP_VERSION_CONFLICT':
      return 'admin.groups.membershipConflict'
    default:
      return undefined
  }
}
