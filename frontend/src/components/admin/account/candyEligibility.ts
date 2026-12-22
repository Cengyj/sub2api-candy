import type { Account } from '@/types'

export function supportsCandyEvaluation(account?: Account | null) {
  if (account?.platform !== 'openai' || account.parent_account_id != null || account.extra?.synthetic_ui_test === true) return false
  if (account.type !== 'apikey' && account.type !== 'oauth') return false
  // Recognise only non-sensitive type flags available on lite rows. Temporary
  // eligibility (quota, scheduling, models) must not hide existing history.
  return ![account.credentials?.auth_mode, account.credentials?.openai_auth_mode].some(mode =>
    typeof mode === 'string' && ['personalaccesstoken', 'personal_access_token', 'agentidentity', 'agent_identity']
      .includes(mode.trim().toLowerCase()))
}
