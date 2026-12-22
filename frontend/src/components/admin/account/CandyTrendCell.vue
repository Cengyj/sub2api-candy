<template>
  <span
    class="inline-flex max-w-full items-center gap-2 whitespace-nowrap align-middle"
    role="img"
    :data-testid="`candy-trend-${accountId}`"
    :aria-label="description"
    :title="summary"
  >
    <span class="candy-rounds" aria-hidden="true">
      <span
        v-for="(point, index) in points"
        :key="index"
        class="rounded-[2.5px]"
        :class="colors[point]"
        :data-round="point"
        :title="point === 'empty' ? undefined : outcomeLabel(point)"
      />
    </span>
    <span
      class="inline-flex h-5 min-w-[3.375rem] shrink-0 items-center justify-center rounded-md px-1 text-[11px] font-semibold tabular-nums leading-none"
      :class="tone"
      aria-hidden="true"
    >{{ rate }}</span>
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { candyTrendSize, type CandyOutcome } from '@/api/admin/candyTrend'
import type { TrendState } from './useCandyTrend'

const props = defineProps<{
  accountId: number
  supported: boolean
  sessionExpired: boolean
  state?: TrendState
}>()
const { t } = useI18n()
type Point = CandyOutcome | 'empty'

const colors: Record<Point, string> = {
  correct: 'h-3 bg-emerald-500 dark:bg-emerald-400',
  incorrect: 'h-3 bg-rose-500 dark:bg-rose-400',
  failed: 'h-3 bg-amber-500 dark:bg-amber-400',
  ungradable: 'h-3 bg-amber-300 dark:bg-amber-200',
  uncertain: 'h-3 bg-amber-300 dark:bg-amber-200',
  unverified: 'h-3 bg-amber-300 dark:bg-amber-200',
  cancelled: 'h-3 bg-slate-400 dark:bg-slate-500',
  running: 'h-3 bg-sky-500 dark:bg-sky-400',
  empty: 'h-[5px] bg-slate-200 dark:bg-slate-700'
}

const rounds = computed(() => {
  const { state } = props
  if (!props.supported || props.sessionExpired || state?.error || state?.loading ||
      state?.item?.account_id !== props.accountId) return []
  return state.item.recent_rounds
})
const points = computed<Point[]>(() => [
  ...Array<Point>(candyTrendSize - rounds.value.length).fill('empty'), ...rounds.value
])
const correct = computed(() => rounds.value.filter(item => item === 'correct').length)
const scored = computed(() => correct.value + rounds.value.filter(item => item === 'incorrect').length)
const rate = computed(() => scored.value ? Math.round(correct.value * 10_000 / scored.value) / 100 + '%' : '—')
const tone = computed(() => {
  if (!scored.value) return 'text-slate-400 dark:text-slate-500'
  if (!correct.value) return 'bg-rose-50 text-rose-700 dark:bg-rose-400/15 dark:text-rose-300'
  if (correct.value === scored.value) return 'bg-emerald-50 text-emerald-700 dark:bg-emerald-400/15 dark:text-emerald-300'
  return 'bg-slate-100 text-slate-700 dark:bg-slate-700/70 dark:text-slate-200'
})

function outcomeLabel(outcome: CandyOutcome) {
  if (outcome === 'uncertain') return t('admin.candyEvaluation.uncertain')
  if (outcome === 'unverified') return t('admin.candyCheck.inconclusive')
  return t('admin.candyEvaluation.status.' + outcome)
}

const summary = computed(() => {
  if (props.sessionExpired || props.state?.error) return t('admin.candyTrend.failed')
  if (!props.supported) return t('admin.candyTrend.unavailable')
  if (!props.state || props.state.loading) return t('common.loading')
  const count = rounds.value.length
  if (!count) return t('admin.candyTrend.empty')
  if (!scored.value) return t('admin.candyTrend.unscored', { count })
  return t('admin.candyTrend.score', { count, correct: correct.value, scored: scored.value, rate: rate.value })
})
const description = computed(() => [summary.value, ...rounds.value.map(outcomeLabel)].join(' · '))
</script>

<style scoped>
.candy-rounds {
  display: grid;
  grid-auto-flow: column;
  grid-auto-columns: minmax(0, 1fr);
  align-items: center;
  width: 87px;
  column-gap: 3px;
}

@media (max-width: 400px) {
  .candy-rounds {
    width: 78px;
    column-gap: 2px;
  }
}
</style>
