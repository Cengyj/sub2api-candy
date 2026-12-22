<template>
  <table class="monitor-table record-table" :class="{ 'run-history': list === 'runs' }" :aria-label="t('admin.candyMonitor.tabs.' + list)">
    <colgroup>
      <col class="when" /><col class="who" /><col class="result" /><col /><col class="link" />
    </colgroup>
    <thead>
      <tr>
        <th scope="col">{{ desk(list === 'runs' ? 'schedule' : 'performed') }}</th>
        <th scope="col">{{ list === 'runs' ? t('admin.candyDetail.checkedAccount') : desk('planAndAccount') }}</th>
        <th scope="col">{{ desk(list === 'runs' ? 'runResult' : 'effects') }}</th>
        <th scope="col">{{ list === 'runs' ? t('admin.candyDetail.accountAction') : desk('followup') }}</th>
        <th scope="col"><span class="sr-only">{{ desk('details') }}</span></th>
      </tr>
    </thead>
    <tbody v-for="item in rows" :key="item.id">
      <tr :class="{ open: expanded.has(item.id) }" :data-testid="'monitor-' + list + '-row-' + item.id">
        <td class="time-cell">
          <time v-if="item.day" :datetime="item.at" :title="formatDateTime(item.at)">
            <strong>{{ eventTime(item.at) }}</strong>
            <span class="secondary">{{ item.day }}</span>
          </time>
          <span v-else>—</span>
        </td>
        <td class="account-cell">
          <button
            type="button" class="who-link" :title="item.fullName"
            :aria-expanded="expanded.has(item.id)" :data-testid="'monitor-' + list + '-account-' + item.id"
            :aria-label="desk('moreAccount', { name: item.fullName })" @click="emit('toggle', item.id)"
          >
            <span class="user-name">{{ item.account_name || desk('account') }}</span>
            <span class="id">
              #{{ item.account_id }}<Icon :name="expanded.has(item.id) ? 'chevronUp' : 'chevronDown'" size="xs" class="text-gray-400" aria-hidden="true" />
            </span>
          </button>
          <span v-if="item.policy_deleted" class="secondary archived" :title="item.policy_name">
            <span v-if="item.policy_name" class="truncate">{{ item.policy_name }}</span>
            <span class="shrink-0">{{ t('admin.candyDetail.policyDeleted') }}</span>
          </span>
          <button
            v-else-if="item.policy_name && item.policy_id" type="button" class="policy-link" :title="item.policy_name + ' · #' + item.policy_id"
            @click="emit('select', item.policy_id)"
          ><span class="truncate">{{ item.policy_name }}</span> <span class="id">#{{ item.policy_id }}</span></button>
        </td>
        <template v-if="item.kind === 'run'">
          <td class="check-cell" :data-label="desk('runResult')">
            <template v-if="item.ratio">
              <MonitorMark :tone="item.mark.tone" :text="item.ratio" :hint="item.score" aria-hidden="true" />
              <span class="sr-only">{{ item.score }}</span>
              <span class="secondary">{{ item.mark.text }}</span>
            </template>
            <MonitorMark v-else v-bind="item.mark" />
            <span v-if="item.warning" class="note" :class="{ truncate: !item.result?.rate_limit }" :title="item.warning">{{ item.shortWarning }}</span>
            <span v-else-if="!item.ratio && item.score" class="secondary tabular-nums">{{ item.score }}</span>
          </td>
          <td class="decision-cell" :data-label="t('admin.candyDetail.accountAction')">
            <button
              v-if="item.linked" type="button" class="linked-action"
              :title="item.linked.title" :aria-label="item.linked.title"
              :data-testid="'monitor-linked-action-' + item.id" @click="emit('action', item.linked.id)"
            >
              <MonitorMark v-if="item.linked.mark" v-bind="item.linked.mark" />
              <span v-else>{{ item.linked.title }}</span>
              <Icon name="link" size="xs" class="shrink-0" aria-hidden="true" />
            </button>
            <span v-else class="unlinked-action">{{ t('admin.candyDetail.noLinkedAction') }}</span>
            <span v-if="item.linked?.warning" class="note">{{ item.linked.warning }}</span>
          </td>
        </template>
        <template v-else>
          <td class="check-cell" :data-label="desk('effects')">
            <MonitorMark :tone="actionTone(item.state)" :text="membership({ ...item, membership: item.state })" />
            <span class="secondary truncate" :title="item.scope">{{ item.scope }}</span>
            <span v-if="item.warning" class="note truncate" :title="item.warning">{{ item.warning }}</span>
          </td>
          <td class="decision-cell" :data-label="desk('followup')">
            <span v-if="item.recovery" class="recovery">
              <span>{{ item.recovery }}</span>
              <progress
                v-if="item.requiredPasses > 3" :value="item.streak" :max="item.requiredPasses"
                aria-hidden="true" class="h-1 w-12 shrink-0 overflow-hidden rounded-full accent-primary-500"
              />
              <span v-else-if="item.requiredPasses" class="inline-flex gap-0.5" aria-hidden="true">
                <i
                  v-for="n in item.requiredPasses" :key="n" class="h-1 w-2 rounded-full"
                  :class="item.streak >= n ? 'bg-primary-500' : 'bg-gray-200 dark:bg-dark-600'"
                />
              </span>
            </span>
            <time v-if="item.restored_at" class="primary-copy tabular-nums" :datetime="item.restored_at" :title="formatDateTime(item.restored_at)">
              {{ desk('endedAt', { time: recoveryTime(item.at, item.restored_at) }) }}
            </time>
            <span v-if="!item.control_kind && item.state === 'removed'" class="primary-copy">{{ label(item.decision) }} · {{ t('admin.candyMonitor.streak', { count: item.streak }) }}</span>
            <span v-if="!item.cacheWarning || item.syncWarning" :class="item.syncWarning ? 'note' : 'secondary'">
              {{ item.syncWarning || actionSync(item, true) }}
            </span>
            <span v-if="item.cacheWarning" class="note" :title="item.projectionText">{{ item.cacheWarning }}</span>
          </td>
        </template>
        <td class="detail-cell">
          <button
            type="button" class="detail-link" :data-testid="'monitor-' + item.kind + '-' + item.id"
            :aria-label="t('admin.candyMonitor.' + item.kind + 'Details') + ' #' + item.id"
            @click="open(item.kind, item.id)"
          >{{ desk('details') }}<Icon name="arrowRight" size="xs" aria-hidden="true" /></button>
        </td>
      </tr>
      <tr v-if="expanded.has(item.id)" class="record-context" :data-testid="'monitor-' + list + '-context-' + item.id">
        <td colspan="5">
          <div class="flex flex-wrap items-start justify-between gap-x-3 gap-y-1.5">
            <div class="min-w-0 flex-1 basis-80 space-y-1 text-xs leading-[1.125rem]">
              <p>
                <strong>{{ item.fullName }}</strong>
                <span v-if="item.policy_name"> · {{ item.policy_name }} #{{ item.policy_id }}</span>
                <span v-if="item.group_id"> · {{ desk('group') }} {{ item.group_name }} #{{ item.group_id }}</span>
              </p>
              <template v-if="item.kind === 'run'">
                <p>
                  {{ desk('runNumber', { id: item.id }) }} · {{ label(item.origin) }} · {{ label(item.status) }}
                  <span v-if="item.linked"> · {{ t('admin.candyDetail.actionRef', { id: item.linked.id }) }}</span>
                </p>
                <p v-if="item.result">
                  {{ desk('evidenceScope') }} · {{ item.result.model }}
                  <template v-if="item.result.upstream_model && item.result.upstream_model !== item.result.model"> → {{ item.result.upstream_model }}</template>
                  · {{ item.result.effort }} · {{ desk('sentCalls', { n: item.result.calls, total: item.result.planned }) }}
                  <span v-if="item.score"> · {{ item.score }}</span>
                </p>
                <p v-if="hasRecordedDecision(item)">{{ decision(item, true) }}</p>
                <p v-if="manualRetest(item)">{{ t('admin.candyDetail.manualRun') }}</p>
                <p v-else-if="item.countExpired">{{ desk('countExpired') }}</p>
                <p v-else-if="!item.policy_deleted && item.origin !== 'once' && item.status === 'completed'">{{ decision(item, false) }}</p>
              </template>
              <template v-else>
                <p>
                  {{ desk('actionNumber', { id: item.id }) }} · {{ item.scope }}
                  <time v-if="item.restored_at" :datetime="item.restored_at"> · {{ desk('endedAt', { time: formatDateTime(item.restored_at) }) }}</time>
                </p>
                <p>
                  {{ desk('synced') }} · {{ actionSync(item, true) }}
                  <span v-if="item.projectionText"> · {{ item.projectionText }}</span>
                </p>
              </template>
              <CandyLimitDetails v-if="item.kind === 'run' && item.result?.rate_limit" :limit="item.result.rate_limit" monitor />
              <p v-else-if="item.warning" class="note">{{ item.warning }}</p>
              <p v-if="item.target" class="flex flex-wrap items-center gap-2 text-xs">
                {{ desk('accountNow') }}
                <MonitorMark v-if="item.target.mark" v-bind="item.target.mark" />
                <span v-else>{{ desk('lastEmpty') }}</span>
                <span v-if="item.target.action">{{ item.target.action.text }}</span>
                <span v-if="item.target.progress">{{ item.target.progress }}</span>
                <button v-if="item.target.actionId" class="text-link" type="button" @click="emit('action', item.target.actionId)">
                  {{ desk('actionNumber', { id: item.target.actionId }) }}
                </button>
              </p>
            </div>
            <button class="text-link" type="button" @click="emit('account', item.account_id)">{{ desk('filterByAccount') }}</button>
          </div>
        </td>
      </tr>
    </tbody>
  </table>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { MonitorAction, MonitorRun, MonitorSettings, MonitorPolicy } from '@/api/admin/candyMonitor'
import { Icon } from '@/components/icons'
import CandyLimitDetails from '@/components/admin/account/CandyLimitDetails.vue'
import { useCandyLimitLabels } from '@/components/admin/account/useCandyLimitLabels'
import { formatDateOnly, formatDateTime } from '@/utils/format'
import { useCandyCheckLabels } from './checkLabels'
import { manualRetest, recoveryThreshold, useMonitorMessages } from './useMonitor'
import { actionTone, recoveryState, hasPendingSync, eventTime, eventDate, usePolicySignals } from './usePolicySignals'
import { hasRecordedDecision } from './RunDialog.vue'
import MonitorMark from './MonitorMark.vue'
import { useEvidenceExpiry } from './useEvidenceExpiry'

const props = defineProps<{
  list: 'actions' | 'runs', runs: MonitorRun[], actions: MonitorAction[], settings?: MonitorSettings,
  expanded: Set<number>, policy?: MonitorPolicy
}>()
const emit = defineEmits<{ run: [id: number], action: [id: number], select: [id: number], account: [id: number], toggle: [id: number] }>()
const { t } = useI18n()
const desk = (key: string, args: Record<string, string | number> = {}) => t('admin.candyDesk.' + key, args)
const { recovery, disposition, targetProgress } = usePolicySignals()
const { label, decision, reason, briefReason, actionSync } = useMonitorMessages()
const { outcome, notice, membership } = useCandyCheckLabels()
const { limitLabel, limitSource } = useCandyLimitLabels()
const expired = useEvidenceExpiry(() => {
  const records = props.list === 'runs' ? props.runs : props.actions
  const dates = props.list === 'actions' ? props.actions.map(row => row.streak_expires_at) : []
  for (const row of records) {
    if (!props.expanded.has(row.id)) continue
    if ('origin' in row) dates.push(row.result?.expires_at)
    dates.push(currentAccount(row)?.last_valid?.expires_at)
  }
  return dates
})

function result(row: MonitorRun) {
  // Completion is a lifecycle state, not a score. When no report exists,
  // never manufacture a failure or a pass from a terminal status.
  if (row.result && row.result.status === row.status) return outcome(row.result, row.reason)
  if (row.status === 'completed') return { tone: 'warning', text: desk('rejected') } as const
  if (row.status === 'failed') return { tone: 'warning', text: desk('failReason') } as const
  const live = ['pending', 'running', 'cancelling'].includes(row.status)
  return { tone: live ? 'active' : 'neutral', text: label(row.status) } as const
}
function name(row: MonitorAction | MonitorRun) {
  return (row.account_name || desk('account')) + ' #' + row.account_id
}
function recoveryTime(start: string, end: string) {
  if (new Date(start).toDateString() === new Date(end).toDateString()) return eventTime(end)
  return eventDate(end) + ' ' + formatDateTime(end, { hour: '2-digit', minute: '2-digit', hour12: false })
}
function syncWarning(sync?: string) {
  if (!sync || !hasPendingSync(sync)) return ''
  return sync === 'pending' || sync === 'snapshot' ? desk('syncWaiting') : label(sync)
}
// Only a verified link represents the action associated with this run. The
// account's current restriction may have come from an entirely different run.
function linkedAction(row: MonitorRun) {
  if (!row.action_id || !Number.isSafeInteger(row.action_id) || row.action_id < 1) return
  const mark = row.action_state && {
    tone: actionTone(row.action_state),
    text: membership({ membership: row.action_state, control_kind: row.action_control_kind })
  }
  const ref = t('admin.candyDetail.actionRef', { id: row.action_id })
  return {
    id: row.action_id, mark, title: mark ? ref + ' · ' + mark.text : ref,
    warning: syncWarning(row.action_sync)
  }
}
function scope(row: MonitorAction) {
  if (row.control_kind === 'pause') return desk(row.state === 'removed' ? 'pauseScope' : 'scheduledPause')
  if (row.control_kind !== 'move') return desk('legacy') + ' · ' + label('removed')
  if (!row.target_group_id) return desk('handlingMove')
  const from = row.group_id ? '#' + row.group_id : desk('handlingMove')
  const to = row.target_group_name ? row.target_group_name + ' #' + row.target_group_id : '#' + row.target_group_id
  return from + ' → ' + to
}
function currentAccount(row: MonitorRun | MonitorAction) {
  const policy = props.policy
  if (row.policy_deleted || !policy || policy.id !== row.policy_id || !row.policy_name || !props.expanded.has(row.id)) return
  return policy.targets.find(item => item.account_id === row.account_id)
}
function target(row: MonitorRun | MonitorAction) {
  const match = currentAccount(row)
  if (!match || !props.policy) return
  return {
    mark: match.last_attempt && outcome(match.last_attempt, match.reason),
    action: disposition(match), actionId: match.action_id,
    progress: targetProgress(match, props.policy, props.settings, expired(match.last_valid?.expires_at))
  }
}
const rows = computed(() => {
  if (props.list === 'runs') return props.runs.map(row => {
    const mark = result(row)
    // Partial scores can arrive before the verdict. Keep the lifecycle
    // status or technical issue first until a trusted score is available.
    const ratio = row.result && (mark.tone === 'passed' || mark.tone === 'wrong')
      ? row.result.correct + ' / ' + row.result.scored : ''
    const code = notice(row.result?.reason) || notice(row.reason)
    const limit = row.result?.rate_limit
    const shortWarning = limit ? limitLabel(limit) : ['timeout', 'transport_error', 'rate_limited', 'upstream_error'].includes(code)
      ? t('admin.candyDetail.runWarning.' + code) : briefReason(code)
    return {
      ...row, kind: 'run' as const, at: row.scheduled_for, day: formatDateOnly(row.scheduled_for),
      mark, ratio, fullName: name(row), target: target(row),
      countExpired: !row.policy_deleted && row.origin !== 'once' && row.status === 'completed' &&
        (row.streak > 0 || row.decision !== 'none') && expired(row.result?.expires_at),
      warning: limit ? shortWarning + ' · ' + limitSource(limit) : reason(code), shortWarning, linked: linkedAction(row),
      score: row.result?.scored && row.result.status === row.status ? t('admin.candyMonitor.score', { ...row.result }) : ''
    }
  })
  return props.actions.map(row => {
    const progress = recoveryState(row, props.settings, expired(row.streak_expires_at))
    return {
      ...row, kind: 'action' as const, at: row.removed_at, day: eventDate(row.removed_at),
      fullName: name(row), target: target(row),
      warning: row.state === 'taken_over' && row.reason === 'manual_override' ? '' : reason(notice(row.reason)),
      scope: scope(row), syncWarning: syncWarning(row.sync),
      projectionText: row.projection && t('admin.candyMonitor.continuous.projectionStatus.' + row.projection),
      cacheWarning: row.projection === 'pending' || row.projection === 'timeout'
        ? t('admin.candyDetail.cacheWarning.' + row.projection) : '',
      recovery: recovery(row, progress), requiredPasses: progress === 'active' ? recoveryThreshold(row.recovery_mode) : 0
    }
  })
})
function open(kind: 'run' | 'action', id: number) {
  if (kind === 'run') emit('run', id)
  else emit('action', id)
}
</script>
