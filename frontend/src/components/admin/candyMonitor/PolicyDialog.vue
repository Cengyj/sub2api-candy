<template>
  <MonitorDialog
    :show="!!id && !expired" placement="right" width="extra-wide"
    :title="(op ? t('admin.candyMonitor.op.' + op) : t('admin.candyMonitor.policyDetails')) + (id ? ' #' + id : '')"
    :error="message || (outdated ? t('admin.candyMonitor.error.expired') : '')" :writing="writing"
    @close="emit('close')"
  >
    <p v-if="busy && !writing" role="status" class="py-4 text-gray-500 dark:text-gray-400">{{ t('common.loading') }}</p>
    <template v-else-if="policy">
      <header class="flex flex-wrap items-center justify-between gap-3">
        <div class="flex flex-wrap items-center gap-2">
          <span class="badge" :class="enabled ? 'badge-success' : 'badge-gray'">{{ label(policy.state) }}</span>
          <span class="font-semibold">{{ t('admin.candyMonitor.continuous.legacy') }}</span>
          <span class="text-xs text-gray-600 dark:text-gray-400">{{ t('admin.candyMonitor.version', { version: policy.version }) }}</span>
        </div>
        <button v-if="!op && !message" type="button" class="btn btn-secondary btn-sm" data-testid="monitor-policy-edit" @click="edit">
          <Icon name="edit" size="sm" aria-hidden="true" />{{ t('admin.candyMonitor.editor.edit') }}
        </button>
      </header>

      <div v-if="op" role="alert" class="flex items-start gap-2 border-l-2 border-amber-500 bg-amber-50 p-3 leading-6 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200">
        <Icon name="exclamationTriangle" class="mt-1 shrink-0" size="sm" aria-hidden="true" />
        <div class="min-w-0 space-y-1">
          <p>{{ t('admin.candyMonitor.hint.' + op) }}</p>
          <p v-if="op === 'observe-once'">{{ t('admin.candyMonitor.preview.upper', { count: policyScope(policy) * policy.config.rounds }) }}</p>
          <p v-if="op === 'enable' || op === 'observe-once'">{{ t('admin.candyMonitor.costRisk') }}</p>
        </div>
      </div>

      <section class="space-y-3 border-t border-gray-200 pt-4 dark:border-dark-700">
        <h3 class="font-semibold">{{ t('admin.candyDetail.authorization') }}</h3>
        <dl class="grid gap-x-4 gap-y-3 tabular-nums sm:grid-cols-3">
          <div v-if="policy.config.group_id && policy.group_name" class="min-w-0">
            <dt class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.candyMonitor.editor.source') }}</dt>
            <dd class="mt-1">{{ policy.group_name }} #{{ policy.config.group_id }}</dd>
          </div>
          <div v-if="policy.expires_at">
            <dt class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.candyMonitor.validUntil') }}</dt>
            <dd class="mt-1">{{ formatDateTime(policy.expires_at) || '—' }}</dd>
          </div>
          <div>
            <dt class="text-xs text-gray-500 dark:text-gray-400">{{ t('admin.candyMonitor.removalUntil') }}</dt>
            <dd class="mt-1" data-testid="monitor-policy-grant">
              <template v-if="policy.removal_until">
                {{ formatDateTime(policy.removal_until) || '—' }}
                <span v-if="!armed" class="text-xs text-gray-500 dark:text-gray-400"> · {{ label('expired') }}</span>
              </template>
              <template v-else>{{ t('admin.candyMonitor.notAuthorized') }}</template>
            </dd>
          </div>
        </dl>
        <div v-if="!op" class="space-y-1 text-xs leading-5 text-gray-600 dark:text-gray-300">
          <p>{{ t('admin.candyMonitor.rules') }}</p>
          <p v-if="blocked" class="text-amber-800 dark:text-amber-300">{{ blocked }}</p>
          <p v-else-if="enabled && !armed && !canArm">{{ t('admin.candyMonitor.noRemoval') }}</p>
        </div>
      </section>

      <PolicySummary
        v-if="!requiresPreview || preview" class="legacy-summary border-t border-gray-200 pt-4 dark:border-dark-700"
        :config="preview?.config || policy.config" :targets="preview?.targets || policy.targets || []" :preview="preview"
        @run="openRun"
      />
      <p v-if="op === 'arm-removal' && preview && !preview.removal_block && !fitsApproval" role="alert" class="text-amber-800 dark:text-amber-300">{{ t('admin.candyMonitor.approvalWindow') }}</p>
    </template>
    <template #footer>
      <template v-if="op">
        <button type="button" class="btn btn-secondary" :disabled="writing" @click="back">{{ t('common.back') }}</button>
        <button v-if="requiresPreview && (outdated || failure)" type="button" class="btn btn-primary" :disabled="busy" @click="choose(op)">{{ t('admin.candyMonitor.preview.button') }}</button>
        <button v-else type="button" class="btn" :class="op === 'arm-removal' ? 'btn-danger' : 'btn-primary'" data-testid="monitor-policy-confirm" :disabled="!canSubmit" @click="submit">
          {{ t(writing ? 'common.processing' : 'admin.candyMonitor.confirm.' + op) }}
        </button>
      </template>
      <template v-else-if="policy && !message">
        <button type="button" class="btn btn-secondary" @click="openRuns">{{ t('admin.candyMonitor.tabs.runs') }}</button>
        <button v-if="enabled" type="button" class="btn btn-secondary" data-testid="monitor-pause" @click="choose('pause')">{{ t('admin.candyMonitor.op.pause') }}</button>
        <button v-if="armed" data-testid="monitor-disarm" type="button" class="btn btn-secondary" @click="choose('disarm-removal')">{{ t('admin.candyMonitor.op.disarm-removal') }}</button>
        <button v-else-if="enabled" type="button" class="btn btn-secondary" data-testid="monitor-arm" :disabled="!canArm" @click="choose('arm-removal')">{{ t('admin.candyMonitor.op.arm-removal') }}</button>
        <button v-if="enabled" type="button" class="btn btn-primary" data-testid="monitor-once" :disabled="!!blocked" @click="choose('observe-once')">{{ t('admin.candyMonitor.op.observe-once') }}</button>
        <button v-else type="button" class="btn btn-primary" data-testid="monitor-enable" :disabled="!!blocked" @click="choose('enable')">{{ t('admin.candyMonitor.op.enable') }}</button>
      </template>
      <button v-else-if="message" type="button" class="btn btn-secondary" @click="load">{{ t('common.refresh') }}</button>
    </template>
  </MonitorDialog>
  <TotpStepUpDialog :controller="stepUp" />
</template>

<script setup lang="ts">
import { computed, ref, shallowRef, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { useTimestamp } from '@vueuse/core'
import { candyMonitorAPI as api, monitorOperationID, type MonitorPolicy, type MonitorPolicyOp, type MonitorPreview, type MonitorSettings } from '@/api/admin/candyMonitor'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { Icon } from '@/components/icons'
import { formatDateTime } from '@/utils/format'
import MonitorDialog from './MonitorDialog.vue'
import PolicySummary from './PolicySummary.vue'
import { activationIssue, policyScope, removalSpec, verifyPreview } from './policy'
import { useMonitorMessages, useMonitorRequest } from './useMonitor'

const props = defineProps<{ id?: number, settings?: MonitorSettings }>()
const emit = defineEmits<{ close: [], edit: [policy: MonitorPolicy], changed: [action: MonitorPolicyOp, id: number], run: [id: number], runs: [id: number] }>()
const { t } = useI18n()
const { label } = useMonitorMessages()
const { request, clear, message, failure, busy, writing, expired, current, stepUp } = useMonitorRequest()
const policy = shallowRef<MonitorPolicy>()
const op = ref<MonitorPolicyOp>()
const preview = shallowRef<MonitorPreview>()
const now = useTimestamp({ interval: 1000 })
const enabled = computed(() => policy.value?.state === 'enabled')
const armed = computed(() => !!policy.value?.removal_until && Date.parse(policy.value.removal_until) > now.value)
const blocked = computed(() => {
  if (!props.settings) return t('admin.candyMonitor.continuous.settingsUnavailable')
  if (!props.settings.fleet_ready) return t('admin.candyMonitor.settings.fleetPending')
  if (!props.settings.enabled) return t('admin.candyMonitor.siteOff')
  if (enabled.value && policy.value?.expires_at && Date.parse(policy.value.expires_at) <= now.value) return t('admin.candyMonitor.policyExpired')
  if (!policy.value?.config.accept_unknown_cost) return t('admin.candyMonitor.costMissing')
  return ''
})
const canArm = computed(() => {
  const s = props.settings
  return !blocked.value && s?.allow_removal && s.mode === 'standard' && s.guard_ready &&
    policy.value && removalSpec(policy.value.config) && enabled.value && !armed.value
})
const requiresPreview = computed(() => op.value === 'enable' || op.value === 'arm-removal')
const outdated = computed(() => preview.value && Date.parse(preview.value.expires_at) <= now.value)
const fitsApproval = computed(() => {
  const earliest = preview.value?.earliest_decision
  const expiry = policy.value?.expires_at
  return !!earliest && !!expiry && Date.parse(earliest) < Math.min(Date.parse(expiry), now.value + 7 * 86400000)
})
const canSubmit = computed(() => {
  if (!op.value || !policy.value || failure.value || busy.value || expired.value) return false
  if (op.value === 'pause' || op.value === 'disarm-removal') return true
  if (blocked.value) return false
  if (op.value === 'observe-once') return enabled.value
  if (!preview.value || activationIssue(preview.value) || outdated.value) return false
  // A new preview can report a shutdown after the site card was loaded.
  if (preview.value.warnings?.some(code => code === 'disabled' || code === 'fleet_unconfirmed')) return false
  if (op.value === 'enable') return !enabled.value
  return canArm.value && fitsApproval.value && !preview.value.removal_block && preview.value.targets.length === 1 &&
    !preview.value.targets[0].removal_block && preview.value.targets[0].eligible
})

function load() {
  clear()
  preview.value = op.value = policy.value = undefined
  const id = props.id
  if (!id) return
  request(signal => api.policy(id, signal), data => {
    if (data.id !== id || data.config.interval_seconds) throw { status: 409 }
    policy.value = data
  })
}
watch(() => props.id, load, { immediate: true })
watch(failure, code => {
  if (['forbidden', 'compliance', 'missing'].includes(code)) preview.value = op.value = policy.value = undefined
})

function edit() {
  if (policy.value && !op.value && !busy.value && !message.value && current()) emit('edit', policy.value)
}
function openRuns() {
  if (policy.value && !op.value && !busy.value && !message.value && current()) emit('runs', policy.value.id)
}
function openRun(id: number) {
  if (Number.isSafeInteger(id) && id > 0 && !busy.value && !message.value && current()) emit('run', id)
}

function choose(action: MonitorPolicyOp) {
  const existing = policy.value
  if (!existing || busy.value || !current()) return
  const config = existing.config
  clear()
  preview.value = undefined
  op.value = action
  if (requiresPreview.value) request(signal => api.preview(config, signal, existing), data => {
    if (data.config.interval_seconds) throw { status: 409 }
    preview.value = verifyPreview(config, data)
  })
}
function back() {
  if (failure.value) return load()
  clear()
  op.value = preview.value = undefined
}
function submit() {
  const item = policy.value
  const action = op.value
  const snapshot = preview.value
  if (!item || !action || !canSubmit.value) return
  const operation = monitorOperationID()
  request(() => {
    if (action !== 'disarm-removal' && action !== 'pause' && (!props.settings?.fleet_ready || !props.settings.enabled)) throw { status: 409 }
    if (snapshot && Date.parse(snapshot.expires_at) <= Date.now()) throw { status: 409 }
    if ((action === 'arm-removal' || action === 'observe-once') && item.expires_at && Date.parse(item.expires_at) <= Date.now()) {
      throw { status: 409 }
    }
    return api.policyOp(item, action, snapshot?.preview_id, operation)
  }, () => emit('changed', action, item.id), true)
}
</script>

<style scoped>
.legacy-summary > :deep(div:first-child) {
  border: 0;
  padding: 0;
}

.legacy-summary > :deep(ul) {
  border-inline: 0;
  border-radius: 0;
}

.legacy-summary > :deep(ul > li) {
  padding-inline: 0;
}
</style>
