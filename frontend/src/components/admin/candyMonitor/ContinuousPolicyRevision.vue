<template>
  <div data-testid="monitor-server-revision">
    <p class="font-medium">{{ editText('changed', { name: config.name, version: latest.version }) }}</p>
    <p>{{ t('admin.candyMonitor.state.' + latest.state) }} · {{ config.model }} · {{ t('admin.candyEvaluation.effort') }} {{ config.effort }} · {{ t('admin.candyEvaluation.mode.' + config.mode) }} · {{ text('every', { count: config.interval_seconds }) }}</p>
    <p v-if="config.group_id">
      {{ editText('source') }} {{ latest.group_name }} #{{ config.group_id }}
      · {{ config.account_type ? (config.account_type === 'oauth' ? 'OAuth' : 'API Key') : editText('allTypes') }}
    </p>
    <details v-else>
      <summary class="cursor-pointer text-primary-700 dark:text-primary-300">
        {{ t('admin.candyMonitor.continuous.accountCount', { count: config.account_ids.length }, config.account_ids.length) }}
        <template v-if="changes"> · {{ editText('accountDelta', { added: changes.added.length, removed: changes.removed.length }) }}</template>
      </summary>
      <div class="max-h-24 overflow-y-auto overscroll-contain" tabindex="0">
        <p v-if="changes?.added.length">{{ editText('added') }} · {{ accountList(changes.added) }}</p>
        <p v-if="changes?.removed.length">{{ editText('removed') }} · {{ accountList(changes.removed) }}</p>
        <p>{{ text('accounts') }} · {{ accountList(config.account_ids) }}</p>
      </div>
    </details>
    <p>
      <template v-if="recovery">{{ text('after', { count: config.failure_threshold }) }} · </template>
      {{ text(config.failure_action || 'none') }}
      <template v-if="config.failure_action === 'move'"> → {{ latest.target_group_name }} #{{ config.target_group_id }}</template>
      <template v-if="recovery"> · {{ recovery }}</template>
    </p>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { MonitorPolicy } from '@/api/admin/candyMonitor'
import { effectiveRecoveryMode } from './continuous'
import { useMonitorMessages } from './useMonitor'

const props = defineProps<{ latest: MonitorPolicy, original?: MonitorPolicy }>()
const { t } = useI18n()
const { recoveryLabel } = useMonitorMessages()
type Params = Record<string, string | number | undefined>
const text = (key: string, params: Params = {}) => t('admin.candyMonitor.continuous.' + key, params)
const editText = (key: string, params: Params = {}) => t('admin.candyEditor.' + key, params)
const config = computed(() => props.latest.config)
const recovery = computed(() => {
  const mode = effectiveRecoveryMode(config.value)
  return mode && recoveryLabel(mode)
})
// Compare the saved revisions only. Group members are dynamic and the
// server's preview sample is never the full set of selected accounts.
const changes = computed(() => {
  if (!props.original || props.original.config.group_id || config.value.group_id) return
  const before = new Set(props.original.config.account_ids)
  const after = new Set(config.value.account_ids)
  const added = [...after].filter(id => !before.has(id))
  const removed = [...before].filter(id => !after.has(id))
  return added.length || removed.length ? { added, removed } : undefined
})
const accountNames = computed(() => new Map(props.latest.targets.map(row => [row.account_id, row.name])))
function accountList(ids: number[]) {
  return ids.map(id => accountNames.value.get(id) ? accountNames.value.get(id) + ' #' + id : '#' + id).join(', ')
}
</script>
