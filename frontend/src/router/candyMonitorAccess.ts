import { candyAdminID } from '@/api/admin/candyEvaluationSession'
import type { useAuthStore } from '@/stores/auth'

// Keep navigation and the embedded settings card on the signed-in account.
// The server verifies the administrator JWT and compliance on every request.
export function canAccessCandyMonitor(auth: Pick<ReturnType<typeof useAuthStore>, 'isAuthenticated' | 'isAdmin' | 'user'>) {
  return auth.isAuthenticated && auth.isAdmin && auth.user?.status === 'active' &&
    !auth.user.deleted_at && auth.user.id === candyAdminID()
}
