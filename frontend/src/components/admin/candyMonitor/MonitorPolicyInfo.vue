<template>
  <details class="policy-info" :data-testid="'monitor-config-' + policy.id">
    <summary>
      <span class="min-w-0 truncate" :title="config.model">{{ config.model }}</span>
      <span v-if="continuous" class="shrink-0">{{ t('admin.candyEvaluation.mode.' + config.mode) }}</span>
      <span class="shrink-0">{{ continuous ? text('every', { count: config.interval_seconds }) : t('admin.candyMonitor.interval', { minutes: config.interval_minutes }) }}</span>
      <span class="ml-auto inline-flex shrink-0 items-center gap-1 font-medium text-primary-700 dark:text-primary-300">
        {{ desk('policyParameters') }}<Icon name="chevronDown" size="xs" aria-hidden="true" />
      </span>
    </summary>
    <div class="parameters" tabindex="0" role="region" :aria-label="desk('policyParameters')">
      <p class="font-medium">{{ config.name }} · #{{ policy.id }} · {{ config.model }} · {{ t('admin.candyEvaluation.effort') }} {{ config.effort }}</p>
      <p v-if="config.group_id">{{ policy.group_name || desk('group') }} #{{ config.group_id }}</p>
      <template v-if="continuous">
        <p>
          <template v-if="config.failure_action !== 'none'">{{ desk('after', { count: config.failure_threshold }) }} · </template>{{ handling }}
        </p>
        <MonitorToggleInfo :policy="policy" :site-on="settings?.enabled" />
      </template>
      <template v-else>
        <p v-if="!config.group_id && config.account_ids.length === 1">{{ policy.targets[0]?.name }} #{{ config.account_ids[0] }}</p>
        <p>{{ desk('legacyScope', { count: config.account_ids.length, days: config.duration_days, budget: config.daily_budget }) }}</p>
        <p v-if="policy.state === 'enabled'">{{ t('admin.candyMonitor.hint.pause') }}</p>
        <template v-else>
          <p>{{ t('admin.candyMonitor.hint.enable') }} {{ t('admin.candyMonitor.costRisk') }}</p>
          <p v-if="settings && !settings.enabled">{{ text('enableSite') }}</p>
        </template>
      </template>
      <p v-if="continuous && lockedPolicy(policy)" class="text-amber-900 dark:text-amber-200">{{ desk('locked') }}</p>
      <p v-if="deletionBlocked(policy)" class="text-amber-900 dark:text-amber-200">{{ desk('deleteProtected') }}</p>
    </div>
  </details>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { MonitorPolicy, MonitorSettings } from '@/api/admin/candyMonitor'
import { Icon } from '@/components/icons'
import { deletionBlocked, lockedPolicy } from './usePolicySignals'
import MonitorToggleInfo from './MonitorToggleInfo.vue'

const props = defineProps<{ policy: MonitorPolicy, settings?: MonitorSettings }>()
const { t } = useI18n()
type Params = Record<string, string | number | undefined>
const desk = (key: string, params: Params = {}) => t('admin.candyDesk.' + key, params)
const text = (key: string, params: Params = {}) => t('admin.candyMonitor.continuous.' + key, params)
const config = computed(() => props.policy.config)
const continuous = computed(() => !!config.value.interval_seconds)
const handling = computed(() => {
  if (config.value.failure_action === 'move') return desk('handlingMove')
  return desk(config.value.failure_action === 'pause' ? 'handlingPause' : 'handlingNone')
})
</script>

<style scoped>
.policy-info { @apply min-w-0 text-xs leading-5 text-gray-600 dark:text-dark-300; }
summary { @apply flex min-h-8 min-w-0 cursor-pointer list-none items-center gap-2 rounded focus-visible:outline-primary-500; }
summary::-webkit-details-marker { display: none; }
details[open] summary svg { transform: rotate(180deg); }
.parameters { @apply mt-1 space-y-1 overflow-y-auto overscroll-contain rounded-lg bg-gray-50 px-3 py-2 dark:bg-dark-800; max-height: min(13rem, 28dvh); overflow-wrap: anywhere; }
@media (max-height: 520px) {
  .parameters { max-height: none; }
}
</style>
