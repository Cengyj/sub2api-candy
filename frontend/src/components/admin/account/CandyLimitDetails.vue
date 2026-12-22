<template>
  <div class="space-y-1 text-xs leading-5 text-slate-600 dark:text-dark-200" data-testid="candy-limit-details">
    <p class="flex flex-wrap items-center gap-x-2">
      <strong v-if="!hideLabel" class="font-semibold text-amber-800 dark:text-amber-300">{{ limitLabel(limit) }}</strong>
      <span>{{ limitSource(limit) }}</span>
    </p>
    <dl v-if="times.length" class="flex flex-wrap gap-x-5">
      <div v-for="item in times" :key="item.label" class="flex flex-wrap gap-x-1.5">
        <dt>{{ item.label }}</dt>
        <dd class="font-medium tabular-nums text-slate-800 dark:text-dark-100">
          <time v-if="item.at" :datetime="item.at">{{ formatDateTime(item.at) }}</time>
          <span v-else>{{ t('common.unknown') }}</span>
        </dd>
      </div>
    </dl>
    <p>{{ t(monitor ? 'admin.candyEvaluation.limit.noAction' : 'admin.candyEvaluation.limit.unscored') }}</p>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { CandyRateLimit } from '@/api/admin/candyRateLimit'
import { formatDateTime } from '@/utils/format'
import { useCandyLimitLabels } from './useCandyLimitLabels'

const props = defineProps<{ limit: CandyRateLimit, monitor?: boolean, hideLabel?: boolean }>()
const { t } = useI18n()
const { limitLabel, limitSource, period } = useCandyLimitLabels()
// These are historical provider hints. Only a current monitor target can
// supply the actual wait and next scheduled check.
const times = computed(() => {
  const { windows, reset_at, retry_at } = props.limit
  const reset = t('admin.candyEvaluation.limit.reset')
  const rows = (windows ?? []).map(w => ({ label: period(w.minutes) + ' · ' + reset, at: w.reset_at }))
  // With windows, the aggregate reset is just the last of those same times.
  if (!rows.length && reset_at) rows.push({ label: reset, at: reset_at })
  if (retry_at) rows.push({ label: t('admin.candyEvaluation.limit.retry'), at: retry_at })
  return rows
})
</script>
