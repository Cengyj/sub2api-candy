<template>
  <MonitorDialog
    :show="!expired" placement="right" width="wide" :title="t(existing ? 'admin.candyMonitor.editor.edit' : 'admin.candyMonitor.create')"
    :close-label="t('common.cancel')" :error="editorError" :writing="writing" @close="requestClose"
  >
    <fieldset ref="form" :disabled="locked" class="policy-form candy-policy-editor min-w-0 text-sm">
      <section class="policy-section" aria-labelledby="monitor-scope">
        <label class="field-line name-line">
          <span class="field-title">{{ t('admin.candyMonitor.editor.name') }}<span class="ml-2 text-xs font-normal text-gray-500 dark:text-gray-400">{{ text('optional') }}</span></span>
          <span class="name-control">
            <input
              v-model="draft.name" name="name" class="input" maxlength="64"
              :placeholder="summary ? autoName : editText('namePlaceholder')" autocomplete="off"
            />
          </span>
        </label>
        <div class="scope-line">
          <h4 id="monitor-scope" class="section-title">{{ t('admin.candyMonitor.editor.scope') }}</h4>
          <div class="scope-options" role="group" aria-labelledby="monitor-scope">
            <button
              v-for="key in scopes" :key="key" type="button" :aria-pressed="scope === key"
              :data-testid="'monitor-scope-' + key" @click="scope = key"
            >
              <Icon :name="key === 'group' ? 'users' : 'user'" size="sm" aria-hidden="true" />
              {{ text(key) }}
            </button>
          </div>
        </div>
        <template v-if="scope === 'group'">
          <div class="group-settings">
            <label class="field-line source-line">
              <span class="field-title">{{ editText('source') }}</span>
              <span class="select-control">
                <select
                  v-model="draft.group_id" class="input" name="group_id" required
                  :disabled="groupsBusy" :aria-invalid="!!draft.group_id && !groupsBusy && !source"
                >
                  <option :value="0" disabled>{{ groupsBusy ? t('common.loading') : editText('selectGroup') }}</option>
                  <option v-if="draft.group_id && !source" :value="draft.group_id" disabled>#{{ draft.group_id }} · {{ groupsBusy ? t('common.loading') : editText('unavailable') }}</option>
                  <option v-for="group in groups" :key="group.id" :value="group.id">{{ group.name }} · #{{ group.id }}</option>
                </select>
                <Icon name="chevronDown" size="sm" aria-hidden="true" />
              </span>
            </label>
            <label class="field-line">
              <span class="field-title">{{ editText('accountType') }}</span>
              <span class="select-control">
                <select v-model="groupType" class="input" name="account_type" data-testid="monitor-group-account-type">
                  <option value="">{{ editText('allTypes') }}</option>
                  <option value="oauth">OAuth</option>
                  <option value="apikey">API Key</option>
                </select>
                <Icon name="chevronDown" size="sm" aria-hidden="true" />
              </span>
            </label>
          </div>
          <p v-if="!groupsBusy && !groupsError && draft.group_id && !source" class="caution aligned-note">{{ text('missingGroup') }}</p>
          <div v-else-if="!groupsError && groups.length" class="aligned-note grid grid-cols-[minmax(0,1fr)_auto] items-start gap-x-2">
            <p class="hint" data-testid="monitor-dynamic-scope">
              {{ groupType ? editText('dynamicType', { type: typeName(groupType) }) : text('dynamic') }}
            </p>
            <ContinuousGroupMembers v-if="source && !groupsBusy" :group="source.id" :type="groupType" :locked="locked" />
          </div>
        </template>
        <ContinuousAccountPicker
          v-else v-model="draft.account_ids" :names="names" :types="accountTypes" :groups="groups" :locked="locked"
          @names="remember"
        />
        <p v-if="groupsError || (scope === 'group' && !groupsBusy && !groups.length)" class="caution" role="alert">
          {{ groupsError || text('noGroups') }}
          <button type="button" name="retry_groups" class="underline" @click="loadGroups">{{ t('common.refresh') }}</button>
        </p>
      </section>

      <section class="policy-section schedule" aria-labelledby="monitor-schedule">
        <div class="schedule-header">
          <h4 id="monitor-schedule" class="section-title">{{ editText('schedule') }}</h4>
          <div class="question-type" role="radiogroup" aria-labelledby="monitor-question-label" aria-describedby="monitor-question-hint">
            <span id="monitor-question-label" class="hint">{{ t('admin.candyEvaluation.questionType') }}</span>
            <div class="scope-options">
              <label v-for="mode in questionModes" :key="mode" class="question-option">
                <input v-model="draft.mode" type="radio" name="mode" :value="mode" :data-testid="'monitor-question-' + mode" />
                <span>{{ t('admin.candyEvaluation.mode.' + mode) }}</span>
              </label>
            </div>
          </div>
        </div>
        <div class="model-settings">
          <div class="field-line">
            <label class="field-title" for="monitor-model">{{ text('model') }}</label>
            <div class="with-icon">
              <Icon name="cube" size="sm" aria-hidden="true" />
              <input
                id="monitor-model" v-model.trim="draft.model" name="model" class="input" maxlength="128" required
                autocomplete="off" spellcheck="false" :aria-invalid="!validModel(draft.model)"
                :aria-describedby="!validModel(draft.model) ? 'monitor-model-error' : undefined"
              />
            </div>
          </div>
          <div class="field-line">
            <label class="field-title" for="monitor-effort">{{ t('admin.candyEvaluation.effort') }}</label>
            <div class="select-control">
              <select
                id="monitor-effort" v-model="draft.effort" name="effort" required class="input"
                :aria-busy="effortBusy" :aria-invalid="!validCandyEffort(draft.effort)"
                :aria-describedby="effortHint ? 'monitor-effort-hint' : effortCoverage ? 'monitor-effort-coverage' : undefined"
              >
                <option v-for="choice in effortChoices" :key="choice.value" :value="choice.value">{{ choice.label }}</option>
              </select>
              <Icon name="chevronDown" size="sm" aria-hidden="true" />
            </div>
          </div>
          <p v-if="!validModel(draft.model)" id="monitor-model-error" class="input-error-text col-span-full">{{ text('invalidModel') }}</p>
          <div class="model-choices shortcuts" role="group" :aria-label="text('quickModels')">
            <button
              v-for="model in CANDY_MODEL_CHOICES" :key="model" type="button"
              :aria-pressed="draft.model === model" @click="draft.model = model"
            >{{ model }}</button>
          </div>
        </div>
        <div class="field-line">
          <label class="field-title" for="monitor-interval">{{ editText('interval') }}</label>
          <div class="interval-controls">
            <div class="interval-number with-icon">
              <Icon name="clock" size="sm" aria-hidden="true" />
              <input
                id="monitor-interval" v-model.number="draft.interval_seconds" name="interval_seconds" class="input tabular-nums"
                type="number" min="1" max="604800" step="1" required inputmode="numeric"
                :aria-label="text('interval')" :aria-invalid="!validInterval"
                :aria-describedby="!validInterval ? 'monitor-interval-error' : undefined"
              />
              <span aria-hidden="true">{{ editText('unit') }}</span>
            </div>
            <div class="interval-choices shortcuts" role="group" :aria-label="text('interval')">
              <button
                v-for="seconds in [60, 120, 300]" :key="seconds" type="button" :data-testid="'monitor-seconds-' + seconds"
                :aria-pressed="draft.interval_seconds === seconds" @click="draft.interval_seconds = seconds"
              >{{ editText('seconds', { count: seconds }) }}</button>
            </div>
            <span v-if="!validInterval" id="monitor-interval-error" class="input-error-text col-span-full">{{ text('intervalRange') }}</span>
          </div>
        </div>
        <p v-if="effortHint" id="monitor-effort-hint" class="caution aligned-note" role="status">
          {{ effortHint }}
          <button v-if="effortFailure" type="button" class="underline" @click="retryEfforts">{{ t('admin.candyDesk.retry') }}</button>
        </p>
        <p v-else-if="effortCoverage" id="monitor-effort-coverage" class="hint aligned-note" role="status">
          {{ effortCoverage }}
        </p>
        <p id="monitor-question-hint" class="hint aligned-note" aria-live="polite">
          <span
            v-for="mode in questionModes" :key="mode"
            :style="{ visibility: mode === draft.mode ? 'visible' : 'hidden' }"
            :aria-hidden="mode !== draft.mode"
          >{{ editText(mode === 'fixed' ? 'fixedQuestion' : 'question') }} {{ editText('priority') }} {{ editText('overlap') }}</span>
        </p>
      </section>

      <ContinuousHandling
        v-model:action="draft.failure_action" v-model:threshold="draft.failure_threshold"
        v-model:target="draft.target_group_id" v-model:auto-restore="autoRestore" v-model:passes="restorePasses"
        class="policy-section" :locked="locked" :move-allowed="moveAllowed" :standard="settings?.mode === 'standard'"
        :groups-busy="groupsBusy" :source="source" :destinations="destinations"
      />
    </fieldset>

    <template #footerStart>
      <p v-if="saveWarning" id="monitor-save-warning" class="caution basis-full" role="note">
        {{ saveWarning }}
      </p>
      <div v-if="saveHint || (summary && !latest && !reloaded && !editorError)" class="save-context" :class="{ issue: saveHint }" role="status">
        <div v-if="saveHint" id="monitor-save-hint" class="hint">
          <button v-if="missingField" type="button" class="jump-to-field" @click="focusMissing">
            {{ saveHint }}<Icon name="arrowUp" size="xs" aria-hidden="true" />
          </button>
          <template v-else>{{ saveHint }}</template>
        </div>
        <div v-else-if="summary" class="scope-summary" data-testid="monitor-scope-summary">
          <Icon :name="scope === 'group' ? 'users' : 'user'" size="sm" class="shrink-0" aria-hidden="true" />
          <span class="shrink-0 font-medium">{{ summary.label }}</span>
          <span class="min-w-0 truncate" :title="summary.names">{{ summary.names }}</span>
          <span v-if="summary.type" class="shrink-0">{{ summary.type }}</span>
        </div>
      </div>
    </template>
    <template #footer>
      <div v-if="!saveHint && (latest || (reloaded && !editorError))" class="order-first w-full text-xs leading-5 text-gray-600 dark:text-gray-300" role="status">
        <ContinuousPolicyRevision v-if="latest" :latest="latest" :original="editing" />
        <p v-else>{{ editText('reloaded') }}</p>
      </div>
      <button
        v-if="canRefresh" type="button" class="btn btn-secondary" data-testid="monitor-reload-draft"
        :disabled="locked" @click="readLatest"
      >{{ editText('reload') }}</button>
      <button
        v-if="latest && !blocked && !readError" type="button" class="btn btn-secondary" data-testid="monitor-replace-draft"
        :disabled="locked" @click="replaceDraft"
      >{{ editText('replace') }}</button>
      <button
        type="button" class="btn btn-primary" :disabled="!canSave" data-testid="monitor-save"
        :aria-describedby="saveHint ? 'monitor-save-hint' : saveWarning ? 'monitor-save-warning' : undefined" @click="save"
      >{{ writing ? t('common.processing') : editText(running ? 'savePause' : 'savePolicy') }}</button>
    </template>
  </MonitorDialog>
  <PolicyDiscardDialog :show="confirming && !expired" @keep="keep" @discard="discard" />
  <TotpStepUpDialog :controller="stepUp" />
</template>

<script setup lang="ts">
import { computed, onMounted, reactive, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { candyMonitorAPI as api, type MonitorConfig, type MonitorPolicy, type MonitorPreview, type MonitorSettings } from '@/api/admin/candyMonitor'
import { list as listGroups } from '@/api/admin/groups'
import { automaticRecoveryMode, recoveryThreshold } from '@/api/admin/candyRecovery'
import { validCandyEffort } from '@/api/admin/candyEffort'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { Icon } from '@/components/icons'
import MonitorDialog from './MonitorDialog.vue'
import PolicyDiscardDialog from './PolicyDiscardDialog.vue'
import ContinuousAccountPicker from './ContinuousAccountPicker.vue'
import ContinuousGroupMembers from './ContinuousGroupMembers.vue'
import ContinuousHandling from './ContinuousHandling.vue'
import ContinuousPolicyRevision from './ContinuousPolicyRevision.vue'
import { CANDY_MODEL_CHOICES } from './modelChoices'
import {
  continuousSave, DEFAULT_FAILURE_THRESHOLD, inRange, newContinuousConfig, sameContinuousConfig, validContinuousConfig, validModel
} from './continuous'
import { useMonitorRequest, useMonitorSession } from './useMonitor'
import { usePolicyDraft } from './usePolicyDraft'
import { useContinuousEffort } from './useContinuousEffort'

type Choice = { id: number, name: string, type?: string }
type GroupType = NonNullable<MonitorConfig['account_type']>
function typeName(type: GroupType) {
  return type === 'oauth' ? 'OAuth' : 'API Key'
}
function initialPasses(policy?: MonitorPolicy) {
  // Only new policies default to one pass. When switching an existing
  // manual policy back to automatic, retain the previous three-pass preset.
  if (!policy) return 1
  const mode = policy.config.recovery_mode
  return recoveryThreshold(mode === 'manual' ? undefined : mode)
}
const props = defineProps<{ settings?: MonitorSettings, existing?: MonitorPolicy, accounts?: number[], group?: number }>()
const emit = defineEmits<{ close: [], saved: [policy: MonitorPolicy, preview: MonitorPreview], refreshed: [] }>()
const { t } = useI18n()
type Params = Record<string, string | number | undefined>
const text = (key: string, params: Params = {}) => t('admin.candyMonitor.continuous.' + key, params)
const editText = (key: string, params: Params = {}) => t('admin.candyEditor.' + key, params)
const session = useMonitorSession()
const { request, clear, current, failure, message, writing, expired, stepUp } = useMonitorRequest(session)
const { request: queryGroups, busy: groupsBusy, message: groupsError } = useMonitorRequest(session)
const { request: read, busy: reading, message: readError } = useMonitorRequest(session)
const form = ref<HTMLFieldSetElement>()
const scopes = ['group', 'accounts'] as const
const questionModes = ['random', 'fixed'] as const
const editing = shallowRef(props.existing)
const initial = props.existing
const latest = shallowRef<MonitorPolicy>()
const reloaded = ref(false)
const freshSettings = shallowRef<MonitorSettings>()
const settings = computed(() => freshSettings.value && freshSettings.value.version >= (props.settings?.version ?? 0)
  ? freshSettings.value : props.settings)
const draft = ref<MonitorConfig>({
  ...newContinuousConfig(), ...editing.value?.config,
  account_ids: [...(editing.value?.config.account_ids ?? props.accounts ?? [])],
  group_id: editing.value?.config.group_id ?? props.group ?? 0
})
const scope = ref<typeof scopes[number]>(draft.value.account_ids.length ? 'accounts' : 'group')
const groupType = ref<GroupType | ''>(draft.value.account_type ?? '')
const autoRestore = ref(draft.value.recovery_mode !== 'manual')
const restorePasses = ref<number | undefined>(initialPasses(editing.value))
const restoreCondition = computed(() => restorePasses.value === undefined ? undefined : automaticRecoveryMode(restorePasses.value))
const running = computed(() => editing.value?.state === 'enabled')
// Deep links can open the form before its first settings read has finished.
// Retain the original site revision while editing an active policy.
const siteVersion = ref(settings.value?.version)
watch(() => settings.value?.version, version => { siteVersion.value ??= version })
const siteChanged = computed(() => running.value && (
  !inRange(siteVersion.value, Number.MAX_SAFE_INTEGER) || siteVersion.value !== settings.value?.version
))
const groups = shallowRef<Choice[]>([])
const names = reactive(new Map<number, string>((props.existing?.targets ?? []).map(row => [row.account_id, row.name])))
const accountTypes = reactive(new Map<number, GroupType>())
const source = computed(() => groups.value.find(row => row.id === draft.value.group_id))
const destinations = computed(() => groups.value.filter(row => row.id !== draft.value.group_id))
const destination = computed(() => destinations.value.find(row => row.id === draft.value.target_group_id))
const moveAllowed = computed(() => scope.value === 'group' && settings.value?.mode === 'standard')
const automatic = computed(() => draft.value.failure_action !== 'none')
const validRecovery = computed(() => !automatic.value || !autoRestore.value || !!restoreCondition.value)
const validInterval = computed(() => inRange(draft.value.interval_seconds, 604800))
const blocked = computed(() => (latest.value || editing.value)?.targets.some(row => ['removed', 'conflict'].includes(row.membership)))
const autoName = computed(() => {
  const ids = draft.value.account_ids
  const groupName = source.value && groupType.value ? source.value.name + ' · ' + typeName(groupType.value) : source.value?.name
  const name = scope.value === 'group' ? groupName : ids.length === 1 ? accountLabel(ids[0]) :
    ids.length ? t('admin.candyMonitor.continuous.accountCount', { count: ids.length }, ids.length) : ''
  return Array.from(name ? text('autoName', { name }) : t('admin.candyMonitor.title')).slice(0, 64).join('').trim()
})
const config = computed<MonitorConfig>(() => {
  const previous = editing.value?.config
  const value = {
    ...draft.value, name: draft.value.name.trim() || autoName.value,
    account_ids: scope.value === 'accounts' ? [...draft.value.account_ids] : [],
    group_id: scope.value === 'group' ? draft.value.group_id : 0,
    target_group_id: draft.value.failure_action === 'move' ? draft.value.target_group_id : 0,
    // A disabled input may hold an invalid draft. Preserve the saved threshold on edits.
    failure_threshold: automatic.value ? draft.value.failure_threshold : previous?.failure_threshold ?? DEFAULT_FAILURE_THRESHOLD
  }
  // Discard inactive fields from a copy. Keep the visible draft intact if
  // the administrator returns to a previous scope or failure action.
  if (scope.value === 'group' && groupType.value) value.account_type = groupType.value
  else delete value.account_type
  const preserveDefault = previous?.failure_action === value.failure_action && previous?.recovery_mode === undefined &&
    autoRestore.value && restoreCondition.value === 'three_passes'
  if (automatic.value && !preserveDefault) value.recovery_mode = autoRestore.value ? restoreCondition.value : 'manual'
  else delete value.recovery_mode
  return value
})
const summary = computed(() => {
  if (scope.value === 'group') {
    if (!source.value || groupsBusy.value || groupsError.value) return
    return {
      label: text('dynamicScope'),
      names: source.value.name + ' · #' + source.value.id,
      type: groupType.value ? typeName(groupType.value) : editText('allTypes')
    }
  }
  const ids = draft.value.account_ids
  if (!ids.length) return
  // A filter on the picker never changes the scope. Only describe types we
  // have actually seen, so an off-page selection cannot inherit a filter.
  const types = new Set(ids.map(id => accountTypes.get(id)))
  return {
    label: t('admin.candyMonitor.continuous.accountCount', { count: ids.length }, ids.length),
    names: ids.slice(0, 3).map(accountLabel).join(' / ') + (ids.length > 3 ? ' …' : ''),
    type: types.has(undefined) ? '' : [...types].map(type => type && typeName(type)).join(' + ')
  }
})
function snapshot() {
  // Only user-editable values matter. Search results, page and asynchronously
  // resolved account names cannot turn a pristine form into a dirty one.
  const value = config.value
  return JSON.stringify([
    scope.value, value.group_id, [...value.account_ids].sort((a, b) => a - b),
    draft.value.name, draft.value.model, value.effort, value.mode, value.interval_seconds, value.failure_action,
    value.failure_threshold, value.target_group_id, value.account_type, value.recovery_mode,
    automatic.value && autoRestore.value ? restorePasses.value : null
  ])
}
const { dirty, confirming, requestClose, keep, discard, start } = usePolicyDraft({
  active: () => !expired.value, writing: () => writing.value, snapshot, close: () => emit('close')
})
const locked = computed(() => writing.value || reading.value || confirming.value || expired.value)
const ready = computed(() => props.existing === initial && validRecovery.value && validContinuousConfig(config.value) && !blocked.value && !latest.value &&
  (scope.value !== 'group' || (!groupsBusy.value && !!source.value && !groupsError.value)) &&
  (config.value.failure_action !== 'move' || (moveAllowed.value && !!destination.value)) &&
  !siteChanged.value)
const lockWrite = computed(() => ['unconfirmed', 'forbidden', 'missing'].includes(failure.value))
const reviewable = computed(() => ready.value && !locked.value && !readError.value &&
  !lockWrite.value && failure.value !== 'conflict' && failure.value !== 'siteChanged')
const canSave = computed(() => reviewable.value && (!editing.value || dirty.value))
const { choices: effortChoices, hint: effortHint, coverage: effortCoverage, busy: effortBusy, failure: effortFailure, retry: retryEfforts } =
  useContinuousEffort(session, config, editing, reviewable)
const canRefresh = computed(() => !expired.value && !lockWrite.value &&
  (siteChanged.value || failure.value === 'siteChanged' || failure.value === 'conflict' || !!blocked.value || !!readError.value))
const editorError = computed(() => {
  if (lockWrite.value) return message.value
  if (readError.value) return readError.value
  if (blocked.value) return text('pendingHint')
  if (latest.value) return ''
  if (siteChanged.value || failure.value === 'siteChanged') return editText('siteChanged')
  if (failure.value === 'previewFailed') return editText('previewDraft')
  if (failure.value === 'invalid') return editText('invalid')
  return message.value
})
const saveWarning = computed(() => {
  if (editorError.value || latest.value) return ''
  if (running.value) return editText('pauseOnSave')
  if (!settings.value) return text('settingsUnavailable')
  if (!settings.value.fleet_ready) return editText('fleetPending')
  return ''
})
const saveIssue = computed<{ message: string, field?: string } | undefined>(() => {
  if (canSave.value || editorError.value || latest.value || locked.value) return
  if (!validInterval.value) return { message: editText('checkInterval'), field: 'interval_seconds' }
  if (scope.value === 'accounts' && !draft.value.account_ids.length) return { message: text('addAccount'), field: 'account_search' }
  if (scope.value === 'group') {
    if (groupsBusy.value) return { message: t('common.loading') }
    if (groupsError.value) return { message: editText('retryGroups'), field: 'retry_groups' }
    if (!groups.value.length) return { message: text('noGroups'), field: 'retry_groups' }
    if (!source.value) return { message: text('chooseGroup'), field: 'group_id' }
  }
  if (!validModel(draft.value.model)) return { message: editText('checkModel'), field: 'model' }
  if (!validCandyEffort(draft.value.effort)) return { message: t('admin.candyEvaluation.selectEffort'), field: 'effort' }
  if (automatic.value && !inRange(draft.value.failure_threshold, 100)) {
    return { message: editText('checkThreshold'), field: 'failure_threshold' }
  }
  if (draft.value.failure_action === 'move') {
    if (!moveAllowed.value) return { message: text('moveMode'), field: 'failure_action' }
    if (!destination.value) return destinations.value.length
      ? { message: text('chooseTarget'), field: 'target_group_id' }
      : { message: editText('noDestination'), field: 'failure_action' }
  }
  if (!validRecovery.value) return { message: editText('checkRecovery'), field: 'recovery_passes' }
  return { message: editText(editing.value && !dirty.value ? 'unchanged' : 'invalid') }
})
const saveHint = computed(() => saveIssue.value?.message)
const missingField = computed(() => saveIssue.value?.field)
function focusMissing() {
  if (locked.value || !missingField.value) return
  const field = missingField.value === 'failure_action'
    ? form.value?.querySelector('[name="failure_action"]:checked:enabled') ??
      form.value?.querySelector('[name="failure_action"]:enabled')
    : form.value?.elements.namedItem(missingField.value)
  if (field instanceof HTMLElement) field.focus()
}

function remember(rows: Choice[]) {
  for (const row of rows) {
    names.set(row.id, row.name)
    if (row.type === 'oauth' || row.type === 'apikey') accountTypes.set(row.id, row.type)
  }
}
function accountLabel(id: number) {
  const name = names.get(id)
  return name ? name + ' · #' + id : t('admin.candyMonitor.account', { id })
}
function loadGroups() {
  queryGroups(async signal => {
    const items: Choice[] = []
    for (let page = 1; !signal.aborted && current(); page++) {
      const response = await listGroups(page, 100, { platform: 'openai', status: 'active' }, { signal })
      for (const group of response.items) items.push({ id: group.id, name: group.name })
      if (!response.items.length || !(response.pages > page)) break
    }
    return items
  }, data => { groups.value = data })
}
onMounted(loadGroups)
watch(scope, next => {
  if (next === 'accounts' && draft.value.failure_action === 'move') {
    draft.value.failure_action = 'none'
    draft.value.target_group_id = 0
  }
})
watch(() => draft.value.group_id, id => {
  if (id === draft.value.target_group_id) draft.value.target_group_id = 0
})

function readLatest() {
  if (locked.value || !canRefresh.value || !current()) return
  const existing = editing.value
  const isCurrentSite = (site: MonitorSettings) =>
    Number.isSafeInteger(site.version) && site.version >= Math.max(1, siteVersion.value ?? 0, settings.value?.version ?? 0)
  read(async signal => {
    const site = await api.settings(signal)
    if (signal.aborted || !current() || !isCurrentSite(site)) throw { status: 409 }
    const policy = existing ? await api.policy(existing.id, signal) : undefined
    if (!isCurrentSite(site)) throw { status: 409 }
    if (existing && (!policy || policy.id !== existing.id || !Number.isSafeInteger(policy.version) ||
      policy.version < (latest.value?.version ?? existing.version) ||
      !policy.config.interval_seconds || !validContinuousConfig(policy.config))) throw { status: 409 }
    return { site, policy }
  }, ({ site, policy }) => {
    // A changed policy needs an explicit replacement. Do not silently rebase
    // a stale draft onto an updated revision or revive a stopped site.
    if (existing && policy && (policy.version !== existing.version || policy.state !== existing.state ||
        !sameContinuousConfig(existing.config, policy.config) ||
        policy.targets.some(row => ['removed', 'conflict'].includes(row.membership)))) {
      latest.value = policy
    } else {
      latest.value = undefined
      editing.value = policy
      reloaded.value = true
      clear()
    }
    freshSettings.value = site
    siteVersion.value = site.version
    loadGroups()
    emit('refreshed')
  })
}
function replaceDraft() {
  const item = latest.value
  if (!item || locked.value || blocked.value || readError.value || !current()) return
  editing.value = item
  draft.value = { ...item.config, account_ids: [...item.config.account_ids] }
  scope.value = item.config.group_id ? 'group' : 'accounts'
  groupType.value = item.config.account_type ?? ''
  autoRestore.value = item.config.recovery_mode !== 'manual'
  restorePasses.value = initialPasses(item)
  names.clear()
  accountTypes.clear()
  remember(item.targets.map(row => ({ id: row.account_id, name: row.name })))
  latest.value = undefined
  reloaded.value = false
  clear()
  start()
}
function save() {
  if (!canSave.value) return
  const before = config.value
  const existing = editing.value
  const valid = () => current() && ready.value && existing === editing.value &&
    sameContinuousConfig(before, config.value)
  // Only the card action can authorize starting a policy or the site.
  request(continuousSave(before, false, existing, siteVersion.value, valid), ({ policy, preview }) => {
    start()
    emit('saved', policy, preview)
  }, true)
}
</script>

<style scoped>
:global(.modal-content.drawer-content.drawer-wide:has(.candy-policy-editor)) { max-width: 48rem; }
:global(.drawer-content:has(.candy-policy-editor) > .modal-body) { padding-block: 1.5rem; }
.policy-form {
  --row-gap: 1rem;
  --section-gap: 1.375rem;
  container: policy-editor / inline-size;
  @apply grid grid-cols-1;
  gap: var(--section-gap);
}
.policy-section {
  @apply grid min-w-0 grid-cols-1;
  gap: var(--row-gap);
}
.schedule {
  @apply border-t border-gray-100 dark:border-dark-700;
  padding-top: var(--section-gap);
}
.section-title { @apply text-[15px] font-semibold leading-6; }
.schedule-header { @apply col-span-full flex min-w-0 flex-wrap items-center justify-between gap-2; }
.question-type { @apply inline-flex items-center gap-2; }
.question-option { @apply relative grid min-w-20; }
.question-option input {
  @apply absolute inset-0 m-0 h-full w-full cursor-pointer appearance-none rounded-md disabled:cursor-not-allowed;
}
.question-option span {
  @apply pointer-events-none relative inline-flex min-h-8 items-center justify-center rounded-md px-3 text-[13px] font-medium text-gray-600 dark:text-gray-300;
}
.question-option input:checked + span { @apply bg-white text-primary-700 shadow-sm dark:bg-dark-900 dark:text-primary-300; }
.question-option input:focus-visible + span { @apply ring-2 ring-primary-500; }
#monitor-question-hint { @apply grid; }
#monitor-question-hint span { grid-area: 1 / 1; }
.scope-line { @apply flex min-w-0 flex-wrap items-center justify-between gap-2 border-t border-gray-100 pt-4 dark:border-dark-700; }
.group-settings { @apply grid min-w-0 grid-cols-1 gap-3; }
.policy-form :deep(.field-line) { @apply grid min-w-0 grid-cols-1 items-start gap-y-1.5; }
.policy-form :deep(.field-title) { @apply text-sm font-medium leading-5 text-gray-800 dark:text-gray-200; }
.scope-options {
  @apply inline-grid grid-cols-2 gap-1 rounded-lg bg-gray-100 p-[3px] dark:bg-dark-700;
}
.scope-options button {
  @apply inline-flex min-h-8 items-center justify-center gap-1.5 rounded-md px-4 py-1 text-[13px] font-medium text-gray-600 transition-colors hover:text-gray-900 dark:text-gray-300 dark:hover:text-gray-100;
}
.scope-options button[aria-pressed="true"] {
  @apply bg-white text-primary-700 shadow-sm dark:bg-dark-900 dark:text-primary-300;
}
.input {
  @apply h-[42px] min-w-0 rounded-xl px-3.5 py-2 text-sm dark:[color-scheme:dark];
}
.input[aria-invalid="true"] { @apply border-red-400 dark:border-red-500; }
.policy-form :deep(.select-control), .with-icon { @apply relative block min-w-0; }
.policy-form :deep(.select-control select) { @apply appearance-none truncate pr-8; }
.policy-form :deep(.select-control svg), .with-icon :deep(svg) {
  @apply pointer-events-none absolute top-1/2 -translate-y-1/2 text-gray-500 dark:text-dark-300;
}
.policy-form :deep(.select-control svg) { @apply right-2.5; }
.with-icon :deep(svg) { @apply left-2.5; }
.with-icon .input { @apply pl-8; }
.name-control, .interval-number { @apply relative block min-w-0; }
.interval-number > span {
  @apply pointer-events-none absolute inset-y-0 right-3 flex items-center text-xs text-gray-500 dark:text-gray-400;
}
.interval-controls {
  @apply grid min-w-0 items-center gap-x-4 gap-y-2;
  grid-template-columns: minmax(7rem, 1fr) minmax(10rem, 1.5fr);
}
.interval-number input {
  @apply pr-9;
  appearance: textfield;
}
.interval-number input::-webkit-inner-spin-button, .interval-number input::-webkit-outer-spin-button { appearance: none; }
.shortcuts { @apply grid min-w-0 gap-1; }
.model-settings {
  @apply grid min-w-0 items-start gap-x-4 gap-y-2;
  grid-template-columns: minmax(0, 1fr) minmax(9.5rem, 36%);
}
.model-choices { @apply col-span-full grid-cols-2; }
.interval-choices { @apply grid-cols-3 tabular-nums; }
.shortcuts button {
  @apply min-h-8 rounded-lg border border-gray-200 bg-white px-1.5 dark:border-dark-600 text-xs font-medium text-slate-600 transition-colors hover:bg-slate-100 hover:text-primary-700 dark:bg-dark-700 dark:text-dark-200 dark:hover:bg-dark-600 dark:hover:text-primary-300;
}
.shortcuts button[aria-pressed="true"] {
  @apply border-primary-200 bg-primary-50 font-medium text-primary-800 dark:border-primary-700 dark:bg-primary-900/40 dark:text-primary-200;
}
.policy-form button:disabled { @apply cursor-not-allowed opacity-50; }
.policy-form button:focus-visible, .jump-to-field:focus-visible {
  @apply rounded-md outline-none ring-2 ring-primary-500 ring-offset-2 dark:ring-offset-dark-800;
}
.hint { @apply text-xs font-normal leading-[1.125rem] text-gray-500 dark:text-gray-400; }
.caution { @apply text-xs leading-[1.125rem] text-amber-800 dark:text-amber-300; }
.aligned-note { margin-top: calc(0.375rem - var(--row-gap)); }

.save-context { @apply mr-auto min-w-0 basis-full sm:basis-40 sm:grow; }
.jump-to-field {
  @apply inline-flex min-h-8 items-center gap-1.5 text-left font-medium text-primary-700 hover:underline dark:text-primary-300;
}
.scope-summary {
  @apply flex min-w-0 items-center gap-2 text-xs leading-5 text-gray-600 dark:text-gray-300;
}
.scope-summary :deep(svg) { @apply text-gray-500 dark:text-gray-400; }
@container policy-editor (min-width: 415px) {
  .group-settings { @apply grid-cols-2 gap-4; }
}
@container policy-editor (min-width: 500px) {
  .shortcuts { @apply gap-x-2; }
  .model-choices { @apply grid-cols-4; }
  .interval-controls { grid-template-columns: minmax(0, 1fr) minmax(0, 1.25fr); }
}
@container policy-editor (min-width: 675px) {
  .schedule { grid-template-columns: minmax(0, 2fr) minmax(0, 1fr); column-gap: 1.5rem; align-items: start; }
  .schedule > p { grid-column: 1 / -1; }
  .interval-controls { grid-template-columns: minmax(0, 1fr); }
  .model-choices, .interval-choices { @apply gap-1.5; }
  .shortcuts button { @apply px-1; }
}
@container policy-editor (max-width: 499px) {
  .model-settings { @apply gap-x-2; grid-template-columns: minmax(0, 1fr) minmax(8rem, 40%); }
  .model-settings select.input { @apply pl-2.5; }
  .scope-options button { @apply min-h-8 gap-1 whitespace-nowrap px-2.5; }
  .scope-options svg { display: none; }
  .question-option { min-width: 4.25rem; }
  .question-option span { @apply min-h-9 px-2; }
  .question-type:lang(en) #monitor-question-label { @apply sr-only; }
  .shortcuts button { @apply min-h-9; }
  .model-choices { @apply gap-1.5; }
}
@container policy-editor (max-width: 309px) {
  .interval-controls, .model-settings { grid-template-columns: minmax(0, 1fr); }
  .scope-options button { @apply px-2; }
}
@media (min-width: 360px) and (max-width: 639px) {
  :global(.drawer-content:has(.candy-policy-editor) > .modal-footer .btn) { padding-inline: 0.75rem; }
}
@media (max-width: 639px) {
  .save-context { @apply grid min-h-8 items-center; }
  .save-context.issue .jump-to-field { line-height: 1rem; }
  :global(.drawer-content:has(.candy-policy-editor) > .modal-header),
  :global(.drawer-content:has(.candy-policy-editor) > .modal-footer) { padding-block: 0.625rem; }
  :global(.drawer-content:has(.candy-policy-editor) > .modal-body) { padding-block: 1rem; }
  .policy-form { --row-gap: 0.875rem; --section-gap: 1rem; }
}
@media (min-width: 640px) and (max-height: 960px) {
  .policy-form { --row-gap: 0.75rem; --section-gap: 0.875rem; }
  .scope-line { padding-top: var(--section-gap); }
  :global(.drawer-content:has(.candy-policy-editor) > .modal-body) { padding-block: 0.75rem; }
}
</style>
