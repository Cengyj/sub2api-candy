<template>
  <div class="filters" :class="{ 'with-shortcut': !!$slots.default, 'with-heading': !!$slots.heading }">
    <form class="flex min-w-0 items-center gap-2" role="search" :aria-label="kind" @submit.prevent="search">
      <slot name="heading" />
      <div class="search-box relative block min-w-0 flex-1">
        <input
          v-model="input" type="search" class="input h-8 min-w-0 rounded-lg py-1 pl-8 pr-2.5 text-[13px]"
          :data-testid="'monitor-search-' + list" :aria-label="placeholder" :placeholder="shortLabel" :title="placeholder" autocomplete="off" maxlength="200"
          :aria-invalid="!!error && !open" @input="error = ''"
        />
        <button
          type="submit" class="search-icon" :aria-label="t('common.search')" :title="t('common.search')"
          :class="{ 'text-primary-700 dark:text-primary-300': pending }"
        ><Icon :name="pending ? 'arrowRight' : 'search'" size="sm" aria-hidden="true" /></button>
      </div>
      <div class="state-choice" :title="scope.status ? stateText(scope.status) : statusLabel">
        <span aria-hidden="true" class="truncate">{{ scope.status ? stateText(scope.status) : t('admin.candyDesk.allStatuses') }}</span>
        <Icon name="chevronDown" size="xs" class="shrink-0 text-gray-500 dark:text-dark-300" aria-hidden="true" />
        <select
          class="absolute inset-0 h-full w-full cursor-pointer opacity-0 dark:[color-scheme:dark]"
          :aria-label="statusLabel" :value="scope.status || ''" :data-testid="'monitor-state-' + list"
          @change="changeStatus(($event.target as HTMLSelectElement).value)"
        >
          <option value="">{{ t('admin.candyDesk.allStatuses') }}</option>
          <option v-for="code in statusCodes[list]" :key="code" :value="code">{{ stateText(code) }}</option>
        </select>
      </div>
      <button
        type="button" class="filter-button" :title="filterTitle" :aria-label="filterTitle" :aria-expanded="open"
        :data-testid="'monitor-filters-' + list" @click="edit"
      ><Icon name="filter" size="sm" aria-hidden="true" /></button>
      <slot />
    </form>
    <p v-if="error && !open" role="alert" class="mt-1 text-xs text-red-700 dark:text-red-300">{{ error }}</p>
    <div v-if="active.length || pending" class="mt-2 flex flex-wrap items-center gap-1.5 text-xs">
      <span v-if="pending" class="text-amber-700 dark:text-amber-300">{{ t('admin.candyDesk.draft') }}</span>
      <span v-if="active.length" class="sr-only">{{ t('admin.candyDesk.applied') }}</span>
      <div v-if="active.length" class="chosen-terms" :class="{ several: active.length > 1 }">
        <button
          v-for="item in active" :key="item.key" class="scope-chip" type="button"
          :aria-label="t('admin.candyDesk.removeTerm', { field: item.text })" :title="item.text" @click="remove(item.key)"
        ><span class="truncate">{{ item.text }}</span><Icon name="x" size="xs" class="shrink-0" aria-hidden="true" /></button>
      </div>
      <button v-if="active.length > 1" type="button" class="text-link shrink-0" @click="reset">{{ t('common.reset') }}</button>
    </div>
    <MonitorDialog
      :show="open" :title="filterTitle" placement="right" width="normal" :error="error"
      :close-label="t('common.cancel')" @close="close"
    >
      <form class="space-y-4" @submit.prevent="apply">
        <label v-for="key in keys" :key="key" class="block">
          <span class="input-label">{{ t('admin.candyDesk.' + key) }}</span>
          <input
            v-model="fields[key]" type="text" :name="'filter_' + key" class="input" autocomplete="off"
            :placeholder="example(key)" maxlength="200" @input="error = ''"
          />
        </label>
        <p class="input-hint">{{ t('admin.candyDesk.queryHint') }}</p>
        <label class="block">
          <span class="input-label">{{ statusLabel }}</span>
          <select v-model="fields.status" name="status" class="input dark:[color-scheme:dark]">
            <option value="">{{ t('common.all') }}</option>
            <option v-for="code in statusCodes[list]" :key="code" :value="code">{{ stateText(code) }}</option>
          </select>
        </label>
        <p v-if="fields.status === 'abnormal' || fields.status === 'unresolved'" class="input-hint">
          {{ t(fields.status === 'unresolved' ? 'admin.candyDesk.unresolvedRange' : 'admin.candyDesk.abnormalHint') }}
        </p>
        <button type="submit" hidden tabindex="-1">{{ t('common.apply') }}</button>
      </form>
      <template #footer>
        <button type="button" class="btn btn-secondary" @click="reset">{{ t('common.reset') }}</button>
        <button type="button" class="btn btn-primary" :data-testid="'monitor-apply-' + list" @click="apply">{{ t('common.apply') }}</button>
      </template>
    </MonitorDialog>
  </div>
</template>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import MonitorDialog from './MonitorDialog.vue'
import { useMonitorMessages } from './useMonitor'
import { criteria, dimensions, parseCriteria, searchKey, statusCodes, type Dimension } from './monitorScope'
import type { MonitorList, MonitorScope } from './useMonitorPage'

const props = defineProps<{ list: MonitorList, scope: MonitorScope, scoped?: boolean }>()
const emit = defineEmits<{ apply: [scope: MonitorScope], editing: [open: boolean] }>()
const { t } = useI18n()
const { label } = useMonitorMessages()
const kind = computed(() => t('admin.candyMonitor.tabs.' + props.list))
const filterTitle = computed(() => t('admin.candyDesk.filterTitle', { kind: kind.value }))
const statusLabel = computed(() => t('admin.candyDesk.' + ({ policies: 'policyState', runs: 'stage', actions: 'phase' })[props.list]))
const primary = computed(() => searchKey(props.list))
const keys = computed(() => dimensions.filter(key => key !== 'policy' || !props.scoped))
const initial = computed(() => criteria(props.scope))
const open = ref(false)
const fields = ref(criteria(props.scope))
const input = ref('')
const error = ref('')
const pending = computed(() => input.value.trim() !== initial.value[primary.value])
const example = (key: Dimension) => t('admin.candyDesk.' + ({ policy: 'searchPolicy', account: 'searchAccount', group: 'searchGroup' })[key])
const placeholder = computed(() => example(primary.value))
const shortLabel = computed(() => t('admin.candyDesk.' + (primary.value === 'policy' ? 'policyTerm' : 'accountTerm')))
const active = computed(() => {
  const chips: { key: Dimension | 'status', text: string }[] = []
  for (const key of keys.value) {
    const value = initial.value[key]
    if (value) chips.push({ key, text: t('admin.candyDesk.' + (key === 'group' ? 'groupChip' : key)) + ' ' + value })
  }
  if (initial.value.status) chips.push({ key: 'status', text: stateText(initial.value.status) })
  return chips
})

function stateText(code: string) {
  if (['abnormal', 'unresolved', 'sync_pending'].includes(code)) return t('admin.candyDesk.' + code)
  return code === 'removed' ? t('admin.candyMonitor.continuous.pendingAction') : label(code)
}
function edit() {
  fields.value = { ...initial.value, [primary.value]: input.value }
  error.value = ''
  open.value = true
  emit('editing', true)
}
function close() {
  error.value = ''
  open.value = false
  emit('editing', false)
}
function apply() {
  const scope = parseCriteria(fields.value, props.list)
  if (!scope) {
    error.value = t('admin.candyDesk.errorTerm')
    return
  }
  input.value = criteria(scope)[primary.value]
  close()
  emit('apply', scope)
}
function remove(key: Dimension | 'status') {
  fields.value = { ...initial.value, [key]: '' }
  apply()
}
function reset() {
  fields.value = criteria({})
  apply()
}
function search() {
  fields.value = { ...initial.value, [primary.value]: input.value }
  apply()
}
function changeStatus(status: string) {
  // A quick status change never submits unfinished search text.
  const previous = { ...props.scope }
  if (status) previous.status = status
  else delete previous.status
  emit('apply', previous)
}

watch([() => props.list, () => initial.value[primary.value]], () => {
  input.value = initial.value[primary.value]
  error.value = ''
}, { immediate: true })
</script>

<style scoped>
.filters { container: filters / inline-size; }
.state-choice {
  @apply relative inline-flex h-8 min-w-0 max-w-[40%] items-center justify-between gap-2 rounded-lg border border-gray-200 bg-white px-2.5 text-xs text-gray-700 focus-within:ring-2 focus-within:ring-primary-500 dark:border-dark-600 dark:bg-dark-800 dark:text-dark-200;
}
.with-heading form {
  @apply grid items-center gap-x-2 gap-y-3;
  grid-template-columns: minmax(0, 1fr) auto 2rem;
}
.with-heading .state-choice { grid-area: 1 / 2; max-width: 8rem; }
.with-heading .filter-button { grid-area: 1 / 3; }
.with-heading .search-box { @apply col-span-full row-start-2; }
.with-heading input[type=search] { @apply h-[38px] border-gray-200 bg-gray-50 pl-9 text-sm shadow-none dark:border-dark-700 dark:bg-dark-800; }
.with-heading .search-icon { @apply w-9 text-gray-400; }
@media (max-height: 780px) {
  .with-heading form { @apply gap-y-2; }
}
@container monitor-desk (max-width: 909.99px) {
  .with-heading form { display: flex; }
  .with-heading form :deep(.panel-title) { @apply sr-only; }
  .with-heading .state-choice { max-width: 38%; }
}
.chosen-terms { @apply flex min-w-0 flex-wrap items-center gap-1.5; }
@container filters (max-width: 380px) {
  .with-shortcut .state-choice { display: none; }
  .chosen-terms { flex: 1 1 65%; }
  .several .scope-chip { max-width: calc(50% - 3px); }
}
@container filters (max-width: 345px) {
  .state-choice { @apply gap-1 px-2; }
}
@container filters (max-width: 275px) {
  .filters form { @apply gap-1.5; }
  .chosen-terms .scope-chip { @apply gap-0.5 px-1.5; }
  .state-choice { @apply px-1.5; }
}
@container filters (max-width: 228px) {
  .state-choice { display: none; }
}
.filter-button, .search-icon {
  @apply inline-flex h-8 w-8 shrink-0 items-center justify-center rounded-lg text-gray-500 hover:bg-gray-50 hover:text-primary-700 dark:text-dark-300 dark:hover:bg-dark-700 dark:hover:text-primary-300;
}
.search-icon { @apply absolute inset-y-0 left-0 my-auto; }
.filter-button { @apply border border-gray-200 dark:border-dark-600; }
.scope-chip {
  @apply inline-flex min-w-0 max-w-full items-center gap-1 rounded-md bg-primary-50 px-2 py-1 text-primary-800 hover:bg-primary-100 dark:bg-primary-900/30 dark:text-primary-200 dark:hover:bg-primary-900/50;
}
</style>
