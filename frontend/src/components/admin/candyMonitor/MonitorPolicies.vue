<template>
  <section id="monitor-policy-list-title" tabindex="-1" class="card panel policy-panel" :aria-label="title" :class="{ 'is-mobile': board.onLeft.value }">
    <header class="panel-head">
      <MonitorFilters list="policies" :scope="policies.applied" @editing="emit('editing', $event)" @apply="policies.apply">
        <template #heading>
          <h2 class="panel-title flex min-w-0 flex-wrap items-center gap-2">
            {{ title }}
            <span v-if="policies.data" class="match-count" :title="desk('policiesMatched')">{{ policies.data.total }}</span>
          </h2>
        </template>
      </MonitorFilters>
      <p v-if="startsSite" class="mobile-tip">{{ desk('startHint') }}</p>
      <div v-if="rows.length" class="select-bar">
        <label class="inline-flex min-h-7 cursor-pointer items-center gap-2">
          <input
            type="checkbox" data-testid="monitor-check-page" class="policy-check" :disabled="unavailable || !available.length"
            :indeterminate="!!chosen.length && chosen.length < available.length"
            :checked="!!available.length && chosen.length === available.length" @change="checkPage"
          />
          {{ desk('checkPage') }}
        </label>
        <template v-if="chosen.length">
          <span role="status" class="tabular-nums">{{ t('admin.candyDesk.checked', { count: chosen.length }) }}</span>
          <button type="button" class="text-link" data-testid="monitor-uncheck" @click="checks.clear()">{{ desk('uncheck') }}</button>
        </template>
        <button type="button" class="delete-selected" :disabled="unavailable || !chosen.length" data-testid="monitor-delete-selected" @click="remove(chosen)">
          <Icon name="trash" size="xs" aria-hidden="true" />{{ desk('deleteSelected') }}
        </button>
      </div>
      <button
        type="button" class="all-records" :class="{ chosen: !selectedId }"
        :aria-pressed="!selectedId" data-testid="monitor-all" @click="board.all"
      >
        <Icon name="users" size="sm" aria-hidden="true" />
        <span>{{ desk('scopeAll') }}</span>
        <Icon name="chevronRight" size="xs" class="ml-auto" aria-hidden="true" />
      </button>
    </header>
    <MonitorViewport
      v-model:scroll="policies.scroll" list="policies" :visible="board.onLeft.value" :title="title" :page="policies.page"
      :empty="desk('nonePolicies')" :hint="!filtered ? desk('emptyPoliciesHint') : ''" :filtered="filtered"
      :busy="policies.busy" :error="policies.message" :total="policies.data?.total"
      @retry="policies.read()" @go="policies.go" @reset="policies.apply({})"
    >
      <template #empty>
        <button type="button" class="btn btn-sm btn-primary" @click="emit('create')">{{ desk('newPolicy') }}</button>
      </template>
      <ul v-if="policies.data" class="policy-grid">
        <ContinuousPolicyRow
          v-for="policy in rows" :key="policy.id" :policy="policy" :settings="settings"
          :busy="unavailable" :toggle-busy="toggleBusy" :pending="pendingId === policy.id" :selected="selectedId === policy.id" :now="now"
          :checked="checks.get(policy.id) === policy.version" :guarded="deletionBlocked(policy)"
          @check="check(policy)" @remove="remove([policy])"
          @select="board.select(policy.id)" @attention="board.attention(policy.id)" @manage="emit('manage', policy.id)"
          @toggle="emit('toggle', policy)" @edit="emit('edit', policy)" @run="emit('run', $event)"
          @runs="board.select(policy.id, 'runs')" @actions="board.openActions(policy.id)"
        />
      </ul>
    </MonitorViewport>
  </section>
</template>

<script setup lang="ts">
import { computed, reactive, watch } from 'vue'
import { useTimestamp } from '@vueuse/core'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import type { MonitorPolicy, MonitorSettings } from '@/api/admin/candyMonitor'
import type { MonitorBoard } from './useMonitorBoard'
import { canStartPolicy } from './useMonitorToggle'
import { deletionBlocked } from './usePolicySignals'
import ContinuousPolicyRow from './ContinuousPolicyRow.vue'
import MonitorFilters from './MonitorFilters.vue'
import MonitorViewport from './MonitorViewport.vue'

const props = defineProps<{ board: MonitorBoard, settings?: MonitorSettings, blocked: boolean, pendingId?: number }>()
const emit = defineEmits<{
  edit: [policy: MonitorPolicy], manage: [id: number], toggle: [policy: MonitorPolicy], run: [id: number],
  editing: [open: boolean], create: [], remove: [rows: MonitorPolicy[]]
}>()
const { policies, selectedId } = props.board
const { t } = useI18n()
const title = computed(() => t('admin.candyMonitor.tabs.policies'))
const desk = (key: string) => t('admin.candyDesk.' + key)
const filtered = computed(() => !!Object.keys(policies.applied).length)
const now = useTimestamp({ interval: 30000 })
const rows = computed(() => policies.data?.items ?? [])
const unavailable = computed(() => props.blocked || !!policies.failure || policies.busy)
// Starting a version-bound operation interrupts a quiet refresh synchronously.
// Keep editing, selection and deletion guarded until the list is current.
const toggleBusy = computed(() => props.blocked || !!policies.failure || (policies.busy && !policies.polling))
const startsSite = computed(() => props.settings?.enabled === false && rows.value.some(row =>
  row.state !== 'enabled' && canStartPolicy(row, props.settings)))
const available = computed(() => rows.value.filter(row => !deletionBlocked(row)))
// Keep selection separate from the active record scope. A new version
// arriving during a quiet poll must be explicitly selected again.
const checks = reactive(new Map<number, number>())
const chosen = computed(() => available.value.filter(row => checks.get(row.id) === row.version))
watch(available, next => {
  for (const [id, version] of checks) {
    if (!next.some(row => row.id === id && row.version === version)) checks.delete(id)
  }
}, { flush: 'sync' })
function check(row: MonitorPolicy) {
  if (unavailable.value || deletionBlocked(row)) return
  if (checks.has(row.id)) checks.delete(row.id)
  else checks.set(row.id, row.version)
}
function checkPage() {
  if (unavailable.value) return
  const all = chosen.value.length === available.value.length
  checks.clear()
  if (!all) for (const row of available.value) checks.set(row.id, row.version)
}
function remove(records: MonitorPolicy[]) {
  if (unavailable.value || !records.length || records.some(row => !available.value.includes(row))) return
  emit('remove', records)
}
</script>

<style scoped>
.policy-grid { @apply grid min-w-0 grid-cols-1 items-start gap-3 px-4 pb-4; }
.mobile-tip { @apply text-left text-xs leading-4 text-slate-500 dark:text-dark-300; }
.all-records {
  @apply flex min-h-10 w-full items-center gap-2 rounded-lg px-3 text-sm font-medium text-slate-600 transition-colors hover:bg-slate-100 dark:bg-dark-700 dark:text-dark-300 dark:hover:bg-dark-600;
}
.all-records.chosen { @apply bg-primary-50 text-primary-700 hover:bg-primary-100 dark:bg-primary-900/30 dark:text-primary-200; }
@container monitor-list (min-width: 654px) {
  .policy-grid { @apply grid-cols-2 items-stretch; }
}
@container monitor-desk (max-width: 909.99px) {
  .all-records.chosen { display: none; }
  .policy-grid { @apply px-3; }
}
.match-count { @apply rounded-md bg-gray-100 px-1.5 text-xs font-medium tabular-nums leading-5 text-gray-500 dark:bg-dark-700 dark:text-gray-300; }
.select-bar { @apply flex min-h-7 flex-wrap items-center gap-x-2 gap-y-1 text-xs text-gray-600 dark:text-gray-300; }
.delete-selected { @apply ml-auto inline-flex min-h-7 items-center gap-1 rounded-lg px-2 font-medium text-red-600 hover:bg-red-50 disabled:opacity-50 dark:text-red-300 dark:hover:bg-red-900/20; }
.policy-panel :deep(.policy-check) { @apply h-4 w-4 shrink-0 cursor-pointer rounded border-gray-300 accent-primary-600 disabled:cursor-not-allowed dark:border-dark-500; }
@media (max-height: 780px) {
  .all-records { @apply min-h-9 text-[13px]; }
}
</style>
