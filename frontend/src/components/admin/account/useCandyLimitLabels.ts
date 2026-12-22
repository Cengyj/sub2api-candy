import { useI18n } from 'vue-i18n'
import type { CandyRateLimit } from '@/api/admin/candyRateLimit'

// Only normalized observations pass the API boundary. A missing observation
// (older report) has neither a known HTTP status nor a known reason.
export function useCandyLimitLabels() {
  const { t } = useI18n()
  function period(minutes: 300 | 10080) {
    return t(minutes === 300 ? 'admin.candyEvaluation.limit.fiveHours' : 'admin.candyEvaluation.limit.sevenDays')
  }
  function limitLabel(limit?: CandyRateLimit) {
    if (!limit || limit.kind === 'unknown') return t('admin.candyEvaluation.errors.rate_limited')
    if (limit.kind === 'window') {
      return t('admin.candyEvaluation.limit.kind.window', {
        period: limit.windows?.map(w => period(w.minutes)).join(' / ') || t('admin.candyEvaluation.limit.window')
      })
    }
    return t('admin.candyEvaluation.limit.kind.' + limit.kind)
  }
  function limitSource(limit: CandyRateLimit) {
    return t('admin.candyEvaluation.limit.source.' + limit.source)
  }
  return { limitLabel, limitSource, period }
}
