<template>
  <section data-testid="candy-monitor-settings" :class="{ 'card overflow-hidden': !dashboard }" class="text-sm text-gray-900 dark:text-gray-100">
    <MonitorOverview
      v-if="dashboard" :site="settings" :busy="busy" :writing="writing" :expired="expired"
      :refreshing="refreshing" :cannot-create="cannotCreate" :notice="notice"
      :hint="settings && (!fleetReady || (settings.mode === 'standard' && !settings.guard_ready)) ? guardHint : ''"
      :error="!dialog ? message : ''" @retry="refresh" @stop="open('stop')"
      @create="emit('create')" @refresh="emit('refresh')" @unresolved="emit('unresolved')"
    />
    <div v-else class="space-y-4 p-4 sm:p-5">
      <div class="flex flex-wrap items-start justify-between gap-3">
        <div class="flex min-w-0 items-start gap-3">
          <span class="rounded-xl bg-primary-50 p-2.5 text-primary-700 dark:bg-primary-900/30 dark:text-primary-300">
            <Icon name="beaker" aria-hidden="true" />
          </span>
          <div class="min-w-0">
            <div class="flex flex-wrap items-center gap-2">
              <h2 class="text-lg font-semibold">{{ t('admin.candyMonitor.title') }}</h2>
              <template v-if="settings && !expired">
                <span class="badge" :class="settings.enabled ? 'badge-success' : 'badge-gray'">
                  {{ t(settings.enabled ? 'common.enabled' : 'common.disabled') }}
                </span>
                <span class="text-xs text-gray-500 dark:text-gray-400">{{ label(settings.mode) }}</span>
                <span v-if="fleetReady" class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.candyMonitor.settings.fleetReady') }}</span>
              </template>
            </div>
            <p class="mt-1 text-xs leading-5 text-gray-600 dark:text-gray-400">{{ t('admin.candyMonitor.description') }}</p>
          </div>
        </div>
        <div class="flex flex-wrap gap-2">
          <RouterLink to="/admin/candy-monitor" class="btn btn-sm btn-secondary">
            {{ t('admin.candyMonitor.settings.open') }} <Icon name="arrowRight" size="sm" aria-hidden="true" />
          </RouterLink>
          <button type="button" class="btn btn-secondary btn-sm" data-testid="monitor-settings-edit" :disabled="!settings || busy || expired" @click="open('edit')">
            <Icon name="cog" size="sm" aria-hidden="true" />{{ t('admin.candyMonitor.settings.title') }}
          </button>
          <button type="button" class="btn btn-sm btn-secondary text-red-700 dark:text-red-300" :disabled="writing || expired" data-testid="monitor-emergency" @click="open('stop')">
            <Icon name="xCircle" size="sm" aria-hidden="true" />{{ t('admin.candyMonitor.settings.stop') }}
          </button>
        </div>
      </div>

      <div v-if="!dialog && message" role="alert" class="rounded-lg bg-red-50 p-3 text-red-800 dark:bg-red-900/30 dark:text-red-200">
        {{ message }}
        <button v-if="!expired" type="button" class="ml-2 underline" @click="refresh">{{ t('common.refresh') }}</button>
      </div>
      <template v-if="settings && !expired">
        <div class="flex flex-wrap items-center gap-x-6 gap-y-2 border-t border-gray-100 pt-3 text-xs tabular-nums text-gray-600 dark:border-dark-700 dark:text-gray-300">
          <span>{{ t('admin.candyDesk.inProgress') }} · {{ settings.running }}</span>
          <span>{{ t('admin.candyMonitor.settings.unresolved') }} · {{ settings.unresolved }}</span>
          <span>{{ formatDateTime(settings.as_of) }}</span>
        </div>
        <p v-if="!fleetReady" class="flex gap-2 rounded-lg bg-amber-50 p-3 text-xs leading-5 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200">
          <Icon name="shield" size="sm" class="mt-0.5 shrink-0" aria-hidden="true" />{{ guardHint }}
        </p>
        <details class="text-xs">
          <summary class="cursor-pointer text-gray-600 dark:text-gray-300">{{ t('admin.candyMonitor.continuous.legacySettings') }}</summary>
          <dl class="mt-2 grid gap-4 border-t border-gray-100 pt-4 tabular-nums dark:border-dark-700 sm:grid-cols-2">
            <div>
              <dt class="text-xs text-gray-600 dark:text-gray-400">{{ t('admin.candyMonitor.settings.budget') }}</dt>
              <dd class="mt-1 text-lg font-semibold">{{ settings.used + settings.reserved + settings.uncertain }} <span class="text-sm font-normal text-gray-500 dark:text-gray-400">/ {{ settings.daily_budget }}</span></dd>
              <dd class="mt-1 text-xs text-gray-600 dark:text-gray-400">{{ t('admin.candyMonitor.settings.cost', { ...settings }) }}</dd>
              <dd class="mt-1 text-xs text-gray-600 dark:text-gray-400">{{ t('admin.candyMonitor.settings.accountLimit', { count: settings.account_budget }) }}</dd>
            </div>
            <div>
              <dt class="text-xs text-gray-600 dark:text-gray-400">{{ t('admin.candyMonitor.settings.permissions') }}</dt>
              <dd class="mt-1 font-semibold leading-7">{{ t(groupReady && settings.allow_removal ? 'admin.candyMonitor.settings.removal' : 'admin.candyMonitor.settings.observe') }}</dd>
              <dd class="mt-1 text-xs text-gray-600 dark:text-gray-400">{{ t(groupReady && settings.allow_auto_restore ? 'admin.candyMonitor.settings.auto' : 'admin.candyMonitor.settings.manual') }}</dd>
            </div>
          </dl>
          <p v-if="fleetReady && guardHint" class="mt-3 flex gap-2 rounded-lg bg-amber-50 p-3 text-xs leading-5 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200">
            <Icon name="shield" size="sm" class="mt-0.5 shrink-0" aria-hidden="true" />{{ guardHint }}
          </p>
        </details>
      </template>
      <p v-else-if="busy" role="status">{{ t('common.loading') }}</p>
      <p v-if="notice && !expired" role="status" class="text-sm text-primary-700 dark:text-primary-300">{{ t('admin.candyMonitor.settings.' + notice) }}</p>
    </div>

    <MonitorDialog
      :show="!!dialog && !expired"
      :title="t(dialog === 'stop' ? 'admin.candyMonitor.settings.stop' : 'admin.candyMonitor.settings.title')"
      :width="dialog === 'stop' ? 'normal' : 'wide'"
      :placement="dialog === 'stop' ? 'center' : 'right'"
      :error="message"
      :writing="writing"
      @close="dialog === 'edit' ? guard.requestClose() : close()"
    >
      <p v-if="dialog === 'stop'" class="leading-6">{{ t('admin.candyMonitor.settings.stopHint') }}</p>
      <template v-else-if="draft">
        <fieldset class="min-w-0 space-y-4" :disabled="writing">
          <div v-if="settings" class="space-y-1 rounded-lg bg-gray-50 p-3 text-xs text-gray-700 dark:bg-dark-900 dark:text-dark-200">
            <p>{{ label(settings.mode) }}<template v-if="fleetReady"> · {{ t('admin.candyMonitor.settings.fleetReady') }}</template></p>
          </div>
          <p v-if="guardHint" class="text-xs text-amber-800 dark:text-amber-300">{{ guardHint }}</p>
          <component
            :is="section.legacy ? 'details' : 'div'" v-for="section in sections" :key="section.key"
            :class="section.legacy ? 'rounded-lg border border-gray-200 p-3 dark:border-dark-600' : ''"
            :data-testid="'monitor-settings-' + section.key"
          >
            <summary v-if="section.legacy" class="cursor-pointer text-sm font-medium">
              {{ t('admin.candyMonitor.continuous.legacySettings') }}
            </summary>
            <p v-if="section.legacy && settings" class="my-2 text-xs leading-5 text-gray-600 dark:text-dark-300">
              {{ t('admin.candyMonitor.continuous.legacyHint') }} {{ t('admin.candyMonitor.settings.cost', { ...settings }) }}
            </p>
            <div class="divide-y divide-gray-100 dark:divide-dark-700">
              <div v-for="key in section.flags" :key="key" class="flex items-center justify-between gap-4 py-3 first:pt-0">
                <div>
                  <p class="font-medium">{{ t('admin.candyMonitor.settings.' + key) }}</p>
                  <p class="input-hint">{{ t('admin.candyMonitor.settings.' + key + 'Hint') }}</p>
                </div>
                <Toggle
                  :model-value="draft[key]" :aria-label="t('admin.candyMonitor.settings.' + key)"
                  :data-testid="'monitor-' + key" :disabled="!draft[key] && !canEnable(key)"
                  class="disabled:cursor-not-allowed disabled:opacity-50"
                  @update:model-value="setFlag(key, $event)"
                />
              </div>
            </div>
            <div class="grid gap-3 sm:grid-cols-2">
              <label v-for="item in section.limits" :key="item.key" class="min-w-0">
                <span class="input-label">{{ t('admin.candyMonitor.settings.' + item.key) }}</span>
                <input v-model.number="draft[item.key]" :name="item.key" type="number" min="1" :max="item.max" step="1" required class="input" />
                <span class="input-hint">1 – {{ item.max }}</span>
              </label>
            </div>
          </component>
          <p v-if="!valid && !message" class="text-xs leading-5 text-gray-600 dark:text-dark-300" role="status">{{ disabledHint }}</p>
          <div class="space-y-1 rounded-xl bg-amber-50 p-3 text-sm leading-6 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200">
            <p class="font-semibold">{{ t('admin.candyMonitor.settings.changeHint') }}</p>
            <p>{{ t('admin.candyMonitor.settings.risk') }}</p>
          </div>
        </fieldset>
      </template>
      <template #footer>
        <button
          type="button" class="btn" :class="dialog === 'stop' ? 'btn-danger' : 'btn-primary'" data-testid="monitor-settings-submit"
          :disabled="busy || (dialog === 'edit' && !valid) || !!failure" @click="submit"
        >
          {{ t(writing ? 'common.processing' : dialog === 'stop' ? 'admin.candyMonitor.settings.confirmStop' : 'admin.candyMonitor.settings.save') }}
        </button>
      </template>
    </MonitorDialog>
    <PolicyDiscardDialog :show="guard.confirming.value" @keep="guard.keep" @discard="guard.discard" />
    <Teleport to="body">
      <TotpStepUpDialog :controller="stepUp" />
    </Teleport>
  </section>
</template>

<script setup lang="ts">
import { computed, onMounted, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { candyMonitorAPI as api, monitorOperationID, type MonitorSettings } from '@/api/admin/candyMonitor'
import Toggle from '@/components/common/Toggle.vue'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { Icon } from '@/components/icons'
import { formatDateTime } from '@/utils/format'
import MonitorDialog from './MonitorDialog.vue'
import PolicyDiscardDialog from './PolicyDiscardDialog.vue'
import { usePolicyDraft } from './usePolicyDraft'
import MonitorOverview from './MonitorOverview.vue'
import { useMonitorMessages, useMonitorRequest } from './useMonitor'

const props = defineProps<{ dashboard?: boolean, refreshing?: boolean, cannotCreate?: boolean }>()
const emit = defineEmits<{ loaded: [settings?: MonitorSettings], changed: [], refresh: [], create: [], unresolved: [] }>()
const { t } = useI18n()
const { label, reason } = useMonitorMessages()
const { request, clear, failure, message, busy, writing, expired, stepUp } = useMonitorRequest()
const settings = shallowRef<MonitorSettings>()
const dialog = ref<'edit' | 'stop'>()
const draft = ref<MonitorSettings>()
const notice = ref<'stopped' | 'saved'>()
const permissions = ['enabled', 'allow_removal', 'allow_auto_restore'] as const
const limits = [{ key: 'daily_budget', max: 10000 }, { key: 'account_budget', max: 100 }, { key: 'concurrency', max: 8 }] as const

// Keep legacy authorization and budgets editable without presenting them as interval policy controls.
const sections = [
  { key: 'site', legacy: false, flags: permissions.filter(key => key === 'enabled'), limits: limits.filter(l => l.key === 'concurrency') },
  { key: 'legacy', legacy: true, flags: permissions.filter(key => key !== 'enabled'), limits: limits.filter(l => l.key !== 'concurrency') }
]

const fleetReady = computed(() => settings.value?.fleet_ready === true)
const groupReady = computed(() => fleetReady.value && settings.value?.mode === 'standard' && settings.value.guard_ready)
const guardHint = computed(() => {
  const site = settings.value
  if (!site || groupReady.value) return ''
  if (!fleetReady.value) return t('admin.candyMonitor.settings.fleetPending')
  if (site.mode === 'shared') return t('admin.candyMonitor.settings.shared')
  if (site.mode === 'isolated') return t('admin.candyMonitor.settings.isolated')
  return reason(site.guard_reason || 'guard_unavailable')
})
const disabledHint = computed(() => {
  const form = draft.value
  const previous = settings.value
  if (!form || !previous) return t('admin.candyMonitor.continuous.settingsUnavailable')
  if (!limits.every(({ key, max }) => Number.isInteger(form[key]) && form[key] >= 1 && form[key] <= max)) {
    return t('admin.candyDesk.invalidLimits')
  }
  if ((form.enabled && !fleetReady.value) || (form.allow_removal && (!form.enabled || !groupReady.value)) ||
      (form.allow_auto_restore && !form.allow_removal)) return t('admin.candyDesk.invalidPermissions')
  const changed = permissions.some(key => form[key] !== previous[key]) ||
    limits.some(({ key }) => form[key] !== previous[key])
  return changed ? '' : t('admin.candyDesk.settingsSavedHint')
})
const valid = computed(() => !disabledHint.value)

function canEnable(key: typeof permissions[number]) {
  if (key === 'enabled') return fleetReady.value
  return groupReady.value && draft.value?.enabled && (key === 'allow_removal' || draft.value.allow_removal)
}

function setFlag(key: typeof permissions[number], next: boolean) {
  if (!draft.value || (next && !canEnable(key))) return
  draft.value[key] = next
  if (!draft.value.enabled) draft.value.allow_removal = false
  if (!draft.value.allow_removal) draft.value.allow_auto_restore = false
}

function apply(site: MonitorSettings) {
  settings.value = site
  emit('loaded', site)
}
function refresh() {
  if (dialog.value) return
  notice.value = undefined
  return request(api.settings, apply)
}
function refreshSnapshot() {
  if (busy.value || dialog.value || expired.value || failure.value) return
  return request(api.settings, apply)
}
const guard = usePolicyDraft({
  active: () => dialog.value === 'edit' && !expired.value,
  writing: () => writing.value,
  snapshot: () => JSON.stringify(draft.value) || '',
  close
})
function open(action: 'stop' | 'edit') {
  if (writing.value || expired.value || (action === 'edit' && props.dashboard)) return
  clear()
  notice.value = undefined
  draft.value = settings.value && { ...settings.value }
  dialog.value = action
  guard.start()
}
function close() {
  if (writing.value) return
  const reload = !!failure.value || !settings.value
  clear()
  draft.value = dialog.value = undefined
  if (reload) refresh()
}
function submit() {
  if (busy.value || failure.value || !dialog.value || expired.value) return
  const stop = dialog.value === 'stop'
  if (!stop && !valid.value) return
  const op = monitorOperationID()
  const value = draft.value && { ...draft.value }
  request(() => stop ? api.stop(op) : api.updateSettings(value!, op), site => {
    apply(site)
    notice.value = stop ? 'stopped' : 'saved'
    dialog.value = draft.value = undefined
    emit('changed')
  }, true)
}

watch(expired, revoked => {
  if (!revoked) return
  dialog.value = draft.value = settings.value = notice.value = undefined
  emit('loaded', undefined)
}, { flush: 'sync' })

watch(failure, code => {
  if (code && !dialog.value) {
    settings.value = undefined
    emit('loaded', undefined)
  }
})
onMounted(refresh)
defineExpose({ refresh, refreshSnapshot, dialog, busy, writing })
</script>
