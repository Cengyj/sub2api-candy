<template>
  <section class="space-y-3">
    <div class="rounded-xl border border-gray-200 p-4 dark:border-dark-600">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <h4 class="font-semibold">{{ config.name }}</h4>
        <span class="badge badge-primary">{{ config.group_id ? t('admin.candyMonitor.group', { id: config.group_id }) : t('admin.candyMonitor.noGroup') }}</span>
      </div>
      <p class="mt-1 text-sm">{{ config.model }} · {{ config.effort }} · {{ t('admin.candyEvaluation.mode.' + config.mode) }} · {{ t('admin.candyMonitor.rounds', { count: config.rounds }) }}</p>
      <p class="mt-1 text-xs leading-5 text-gray-600 dark:text-gray-400">
        {{ t('admin.candyMonitor.schedule', { interval: config.interval_minutes, window: config.window_minutes, days: config.duration_days }) }}
        · {{ hour(config.start_hour) }}–{{ hour(config.end_hour) }} {{ config.timezone }}
        · {{ t('admin.candyMonitor.callsLimit', { count: config.daily_budget }) }}
      </p>
      <p class="mt-1 text-xs text-gray-600 dark:text-gray-400">{{ t(config.accept_unknown_cost ? 'admin.candyMonitor.costAccepted' : 'admin.candyMonitor.costMissing') }}</p>
    </div>
    <template v-if="preview">
      <dl class="grid grid-cols-2 gap-3 rounded-xl bg-gray-50 p-3 text-xs text-gray-600 dark:bg-dark-900 dark:text-gray-400 sm:grid-cols-4">
        <div v-for="item in metrics" :key="item.key">
          <dt>{{ t('admin.candyMonitor.preview.' + item.key) }}</dt>
          <dd class="mt-1 text-lg font-semibold tabular-nums text-gray-900 dark:text-white">{{ item.value }}</dd>
        </div>
      </dl>
      <div class="space-y-1 text-xs leading-5 text-gray-600 dark:text-gray-300">
        <p>{{ t('admin.candyMonitor.preview.upper', { count: config.rounds * targets.length }) }}</p>
        <p v-if="preview.planned_24h > preview.available_24h" class="text-amber-800 dark:text-amber-300">
          {{ t('admin.candyMonitor.preview.shortfall', { count: preview.planned_24h - preview.available_24h }) }}
        </p>
        <p v-if="preview.earliest_decision">{{ t('admin.candyMonitor.preview.earliest') }} · {{ formatDateTime(preview.earliest_decision) }}</p>
        <p>{{ t('admin.candyMonitor.preview.expires') }} · {{ formatDateTime(preview.expires_at) }}</p>
      </div>
      <p v-if="activationIssue(preview)" role="alert" class="font-medium text-amber-800 dark:text-amber-300">
        {{ t('admin.candyMonitor.' + activationIssue(preview)) }}
      </p>
      <div v-if="warnings.length" class="space-y-1 rounded-xl bg-amber-50 p-3 text-xs leading-5 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200">
        <p v-for="code in warnings" :key="code">{{ reason(code) }}</p>
      </div>
    </template>
    <div class="flex flex-wrap items-center justify-between gap-2">
      <h4 class="font-semibold">{{ t('admin.candyMonitor.preview.targets', { count: targets.length }) }}</h4>
      <span class="text-xs text-gray-600 dark:text-gray-400">{{ t('admin.candyMonitor.localTime', { timezone }) }}</span>
    </div>
    <ul class="divide-y divide-gray-100 rounded-xl border border-gray-200 dark:divide-dark-700 dark:border-dark-600">
      <li v-for="target in targets" :key="target.account_id" class="space-y-2 p-3 text-xs leading-5">
        <div class="flex flex-wrap items-center justify-between gap-2">
          <span class="text-sm font-medium">{{ target.name }} <span class="text-xs text-gray-500 dark:text-gray-400">#{{ target.account_id }}</span></span>
          <span v-if="preview" class="badge" :class="target.eligible ? 'badge-success' : 'badge-warning'">
            {{ t(target.eligible ? 'admin.candyMonitor.preview.eligible' : 'admin.candyMonitor.preview.unavailable') }}
          </span>
          <span v-else class="badge badge-gray">{{ label(target.decision || 'none') }} · {{ t('admin.candyMonitor.streak', { count: target.streak || 0 }) }}</span>
        </div>
        <div class="flex flex-wrap gap-x-4 text-gray-600 dark:text-gray-300">
          <span>{{ t('admin.candyEvaluation.upstream') }} · {{ target.upstream_model || t('common.unknown') }}</span>
          <span v-if="config.group_id">{{ t('admin.candyMonitor.retained') }} · {{ groupIDs(target.remaining_group_ids) }}</span>
          <span v-if="preview && config.group_id">{{ alternativesLabel(target) }}</span>
          <span v-if="target.next_due">{{ t('admin.candyMonitor.next') }} · {{ formatDateTime(target.next_due) }}</span>
          <span v-if="target.membership">{{ t('admin.candyMonitor.membership') }} · {{ label(target.membership) }}</span>
          <span v-if="target.sync">{{ t('admin.candyMonitor.sync') }} · {{ label(target.sync) }}</span>
        </div>
        <dl v-if="!preview" class="grid gap-2 sm:grid-cols-2">
          <div v-for="key in recent" :key="key" class="rounded-lg bg-gray-50 p-2 dark:bg-dark-900">
            <dt class="text-gray-600 dark:text-gray-400">{{ t('admin.candyMonitor.' + key) }}</dt>
            <dd v-if="target[key] && (key !== 'last_valid' || trustedSample(target[key]))">
              {{ formatDateTime(target[key].at) }} · {{ label(target[key].status) }}
              <span class="font-semibold">{{ target[key].scored ? target[key].correct + ' / ' + target[key].scored : t('admin.candyEvaluation.noScore') }}</span>
              <p v-if="target[key].dispatch_uncertain" class="text-amber-800 dark:text-amber-300">{{ t('admin.candyEvaluation.uncertain') }} {{ target[key].dispatch_uncertain }}</p>
              <CandyLimitDetails v-if="target[key].rate_limit" :limit="target[key].rate_limit" monitor />
              <p v-else-if="target[key].reason">{{ reason(target[key].reason) }}</p>
              <p v-if="target[key].expires_at && target[key].reason !== 'rate_limited'">
                {{ t(Date.parse(target[key].expires_at) <= now ? 'admin.candyMonitor.state.expired' : 'admin.candyMonitor.validUntil') }} · {{ formatDateTime(target[key].expires_at) }}
              </p>
              <button v-if="target[key].run_id" type="button" class="font-medium text-primary-700 underline dark:text-primary-300" @click="emit('run', target[key].run_id)">
                {{ t('admin.candyMonitor.runDetails') }} #{{ target[key].run_id }}
              </button>
            </dd>
            <dd v-else>—</dd>
          </div>
        </dl>
        <p v-if="target.reason && (preview || target.reason !== target.last_attempt?.reason)" class="text-amber-800 dark:text-amber-300">{{ reason(capacityReason(target.reason)) }}</p>
        <p v-if="target.removal_block && target.removal_block !== target.reason" class="text-amber-800 dark:text-amber-300">
          {{ t('admin.candyMonitor.removalBlock') }} · {{ reason(removalReason(target.removal_block)) }}
        </p>
      </li>
    </ul>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useTimestamp } from '@vueuse/core'
import type { MonitorConfig, MonitorTarget, MonitorPreview } from '@/api/admin/candyMonitor'
import { formatDateTime } from '@/utils/format'
import CandyLimitDetails from '@/components/admin/account/CandyLimitDetails.vue'
import { trustedSample } from './checkLabels'
import { useMonitorMessages } from './useMonitor'
import { activationIssue, groupIDs } from './policy'

const props = defineProps<{ config: MonitorConfig, targets: MonitorTarget[], preview?: MonitorPreview }>()
const emit = defineEmits<{ run: [id: number] }>()
const { t } = useI18n()
const { label, reason } = useMonitorMessages()
const recent = ['last_attempt', 'last_valid'] as const
const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone
const now = useTimestamp({ interval: 30000 })
const hour = (h: number) => String(h).padStart(2, '0') + ':00'
function capacityReason(code: string) {
  if (code !== 'account_busy') return code
  const warnings = props.preview?.warnings || []
  if (warnings.includes('fleet_unconfirmed')) {
    return warnings.includes('disabled') ? 'capacity_needs_setup' : 'capacity_needs_fleet'
  }
  return warnings.includes('disabled') ? 'capacity_needs_site' : code
}

function alternativesLabel(target: MonitorTarget) {
  // A capacity check can stop before it examines any alternatives.
  if ([target.reason, target.removal_block].some(code => code === 'account_busy' || code === 'capacity_unverified')) {
    return t('admin.candyMonitor.preview.alternativesUnknown')
  }
  return t('admin.candyMonitor.preview.alternatives', { count: target.alternatives })
}

function removalReason(code?: string) {
  if (code === 'disabled') return 'removal_disabled'
  // A group can still be waiting on synchronization after fleet confirmation.
  if (code === 'fleet_unconfirmed' && !props.preview?.warnings?.includes(code)) return 'guard_unavailable'
  return capacityReason(code || '')
}
const warnings = computed(() => {
  const codes = props.preview?.warnings || []
  return [...new Set([...codes.filter(code => code !== 'unknown_cost' || !props.config.accept_unknown_cost).map(capacityReason),
    removalReason(props.preview?.removal_block)].filter(Boolean))]
})
const metrics = computed(() => [
  { key: 'coverage', value: props.preview?.eligible + ' / ' + props.targets.length },
  { key: 'planned', value: props.preview?.planned_24h },
  { key: 'available', value: props.preview?.available_24h },
  { key: 'week', value: props.preview?.estimated_7d }
])
</script>
