<template>
  <section class="card panel history-panel" :class="{ 'is-mobile': !board.onLeft.value }" :aria-label="desk('records')">
    <header class="panel-head" :class="{ 'with-targets': pane === 'targets' }">
      <div class="scope-row" :class="selectedId ? 'active-scope' : 'all-scopes'">
        <div v-if="selectedId" class="flex min-w-0 items-center gap-1.5">
          <button
            type="button" class="panel-title min-w-0 truncate text-left hover:text-primary-700 dark:hover:text-primary-300"
            :title="selected?.config.name" :aria-label="desk('viewAccount')" @click="board.show('targets')"
          >{{ selected?.config.name || desk('policy') }}</button>
          <span class="shrink-0 text-xs text-gray-500 dark:text-dark-300">#{{ selectedId }}</span>
          <button
            type="button" class="clear-policy" :aria-label="desk('clearPolicy')" :title="desk('scopeAll')"
            data-testid="monitor-clear-policy" @click="board.all"
          ><Icon name="x" size="xs" aria-hidden="true" /></button>
        </div>
        <h2 v-else class="panel-title">
          {{ desk('records') }}
          <span class="sr-only">{{ desk(pane === 'runs' ? 'resultHelp' : 'actionHelp') }}</span>
        </h2>
        <nav class="switcher" :aria-label="desk('records')">
          <button
            v-for="item in tabs" :key="item" type="button" :class="{ chosen: pane === item }"
            :aria-pressed="pane === item" :data-testid="'monitor-tab-' + item" @click="board.show(item)"
          >{{ item === 'targets' ? desk('targets') : t('admin.candyMonitor.tabs.' + item) }}</button>
        </nav>
      </div>
      <div v-if="pane !== 'targets'" class="history-filters">
        <span v-if="!selectedId" class="scope-marker">
          <span class="h-1.5 w-1.5 rounded-full bg-primary-500" aria-hidden="true" />{{ desk('allPolicies') }}
        </span>
        <MonitorFilters
          :key="combinedKey" :list="pane" class="min-w-0 flex-1" :scope="history.applied" :scoped="!!selectedId"
          @apply="board.applyHistory" @editing="emit('editing', $event)"
        >
          <button
            type="button" class="quick" :class="{ checked: quickActive }" :aria-pressed="quickActive"
            :data-testid="'monitor-quick-' + pane" :title="desk(pane === 'runs' ? 'abnormalHint' : 'unresolvedRange')" @click="quick"
          >
            <Icon name="exclamationCircle" size="sm" aria-hidden="true" />{{ desk(pane === 'runs' ? 'quickRuns' : 'quickActions') }}
          </button>
        </MonitorFilters>
      </div>
      <p v-if="pane === 'actions' && (!quickActive || settings?.unresolved)" class="scope-hint" data-testid="monitor-visible-scope">
        {{ settings ? t('admin.candyDesk.visibleOnly', { count: settings.unresolved }) : desk('noUnresolvedHere') }}
        <span v-if="quickActive">{{ desk('unresolvedRange') }}</span>
      </p>
      <p v-else-if="pane === 'runs' && quickActive" class="scope-hint">{{ desk('abnormalHint') }}</p>
      <p v-if="policyError" role="alert" class="flex items-start gap-3 text-xs text-red-700 dark:text-red-300">
        <span>{{ policyError }} <span v-if="stalePolicy">{{ desk('stale') }}</span></span>
        <button type="button" class="shrink-0 underline" @click="retryPolicy">{{ desk('retry') }}</button>
      </p>
      <p v-else-if="stalePolicy" role="status" class="scope-hint">{{ desk('stale') }}</p>
    </header>
    <MonitorTargets
      v-if="selected" v-show="pane === 'targets'" :key="selected.id" :policy="selected" :settings="settings" :stale="stalePolicy"
      :view="board.targets.value" :visible="pane === 'targets' && !board.onLeft.value" @run="emit('run', $event)" @action="emit('action', $event)" @history="board.forAccount"
    />
    <div v-if="pane === 'targets' && !selected" role="status" class="flex flex-1 items-center justify-center gap-2 p-4 text-sm">
      <template v-if="board.scopeBusy.value || policies.busy">
        <Icon name="refresh" size="sm" class="animate-spin" aria-hidden="true" />{{ t('common.loading') }}
      </template>
      <button v-else type="button" class="text-link" @click="board.all">{{ desk('scopeAll') }}</button>
    </div>
    <MonitorViewport
      v-if="pane !== 'targets'" :key="combinedKey" v-model:scroll="history.scroll" :list="pane" show-empty-table :visible="!board.onLeft.value"
      :title="t('admin.candyMonitor.tabs.' + pane)" :page="history.page" :error="history.message"
      :filtered="filtered" :busy="history.busy" :total="history.data?.total"
      :empty="desk(pane === 'runs' ? 'noneRuns' : 'noneActions')" :hint="emptyHint"
      @retry="history.read()" @go="history.go" @reset="board.applyHistory({})"
    >
      <MonitorRecordTable
        :list="pane" :expanded="history.expanded" :policy="stalePolicy ? undefined : selected"
        @toggle="history.toggleRow" :runs="runs.data?.total ? runs.data.items : []" :actions="actions.data?.total ? actions.data.items : []" :settings="settings"
        @select="board.select($event)" @account="showAccount" @run="emit('run', $event, true)" @action="emit('action', $event)"
      />
    </MonitorViewport>
  </section>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import type { MonitorSettings } from '@/api/admin/candyMonitor'
import type { MonitorBoard } from './useMonitorBoard'
import type { MonitorPane } from './useMonitorPage'
import { canStartPolicy } from './useMonitorToggle'
import { withoutPolicy } from './monitorScope'
import MonitorFilters from './MonitorFilters.vue'
import MonitorRecordTable from './MonitorRecordTable.vue'
import MonitorTargets from './MonitorTargets.vue'
import MonitorViewport from './MonitorViewport.vue'

const props = defineProps<{ board: MonitorBoard, settings?: MonitorSettings }>()
const emit = defineEmits<{ run: [id: number, siblings?: boolean], action: [id: number], editing: [value: boolean] }>()
const { pane, selectedId, selected, selectedFailed, scopeError, history, combinedKey, policies, runs, actions } = props.board
// In the compact layout the policy list and its retry button are off screen.
const policyError = computed(() => scopeError.value ||
  (selectedId.value && !props.board.scopeBusy.value && (!selected.value || selectedFailed.value) ? policies.message : ''))
async function retryPolicy() {
  if (scopeError.value) return props.board.resolveSelected()
  const id = selectedId.value
  const snapshot = policies.updated
  await policies.read()
  if (id === selectedId.value && policies.updated && policies.updated !== snapshot && !selected.value && !props.board.scopeBusy.value) {
    await props.board.resolveSelected()
  }
}
// Starting a retry clears the request error before a fresh policy arrives.
// Keep the old snapshot marked until it is replaced or the selection changes.
const stalePolicy = ref(false)
watch([selected, selectedFailed], ([policy, failed], [previous]) => {
  if (failed || policy !== previous) stalePolicy.value = !!policy && failed
}, { immediate: true })
const { t } = useI18n()
const desk = (key: string) => t('admin.candyDesk.' + key)
const tabs = computed<MonitorPane[]>(() => selectedId.value ? ['targets', 'runs', 'actions'] : ['runs', 'actions'])
const quickStatus = computed(() => pane.value === 'runs' ? 'abnormal' : 'unresolved')
const quickActive = computed(() => history.value.applied.status === quickStatus.value)
const filtered = computed(() => {
  const filters = history.value.applied
  return Object.keys(selectedId.value ? withoutPolicy(filters) : filters).length > 0
})
const emptyHint = computed(() => {
  if (pane.value === 'actions' && quickActive.value && (!props.settings || props.settings.unresolved > 0)) return desk('hiddenActions')
  if (filtered.value) return ''
  if (pane.value === 'runs' && !selectedId.value && props.settings?.enabled_policies === 0 &&
    !policies.failure && policies.data?.items.some(row =>
      (row.state === 'paused' || row.state === 'draft') && canStartPolicy(row, props.settings))) {
    return desk('noActiveRuns')
  }
  return desk(pane.value === 'runs' ? 'emptyRunsHint' : 'emptyActionsHint')
})
function quick() {
  const scope = { ...history.value.applied }
  if (quickActive.value) delete scope.status
  else scope.status = quickStatus.value
  void props.board.applyHistory(scope)
}
function showAccount(id: number) {
  const scope = { ...history.value.applied, account_id: id }
  delete scope.account_name
  void props.board.applyHistory(scope)
}
</script>

<style scoped>
.history-panel { container: history / inline-size; }
.scope-row { @apply flex min-w-0 flex-wrap items-center justify-between gap-x-3 gap-y-1.5; }
.scope-row > div { @apply flex-1; }
.clear-policy { @apply inline-flex h-6 w-6 shrink-0 items-center justify-center rounded text-gray-500 hover:bg-gray-100 dark:text-dark-300 dark:hover:bg-dark-700; }
.switcher { @apply inline-flex max-w-full flex-wrap rounded-lg bg-gray-100 p-0.5 text-[13px] font-medium text-gray-600 dark:bg-dark-800 dark:text-dark-300; }
.switcher button { @apply min-h-8 rounded-md px-3 transition-colors hover:text-gray-900 dark:hover:text-white; }
.switcher .chosen { @apply bg-white text-primary-700 shadow-sm dark:bg-dark-700 dark:text-primary-300; }
.history-filters { @apply flex items-start gap-4 border-y border-gray-100 bg-gray-50/75 px-4 py-3 dark:border-dark-700 dark:bg-dark-800/40; }
.panel-head .history-filters { margin: 0.875rem -1rem 0; }
.scope-marker { @apply mr-auto flex min-h-8 shrink-0 items-center gap-1.5 text-xs font-medium text-slate-600 dark:text-dark-200; }
.history-filters .filters { max-width: 34rem; margin-left: auto; }
@media (max-height: 780px) {
  .panel-head .history-filters { @apply mt-2 py-2; }
}
@container history (max-width: 680px) {
  .history-filters { @apply gap-2; }
}
@container monitor-desk (max-width: 909.99px) {
  .panel-head .history-filters { margin: 0.5rem -0.75rem 0; }
  .panel-head .all-scopes + .history-filters { @apply m-0 border-0 bg-transparent p-0; }
  .history-filters .filters { max-width: none; }
  .scope-marker { display: none; }
}
.quick {
  @apply inline-flex min-h-8 shrink-0 items-center gap-1 rounded-lg border border-gray-200 bg-white px-2.5 dark:bg-dark-800 text-xs font-medium text-gray-700 hover:bg-gray-50 dark:border-dark-600 dark:text-dark-200 dark:hover:bg-dark-700;
}
.quick.checked { @apply border-amber-200 bg-amber-50 text-amber-800 dark:border-amber-800 dark:bg-amber-900/30 dark:text-amber-300; }
.scope-hint { @apply text-xs leading-[1.125rem] text-gray-500 dark:text-dark-300; }
.panel-head.with-targets { @apply pb-0; }
@container history (max-width: 540px) {
  .scope-row > div { @apply basis-full; }
  .switcher { @apply grow; }
  .switcher button { @apply grow px-1.5; }
  .quick { @apply px-2; }
  .quick svg { @apply hidden; }
}
@container history (max-width: 430px) {
  .scope-row > h2 { @apply sr-only; }
}
</style>
