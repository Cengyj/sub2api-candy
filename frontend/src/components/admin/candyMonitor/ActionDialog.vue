<template>
  <MonitorDialog
    :show="!!id && !expired" placement="right" width="wide"
    :title="(op ? t('admin.candyMonitor.op.' + op) : t('admin.candyMonitor.actionDetails')) + (id ? ' #' + id : '')"
    :error="message || (outdated ? t('admin.candyMonitor.error.expired') : '')" :writing="writing"
    @close="emit('close')"
  >
    <p v-if="busy && !writing && (!action || op)" role="status" class="py-4 text-gray-500 dark:text-gray-400">{{ t('common.loading') }}</p>
    <template v-else-if="action">
      <header class="flex flex-wrap items-start justify-between gap-3">
        <div class="min-w-0 flex-1 basis-48">
          <h3 class="text-base font-semibold">
            {{ action.account_name || t('admin.candyMonitor.account', { id: action.account_id }) }}
            <span v-if="action.account_name" class="ml-1 text-xs font-normal text-gray-500 dark:text-gray-400">#{{ action.account_id }}</span>
          </h3>
          <p class="mt-1 flex flex-wrap gap-x-2 gap-y-1 text-xs leading-5 text-gray-600 dark:text-gray-300">
            <span v-if="action.policy_name">{{ action.policy_name }} #{{ action.policy_id }}</span>
            <span v-if="!redacted && action.policy_deleted">{{ t('admin.candyDetail.policyDeleted') }}</span>
            <span v-else-if="!redacted && !stale && action.policy_state">{{ t('admin.candyDetail.policyState', { state: label(action.policy_state) }) }}</span>
            <span>{{ t('admin.candyDetail.actionVersion', { version: action.version }) }}</span>
            <time v-if="!op && updatedAt" :datetime="new Date(updatedAt).toISOString()" data-testid="monitor-action-read">
              {{ t('admin.candyDesk.readAt', { time: formatDateTime(new Date(updatedAt)) }) }}
            </time>
          </p>
        </div>
        <span v-if="!stale || action.state === 'restored' || action.state === 'taken_over'" class="inline-flex items-center gap-1.5 rounded-md px-2.5 py-1 font-medium" :class="stateColor[action.state]" data-testid="monitor-action-state">
          <Icon :name="stateIcon[action.state]" size="sm" aria-hidden="true" />
          {{ membership({ ...action, membership: action.state }) }}
        </span>
      </header>
      <p v-if="stale && (!op || !message)" role="status" class="text-amber-800 dark:text-amber-300">{{ t('admin.candyDesk.stale') }}</p>

      <div v-if="op" role="alert" class="flex items-start gap-2 border-l-2 border-amber-500 bg-amber-50 p-3 leading-6 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200">
        <Icon name="exclamationTriangle" class="mt-1 shrink-0" size="sm" aria-hidden="true" />
        <div class="min-w-0 space-y-2">
          <p>{{ t(action.control_kind ? 'admin.candyMonitor.continuous.takeOver' : 'admin.candyMonitor.hint.' + op) }}</p>
          <template v-if="op === 'authorize-retest' && retest">
            <p class="font-medium">
              {{ retest.config.model }} · {{ retest.config.effort }} · {{ t('admin.candyMonitor.rounds', { count: retest.config.rounds }) }}
            </p>
            <p class="text-xs">
              {{ t('admin.candyMonitor.interval', { minutes: retest.config.interval_minutes }) }} · {{ t('admin.candyMonitor.callsLimit', { count: retest.config.daily_budget }) }}
              <template v-if="settings"> · {{ t('admin.candyMonitor.settings.accountLimit', { count: settings.account_budget }) }}</template>
            </p>
            <p v-if="retest.expires_at" class="text-xs">{{ t('admin.candyMonitor.validUntil') }} · {{ formatDateTime(retest.expires_at) }}</p>
            <p>{{ t('admin.candyMonitor.costRisk') }}</p>
          </template>
          <p v-if="preview" class="text-xs">{{ t('admin.candyMonitor.preview.expires') }} · {{ formatDateTime(preview.expires_at) }}</p>
        </div>
      </div>

      <div v-if="!stale && (action.state === 'conflict' || notice(action.reason))" class="space-y-1 border-l-2 border-amber-500 pl-3 leading-6 text-amber-800 dark:text-amber-300">
        <p v-if="action.state === 'conflict'" class="font-medium">{{ t('admin.candyMonitor.conflict') }}</p>
        <p v-if="notice(action.reason)">{{ reason(action.reason) }}</p>
      </div>

      <section class="space-y-3 border-t border-gray-200 pt-4 dark:border-dark-700">
        <h4 class="font-semibold">
          {{ t('admin.candyDetail.scope') }}
          <span v-if="action.control_kind && action.state !== 'removed'" class="font-normal">
            · {{ t(action.control_kind === 'move' ? 'admin.candyMonitor.continuous.move' : 'admin.candyMonitor.continuous.pause') }}
          </span>
        </h4>
        <div class="space-y-1">
          <p v-if="!stale && action.control_kind === 'pause' && action.state === 'removed'">{{ t('admin.candyMonitor.continuous.pauseHint') }}</p>
          <p v-if="action.group_id" class="flex flex-wrap items-center gap-2">
            <span>
              <span v-if="action.group_name" class="sr-only">{{ t('admin.candyMonitor.editor.source') }} </span>
              {{ action.group_name ? action.group_name + ' #' + action.group_id : t('admin.candyMonitor.group', { id: action.group_id }) }}
            </span>
            <template v-if="action.control_kind === 'move' && action.target_group_id">
              <Icon name="arrowRight" size="sm" class="shrink-0 text-gray-500 dark:text-gray-400" aria-hidden="true" />
              <span>
                <span v-if="action.target_group_name" class="sr-only">{{ t('admin.candyMonitor.continuous.target') }} </span>
                {{ action.target_group_name || t('admin.candyMonitor.continuous.target') }} #{{ action.target_group_id }}
              </span>
            </template>
          </p>
          <p v-if="action.control_kind === 'move' && !redacted" class="text-xs leading-5 text-gray-600 dark:text-gray-300" data-testid="monitor-move-origin">
            {{ t(action.target_added === true ? 'admin.candyDetail.addedDestination' : action.target_added === false ? 'admin.candyDetail.existingDestination' : 'admin.candyDetail.unknownDestination') }}
            <template v-if="retestState === 'active' && action.target_added != null">
              {{ t(action.target_added ? 'admin.candyDetail.removeAdded' : 'admin.candyDetail.keepExisting') }}
            </template>
          </p>
        </div>
        <dl class="grid gap-x-4 gap-y-3 sm:grid-cols-2">
          <div v-for="item in fields" :key="item.key" class="min-w-0">
            <dt class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.candyMonitor.' + item.key) }}</dt>
            <dd class="mt-1 leading-5 tabular-nums">{{ item.value || '—' }}</dd>
          </div>
        </dl>
      </section>

      <section v-if="action.state === 'removed' && !action.policy_deleted" class="space-y-2 border-t border-gray-200 pt-4 dark:border-dark-700">
        <h4 class="font-semibold">{{ t('admin.candyDetail.recovery') }}</h4>
        <p v-if="stale" class="font-medium text-amber-800 dark:text-amber-300">{{ t('admin.candyDesk.controlHold') }}</p>
        <template v-else-if="action.control_kind">
          <template v-if="retestState === 'active'">
            <div class="flex flex-wrap items-center gap-3" data-testid="monitor-retest-progress">
              <span class="font-medium">{{ retestProgress(action.streak, action.recovery_mode) }}</span>
              <progress
                v-if="requiredPasses > 3" :value="action.streak" :max="requiredPasses"
                aria-hidden="true" class="h-1.5 w-28 overflow-hidden rounded-full accent-emerald-500"
              />
              <div v-else aria-hidden="true" class="flex gap-1">
                <span v-for="n in requiredPasses" :key="n" class="h-1.5 w-8 rounded-full" :class="n <= action.streak ? 'bg-emerald-500' : 'bg-gray-200 dark:bg-dark-600'" />
              </div>
            </div>
            <p class="text-xs leading-5 text-gray-600 dark:text-gray-300">{{ recoveryHint(action.recovery_mode) }}</p>
          </template>
          <p v-else-if="retestState === 'manual'" class="leading-6">{{ recoveryHint(action.recovery_mode) }}</p>
          <p v-else-if="retestState === 'expired'" role="status" class="text-gray-600 dark:text-gray-300">{{ t('admin.candyDesk.countExpired') }}</p>
          <template v-else-if="retestState === 'paused'">
            <p class="font-medium">{{ t('admin.candyDesk.restoreWait') }}</p>
            <p class="text-xs leading-5 text-gray-600 dark:text-gray-300">{{ t('admin.candyDetail.policyStopped') }}</p>
          </template>
          <p v-else class="font-medium text-amber-800 dark:text-amber-300">{{ t('admin.candyDesk.controlHold') }}</p>
        </template>
        <template v-else>
          <p>{{ label(action.decision || 'none') }} · {{ t('admin.candyMonitor.streak', { count: action.streak }) }}</p>
          <p class="text-xs leading-5 text-gray-600 dark:text-gray-300">{{ t('admin.candyMonitor.recoveryRule') }}</p>
          <p v-if="action.sync !== 'synced'" class="text-amber-800 dark:text-amber-300">{{ t('admin.candyMonitor.waitSync') }}</p>
          <p v-else-if="!action.can_restore" class="text-gray-600 dark:text-gray-300">{{ t('admin.candyMonitor.restoreBlocked') }}</p>
        </template>
        <p v-if="!settings" class="text-gray-600 dark:text-gray-300">{{ t('admin.candyMonitor.continuous.settingsUnavailable') }}</p>
        <p v-else-if="!settings.enabled">{{ t('admin.candyMonitor.siteOff') }}</p>
        <p v-else-if="!settings.fleet_ready" class="text-amber-800 dark:text-amber-300">{{ t('admin.candyMonitor.settings.fleetPending') }}</p>
      </section>

      <section v-if="!op && !redacted" class="space-y-3 border-t border-gray-200 pt-4 dark:border-dark-700">
        <h4 class="font-semibold">{{ t('admin.candyMonitor.evidence') }}</h4>
        <div v-for="section in evidence" :key="section.key" class="space-y-1.5">
          <p class="text-xs text-gray-600 dark:text-gray-300">{{ t('admin.candyDetail.' + section.key) }}</p>
          <div v-if="section.ids.length" class="flex flex-wrap gap-1.5" :data-testid="'monitor-' + section.key">
            <button
              v-for="run in section.ids" :key="run" type="button"
              class="inline-flex min-h-8 items-center gap-1 rounded-md bg-primary-50 px-2 py-1 text-sm font-medium text-primary-700 hover:bg-primary-100 focus-visible:ring-2 focus-visible:ring-primary-500 dark:bg-primary-900/20 dark:text-primary-300 dark:hover:bg-primary-900/40"
              :disabled="busy" :data-testid="'monitor-evidence-' + run" @click="openRun(run)"
            >
              <Icon name="document" size="sm" aria-hidden="true" />{{ t('admin.candyMonitor.runDetails') }} #{{ run }}
            </button>
          </div>
          <p v-else class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t('admin.candyDetail.evidenceUnavailable') }}</p>
          <p
            v-if="section.key === 'triggerEvidence' && section.ids.length && action.trigger_evidence_incomplete"
            data-testid="monitor-incomplete-evidence" class="text-xs text-amber-800 dark:text-amber-300"
          >{{ t('admin.candyDetail.incompleteEvidence') }}</p>
        </div>
      </section>

      <section v-if="action.events?.length && !op && !redacted" class="space-y-3 border-t border-gray-200 pt-4 dark:border-dark-700">
        <h4 class="font-semibold">{{ t('admin.candyMonitor.events') }}</h4>
        <ol class="ml-1.5 space-y-3 border-l border-gray-200 pl-4 dark:border-dark-600">
          <li v-for="(event, index) in action.events" :key="index" class="relative leading-5">
            <span aria-hidden="true" class="absolute -left-[21px] top-1.5 h-2 w-2 rounded-full bg-gray-300 ring-2 ring-white dark:bg-dark-500 dark:ring-dark-800" />
            <div class="flex flex-wrap items-baseline justify-between gap-x-3">
              <span>{{ event.kind === 'removed' ? membership({ ...action, membership: 'removed' }) : label(event.kind) }}</span>
              <time class="text-xs tabular-nums text-gray-500 dark:text-gray-400" :datetime="event.at">{{ formatDateTime(event.at) }}</time>
            </div>
            <p v-if="event.reason" class="text-xs text-gray-600 dark:text-gray-300">{{ reason(event.reason) }}</p>
          </li>
        </ol>
      </section>
    </template>
    <template #footer>
      <template v-if="op">
        <button type="button" class="btn btn-secondary" :disabled="writing" @click="load">{{ t(stale ? 'admin.candyDesk.backRefresh' : 'common.back') }}</button>
        <button type="button" class="btn" :class="op === 'take-over' ? 'btn-danger' : 'btn-primary'" :disabled="!canSubmit" data-testid="monitor-action-confirm" @click="submit">
          {{ t(writing ? 'common.processing' : 'admin.candyMonitor.confirm.' + op) }}
        </button>
      </template>
      <template v-else>
        <button type="button" class="btn btn-secondary" :disabled="busy" data-testid="monitor-action-refresh" @click="load">
          <Icon name="refresh" size="sm" :class="{ 'animate-spin': busy }" aria-hidden="true" />{{ t('common.refresh') }}
        </button>
        <template v-if="action && !busy && !message && !stale">
          <button
            v-for="key in available" :key="key" type="button" class="btn"
            :class="key === 'restore' ? 'btn-primary' : key === 'take-over' ? 'btn-danger' : 'btn-secondary'"
            :data-testid="'monitor-' + key" @click="choose(key)"
          >{{ t('admin.candyMonitor.op.' + key) }}</button>
        </template>
      </template>
    </template>
  </MonitorDialog>
  <TotpStepUpDialog :controller="stepUp" />
</template>

<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { candyMonitorAPI as api, monitorOperationID, type MonitorAction, type MonitorActionOp, type MonitorActionPreview, type MonitorPolicy, type MonitorSettings } from '@/api/admin/candyMonitor'
import { Icon } from '@/components/icons'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { formatDateTime } from '@/utils/format'
import MonitorDialog from './MonitorDialog.vue'
import { recoveryThreshold, useMonitorMessages } from './useMonitor'
import { useDetailRefresh } from './useDetailRefresh'
import { groupIDs } from './policy'
import { useCandyCheckLabels } from './checkLabels'
import { hasPendingSync, recoveryState } from './usePolicySignals'

const props = defineProps<{ id?: number, settings?: MonitorSettings, covered?: boolean }>()
const emit = defineEmits<{ close: [], changed: [op: MonitorActionOp], run: [id: number], 'refresh-site': [], observed: [row: MonitorAction, previous?: MonitorAction] }>()
const { t } = useI18n()
const { reason, label, actionSync, recoveryHint, retestProgress } = useMonitorMessages()
const { membership, notice } = useCandyCheckLabels()
const original = shallowRef<MonitorAction>()
const retest = shallowRef<MonitorPolicy>()
const op = ref<MonitorActionOp>()
const preview = shallowRef<MonitorActionPreview>()
const action = computed(() => preview.value?.action || original.value)
const requiredPasses = computed(() => recoveryThreshold(action.value?.recovery_mode))
const { request, clear, message, failure, busy, writing, expired, current, stepUp, refresh, stale, now, updatedAt } = useDetailRefresh<MonitorAction>({
  id: () => props.id,
  covered: () => !!props.covered,
  revalidateOnShow: true,
  locked: () => !!op.value,
  interval: () => {
    const row = original.value
    // A preview has its own authoritative expiry and version.
    if (!row || preview.value) return 0
    return row.state === 'removed' || row.state === 'conflict' || hasPendingSync(row.sync) ||
      row.projection === 'pending' || row.projection === 'timeout' ? 15000 : 0
  },
  read: (id, signal) => {
    if (original.value) emit('refresh-site')
    return api.action(id, signal)
  },
  apply: (row, id) => {
    const last = original.value
    if (row.id !== id || (last && (last.account_id !== row.account_id || last.group_id !== row.group_id ||
        last.control_kind !== row.control_kind || last.target_group_id !== row.target_group_id ||
        last.policy_id !== row.policy_id || last.version > row.version))) throw { status: 409 }
    original.value = row
    emit('observed', row, last)
  }
})
const validUntil = (until?: string) => !!until && Date.parse(until) > now.value
const requiresPreview = computed(() => ['authorize-retest', 'authorize-restore', 'restore', 'take-over'].includes(op.value || ''))
const outdated = computed(() => preview.value && !validUntil(preview.value.expires_at))
const available = computed(() => {
  const row = action.value
  const site = props.settings
  const ops: MonitorActionOp[] = []
  if (!row) return ops
  if (row.state === 'conflict') return ['take-over'] as MonitorActionOp[]
  if (row.control_kind) return row.state === 'removed' ? ['take-over'] as MonitorActionOp[] : ops
  if (['pending', 'snapshot', 'failed', 'sync_pending', 'sync_failed', 'retry', 'timeout'].includes(row.sync)) ops.push('retry-sync')
  if (row.state !== 'removed') return ops
  ops.push('take-over')
  if (validUntil(row.retest_until)) ops.push('revoke-retest')
  else if (site?.enabled && site.fleet_ready && row.sync === 'synced') ops.push('authorize-retest')
  if (validUntil(row.auto_restore_until)) ops.push('revoke-restore')
  else if (row.sync === 'synced' && site?.enabled && site.fleet_ready && site.allow_auto_restore && site.mode === 'standard' && site.guard_ready &&
    validUntil(row.retest_until)) ops.push('authorize-restore')
  if (row.sync === 'synced' && row.can_restore && site?.mode === 'standard') ops.push('restore')
  return ops
})
const canSubmit = computed(() => !!op.value && !message.value && !busy.value && !stale.value && available.value.includes(op.value) &&
  (!requiresPreview.value || (!!preview.value?.preview_id && !outdated.value)))
const redacted = computed(() => action.value?.state === 'conflict' && !action.value.policy_name)
const stateIcon = { removed: 'shield', conflict: 'exclamationTriangle', taken_over: 'user', restored: 'checkCircle' } as const
const stateColor = {
  removed: 'bg-primary-50 text-primary-700 dark:bg-primary-900/25 dark:text-primary-300',
  conflict: 'bg-amber-50 text-amber-900 dark:bg-amber-900/25 dark:text-amber-200',
  taken_over: 'bg-gray-100 text-gray-700 dark:bg-dark-700 dark:text-gray-200',
  restored: 'bg-emerald-50 text-emerald-700 dark:bg-emerald-900/25 dark:text-emerald-300'
}
const retestState = computed(() => {
  if (stale.value || outdated.value) return 'review'
  const until = action.value?.streak_expires_at
  return recoveryState(action.value, props.settings, !!until && !(Date.parse(until) > now.value))
})
const fields = computed(() => {
  const row = action.value
  if (!row) return []
  return [
    { key: row.control_kind ? 'continuous.appliedAt' : 'removed', value: formatDateTime(row.removed_at) },
    ...(row.state === 'restored' ? [{ key: 'restored', value: formatDateTime(row.restored_at) }] : []),
    ...(row.control_kind === 'pause' ? [] : [
      { key: 'original', value: t('admin.candyMonitor.priority', { n: row.original_priority }) + ' · ' + formatDateTime(row.original_created_at) }
    ]),
    { key: 'groupsAfterAction', value: groupIDs(row.retained_group_ids) },
    ...(!stale.value ? [{ key: 'current', value: groupIDs(row.current_group_ids) }] : []),
    ...(!row.control_kind && row.state === 'removed' ? [
      { key: 'retestUntil', value: formatDateTime(row.retest_until) || t('admin.candyMonitor.notAuthorized') },
      { key: 'autoUntil', value: formatDateTime(row.auto_restore_until) || t('admin.candyMonitor.settings.manual') }
    ] : []),
    ...(!stale.value ? [{ key: 'sync', value: actionSync(row) }] : []),
    ...(!stale.value && row.control_kind && row.projection ? [{
      key: 'continuous.projection',
      value: ['confirmed', 'timeout', 'pending', 'superseded'].includes(row.projection)
        ? t('admin.candyMonitor.continuous.projectionStatus.' + row.projection) : t('common.unknown')
    }] : [])
  ]
})

function evidenceIDs(values?: number[]) {
  if (!Array.isArray(values) || values.some(id => !Number.isSafeInteger(id) || id < 1) || new Set(values).size !== values.length) return []
  return values
}
const evidence = computed(() => {
  const row = action.value
  if (!row || redacted.value) return []
  const trigger = evidenceIDs(row.evidence_run_ids)
  const sections = [{ key: 'triggerEvidence', ids: trigger }]
  // A recovery chain has its own membership, timing and retention checks.
  // Never fill missing links from the original failure evidence or nearby runs.
  if (row.control_kind && (row.state === 'restored' || (retestState.value === 'active' && row.streak > 0))) {
    const ids = evidenceIDs(row.recovery_run_ids)
    const count = row.state === 'restored' ? requiredPasses.value : row.streak
    const valid = ids.length === count && !ids.some(id => trigger.includes(id))
    sections.push({ key: 'recoveryEvidence', ids: valid ? ids : [] })
  }
  return sections
})
function openRun(id: number) {
  if (!op.value && !busy.value && !props.covered && current() && evidence.value.some(section => section.ids.includes(id))) emit('run', id)
}

function load() {
  if (writing.value || props.covered) return
  clear()
  preview.value = op.value = retest.value = undefined
  refresh()
}
watch(() => props.id, () => {
  clear()
  original.value = preview.value = op.value = retest.value = undefined
  refresh()
}, { immediate: true })
watch(failure, code => {
  if (['forbidden', 'compliance', 'missing'].includes(code) || (code === 'conflict' && !op.value)) {
    original.value = preview.value = op.value = retest.value = undefined
  }
})

function choose(key: MonitorActionOp) {
  const item = original.value
  if (!item || busy.value || op.value || props.covered || stale.value || message.value || !current() || !available.value.includes(key)) return
  op.value = key
  if (!requiresPreview.value) return
  request(async signal => {
    const data = await api.previewAction(item.id, signal)
    const row = data.action
    if (!data.preview_id || row.id !== item.id || row.version !== item.version || row.account_id !== item.account_id ||
        row.group_id !== item.group_id || row.policy_id !== item.policy_id || row.control_kind !== item.control_kind ||
        row.target_group_id !== item.target_group_id || row.state !== item.state ||
        (item.target_added != null && row.target_added !== item.target_added)) throw { status: 409 }
    const plan = key === 'authorize-retest' && !signal.aborted ? await api.policy(item.policy_id, signal) : undefined
    if (plan && (plan.config.interval_seconds || plan.state !== 'enabled' || plan.id !== item.policy_id || plan.config.group_id !== row.group_id ||
        plan.config.account_ids.length !== 1 || plan.config.account_ids[0] !== row.account_id || !plan.config.accept_unknown_cost)) throw { status: 409 }
    return { data, plan }
  }, ({ data, plan }) => {
    preview.value = data
    retest.value = plan
  })
}
function submit() {
  const item = action.value
  const key = op.value
  const snapshot = preview.value
  if (!item || !key || !canSubmit.value) return
  const operation = monitorOperationID()
  request(() => {
    if (!available.value.includes(key)) throw { status: 409 }
    if (snapshot && Date.parse(snapshot.expires_at) <= Date.now()) throw { status: 409 }
    if (key === 'authorize-restore' && (!item.retest_until || Date.parse(item.retest_until) <= Date.now())) throw { status: 409 }
    if (key === 'authorize-retest' && (!retest.value || (retest.value.expires_at && Date.parse(retest.value.expires_at) <= Date.now()))) {
      throw { status: 409 }
    }
    return api.actionOp(item, key, snapshot?.preview_id, operation)
  }, () => emit('changed', key), true)
}
</script>
