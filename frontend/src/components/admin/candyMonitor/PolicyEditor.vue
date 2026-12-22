<template>
  <MonitorDialog
    :show="show && !expired"
    placement="right" width="wide" :close-label="t('common.cancel')"
    :title="t(preview ? 'admin.candyMonitor.preview.title' : existing ? 'admin.candyMonitor.editor.edit' : 'admin.candyMonitor.create')"
    :error="message || (outdated ? t('admin.candyMonitor.error.expired') : '')"
    :writing="writing"
    @close="requestClose"
  >
    <template v-if="preview">
      <p class="border-l-2 border-primary-300 pl-3 text-sm leading-6 text-gray-700 dark:text-gray-200">
        {{ t(existing ? 'admin.candyMonitor.editor.revision' : 'admin.candyMonitor.editor.draft') }}
      </p>
      <PolicySummary :config="preview.config" :targets="preview.targets" :preview="preview" />
      <p class="text-xs leading-5 text-gray-600 dark:text-gray-300">{{ t('admin.candyMonitor.costRisk') }}</p>
    </template>

    <fieldset v-else class="min-w-0 space-y-4" :disabled="busy || confirming">
      <p class="flex gap-2 text-xs leading-5 text-gray-600 dark:text-gray-400">
        <Icon name="infoCircle" size="sm" class="mt-0.5 shrink-0" aria-hidden="true" />{{ t('admin.candyEditor.legacy') }}
      </p>
      <label class="block">
        <span class="input-label">{{ t('admin.candyMonitor.editor.name') }}</span>
        <input v-model="config.name" class="input" name="name" maxlength="64" :placeholder="t('admin.candyMonitor.editor.example')" required />
      </label>
      <fieldset class="min-w-0 space-y-3 border-t border-gray-100 pt-3 dark:border-dark-700">
        <legend class="flex items-center gap-2 pr-3 font-semibold">
          <Icon name="users" size="sm" class="text-gray-500" aria-hidden="true" />{{ t('admin.candyMonitor.editor.scope') }}
        </legend>
        <div class="grid gap-3 sm:grid-cols-2">
          <label class="min-w-0">
            <span class="input-label">{{ t('admin.candyMonitor.editor.source') }}</span>
            <select v-if="groups.length" v-model.number="config.group_id" name="group_id" class="input dark:[color-scheme:dark]">
              <option :value="0">{{ t('admin.candyMonitor.noGroup') }}</option>
              <option v-if="config.group_id && !groups.some(g => g.id === config.group_id)" :value="config.group_id">#{{ config.group_id }}</option>
              <option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }} · #{{ group.id }}</option>
            </select>
            <input v-else v-model.number="config.group_id" name="group_id" type="number" min="0" class="input" />
          </label>
          <label class="min-w-0">
            <span class="input-label">{{ t('admin.candyMonitor.editor.ids') }}</span>
            <input
              v-model="ids" name="account_ids" class="input" :disabled="wholeGroup" maxlength="2000"
              :aria-invalid="!wholeGroup && !!ids && !parsedIDs" placeholder="12, 18, 31"
            />
          </label>
        </div>
        <label v-if="config.group_id > 0" class="flex items-start gap-2 text-sm">
          <input v-model="wholeGroup" type="checkbox" class="mt-1 shrink-0 accent-primary-600" name="whole_group" />
          {{ t('admin.candyMonitor.editor.whole') }}
        </label>
        <p v-if="!wholeGroup && ids && !parsedIDs" role="alert" class="input-error-text">{{ t('admin.candyMonitor.error.ids') }}</p>
        <p class="input-hint">{{ t(config.group_id ? 'admin.candyMonitor.editor.subset' : 'admin.candyMonitor.editor.byID') }}</p>
        <details v-if="!wholeGroup" class="text-sm">
          <summary class="cursor-pointer font-medium text-primary-700 dark:text-primary-300">{{ t('admin.candyMonitor.editor.pick') }}</summary>
          <div class="mt-2 flex items-center gap-2">
            <input v-model="search" type="search" class="input min-w-0" :aria-label="t('common.search')" :placeholder="t('common.searchPlaceholder')" @keydown.enter.prevent="findAccounts" />
            <button type="button" class="btn btn-secondary shrink-0" :disabled="searching" @click="findAccounts">{{ t('common.search') }}</button>
          </div>
          <p v-if="searchError" role="alert" class="input-error-text">{{ searchError }}</p>
          <p v-else-if="choices && !choices.length" class="input-hint">{{ t('common.noData') }}</p>
          <div v-else-if="choices?.length" class="mt-2 max-h-40 overflow-y-auto">
            <label v-for="account in choices" :key="account.id" class="flex items-center gap-2 py-1.5">
              <input
                type="checkbox" class="accent-primary-600" :checked="parsedIDs?.includes(account.id)"
                :disabled="(!parsedIDs && !!ids) || (parsedIDs?.length === 100 && !parsedIDs.includes(account.id))"
                @change="toggleAccount(account.id)"
              />
              {{ account.name }} · #{{ account.id }}
            </label>
            <p class="input-hint">{{ t('admin.candyMonitor.editor.first20') }}</p>
          </div>
        </details>
      </fieldset>
      <h4 class="flex items-center gap-2 border-t border-gray-100 pt-4 font-semibold dark:border-dark-700">
        <Icon name="cpu" size="sm" class="text-gray-500" aria-hidden="true" />{{ t('admin.candyEditor.legacyQuestions') }}
      </h4>
      <div class="grid gap-3 sm:grid-cols-6">
        <label class="min-w-0 sm:col-span-4">
          <span class="input-label">{{ t('admin.candyEvaluation.model') }}</span>
          <input v-model.trim="config.model" name="model" class="input" list="monitor-models" maxlength="128" :placeholder="DEFAULT_CANDY_MODEL" required />
          <datalist id="monitor-models"><option v-for="item in options?.models" :key="item.id" :value="item.id" /></datalist>
        </label>
        <label class="min-w-0 sm:col-span-2">
          <span class="input-label">{{ t('admin.candyEvaluation.effort') }}</span>
          <select v-model="config.effort" name="effort" class="input dark:[color-scheme:dark]">
            <option v-for="value in efforts" :key="value" :value="value">{{ value }}</option>
          </select>
        </label>
        <div v-if="!wholeGroup && parsedIDs?.length" class="-mt-1 text-xs sm:col-span-6">
          <button type="button" class="text-primary-700 underline dark:text-primary-300" :disabled="loadingOptions" @click="loadOptions">
            {{ t('admin.candyMonitor.editor.options', { id: parsedIDs[0] }) }}
          </button>
          <span v-if="modelError || options?.unavailable_reason" class="ml-2 text-amber-800 dark:text-amber-300">{{ modelError || reason(options?.unavailable_reason) }}</span>
          <div v-if="options?.models.length" class="mt-2 flex flex-wrap gap-1">
            <button v-for="item in options.models" :key="item.id" type="button" class="btn btn-secondary btn-sm" @click="config.model = item.id">{{ item.id }}</button>
          </div>
        </div>
        <label class="sm:col-span-2">
          <span class="input-label">{{ t('admin.candyEvaluation.questionType') }}</span>
          <select v-model="config.mode" name="mode" class="input dark:[color-scheme:dark]">
            <option v-for="mode in ['random', 'fixed', 'mixed']" :key="mode" :value="mode">{{ t('admin.candyEvaluation.mode.' + mode) }}</option>
          </select>
        </label>
        <label class="sm:col-span-2">
          <span class="input-label">{{ t('admin.candyEvaluation.rounds') }}</span>
          <input v-model.number="config.rounds" name="rounds" type="number" min="1" max="20" step="1" class="input" />
        </label>
        <label class="sm:col-span-2">
          <span class="input-label">{{ t('admin.candyMonitor.editor.interval') }}</span>
          <select v-model.number="config.interval_minutes" name="interval_minutes" class="input dark:[color-scheme:dark]">
            <option v-for="minutes in frequencies" :key="minutes" :value="minutes">{{ minutes % 60 ? minutes + ' min' : minutes / 60 + ' h' }}</option>
          </select>
        </label>
      </div>
      <p class="input-hint">{{ t('admin.candyMonitor.editor.spec') }}</p>
      <h4 class="flex items-center gap-2 border-t border-gray-100 pt-4 font-semibold dark:border-dark-700">
        <Icon name="clock" size="sm" class="text-gray-500" aria-hidden="true" />{{ t('admin.candyEditor.legacyTiming') }}
      </h4>
      <div class="grid grid-cols-2 gap-3 sm:grid-cols-6">
        <label class="col-span-2 sm:col-span-2">
          <span class="input-label">{{ t('admin.candyMonitor.editor.timezone') }}</span>
          <input v-model.trim="config.timezone" class="input" name="timezone" list="monitor-timezones" maxlength="64" autocomplete="off" />
          <datalist id="monitor-timezones"><option v-for="zone in zones" :key="zone" :value="zone" /></datalist>
        </label>
        <label v-for="key in hours" :key="key" class="min-w-0 sm:col-span-2">
          <span class="input-label">{{ t('admin.candyMonitor.editor.' + key) }}</span>
          <select v-model.number="config[key]" :name="key" class="input dark:[color-scheme:dark]">
            <option v-for="n in 24" :key="n" :value="key === 'start_hour' ? n - 1 : n">{{ String(key === 'start_hour' ? n - 1 : n).padStart(2, '0') }}:00</option>
          </select>
        </label>
        <label v-for="item in limits" :key="item.key" class="min-w-0 sm:col-span-2">
          <span class="input-label">{{ t('admin.candyMonitor.editor.' + item.key) }}</span>
          <input v-model.number="config[item.key]" :name="item.key" type="number" class="input" :min="item.min" :max="item.max" step="1" />
          <span class="input-hint">{{ item.min }} – {{ item.max }}</span>
        </label>
      </div>
      <div class="space-y-2 border-l-2 border-amber-300 pl-3 leading-5 text-amber-900 dark:border-amber-700 dark:text-amber-200">
        <p class="text-xs">{{ t('admin.candyMonitor.costRisk') }}</p>
        <label class="flex gap-2">
          <input v-model="config.accept_unknown_cost" type="checkbox" class="mt-1 shrink-0 accent-primary-600" name="accept_unknown_cost" />
          {{ t('admin.candyMonitor.editor.accept') }}
        </label>
      </div>
      <p v-if="!valid && config.name && config.model && (ids || wholeGroup)" class="input-error-text">{{ t('admin.candyMonitor.error.invalid') }}</p>
    </fieldset>
    <template #footer>
      <button v-if="preview" type="button" class="btn btn-secondary" :disabled="busy || failure === 'unconfirmed'" @click="back">{{ t('common.back') }}</button>
      <button v-if="preview && !outdated && !failure" type="button" class="btn btn-primary" :disabled="busy" data-testid="monitor-save" @click="save">{{ t('admin.candyMonitor.editor.save') }}</button>
      <button v-else type="button" class="btn btn-primary" :disabled="busy || !valid || failure === 'unconfirmed'" data-testid="monitor-preview" @click="check">
        <Icon name="eye" size="sm" aria-hidden="true" />{{ t('admin.candyMonitor.preview.button') }}
      </button>
    </template>
  </MonitorDialog>
  <PolicyDiscardDialog :show="show && confirming && !expired" @keep="keep" @discard="discard" />
  <TotpStepUpDialog :controller="stepUp" />
</template>

<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useTimestamp } from '@vueuse/core'
import { list as listAccounts } from '@/api/admin/accounts'
import { list as listGroups } from '@/api/admin/groups'
import { candyEvaluationAPI, type CandyOptions } from '@/api/admin/candyEvaluation'
import { candyMonitorAPI as api, monitorOperationID, type MonitorPolicy, type MonitorPreview } from '@/api/admin/candyMonitor'
import { Icon } from '@/components/icons'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import MonitorDialog from './MonitorDialog.vue'
import PolicyDiscardDialog from './PolicyDiscardDialog.vue'
import { usePolicyDraft } from './usePolicyDraft'
import { DEFAULT_CANDY_MODEL } from './modelChoices'
import PolicySummary from './PolicySummary.vue'
import { efforts, intervals, newConfig, validConfig, verifyPreview } from './policy'
import { selectedIDs, useMonitorMessages, useMonitorRequest } from './useMonitor'

const props = defineProps<{ show: boolean, existing?: MonitorPolicy, accounts?: number[], group?: number }>()
const emit = defineEmits<{ close: [], saved: [policy: MonitorPolicy] }>()
const { t } = useI18n()
const { reason } = useMonitorMessages()
const { request, clear, failure, message, busy, writing, expired, stepUp } = useMonitorRequest()
const { request: find, clear: resetSearch, busy: searching, message: searchError } = useMonitorRequest()
const { request: lookup, clear: resetOptions, busy: loadingOptions, message: modelError } = useMonitorRequest()
const { request: fetchGroups, clear: clearGroups } = useMonitorRequest()
const now = useTimestamp({ interval: 1000 })
const config = ref(newConfig())
const ids = ref('')
const wholeGroup = ref(false)
const search = ref('')
const choices = shallowRef<{ id: number, name: string }[]>()
const groups = shallowRef<{ id: number, name: string }[]>([])
const options = shallowRef<CandyOptions>()
const preview = shallowRef<MonitorPreview>()
const hours = ['start_hour', 'end_hour'] as const
const limits = [
  { key: 'window_minutes', min: 5, max: 60 }, { key: 'duration_days', min: 1, max: 30 },
  { key: 'daily_budget', min: 1, max: 10000 }
] as const
const zones = [...new Set(['Asia/Shanghai', Intl.DateTimeFormat().resolvedOptions().timeZone, 'UTC', 'America/New_York', 'Europe/London'])]
const frequencies = computed(() => [...new Set([...intervals, config.value.interval_minutes])].sort((a,b) => a-b))
const parsedIDs = computed(() => selectedIDs(ids.value))
const plan = computed(() => ({ ...config.value, name: config.value.name.trim(), account_ids: wholeGroup.value ? [] : parsedIDs.value || [] }))
const valid = computed(() => (wholeGroup.value || !!parsedIDs.value) && validConfig(plan.value))
const outdated = computed(() => preview.value && Date.parse(preview.value.expires_at) <= now.value)
const { confirming, start, requestClose, keep, discard } = usePolicyDraft({
  active: () => props.show && !expired.value, writing: () => writing.value,
  snapshot: () => JSON.stringify([config.value, wholeGroup.value, ids.value]),
  close: () => emit('close')
})

watch(() => props.show, show => {
  clear()
  clearGroups()
  resetSearch()
  resetOptions()
  preview.value = undefined
  if (!show) return
  config.value = props.existing ? { ...props.existing.config } : { ...newConfig(), group_id: props.group || 0 }
  ids.value = (props.existing?.config.account_ids || props.accounts || []).join(', ')
  wholeGroup.value = !!config.value.group_id && !ids.value && !props.existing
  choices.value = undefined
  search.value = ''
  groups.value = []
  options.value = undefined
  start()
  fetchGroups(signal => listGroups(1, 100, { platform: 'openai', status: 'active' }, { signal }), data => {
    groups.value = data.items.map(({ id, name }) => ({ id, name }))
  })
}, { immediate: true })

watch(() => config.value.group_id, group => {
  if (!group) wholeGroup.value = false
  resetSearch()
  choices.value = undefined
})
watch([ids, wholeGroup], () => {
  resetOptions()
  options.value = undefined
})

function findAccounts() {
  find(signal => listAccounts(1, 20, {
    platform: 'openai', lite: '1', search: search.value.trim(), group: config.value.group_id ? String(config.value.group_id) : undefined
  }, { signal }), page => {
    choices.value = page.items.map(({ id, name }) => ({ id, name }))
  })
}

function toggleAccount(id: number) {
  const current = parsedIDs.value || []
  ids.value = (current.includes(id) ? current.filter(other => other !== id) : [...current, id]).join(', ')
}

function loadOptions() {
  const id = parsedIDs.value?.[0]
  if (!id || wholeGroup.value) return
  lookup(signal => candyEvaluationAPI.options(id, signal), data => { options.value = data })
}

function check() {
  if (!valid.value || busy.value || confirming.value || failure.value === 'unconfirmed') return
  const input = plan.value
  const existing = props.existing
  request(signal => existing ? api.preview(input, signal, existing) : api.preview(input, signal),
    result => { preview.value = verifyPreview(input, result) })
}

function back() {
  if (busy.value || confirming.value || failure.value === 'unconfirmed') return
  clear()
  preview.value = undefined
}

function save() {
  const snapshot = preview.value
  if (!snapshot || failure.value || busy.value || confirming.value || Date.parse(snapshot.expires_at) <= Date.now()) return
  const op = monitorOperationID()
  const existing = props.existing
  request(() => {
    if (Date.parse(snapshot.expires_at) <= Date.now()) throw { status: 409 }
    return api.save(snapshot, existing, op)
  }, policy => {
    start()
    emit('saved', policy)
  }, true)
}
</script>

<style scoped>
.input {
  @apply min-w-0 rounded-lg px-3 py-2;
}
</style>
