<template>
  <MonitorDialog
    :show="!!id && !expired" :title="title" placement="right" width="extra-wide"
    :error="message" :writing="writing" @close="emit('close')"
  >
    <p v-if="busy && !run" role="status" class="py-4 text-gray-500 dark:text-gray-400">{{ t('common.loading') }}</p>
    <template v-if="run">
      <header class="flex flex-wrap items-start justify-between gap-3">
        <div class="min-w-0 flex-1 basis-48">
          <h3 class="text-base font-semibold">
            {{ run.account_name || t('admin.candyMonitor.account', { id: run.account_id }) }}
            <span v-if="run.account_name" class="ml-1 text-xs font-normal text-gray-500 dark:text-gray-400">#{{ run.account_id }}</span>
          </h3>
          <p class="mt-1 flex flex-wrap gap-x-2 gap-y-1 text-xs leading-5 text-gray-600 dark:text-gray-300">
            <span>{{ label(run.origin) }}</span>
            <span>{{ run.policy_name || t('admin.candyDetail.policy') }} #{{ run.policy_id }}</span>
            <span v-if="run.policy_deleted">{{ t('admin.candyDetail.policyDeleted') }}</span>
            <span v-if="run.policy_version">{{ t('admin.candyMonitor.version', { version: run.policy_version }) }}</span>
            <span v-if="run.group_id">{{ run.group_name ? run.group_name + ' #' + run.group_id : t('admin.candyMonitor.group', { id: run.group_id }) }}</span>
          </p>
        </div>
        <span
          class="inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 text-sm font-medium"
          :class="tones[verdict.tone]" data-testid="monitor-run-verdict" role="status"
        >
          <Icon :name="icons[verdict.tone]" size="sm" aria-hidden="true" />{{ verdict.text }}
        </span>
      </header>

      <p v-if="confirming" role="alert" class="flex items-start gap-2 border-l-2 border-red-500 bg-red-50 p-3 leading-6 text-red-800 dark:bg-red-900/20 dark:text-red-200">
        <Icon name="exclamationTriangle" class="mt-1 shrink-0" size="sm" aria-hidden="true" />
        {{ t('admin.candyMonitor.cancelHint') }}
      </p>

      <dl class="grid grid-cols-2 gap-x-4 gap-y-3 border-y border-gray-200 py-4 tabular-nums dark:border-dark-700 sm:grid-cols-3">
        <div>
          <dt class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.candyMonitor.scheduled') }}</dt>
          <dd class="mt-1"><time :datetime="run.scheduled_for">{{ formatDateTime(run.scheduled_for) || '—' }}</time></dd>
        </div>
        <div>
          <dt class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.candyMonitor.finished') }}</dt>
          <dd class="mt-1">
            <time v-if="run.finished_at" :datetime="run.finished_at">{{ formatDateTime(run.finished_at) || '—' }}</time>
            <span v-else>{{ active && !stale ? label(run.status) : '—' }}</span>
          </dd>
        </div>
        <div v-if="run.interval_seconds">
          <dt class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.candyMonitor.editor.interval') }}</dt>
          <dd class="mt-1">{{ t('admin.candyMonitor.continuous.every', { count: run.interval_seconds }) }}</dd>
        </div>
        <div v-else>
          <dt class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.candyDetail.taskState') }}</dt>
          <dd class="mt-1">{{ active && stale ? t('common.unknown') : label(run.status) }}</dd>
        </div>
      </dl>

      <p v-if="stale" role="status" class="text-amber-800 dark:text-amber-300">{{ t('admin.candyDesk.stale') }}</p>
      <div v-if="active || warning || run.origin === 'once'" class="space-y-1 leading-6">
        <CandyLimitDetails v-if="run.result?.rate_limit" :limit="run.result.rate_limit" monitor />
        <p v-else-if="warning" class="flex items-start gap-2 text-amber-800 dark:text-amber-300">
          <Icon name="infoCircle" class="mt-1 shrink-0" size="sm" aria-hidden="true" />{{ reason(warning) }}
        </p>
        <p v-if="active && !stale" class="text-gray-600 dark:text-gray-300">{{ t('admin.candyMonitor.background') }}</p>
        <p v-if="run.origin === 'once'" class="text-gray-600 dark:text-gray-300">{{ t('admin.candyMonitor.trial') }}</p>
      </div>

      <section v-if="showAssessment" class="space-y-2" data-testid="monitor-run-decisions">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <h4 class="font-semibold">{{ t('admin.candyDetail.assessment') }}</h4>
          <span v-if="run.action_id" class="text-xs text-gray-600 dark:text-gray-300">{{ t('admin.candyDetail.actionRef', { id: run.action_id }) }}</span>
        </div>
        <div class="flex flex-wrap gap-x-6 gap-y-1 leading-6">
          <span v-if="manualRetest(run)" class="font-medium">{{ t('admin.candyDetail.manualRun') }}</span>
          <span v-else-if="hasRecordedDecision(run)" class="font-medium">{{ decision(run, true) }}</span>
          <span v-else-if="run.status === 'completed'" class="text-gray-600 dark:text-gray-300">{{ t('admin.candyDetail.noRecorded') }}</span>
          <span v-if="showCurrent" data-testid="monitor-run-current">{{ decision(run, false) }}</span>
        </div>
        <div class="space-y-1 text-xs leading-5 text-gray-500 dark:text-gray-400">
          <p v-if="hasRecordedDecision(run)">{{ t(run.interval_seconds ? 'admin.candyMonitor.continuous.recordedHint' : 'admin.candyMonitor.recordedHint') }}</p>
          <p v-if="evidenceWindow">{{ t(evidenceExpired ? 'admin.candyDetail.streakExpired' : 'admin.candyDetail.evidenceWindow') }} · {{ formatDateTime(evidenceWindow) || '—' }}</p>
        </div>
      </section>

      <section v-if="run.report" class="border-t border-gray-200 pt-4 dark:border-dark-700">
        <CandyEvaluationReport :key="run.report.id" :report="run.report" monitor :limit-summarized="!!run.result?.rate_limit" />
      </section>
      <section v-else class="space-y-2 border-t border-gray-200 pt-4 dark:border-dark-700">
        <template v-if="run.result">
          <h4 class="font-semibold">
            {{ run.result.model }}<template v-if="run.result.upstream_model && run.result.upstream_model !== run.result.model"> → {{ run.result.upstream_model }}</template>
            <span class="ml-1 text-xs font-normal text-gray-500 dark:text-gray-400">{{ run.result.effort }}</span>
            <span v-if="run.interval_seconds && run.result.mode" class="ml-1 text-xs font-normal text-gray-500 dark:text-gray-400">
              {{ t('admin.candyEvaluation.mode.' + run.result.mode) }}
            </span>
          </h4>
          <p class="flex flex-wrap gap-x-4 gap-y-1 leading-6 tabular-nums">
            <span>{{ t('admin.candyEvaluation.calls') }} {{ run.result.calls }} / {{ run.result.planned }}</span>
            <span>{{ run.result.scored ? t('admin.candyMonitor.score', { correct: run.result.correct, scored: run.result.scored }) : t('admin.candyEvaluation.noScore') }}</span>
            <span v-if="run.result.failed">{{ t('admin.candyDesk.failReason') }} {{ run.result.failed }}</span>
            <span v-if="run.result.ungradable">{{ t('admin.candyEvaluation.status.ungradable') }} {{ run.result.ungradable }}</span>
            <span v-if="run.result.cancelled">{{ t('admin.candyEvaluation.status.cancelled') }} {{ run.result.cancelled }}</span>
            <span v-if="run.result.dispatch_uncertain">{{ t('admin.candyEvaluation.uncertain') }} {{ run.result.dispatch_uncertain }}</span>
          </p>
          <p v-if="run.result.dispatch_uncertain" class="text-xs text-amber-800 dark:text-amber-300">{{ t('admin.candyEvaluation.uncertainHint') }}</p>
        </template>
        <p v-if="!active || !stale" class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t(active ? 'admin.candyDetail.waitReport' : 'admin.candyMonitor.noReport') }}</p>
      </section>
    </template>
    <template #footer>
      <nav v-if="(previousId || nextId) && !confirming" class="mr-auto flex items-center gap-2" :aria-label="t('admin.candyDetail.browse')">
        <button type="button" class="btn btn-secondary" :disabled="!canNavigate(previousId)" data-testid="monitor-run-previous" @click="navigate(previousId)">
          <Icon name="chevronLeft" size="sm" aria-hidden="true" />{{ t('admin.candyDetail.previous') }}
        </button>
        <button type="button" class="btn btn-secondary" :disabled="!canNavigate(nextId)" data-testid="monitor-run-next" @click="navigate(nextId)">
          {{ t('admin.candyDetail.next') }}<Icon name="chevronRight" size="sm" aria-hidden="true" />
        </button>
      </nav>
      <button v-if="confirming" type="button" class="btn btn-secondary" :disabled="busy" data-testid="monitor-run-back" @click="back">{{ t(stale ? 'admin.candyDesk.backRefresh' : 'common.back') }}</button>
      <button v-else type="button" class="btn btn-secondary" :disabled="busy" data-testid="monitor-run-refresh" @click="refresh">
        <Icon name="refresh" size="sm" :class="{ 'animate-spin': busy }" aria-hidden="true" />{{ t('common.refresh') }}
      </button>
      <button
        v-if="active && run?.status !== 'cancelling' && !message && (!stale || confirming)" class="btn btn-danger" type="button" :disabled="busy || stale"
        data-testid="monitor-run-cancel" @click="cancel"
      >
        {{ t(confirming ? 'admin.candyMonitor.confirmCancel' : 'admin.candyMonitor.cancel') }}
      </button>
    </template>
  </MonitorDialog>
  <TotpStepUpDialog :controller="stepUp" />
</template>

<script lang="ts">
import type { MonitorRun } from '@/api/admin/candyMonitor'
import { recoveryThreshold } from '@/api/admin/candyRecovery'

// These fields describe the run as completed. Never infer them from the
// reason code, the current projection, or an action's membership state.
export function hasRecordedDecision(row: MonitorRun) {
  const count = row.recorded_streak
  if (row.status !== 'completed' || row.origin === 'once' || count == null || !Number.isInteger(count)) return false
  const threshold = row.origin === 'retest' ? recoveryThreshold(row.recovery_mode) :
    row.interval_seconds ? row.failure_threshold : 3
  if (!threshold || !Number.isInteger(threshold) || threshold < 1 || threshold > 100) return false
  if (row.recorded_decision === 'none') return count >= 0 && (count < threshold ||
    (!!row.interval_seconds && row.origin === 'scheduled' && count === threshold))
  return count === threshold && (
    (row.origin === 'scheduled' && row.recorded_decision === 'suggest_removal') ||
    (row.origin === 'retest' && row.recorded_decision === 'suggest_restore')
  )
}
</script>

<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { candyMonitorAPI as api, monitorOperationID } from '@/api/admin/candyMonitor'
import { checkContinuation } from '@/api/admin/candyEvaluationValidation'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import CandyEvaluationReport from '@/components/admin/account/CandyEvaluationReport.vue'
import CandyLimitDetails from '@/components/admin/account/CandyLimitDetails.vue'
import { Icon } from '@/components/icons'
import { formatDateTime } from '@/utils/format'
import MonitorDialog from './MonitorDialog.vue'
import { manualRetest, useMonitorMessages } from './useMonitor'
import { useDetailRefresh } from './useDetailRefresh'
import { useCandyCheckLabels } from './checkLabels'

const props = defineProps<{ id?: number, previousId?: number, nextId?: number }>()
const emit = defineEmits<{ close: [], changed: [], navigate: [id: number], expired: [row: MonitorRun], observed: [row: MonitorRun, previous?: MonitorRun] }>()
const { t } = useI18n()
const { reason, label, decision } = useMonitorMessages()
const { notice, outcome } = useCandyCheckLabels()
const run = shallowRef<MonitorRun>()
const confirming = ref(false)
const active = computed(() => ['running', 'pending', 'queued', 'cancelling'].includes(run.value?.status || ''))
const { request, clear, message, failure, busy, writing, expired, current, stepUp, refresh, stale, now } = useDetailRefresh<MonitorRun>({
  id: () => props.id,
  locked: () => confirming.value,
  interval: pollInterval,
  read: (id, signal) => api.run(id, signal),
  apply: acceptRun
})
const evidenceExpired = computed(() => {
  const until = run.value?.result?.expires_at
  return !!until && !(Date.parse(until) > now.value)
})
watch(evidenceExpired, (value, previous) => {
  if (value && !previous && run.value?.origin !== 'once' && run.value?.finished_at) emit('expired', run.value)
})
function pollInterval(): number {
  if (active.value) return 5000
  const row = run.value
  // A completed report is historical. Its live recommendation can still be
  // reset by a newer run, a policy edit or a revoked authorization.
  return row?.status === 'completed' && row.origin !== 'once' && !row.policy_deleted && !manualRetest(row) &&
    (row.streak > 0 || row.decision !== 'none') &&
    !evidenceExpired.value ? 15000 : 0
}
const title = computed(() => t(confirming.value ? 'admin.candyMonitor.confirmCancel' : 'admin.candyMonitor.runDetails') + (props.id ? ' #' + props.id : ''))
const warning = computed(() => notice(run.value?.result?.reason) || notice(run.value?.reason))
const showCurrent = computed(() => run.value && !stale.value && !evidenceExpired.value &&
  !run.value.policy_deleted && !manualRetest(run.value) && warning.value !== 'rate_limited')
const evidenceWindow = computed(() => run.value && !run.value.policy_deleted && !manualRetest(run.value) &&
  warning.value !== 'rate_limited' ? run.value.result?.expires_at : undefined)
const showAssessment = computed(() => {
  const row = run.value
  return row && row.origin !== 'once' && !active.value &&
    (row.status === 'completed' || row.action_id || manualRetest(row) || showCurrent.value || evidenceWindow.value)
})
const icons = { active: 'clock', neutral: 'infoCircle', wrong: 'xCircle', warning: 'exclamationTriangle', passed: 'checkCircle' } as const
const tones = {
  active: 'bg-primary-50 text-primary-700 dark:bg-primary-900/25 dark:text-primary-300',
  neutral: 'bg-gray-100 text-gray-700 dark:bg-dark-700 dark:text-gray-200',
  wrong: 'bg-red-50 text-red-700 dark:bg-red-900/25 dark:text-red-300',
  warning: 'bg-amber-50 text-amber-900 dark:bg-amber-900/25 dark:text-amber-200',
  passed: 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/25 dark:text-emerald-300'
}
const verdict = computed(() => {
  const row = run.value
  if (active.value && stale.value) return { tone: 'neutral' as const, text: t('common.unknown') }
  if (row?.result && row.result.status === row.status) return outcome(row.result, row.reason)
  if (row?.status === 'completed') return { tone: 'warning' as const, text: t('admin.candyCheck.inconclusive') }
  if (active.value) return { tone: 'active' as const, text: label(row?.status) }
  if (row?.status === 'failed') return { tone: 'warning' as const, text: label(row.status) }
  return { tone: 'neutral' as const, text: label(row?.status) }
})
function canNavigate(id?: number): id is number {
  return !!id && Number.isSafeInteger(id) && id > 0 && id !== props.id && !expired.value && !writing.value && !confirming.value
}
function navigate(id?: number) {
  if (canNavigate(id) && current()) emit('navigate', id)
}

function acceptRun(row: MonitorRun, id: number) {
  const last = run.value
  if (row.id !== id || (last && (last.account_id !== row.account_id || last.policy_id !== row.policy_id ||
      last.group_id !== row.group_id || last.origin !== row.origin || last.scheduled_for !== row.scheduled_for ||
      last.policy_version !== row.policy_version))) throw { status: 409 }
  if (row.report && last?.report) checkContinuation(last.report, row.report)
  run.value = row
  emit('observed', row, last)
}
watch(() => props.id, () => {
  clear()
  run.value = undefined
  confirming.value = false
  refresh()
}, { immediate: true })
watch(failure, code => {
  if (code && ['forbidden', 'compliance', 'missing', 'conflict'].includes(code)) run.value = undefined
  if (code) confirming.value = false
})

function back() {
  if (busy.value) return
  confirming.value = false
  if (stale.value) refresh()
}

async function cancel() {
  const id = props.id
  if (!id || !active.value || busy.value || message.value || stale.value) return
  if (!confirming.value) {
    confirming.value = true
    return
  }
  const operation = monitorOperationID()
  await request(() => api.cancel(id, operation), () => {
    confirming.value = false
    emit('changed')
  }, true)
  if (!confirming.value && !failure.value && props.id === id) refresh()
}
</script>
