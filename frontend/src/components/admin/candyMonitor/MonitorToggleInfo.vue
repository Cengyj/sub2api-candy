<template>
  <div class="space-y-1">
    <p v-if="policy.config.group_id">{{ accountType ? t('admin.candyEditor.dynamicType', { type: accountType }) : text('dynamic') }}</p>
    <div v-else data-testid="monitor-confirm-accounts">
      <p>{{ text('accountCount', { count: accounts.length }) }} · {{ accounts.slice(0, 3).join(' / ') }}</p>
      <details v-if="accounts.length > 3">
        <summary class="cursor-pointer font-medium text-primary-700 dark:text-primary-300">
          {{ t('admin.candyEditor.remainingAccounts', { count: accounts.length - 3 }, accounts.length - 3) }}
        </summary>
        <ul><li v-for="name in accounts.slice(3)" :key="name">{{ name }}</li></ul>
      </details>
    </div>
    <template v-if="policy.config.failure_action !== 'none'">
      <p v-if="policy.config.failure_action === 'move'">
        {{ text('target') }} · {{ policy.target_group_name }} #{{ policy.config.target_group_id }} · {{ text('moveHint') }}
      </p>
      <p v-else>{{ text('pauseHint') }}</p>
      <p>{{ text('technical') }} {{ recoveryHint(policy.config.recovery_mode) }}</p>
    </template>
    <div :id="'monitor-impact-' + policy.id" class="space-y-1 border-t border-slate-200 pt-1 dark:border-dark-600">
      <template v-if="activate">
        <p v-if="siteOn === undefined" class="font-medium text-amber-800 dark:text-amber-300">{{ text('settingsUnavailable') }}</p>
        <p v-else :class="{ 'font-medium text-amber-800 dark:text-amber-300': !siteOn }">{{ text(siteOn ? 'background' : 'enableSite') }}</p>
        <p>{{ t('admin.candyEditor.risk') }} {{ t('admin.candyEditor.priority') }}</p>
        <p v-if="outstanding" class="text-amber-800 dark:text-amber-300">
          {{ t('admin.candyEditor.resumeChecks', { count: outstanding }) }}
        </p>
      </template>
      <p v-else>{{ t('admin.candyDesk.pausedHint') }}</p>
    </div>
  </div>
</template>

<script lang="ts">
import type { MonitorPolicy } from '@/api/admin/candyMonitor'

export function pendingRetests(policy: MonitorPolicy) {
  return policy.targets.filter(target =>
    target.membership === 'removed' && (target.control_kind === 'pause' || target.control_kind === 'move')
  ).length
}
</script>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { useMonitorMessages } from './useMonitor'

const props = defineProps<{ policy: MonitorPolicy, siteOn: boolean | undefined }>()
const { t } = useI18n()
const { recoveryHint } = useMonitorMessages()
const activate = computed(() => props.policy.state !== 'enabled')
const accounts = computed(() => {
  const policy = props.policy
  if (policy.config.group_id) return []
  // Retest targets outside the configured scope are described separately.
  const names = new Map(policy.targets.map(row => [row.account_id, row.name]))
  return policy.config.account_ids.map(id => [names.get(id), '#' + id].filter(Boolean).join(' '))
})
const outstanding = computed(() => pendingRetests(props.policy))
const accountType = computed(() => {
  const type = props.policy.config.account_type
  return type === 'oauth' ? 'OAuth' : type === 'apikey' ? 'API Key' : ''
})
const text = (key: string, args: Record<string, number | undefined> = {}) => t('admin.candyMonitor.continuous.' + key, args)
</script>
