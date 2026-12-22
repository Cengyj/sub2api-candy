<template>
  <div class="account-picker">
    <div class="account-filters">
      <label class="account-search">
        <span class="input-label">{{ t('admin.candyEditor.searchLabel') }}</span>
        <span class="relative block">
          <Icon name="search" size="sm" aria-hidden="true" class="pointer-events-none absolute left-3 top-1/2 -translate-y-1/2 text-gray-400" />
          <input
            v-model.trim="search" type="search" class="input" maxlength="100" name="account_search"
            :placeholder="t('admin.candyEditor.search')" autocomplete="off" @keydown.enter.prevent="load(1)"
          />
        </span>
      </label>
      <label>
        <span class="input-label">{{ t('admin.candyEditor.accountGroup') }}</span>
        <select v-model="group" class="input" name="account_group">
          <option value="">{{ t('admin.candyEditor.allGroups') }}</option>
          <option value="ungrouped">{{ t('admin.candyEditor.ungrouped') }}</option>
          <option v-for="item in groups" :key="item.id" :value="String(item.id)">{{ item.name }} · #{{ item.id }}</option>
        </select>
      </label>
      <label>
        <span class="input-label">{{ t('admin.candyEditor.accountType') }}</span>
        <select v-model="type" class="input" name="account_type" data-testid="monitor-account-type-filter">
          <option value="">{{ t('admin.candyEditor.allTypes') }}</option>
          <option value="oauth">OAuth</option>
          <option value="apikey">API Key</option>
        </select>
      </label>
    </div>
    <div class="min-w-0 overflow-hidden rounded-lg border border-gray-200 dark:border-dark-600" :aria-busy="busy || searching">
      <div v-if="message" role="alert" class="p-3 text-xs text-red-700 dark:text-red-300">
        {{ message }} <button type="button" class="underline" @click="load(page)">{{ t('common.refresh') }}</button>
      </div>
      <p v-else-if="busy || searching" class="p-3 text-center text-xs text-gray-500 dark:text-gray-400" role="status">{{ t('common.loading') }}</p>
      <div v-else data-testid="monitor-account-options" class="account-options">
        <label
          v-for="account in items" :key="account.id" class="account-option"
          :class="{ 'is-selected': selected.has(account.id) }"
        >
          <input
            type="checkbox" name="selected_account" class="h-4 w-4 shrink-0 accent-primary-600" :checked="selected.has(account.id)"
            :value="account.id" :disabled="locked || (modelValue.length >= 100 && !selected.has(account.id))"
            @change="toggle(account.id, ($event.target as HTMLInputElement).checked)"
          />
          <span class="min-w-0 truncate" :title="account.name">{{ account.name }}</span>
          <span class="shrink-0 text-xs tabular-nums text-gray-500 dark:text-gray-400">#{{ account.id }}</span>
          <span class="account-kind ml-auto">
            {{ account.type === 'oauth' ? 'OAuth' : 'API Key' }}
          </span>
        </label>
        <p v-if="!items.length" class="col-span-full p-3 text-center text-xs text-gray-500 dark:text-gray-400">
          {{ t(pages > 1 ? 'admin.candyEditor.noPageMatches' : 'admin.candyMonitor.continuous.noAccounts') }}
        </p>
      </div>
      <div class="page-actions">
        <button
          type="button" class="min-h-8 font-medium text-primary-700 dark:text-primary-300"
          :disabled="locked || busy || !available.length || exceedsLimit" data-testid="monitor-select-page" @click="selectPage"
        >{{ t('admin.candyEditor.pageSelect') }}</button>
        <div v-if="pages > 1" class="flex items-center gap-1">
          <button type="button" class="btn btn-ghost btn-sm" data-testid="monitor-previous-page" :disabled="locked || busy || searching || page <= 1" @click="load(page - 1)">
            <Icon name="chevronLeft" size="xs" aria-hidden="true" />{{ t('admin.candyEditor.previous') }}
          </button>
          <span class="tabular-nums" aria-live="polite">{{ page }} / {{ pages }}</span>
          <button type="button" class="btn btn-ghost btn-sm" data-testid="monitor-next-page" :disabled="locked || busy || searching || page >= pages" @click="load(page + 1)">
            {{ t('admin.candyEditor.next') }}<Icon name="chevronRight" size="xs" aria-hidden="true" />
          </button>
        </div>
      </div>
      <p v-if="exceedsLimit" class="px-3 pb-2 text-xs text-amber-800 dark:text-amber-300" role="status">{{ t('admin.candyEditor.limit') }}</p>
    </div>
    <div class="min-w-0 space-y-1.5">
      <div class="flex flex-wrap items-center justify-between gap-x-2">
        <span class="text-[13px] font-medium tabular-nums text-gray-800 dark:text-gray-100" role="status" data-testid="monitor-account-count">
          {{ t('admin.candyEditor.selected', { count: modelValue.length }) }}
        </span>
        <button
          type="button" class="min-h-8 text-xs text-gray-600 enabled:hover:underline dark:text-gray-300" :disabled="locked || !modelValue.length"
          data-testid="monitor-clear-accounts" @click="update([])"
        >{{ t('admin.candyEditor.clear') }}</button>
      </div>
      <div v-if="modelValue.length" class="flex max-h-24 min-w-0 flex-wrap gap-1.5 overflow-y-auto overscroll-contain">
        <button
          v-for="id in modelValue" :key="id" type="button" :disabled="locked" class="selected-account"
          :aria-label="t('admin.candyMonitor.continuous.removeAccount', { name: selectedLabel(id) })" :data-testid="'monitor-remove-account-' + id" :title="selectedLabel(id)"
          @click="toggle(id, false)"
        >
          <template v-if="names.get(id)">
            <span class="min-w-0 truncate">{{ names.get(id) }}</span>
            <span class="shrink-0 tabular-nums">· #{{ id }}</span>
          </template>
          <span v-else class="shrink-0 tabular-nums">{{ name(id) }}</span>
          <span v-if="types.has(id)" class="account-kind">{{ types.get(id) === 'oauth' ? 'OAuth' : 'API Key' }}</span>
          <Icon name="x" size="xs" class="shrink-0" aria-hidden="true" />
        </button>
      </div>
      <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t('admin.candyEditor.fixedScope') }}</p>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { list as listAccounts } from '@/api/admin/accounts'
import { Icon } from '@/components/icons'
import { supportsCandyEvaluation } from '../account/candyEligibility'
import { useMonitorRequest } from './useMonitor'

type Choice = { id: number, name: string }
type Option = Choice & { type: string }
const props = defineProps<{
  modelValue: number[]
  names: ReadonlyMap<number, string>
  types: ReadonlyMap<number, 'apikey' | 'oauth'>
  groups: Choice[]
  locked: boolean
}>()
const emit = defineEmits<{ 'update:modelValue': [ids: number[]], names: [rows: Option[]] }>()
const { t } = useI18n()
const { request, current, busy, message, clear } = useMonitorRequest()
const search = ref('')
const group = ref('')
const type = ref('')
const page = ref(1)
const pages = ref(1)
const searching = ref(false)
const items = shallowRef<Option[]>([])
const selected = computed(() => new Set(props.modelValue))
const available = computed(() => items.value.filter(item => !selected.value.has(item.id)))
const exceedsLimit = computed(() => props.modelValue.length + available.value.length > 100)
let timer: ReturnType<typeof setTimeout> | undefined
let deferredPage: number | undefined

function name(id: number) {
  const label = props.names.get(id)
  return label ? label + ' · #' + id : t('admin.candyMonitor.account', { id })
}
function selectedLabel(id: number) {
  const type = props.types.get(id)
  return name(id) + (type ? ' · ' + (type === 'oauth' ? 'OAuth' : 'API Key') : '')
}
function update(ids: number[]) {
  if (props.locked || !current() || ids.length > 100) return
  emit('names', items.value.filter(row => ids.includes(row.id)))
  emit('update:modelValue', ids)
}
function toggle(id: number, checked: boolean) {
  if (!checked) return update(props.modelValue.filter(item => item !== id))
  if (available.value.some(item => item.id === id)) update([...props.modelValue, id])
}
function selectPage() {
  if (!busy.value && !searching.value && !exceedsLimit.value) update([...props.modelValue, ...available.value.map(row => row.id)])
}
function load(number: number) {
  clearTimeout(timer)
  if (!current()) return
  if (props.locked) {
    // A debounce can expire while a write or discard prompt owns the form.
    // Resume that read after unlocking instead of showing an empty result.
    deferredPage = number
    return
  }
  deferredPage = undefined
  searching.value = false
  page.value = number
  items.value = []
  const filters = {
    platform: 'openai', lite: '1', search: search.value, sort_by: 'id', sort_order: 'asc' as const,
    ...(group.value && { group: group.value }), ...(type.value && { type: type.value })
  }
  request(signal => listAccounts(number, 20, filters, { signal }), data => {
    const seen = new Set<number>()
    const next: Option[] = []
    for (const row of data.items) {
      if (!supportsCandyEvaluation(row) || !Number.isSafeInteger(row.id) || row.id <= 0 || seen.has(row.id)) continue
      seen.add(row.id)
      next.push({ id: row.id, name: row.name, type: row.type })
    }
    items.value = next
    pages.value = Math.max(1, data.pages || Math.ceil((data.total || 0) / 20))
    if (!props.locked) emit('names', next.filter(row => selected.value.has(row.id)))
  })
}
watch(search, () => {
  clearTimeout(timer)
  clear()
  items.value = []
  page.value = pages.value = 1
  searching.value = true
  timer = setTimeout(() => load(1), 250)
}, { flush: 'sync' })
watch([group, type], () => load(1), { flush: 'sync' })
watch(() => props.locked, locked => {
  if (!locked && deferredPage !== undefined) load(deferredPage)
})
onMounted(() => load(1))
onBeforeUnmount(() => clearTimeout(timer))
</script>

<style scoped>
.account-picker {
  container: account-picker / inline-size;
  @apply grid min-w-0 grid-cols-1 gap-3;
}
.account-filters {
  @apply grid min-w-0 grid-cols-2 gap-3;
}
.account-filters label {
  @apply min-w-0;
}
.account-search {
  @apply col-span-full;
}
.input-label {
  @apply mb-1 text-[13px] leading-5;
}
.input {
  @apply h-[38px] min-w-0 rounded-lg px-3 py-2 dark:[color-scheme:dark];
}
input[type="search"].input {
  @apply pl-9;
}
.account-options {
  @apply grid max-h-44 min-w-0 grid-cols-1 gap-1 overflow-y-auto overscroll-contain p-1;
}
.account-option {
  @apply flex min-h-[38px] min-w-0 cursor-pointer items-center gap-2 rounded-md px-2 py-1.5 text-[13px] text-gray-800 hover:bg-gray-50 dark:text-gray-100 dark:hover:bg-dark-700;
}
.account-option.is-selected {
  @apply bg-primary-50 font-medium text-primary-800 dark:bg-primary-900/30 dark:text-primary-200;
}
.account-option:has(input:disabled) {
  @apply cursor-not-allowed opacity-60;
}
.account-kind {
  @apply shrink-0 whitespace-nowrap text-[11px] font-medium text-gray-600 dark:text-gray-300;
}
.account-option .account-kind {
  @apply rounded bg-gray-100 px-1.5 py-0.5 dark:bg-dark-700;
}
.page-actions {
  @apply flex flex-wrap items-center justify-between gap-x-2 border-t border-gray-100 py-1 pl-3 pr-1.5 text-xs text-gray-600 dark:border-dark-600 dark:text-gray-300;
}
.page-actions .btn {
  @apply min-h-8 gap-1 px-1.5;
}
.selected-account {
  @apply inline-flex min-h-8 max-w-full items-center gap-1.5 rounded-md bg-gray-100 px-2 py-1 text-xs text-gray-800 hover:bg-gray-200 dark:bg-dark-700 dark:text-gray-100 dark:hover:bg-dark-600;
}
.account-picker button:disabled {
  @apply cursor-not-allowed opacity-50;
}
.account-picker button:focus-visible {
  @apply rounded-md outline-none ring-2 ring-inset ring-primary-500;
}
@container account-picker (min-width: 528px) {
  .account-filters {
    grid-template-columns: minmax(0, 1.35fr) minmax(0, 1.05fr) minmax(0, 0.8fr);
  }
  .account-search {
    grid-column: auto;
  }
  .account-options {
    @apply grid-cols-2;
  }
}
@media (max-height: 620px) {
  .account-options {
    max-height: min(8rem, 33dvh);
  }
}
</style>
