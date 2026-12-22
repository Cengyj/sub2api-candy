<template>
  <div class="target-pane" data-testid="monitor-targets">
    <div class="px-3.5 pb-2 pt-1">
      <MonitorPolicyInfo v-if="!stale" class="mb-2" :policy="policy" :settings="settings" />
      <div class="flex min-w-0 flex-wrap items-center gap-2">
        <label class="relative min-w-0 flex-[1_1_9rem]">
          <Icon name="search" size="sm" class="absolute left-2.5 top-2 text-gray-400" aria-hidden="true" />
          <input
            v-model.trim="term" type="search" class="input h-8 rounded-lg py-1 pl-8 text-[13px]" maxlength="200"
            data-testid="monitor-search-targets" :placeholder="desk('accountScope')" :aria-label="desk('searchAccount')"
          />
        </label>
        <button
          type="button" class="review-button" :class="{ active: onlyAttention }"
          :aria-pressed="onlyAttention" data-testid="monitor-targets-review" @click="onlyAttention = !onlyAttention"
        >
          <Icon :name="draftReview ? 'infoCircle' : 'exclamationCircle'" size="sm" aria-hidden="true" />{{ desk(draftReview ? 'reviewConfig' : 'onlyReview') }} {{ attention }}
        </button>
      </div>
      <p v-if="dynamic" class="mt-2 text-xs leading-[1.125rem] text-gray-500 dark:text-dark-300">{{ desk('liveHint') }}</p>
    </div>
    <MonitorViewport
      v-model:scroll="offset" list="targets" :visible="visible" :filtered="!!term || onlyAttention" :page="page" :total="found.length"
      :empty="desk('emptyScope')" :title="desk('targets')" :hint="dynamic && !term && !onlyAttention ? desk('targetEmpty') : ''"
      @go="go" @reset="reset"
    >
      <table class="monitor-table" :aria-label="desk('targets')">
        <colgroup><col class="who" /><col class="result" /><col /><col class="link" /></colgroup>
        <thead>
          <tr>
            <th scope="col">{{ desk('account') }}</th>
            <th scope="col">{{ desk('lastCheck') }}</th>
            <th scope="col">{{ desk('treatment') }}</th>
            <th scope="col"><span class="sr-only">{{ desk('extra') }}</span></th>
          </tr>
        </thead>
        <tbody v-for="item in items" :key="item.id" :data-testid="'monitor-target-' + item.id">
          <tr :class="{ expanded: expanded.has(item.id) }">
            <td class="account-cell">
              <button
                type="button" class="who-link" :title="item.name" :aria-expanded="expanded.has(item.id)"
                :aria-label="desk('moreAccount', { name: item.name })" @click="toggle(item.id)"
              >
                <span class="user-name">{{ item.name }}</span>
                <span class="id">#{{ item.id }}</span>
              </button>
              <span v-if="!stale && item.waitUntil" class="note tabular-nums [overflow-wrap:normal]">
                {{ t('admin.candyEvaluation.limit.wait') }}
                <time :datetime="item.waitUntil">{{ formatDateTime(item.waitUntil) }}</time>
              </span>
              <span v-if="!stale" class="secondary tabular-nums [overflow-wrap:normal]">{{ desk('plannedNext') }} · {{ item.next }}</span>
            </td>
            <td class="check-cell" :data-label="desk('lastCheck')">
              <template v-if="item.attempt && item.mark">
                <MonitorMark v-bind="item.mark" />
                <span class="secondary">{{ item.origin }}{{ formatDateTime(item.attempt.at) }}</span>
                <span v-if="item.attempt.scored" class="secondary">{{ t('admin.candyMonitor.score', { ...item.attempt }) }}</span>
                <span v-if="item.checkNote" class="note">{{ item.checkNote }}</span>
                <button
                  v-if="item.attempt.run_id" type="button" class="text-link"
                  :data-testid="'monitor-target-run-' + item.id" @click="emit('run', item.attempt.run_id)"
                >{{ desk('runNumber', { id: item.attempt.run_id }) }}</button>
              </template>
              <span v-else class="secondary">{{ desk('firstRun') }}</span>
            </td>
            <td class="decision-cell" :data-label="desk('treatment')">
              <MonitorMark v-if="item.disposition" v-bind="item.disposition" />
              <span v-else class="primary-copy">{{ desk('noAction') }}</span>
              <span v-if="!stale && item.progress" class="secondary">{{ item.progress }}</span>
              <span v-if="!stale && item.syncNote" class="note">{{ item.syncNote }}</span>
              <span v-if="item.policyNote" class="note">{{ item.policyNote }}</span>
              <button
                v-if="item.row.action_id" class="text-link" type="button" :data-testid="'monitor-target-action-' + item.id"
                @click="emit('action', item.row.action_id)"
              >{{ desk('actionNumber', { id: item.row.action_id }) }}</button>
            </td>
            <td class="detail-cell">
              <button
                type="button" class="detail-link" :aria-expanded="expanded.has(item.id)"
                :aria-label="expanded.has(item.id) ? desk('less') : desk('extra')"
                :data-testid="'monitor-expand-' + item.id" @click="toggle(item.id)"
              >
                {{ desk('details') }}<Icon :name="expanded.has(item.id) ? 'chevronUp' : 'chevronDown'" size="xs" aria-hidden="true" />
              </button>
            </td>
          </tr>
          <tr v-if="expanded.has(item.id)" class="more-row" :data-testid="'monitor-expanded-' + item.id">
            <td colspan="4">
              <div class="space-y-2 text-xs leading-5">
                <CandyLimitDetails v-if="item.attempt?.rate_limit" :limit="item.attempt.rate_limit" monitor />
                <div class="flex flex-wrap gap-x-5 gap-y-0.5">
                  <span class="font-semibold">{{ item.name }} · #{{ item.id }}</span>
                  <span>{{ t('admin.candyMonitor.continuous.model') }} · {{ policy.config.model }}</span>
                  <span v-if="item.attempt?.upstream_model">{{ desk('currentModel') }} · {{ item.attempt.upstream_model }}</span>
                  <span v-if="item.attempt">{{ desk('sentCalls', { n: item.attempt.calls, total: item.attempt.planned }) }}</span>
                </div>
                <div class="flex flex-wrap gap-x-5 gap-y-0.5">
                  <span v-if="policy.config.group_id">{{ desk('group') }} · {{ policy.group_name }} #{{ policy.config.group_id }}</span>
                  <span v-if="item.destination">
                    {{ item.actionGroup ? desk('actionDestination') : t('admin.candyMonitor.continuous.target') }} ·
                    <template v-if="item.destination === policy.config.target_group_id && policy.target_group_name">{{ policy.target_group_name }}</template>
                    #{{ item.destination }}
                  </span>
                  <span v-if="item.otherGroups.length">{{ desk('retained') }} · {{ item.otherGroups.map(id => '#' + id).join(' / ') }}</span>
                  <span v-if="!stale && item.row.sync">{{ desk('synced') }} · {{ actionSync(item.row, true) }}</span>
                  <span v-if="item.row.removal_block" class="note">{{ reason(item.row.removal_block) }}</span>
                </div>
                <div class="flex flex-wrap gap-x-5 gap-y-1">
                  <button class="text-link" type="button" :data-testid="'monitor-history-runs-' + item.id" @click="emit('history', item.id, 'runs')">{{ desk('viewRuns') }}</button>
                  <button class="text-link" type="button" :data-testid="'monitor-history-actions-' + item.id" @click="emit('history', item.id, 'actions')">{{ desk('viewActions') }}</button>
                </div>
              </div>
            </td>
          </tr>
        </tbody>
      </table>
    </MonitorViewport>
  </div>
</template>

<script setup lang="ts">
import { computed, toRefs, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import CandyLimitDetails from '@/components/admin/account/CandyLimitDetails.vue'
import { useCandyLimitLabels } from '@/components/admin/account/useCandyLimitLabels'
import type { MonitorPolicy, MonitorSettings } from '@/api/admin/candyMonitor'
import { formatDateTime } from '@/utils/format'
import { useCandyCheckLabels, manuallyManaged } from './checkLabels'
import { useMonitorMessages } from './useMonitor'
import { pageSize } from './useMonitorPage'
import { useEvidenceExpiry } from './useEvidenceExpiry'
import type { TargetPosition } from './useMonitorBoard'
import { hasPendingSync, inControl, otherGroupIDs, usePolicySignals } from './usePolicySignals'
import MonitorMark from './MonitorMark.vue'
import MonitorPolicyInfo from './MonitorPolicyInfo.vue'
import MonitorViewport from './MonitorViewport.vue'

const props = defineProps<{ policy: MonitorPolicy, settings?: MonitorSettings, view: TargetPosition, visible: boolean, stale?: boolean }>()
const emit = defineEmits<{ run: [id: number], action: [id: number], history: [id: number, next: 'runs' | 'actions'] }>()
const { t } = useI18n()
const { reason, briefReason, label, actionSync } = useMonitorMessages()
const { outcome, notice, policyNotice } = useCandyCheckLabels()
const { limitLabel } = useCandyLimitLabels()
const { priority, disposition, targetProgress, draftNeedsReview } = usePolicySignals()
const draftReview = computed(() => draftNeedsReview(props.policy))
const desk = (key: string, args: Record<string, string | number> = {}) => t('admin.candyDesk.' + key, args)
const dynamic = computed(() => !!(props.policy.config.interval_seconds && props.policy.config.group_id))
const { term, onlyAttention, page, offset, expanded } = toRefs(props.view)
const ranked = computed(() => props.policy.targets.map(row => ({ row, rank: priority(row) }))
  .sort((a, b) => a.rank - b.rank || a.row.account_id - b.row.account_id))
const attention = computed(() => ranked.value.filter(item => item.rank < 4).length)
const found = computed(() => {
  const q = term.value.toLocaleLowerCase()
  return ranked.value.filter(({ row, rank }) => {
    if (onlyAttention.value && rank >= 4) return false
    if (!q) return true
    if (/^#?\d+$/.test(q)) return String(row.account_id) === q.replace(/^#/, '')
    return !q.startsWith('#') && row.name.toLocaleLowerCase().includes(q.replace(/^=/, ''))
  })
})
function nextPlan(row: MonitorPolicy['targets'][number]) {
  const site = props.settings
  if (props.policy.state !== 'enabled' || manuallyManaged(row)) return desk('noPlan')
  if (!site) return desk('noSettings')
  if (!site.enabled) return desk('noPlan')
  if (!site.fleet_ready) return desk('awaitFleet')
  return row.next_due ? formatDateTime(row.next_due) : desk('noPlan')
}
const currentRows = computed(() => found.value.slice((page.value - 1) * pageSize, page.value * pageSize))
const expired = useEvidenceExpiry(() => props.visible
  ? currentRows.value.flatMap(({ row }) => [row.last_valid?.expires_at, row.wait_until]) : [])
const items = computed(() => currentRows.value.map(({ row }) => {
  const attempt = row.last_attempt
  const checkNote = attempt?.rate_limit ? limitLabel(attempt.rate_limit) : briefReason(notice(attempt?.reason))
  const policyNote = row.reason === attempt?.reason ? '' : briefReason(policyNotice(row.reason))
  const waiting = props.policy.state === 'enabled' && props.settings?.enabled && props.settings.fleet_ready &&
    !manuallyManaged(row) && row.wait_until && !expired(row.wait_until)
  // Closed actions can point at an earlier destination. They do not
  // describe the current policy or remove an existing membership.
  const actionGroup = inControl(row) && row.control_kind === 'move' ? row.target_group_id : undefined
  const configuredGroup = props.policy.config.failure_action === 'move' ? props.policy.config.target_group_id : undefined
  return {
    row, attempt, actionGroup, id: row.account_id, name: row.name || desk('account'),
    destination: inControl(row) ? actionGroup : configuredGroup,
    // During a global pause the API includes the still-bound source group.
    otherGroups: otherGroupIDs(row, props.policy.config.group_id),
    origin: row.last_attempt_origin ? label(row.last_attempt_origin) + ' · ' : '',
    next: nextPlan(row), waitUntil: waiting ? row.wait_until : undefined,
    mark: attempt && outcome(attempt, row.reason), disposition: disposition(row),
    checkNote, policyNote: policyNote === checkNote ? '' : policyNote,
    syncNote: hasPendingSync(row.sync) ? desk('syncWaiting') + ' · ' + label(row.sync) : '',
    progress: targetProgress(row, props.policy, props.settings, expired(row.last_valid?.expires_at))
  }
}))

function go(number: number) {
  page.value = number
  offset.value = 0
}
function reset() {
  term.value = ''
  onlyAttention.value = false
  go(1)
}
function toggle(id: number) {
  if (expanded.value.has(id)) expanded.value.delete(id)
  else expanded.value.add(id)
}
watch([term, onlyAttention], () => go(1))
watch(() => found.value.length, total => {
  const last = Math.max(1, Math.ceil(total / pageSize))
  if (page.value > last) go(last)
}, { immediate: true })
</script>

<style scoped>
.target-pane { @apply flex min-h-0 min-w-0 flex-1 flex-col; }
.review-button {
  @apply inline-flex min-h-8 items-center gap-1 rounded-lg border border-gray-200 px-2.5 text-xs font-medium text-gray-600 hover:bg-gray-50 dark:border-dark-600 dark:text-dark-300 dark:hover:bg-dark-700;
}
.review-button.active { @apply border-amber-200 bg-amber-50 text-amber-800 dark:border-amber-800 dark:bg-amber-900/30 dark:text-amber-300; }
.monitor-table tr.more-row td, .monitor-table tr.expanded td { @apply bg-primary-50/40 dark:bg-primary-900/10; }
@container monitor-list (max-width: 590px) {
  .monitor-table tbody .account-cell, .monitor-table tbody .more-row td { @apply col-span-2; }
  .monitor-table tbody tr.more-row { @apply pt-0; }
  .monitor-table tbody tr.expanded { @apply border-b-0; }
  .monitor-table .account-cell .secondary { @apply mt-0.5; }
}
</style>
