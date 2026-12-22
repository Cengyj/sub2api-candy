<template>
  <section class="space-y-3">
    <div class="flex flex-wrap items-center justify-between gap-2">
      <div class="flex flex-wrap items-center gap-x-2 gap-y-1">
        <span class="break-all font-medium">
          {{ report.model }}<template v-if="report.upstream_model !== report.model"> → {{ report.upstream_model }}</template>
        </span>
        <span class="text-xs text-gray-600 dark:text-gray-300">
          {{ t('admin.candyEvaluation.effort') }} {{ report.effort }} · {{ t(`admin.candyEvaluation.mode.${report.mode}`) }}
        </span>
      </div>
      <span class="text-xs text-gray-500 dark:text-gray-400">
        <time :datetime="report.created_at">{{ formatDateTime(report.created_at) }}</time>
        · <span data-testid="candy-status" aria-live="polite">{{ statusLabel(report.status) }}</span>
      </span>
    </div>

    <div class="space-y-3 rounded-xl border border-gray-200 p-4 tabular-nums dark:border-dark-600">
      <dl class="grid grid-cols-2 gap-3 text-xs sm:grid-cols-6">
        <div class="col-span-2">
          <dt class="text-gray-600 dark:text-gray-400">{{ t('admin.candyEvaluation.accuracy') }}</dt>
          <dd class="mt-1 flex flex-wrap items-baseline gap-x-2">
            <strong v-if="report.stats.scored" class="text-2xl text-primary-700 dark:text-primary-300">
              {{ accuracy(report.stats) }}
            </strong>
            <strong v-else class="text-sm">{{ t('admin.candyEvaluation.noScore') }}</strong>
            <span v-if="report.stats.scored" class="text-gray-600 dark:text-gray-400">
              {{ report.stats.correct }} / {{ report.stats.scored }}
            </span>
          </dd>
        </div>
        <div v-for="key in counts" :key="key">
          <dt class="text-gray-600 dark:text-gray-400">{{ t(`admin.candyEvaluation.${key}`) }}</dt>
          <dd :data-testid="`candy-count-${key}`" class="mt-1 text-xl font-semibold">{{ key === 'planned' ? report.planned : report.stats[key] }}</dd>
        </div>
      </dl>
      <div class="flex gap-1" aria-hidden="true">
        <span
          v-for="n in report.planned"
          :key="n"
          class="h-1.5 flex-1 rounded-full"
          :class="colors[report.rounds?.[n - 1]?.status ?? 'pending']"
        />
      </div>
      <dl class="flex flex-wrap items-center gap-x-5 gap-y-2 text-xs">
        <div v-for="key in verdicts" :key="key" class="flex items-center gap-1.5">
          <dt class="flex items-center gap-1.5 text-gray-600 dark:text-gray-300">
            <span class="h-2 w-2 rounded-full" :class="colors[key]" aria-hidden="true"></span>
            {{ statusLabel(key) }}
          </dt>
          <dd :data-testid="`candy-count-${key}`" class="font-semibold">{{ report.stats[key] }}</dd>
        </div>
        <div class="flex items-center gap-1.5">
          <dt class="text-gray-600 dark:text-gray-300">{{ t('admin.candyEvaluation.uncertain') }}</dt>
          <dd data-testid="candy-count-uncertain" class="font-semibold">{{ report.stats.dispatch_uncertain }}</dd>
        </div>
      </dl>
      <p v-if="report.stats.dispatch_uncertain" class="text-xs text-amber-800 dark:text-amber-300">
        {{ t('admin.candyEvaluation.uncertainHint') }}
      </p>
      <div class="flex flex-wrap gap-x-6 gap-y-2 border-t border-gray-100 pt-3 text-xs dark:border-dark-600">
        <div v-for="kind in kinds" :key="kind" class="flex flex-wrap gap-x-2">
          <span class="font-medium">{{ t(`admin.candyEvaluation.mode.${kind}`) }}</span>
          <span v-if="report[kind].scored">
            {{ accuracy(report[kind]) }} ({{ report[kind].correct }} / {{ report[kind].scored }})
          </span>
          <span v-else class="text-gray-500 dark:text-gray-400">{{ t('admin.candyEvaluation.noScore') }}</span>
        </div>
      </div>
    </div>

    <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t('admin.candyEvaluation.scoringHint') }}</p>
    <div v-if="report.rounds?.length" class="space-y-2">
      <div class="flex flex-wrap items-center justify-between gap-1">
        <h4 class="font-semibold">
          {{ t('admin.candyEvaluation.results') }}
          <span class="ml-1 text-xs font-normal tabular-nums text-gray-500 dark:text-gray-400">
            {{ report.rounds.length }} / {{ report.planned }}
          </span>
        </h4>
        <span class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.candyEvaluation.expandHint') }}</span>
      </div>
      <details
        v-for="row in report.rounds"
        :key="row.number"
        class="group rounded-xl border border-gray-200 dark:border-dark-600"
      >
        <summary class="flex cursor-pointer list-none items-center gap-2 rounded-xl p-3 text-xs hover:bg-gray-50 focus-visible:ring-2 focus-visible:ring-primary-500 dark:hover:bg-dark-700">
          <span class="flex h-6 w-6 shrink-0 items-center justify-center rounded-md bg-gray-100 font-semibold tabular-nums dark:bg-dark-600">
            {{ row.number }}
          </span>
          <span class="min-w-0 flex-1 sm:grid sm:grid-cols-[6rem_8rem_1fr] sm:items-center">
            <span class="mr-2 font-medium">{{ t(`admin.candyEvaluation.mode.${row.kind}`) }}</span>
            <span class="inline-flex items-center gap-1.5 font-medium">
              <span class="h-2 w-2 rounded-full" :class="colors[row.status]" aria-hidden="true"></span>
              {{ row.rate_limit ? t('admin.candyEvaluation.limit.badge') : statusLabel(row.status) }}
            </span>
            <span class="mt-1 block min-w-0 text-gray-600 [overflow-wrap:anywhere] dark:text-gray-300 sm:mt-0">
              <template v-if="row.rate_limit">{{ limitLabel(row.rate_limit) }}</template>
              <template v-else-if="row.error_code">{{ failureMessage(row.error_code) }}</template>
              <template v-else>
                {{ t('admin.candyEvaluation.answer') }} {{ row.answer ?? t('common.unknown') }}
                · {{ t('admin.candyEvaluation.expected') }} {{ row.expected }}
              </template>
            </span>
          </span>
          <span class="shrink-0 tabular-nums text-gray-500 dark:text-gray-400">
            {{ row.elapsed_ms == null ? t('common.unknown') : `${row.elapsed_ms} ms` }}
          </span>
          <Icon name="chevronDown" size="sm" class="shrink-0 transition-transform group-open:rotate-180" aria-hidden="true" />
        </summary>
        <div class="space-y-3 border-t border-gray-100 p-3 leading-6 [overflow-wrap:anywhere] dark:border-dark-700">
          <CandyLimitDetails
            v-if="row.rate_limit && !limitSummarized" :limit="row.rate_limit" hide-label :monitor="monitor"
          />
          <dl class="grid grid-cols-2 gap-3 text-xs sm:grid-cols-3 lg:grid-cols-6">
            <div>
              <dt class="text-gray-600 dark:text-gray-400">{{ t('admin.candyEvaluation.dispatch') }}</dt>
              <dd class="mt-1 font-medium">
                {{ t(row.dispatch_uncertain ? 'admin.candyEvaluation.uncertain' : row.called ? 'admin.candyEvaluation.called' : 'admin.candyEvaluation.notCalled') }}
              </dd>
            </div>
            <div v-for="key in metrics" :key="key">
              <dt class="text-gray-600 dark:text-gray-400">{{ t(`admin.candyEvaluation.observed.${key}`) }}</dt>
              <dd class="mt-1 font-medium">{{ row[key] ?? t('common.unknown') }}</dd>
            </div>
          </dl>
          <div>
            <h5 class="text-xs font-semibold text-gray-600 dark:text-gray-300">
              {{ t('admin.candyEvaluation.question') }} · {{ row.version }}
            </h5>
            <p class="mt-1 whitespace-pre-wrap">{{ row.prompt }}</p>
          </div>
          <p class="font-medium text-primary-700 dark:text-primary-300">
            {{ t('admin.candyEvaluation.solution', { circles: row.circles, stars: row.stars, total: row.expected }) }}
          </p>
          <div v-if="row.output">
            <h5 class="text-xs font-semibold text-gray-600 dark:text-gray-300">{{ t('admin.candyEvaluation.output') }}</h5>
            <pre
              tabindex="0"
              class="mt-1 max-h-64 overflow-y-auto whitespace-pre-wrap break-words rounded-lg bg-gray-50 p-3 font-sans text-sm leading-6 [overflow-wrap:anywhere] dark:bg-dark-900"
            >{{ row.output }}</pre>
          </div>
        </div>
      </details>
    </div>
    <p class="break-all text-xs text-gray-500 dark:text-gray-400">{{ t('admin.candyEvaluation.reportID') }} · {{ report.id }}</p>
  </section>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import { formatDateTime } from '@/utils/format'
import type { CandyReport, CandyStats } from '@/api/admin/candyEvaluation'
import CandyLimitDetails from './CandyLimitDetails.vue'
import { useCandyLimitLabels } from './useCandyLimitLabels'

const props = defineProps<{ report: CandyReport, monitor?: boolean, limitSummarized?: boolean }>()
const { t, te } = useI18n()
const { limitLabel } = useCandyLimitLabels()
const kinds = ['fixed', 'random'] as const
const counts = ['planned', 'calls', 'completed', 'scored'] as const
const verdicts = ['correct', 'incorrect', 'ungradable', 'failed', 'cancelled'] as const
const metrics = ['model', 'effort', 'input_tokens', 'output_tokens', 'reasoning_tokens'] as const
const colors = {
  pending: 'bg-gray-200 dark:bg-dark-600',
  running: 'bg-primary-500',
  correct: 'bg-emerald-500',
  incorrect: 'bg-red-500',
  ungradable: 'bg-amber-500',
  failed: 'bg-violet-500',
  cancelled: 'bg-gray-500'
}

function statusLabel(status: string) {
  return status === 'failed' && props.monitor ? t('admin.candyDesk.failReason') : t(`admin.candyEvaluation.status.${status}`)
}

function accuracy(stats: CandyStats) {
  return stats.accuracy == null ? t('admin.candyEvaluation.noScore') : `${(stats.accuracy * 100).toFixed(2)}%`
}

function failureMessage(code: string) {
  const key = `admin.candyEvaluation.errors.${code}`
  return /^[a-z_]+$/.test(code) && te(key) ? t(key) : t('admin.candyEvaluation.errors.internal_error')
}
</script>
