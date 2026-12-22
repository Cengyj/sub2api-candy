// Consistency check only. Authentication and ownership remain server-side.
// An OAuth callback writes its JWT before /auth/me updates the profile.
function tokenUserID(token: string | null): number | null {
  if (!token || token.length > 8192) return null
  try {
    const parts = token.split('.')
    if (parts.length !== 3 || !parts.every(part => /^[A-Za-z0-9_-]+$/.test(part))) return null
    const data = atob(parts[1].replace(/-/g, '+').replace(/_/g, '/'))
    const bytes = Uint8Array.from(data, c => c.charCodeAt(0))
    const id = JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(bytes))?.user_id
    return Number.isSafeInteger(id) && id > 0 ? id : null
  } catch {
    return null
  }
}

export function candyAdminID(change?: StorageEvent): number | null {
  try {
    const user = change?.key === 'auth_user' ? change.newValue : localStorage.getItem('auth_user')
    const token = change?.key === 'auth_token' ? change.newValue : localStorage.getItem('auth_token')
    const profile = user ? JSON.parse(user) : null
    // Older snapshots can contain just the ID. An explicit revocation must
    // also stop a queued request or token-refresh replay for that same ID.
    if (!profile || (profile.role != null && profile.role !== 'admin') ||
        (profile.status != null && profile.status !== 'active') || profile.deleted_at) return null
    const id = tokenUserID(token)
    return id !== null && profile.id === id ? id : null
  } catch {
    return null
  }
}

export function matchesCandyAdmin(admin: number | null, authorization: unknown) {
  return admin !== null && admin === candyAdminID() && typeof authorization === 'string' &&
    authorization.startsWith('Bearer ') && tokenUserID(authorization.slice(7)) === admin
}
