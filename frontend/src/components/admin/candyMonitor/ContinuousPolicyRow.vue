<template>
  <li
    class="policy" :class="{ selected, checked, dynamic: continuous && config.group_id }" :data-testid="'monitor-card-' + policy.id"
    :data-selected="selected" :aria-labelledby="'monitor-title-' + policy.id" @click="selectCard"
  >
    <div class="identity">
      <label class="check-target" :title="guarded ? desk('deleteProtected') : undefined">
        <input
          type="checkbox" class="policy-check" :data-testid="'monitor-check-' + policy.id"
          :aria-label="desk('selectPolicy', { name: config.name, id: policy.id })"
          :checked="checked" :disabled="busy || guarded" @change="emit('check')"
        />
      </label>
      <span class="avatar" aria-hidden="true">
        <Icon v-if="config.group_id" name="users" size="md" />
        <span v-else>{{ initial }}</span>
      </span>
      <button
        :id="'monitor-title-' + policy.id" type="button" class="title" :aria-pressed="selected"
        :title="config.name + ' · #' + policy.id" :aria-describedby="'monitor-scope-' + policy.id"
        :data-testid="'monitor-select-' + policy.id" @click="emit('select')"
      >
        <strong>{{ config.name }}</strong>
        <span class="number">#{{ policy.id }}</span>
      </button>
      <button
        :key="toggleKey" type="button" class="state state-button" :class="{ enabled: active }"
        :aria-pressed="active" :aria-label="text('toggle', { name: config.name })" :aria-busy="pending"
        :aria-describedby="'monitor-risk-' + policy.id"
        :id="'monitor-toggle-' + policy.id" :data-testid="'monitor-toggle-' + policy.id" :title="toggleHint" :aria-description="toggleHint"
        :disabled="toggleBusy || enableBlocked"
        @keydown.enter="preventRepeat" @click="toggleStatus"
      >
        <span class="state-dot" aria-hidden="true" />{{ label(policy.state) }}
      </button>
      <div :id="'monitor-scope-' + policy.id" class="scope" :title="scopeTitle">
        <span>{{ continuous ? scopeKind : desk('legacy') }}</span>
        <span v-if="showSource" class="source-name">{{ sourceName }}</span>
        <span v-if="accountType" class="source-type">{{ accountType }}</span>
        <span>{{ targetCount }}</span>
      </div>
      <span :id="'monitor-risk-' + policy.id" class="sr-only">
        <template v-if="continuous">
          {{ active ? desk('pausedHint') : t('admin.candyEditor.risk') }}
          <template v-if="!active && outstanding">{{ t('admin.candyEditor.resumeChecks', { count: outstanding }) }}</template>
        </template>
        <template v-else>
          {{ t(active ? 'admin.candyMonitor.hint.pause' : 'admin.candyMonitor.hint.enable') }}
          {{ desk('legacyScope', { count, days: config.duration_days, budget: config.daily_budget }) }}
          <template v-if="!active">{{ t('admin.candyMonitor.costRisk') }}</template>
        </template>
        <template v-if="!active && settings && !settings.enabled">{{ text('enableSite') }}</template>
      </span>
    </div>

    <div class="schedule">
      <span class="model" :title="continuous ? config.model + ' · ' + effortLabel : config.model">
        <code class="min-w-0 truncate">{{ config.model }}</code>
        <span v-if="continuous" class="effort" :data-testid="'monitor-effort-' + policy.id">
          <span class="sr-only">{{ t('admin.candyEvaluation.effort') }} </span>{{ config.effort }}
        </span>
      </span>
      <span v-if="continuous" class="question" :data-testid="'monitor-question-mode-' + policy.id">{{ t('admin.candyEvaluation.mode.' + config.mode) }}</span>
      <span class="cadence" :title="cadence">
        <Icon name="clock" size="xs" aria-hidden="true" />
        <span :class="{ 'interval-full': continuous }">{{ cadence }}</span>
        <span v-if="continuous" class="interval-short" aria-hidden="true">{{ t('admin.candyEditor.seconds', { count: config.interval_seconds }) }}</span>
      </span>
    </div>
    <div v-if="lastAction || armed" class="disposition">
      <span v-if="lastAction" class="past-action" :title="lastAction.text">{{ lastAction.text }}</span>
      <span v-if="armed" class="font-medium text-amber-900 dark:text-amber-200">{{ t('admin.candyMonitor.armed') }}</span>
    </div>

    <PolicyActivity
      v-if="overview.latest?.last_attempt || active"
      :latest="overview.latest" :mark="overview.mark" :next="next" :waiting="waiting" :now="now"
      :fleet-pending="settings?.enabled && !settings.fleet_ready" :multiple="count > 1"
      @run="emit('run', $event)"
    />
    <div v-if="overview.attention" class="attention" :class="{ 'draft-review': overview.draftReview }">
      <button
        type="button" class="inline-flex min-w-0 items-center gap-1 text-left font-medium" :class="{ 'has-limits': showLimited }"
        :data-testid="'monitor-attention-' + policy.id" @click="emit('attention')"
      >
        <template v-if="overview.draftReview">
          <span>{{ desk('draftReview', { count: overview.attention }) }}</span>
        </template>
        <template v-else>
          <Icon name="exclamationCircle" size="sm" class="shrink-0" aria-hidden="true" />
          <span class="shrink-0">{{ desk('attention', { count: overview.attention }) }}</span>
          <span v-if="limitSummary" class="max-w-full truncate" :title="limitSummary">
            · {{ limitSummary }}
          </span>
          <span v-if="attentionText" class="attention-owner">
            <span class="truncate" :title="attentionHint">
              <span aria-hidden="true">· </span>{{ attentionText }}
            </span>
            <span v-if="otherAccount && overview.sample?.name" class="max-w-[50%] shrink-0 truncate tabular-nums" :title="'#' + overview.sample.account_id">#{{ overview.sample.account_id }}</span>
          </span>
        </template>
      </button>
      <button
        v-if="overview.unresolved" type="button" class="ml-auto inline-flex shrink-0 items-center gap-0.5 font-semibold"
        :data-testid="'monitor-policy-actions-' + policy.id" @click="emit('actions')"
      >{{ desk('quickActions') }} {{ overview.unresolved }}</button>
    </div>
    <p v-if="warning" class="warning" :title="warning">{{ warning }}</p>
    <div class="actions">
      <button type="button" class="text-link" :data-testid="'monitor-policy-runs-' + policy.id" @click="emit('runs')">
        <Icon name="document" size="xs" aria-hidden="true" />{{ t('admin.candyMonitor.tabs.runs') }}
      </button>
      <button
        type="button" :disabled="busy || locked" :title="locked ? desk('locked') : undefined" class="text-link"
        :data-testid="'monitor-policy-' + policy.id" @click="continuous ? emit('edit') : emit('manage')"
      >
        <Icon :name="locked ? 'lock' : 'edit'" size="xs" class="shrink-0" aria-hidden="true" />
        {{ t(continuous ? 'common.edit' : 'admin.candyMonitor.manage') }}
      </button>
      <button
        type="button" :disabled="busy || guarded" class="delete-button"
        :aria-label="desk('deleteSingle', { name: config.name })" :title="guarded ? desk('deleteProtected') : undefined"
        :data-testid="'monitor-delete-' + policy.id" @click="emit('remove')"
      ><Icon name="trash" size="xs" aria-hidden="true" />{{ t('common.delete') }}</button>
    </div>
  </li>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import type { MonitorPolicy, MonitorSettings } from '@/api/admin/candyMonitor'
import PolicyActivity from './PolicyActivity.vue'
import { pendingRetests } from './MonitorToggleInfo.vue'
import { canStartPolicy } from './useMonitorToggle'
import { useMonitorMessages } from './useMonitor'
import { lockedPolicy, usePolicySignals } from './usePolicySignals'

const props = defineProps<{ policy: MonitorPolicy, settings?: MonitorSettings, busy: boolean, toggleBusy: boolean, pending?: boolean, selected: boolean, checked: boolean, guarded: boolean, now: number }>()
const emit = defineEmits<{
  select: [], attention: [], manage: [], edit: [], runs: [], actions: [], run: [id: number], toggle: [], remove: [], check: []
}>()
const { t } = useI18n()
type Params = Record<string, string | number | undefined>
const text = (key: string, params: Params = {}) => t('admin.candyMonitor.continuous.' + key, params)
const desk = (key: string, params: Params = {}) => t('admin.candyDesk.' + key, params)
const { label, reason } = useMonitorMessages()
const { summary, accountName, disposition } = usePolicySignals()
const config = computed(() => props.policy.config)
const continuous = computed(() => !!config.value.interval_seconds)
const cadence = computed(() => continuous.value ? text('every', { count: config.value.interval_seconds })
  : t('admin.candyMonitor.interval', { minutes: config.value.interval_minutes }))
const effortLabel = computed(() => t('admin.candyEvaluation.effort') + ' ' + t('admin.candyEvaluation.levels.' + config.value.effort))
const outstanding = computed(() => pendingRetests(props.policy))
const active = computed(() => props.policy.state === 'enabled')
const armed = computed(() => props.policy.removal_until && Date.parse(props.policy.removal_until) > props.now)
const locked = computed(() => continuous.value && lockedPolicy(props.policy))
const group = computed(() => props.policy.group_name || t('admin.candyMonitor.group', { id: config.value.group_id }))
const count = computed(() => continuous.value && config.value.group_id ? props.policy.targets.length : config.value.account_ids.length)
const initial = computed(() => Array.from(config.value.name.trim())[0]?.toUpperCase())
const scopeKind = computed(() => desk(config.value.group_id ? 'dynamic' : 'explicit'))
const targetCount = computed(() => config.value.group_id && continuous.value
  ? desk('hasTracked', { count: count.value })
  : t('admin.candyMonitor.continuous.accountCount', { count: count.value }, count.value))
const overview = computed(() => summary(props.policy))
const showLimited = computed(() => overview.value.limited > 0 && count.value > 1)
const limitSummary = computed(() => {
  if (!showLimited.value) return ''
  const { attention, limited, unresolved, sample, warning } = overview.value
  // One affected member has a specific cause. Otherwise the account named
  // here may be a different, higher-priority incident (e.g. a held account).
  if (attention === 1 && !unresolved && sample?.last_attempt?.rate_limit) {
    return otherAccount.value ? warning : ''
  }
  return t('admin.candyEvaluation.limit.latest', { count: limited })
})
const next = computed(() => active.value && props.settings?.enabled && props.settings.fleet_ready
  ? overview.value.next : undefined)
const accountType = computed(() => config.value.group_id && continuous.value && config.value.account_type
  ? config.value.account_type === 'oauth' ? 'OAuth' : 'API Key'
  : '')
const sourceName = computed(() => {
  if (config.value.group_id) return group.value
  return count.value === 1 && !overview.value.latest && !next.value ? props.policy.targets[0]?.name : ''
})
const showSource = computed(() => {
  const name = sourceName.value
  if (!name || name === config.value.name || text('autoName', { name }) === config.value.name) return false
  return !accountType.value || text('autoName', { name: name + ' · ' + accountType.value }) !== config.value.name
})
const scopeTitle = computed(() => [
  continuous.value ? scopeKind.value : desk('legacy'), sourceName.value,
  accountType.value, targetCount.value
].filter(Boolean).join(' · '))
const waiting = computed(() => {
  if (!active.value || next.value) return ''
  if (!props.settings) return desk('noSettings')
  if (!props.settings.enabled) return reason('disabled')
  if (!props.settings.fleet_ready) return desk('awaitFleet')
  return overview.value.manualOnly ? text('manual') : text('waiting')
})
// A terminal action belongs to one account. Do not attach it to a group.
const lastAction = computed(() => count.value === 1 && props.policy.targets.length === 1 &&
  !overview.value.unresolved && disposition(props.policy.targets[0]))
// A poll between keydown and keyup must not turn a pause into a start.
const toggleKey = computed(() => [props.policy.version, props.policy.state,
  ...(!active.value ? [props.settings?.version, props.settings?.enabled] : [])].join(':'))
const enableBlocked = computed(() => !active.value && !canStartPolicy(props.policy, props.settings))
const toggleHint = computed(() => {
  if (!active.value && !props.settings) return text('settingsUnavailable')
  if (!active.value && !props.settings?.fleet_ready) return t('admin.candyMonitor.settings.fleetPending')
  if (!active.value && config.value.failure_action === 'move' && props.settings?.mode !== 'standard') return text('moveMode')
  if (!active.value && !continuous.value) {
    if (!config.value.accept_unknown_cost) return t('admin.candyMonitor.costMissing')
    if (lockedPolicy(props.policy)) return desk('legacyUnresolved')
    if (!config.value.account_ids.length) return t('admin.candyMonitor.noEligible')
  }
  if (enableBlocked.value) return text('settingsUnavailable')
  if (active.value) return desk('pauseTitle')
  return [props.settings?.enabled ? desk('enableTitle') : text('enableSite'), t('admin.candyEditor.risk')].join(' · ')
})
function preventRepeat(event: KeyboardEvent) {
  if (event.repeat) event.preventDefault()
}
function toggleStatus(event: MouseEvent) {
  // A fast write may finish before the second click of a double-click.
  if (event.detail < 2) emit('toggle')
}
function selectCard(event: MouseEvent) {
  if (!(event.target instanceof Element) || event.target.closest('button, a, input, label')) return
  if (window.getSelection()?.toString()) return
  emit('select')
}
const otherAccount = computed(() => {
  const { sample, latest } = overview.value
  return sample && sample !== latest ? accountName(sample) : ''
})
const attentionText = computed(() => otherAccount.value || overview.value.warning)
const attentionHint = computed(() => [otherAccount.value, overview.value.warning].filter(Boolean).join(' · '))
const warning = computed(() => {
  // A site-wide warning is already in the overview. Keep the individual
  // account reason visible and explain the block on the disabled button.
  if (enableBlocked.value && props.settings?.fleet_ready) return toggleHint.value
  return overview.value.attention ? '' : overview.value.warning
})
</script>

<style scoped>
.policy {
  container: policy-card / inline-size;
  @apply min-w-0 cursor-pointer rounded-xl border border-gray-200 bg-white px-3 pt-3 text-xs leading-[1.125rem] text-slate-600 transition-colors hover:border-primary-300 dark:border-dark-700 dark:bg-dark-900 dark:text-dark-300 dark:hover:border-primary-700;
}
.policy.selected { @apply border-primary-300 bg-primary-50/30 ring-1 ring-primary-100 dark:border-primary-700 dark:bg-primary-950/20 dark:ring-primary-900; }
.policy.checked { @apply border-primary-400 bg-primary-50/60 dark:border-primary-600 dark:bg-primary-950/40; }
.policy :is(button, input):focus-visible { @apply outline outline-2 outline-offset-2 outline-primary-500; }
.identity {
  @apply grid min-w-0 items-center gap-x-2 gap-y-0.5;
  grid-template-columns: 1.125rem 2rem minmax(0, 1fr) auto;
}
.check-target { @apply row-span-2 -ml-1 flex h-9 w-6 cursor-pointer items-center justify-center; }
.avatar { @apply row-span-2 flex h-8 w-8 items-center justify-center rounded-lg bg-slate-100 text-[13px] font-semibold text-slate-600 dark:bg-dark-700 dark:text-slate-300; }
.dynamic .avatar { @apply bg-sky-50 text-sky-700 dark:bg-sky-950/50 dark:text-sky-400; }
.selected .avatar { @apply bg-primary-100 text-primary-700 dark:bg-primary-900/60 dark:text-primary-300; }
.title { @apply flex min-w-0 items-baseline gap-1.5 rounded text-left; }
.title strong { @apply line-clamp-2 min-w-0 text-sm font-semibold leading-5 text-slate-900 hover:text-primary-700 dark:text-white dark:hover:text-primary-300; overflow-wrap: anywhere; }
.number { @apply max-w-[38%] shrink-0 truncate text-[11px] tabular-nums text-slate-500 dark:text-dark-300; }
.scope { @apply col-start-3 -col-end-1 row-start-2 flex min-w-0 items-center gap-1.5 whitespace-nowrap text-[11px] leading-4 tabular-nums text-slate-500 dark:text-dark-300; }
.scope span + span::before { content: '·'; @apply mr-1.5 opacity-70; }
.source-name { @apply min-w-0 truncate; }
.state-button {
  @apply relative inline-flex items-center gap-1 self-start whitespace-nowrap rounded-full bg-gray-100 px-2 py-1 text-[11px] font-medium leading-[15px] text-gray-600 enabled:hover:bg-gray-200 disabled:cursor-not-allowed disabled:opacity-40 dark:bg-dark-800 dark:text-dark-200 dark:enabled:hover:bg-dark-700;
}
@media (prefers-contrast: more) {
  .state-button:not(.enabled) { @apply text-gray-700 dark:text-dark-200; }
}
.state-dot { @apply h-1.5 w-1.5 rounded-full bg-current; }
.state-button.enabled { @apply bg-emerald-50 text-emerald-700 enabled:hover:bg-emerald-100 dark:bg-emerald-950/40 dark:text-emerald-400 dark:enabled:hover:bg-emerald-900/50; }
.state-button[aria-busy="true"] { @apply cursor-wait; }
.state-button[aria-busy="true"] .state-dot {
  @apply h-2.5 w-2.5 motion-safe:animate-spin border border-current border-t-transparent bg-transparent;
  margin-inline: -2px;
}
.schedule, .attention, .disposition { @apply flex min-h-5 min-w-0 items-center gap-1.5; }
.schedule { @apply mt-2.5 flex-wrap gap-x-2 gap-y-1 whitespace-nowrap text-[11px] text-slate-500 dark:text-dark-300; }
.model { @apply inline-flex min-w-0 max-w-full items-center rounded bg-slate-100 px-1.5 leading-5 text-slate-700 dark:bg-dark-700 dark:text-dark-100; }
.effort { @apply ml-1.5 shrink-0 border-l border-slate-300 pl-1.5 leading-3 text-slate-600 dark:border-dark-500 dark:text-dark-200; }
.cadence { @apply ml-auto inline-flex items-center gap-1 tabular-nums; }
.interval-short { display: none; }

.disposition { @apply mt-1.5 flex-wrap; }
.attention { @apply mt-1 text-amber-800 dark:text-amber-300; }
.attention > button { @apply min-h-7 hover:underline; }
.attention > button:first-child { @apply flex-1; }
.attention-owner { @apply inline-flex min-w-0 items-center gap-1; }
.attention .has-limits { @apply flex-wrap gap-y-0; }
.has-limits .attention-owner { @apply grow basis-16; }
.attention.draft-review { @apply text-slate-500 dark:text-dark-300; }
.draft-review > button { @apply font-normal hover:text-primary-700 dark:hover:text-primary-300; }
.warning { @apply mt-1 line-clamp-2 leading-5 text-amber-800 dark:text-amber-200; }

.actions { @apply mt-2.5 grid grid-cols-3 items-center gap-1 border-t border-slate-100 py-1 dark:border-dark-600; }
.actions .text-link, .actions .delete-button {
  @apply inline-flex min-h-8 min-w-0 items-center justify-center gap-1 rounded-md px-0.5 text-xs disabled:cursor-not-allowed disabled:opacity-50;
  overflow-wrap: anywhere;
}
.actions .text-link { @apply font-medium text-slate-600 enabled:hover:bg-slate-100 enabled:hover:text-primary-700 dark:text-dark-200 dark:enabled:hover:bg-dark-700 dark:enabled:hover:text-primary-300; }
.actions .text-link:first-child { @apply text-primary-700 dark:text-primary-300; }
.delete-button { @apply text-slate-500 enabled:hover:bg-red-50 enabled:hover:text-red-700 dark:text-dark-300 dark:enabled:hover:bg-red-950/50 dark:enabled:hover:text-red-300; }

@container monitor-list (min-width: 654px) {
  .policy { @apply flex flex-col; }
  .policy > :nth-last-child(2) { margin-bottom: 0.5rem; }
  .actions { margin-top: auto; }
}
@container policy-card (max-width: 300px) {
  .schedule { @apply gap-1.5; }
  .identity { @apply gap-x-1.5; }
  .scope { @apply gap-x-1; }
  .scope span + span::before { @apply mr-1; }
}
@container policy-card (max-width: 310px) {
  .cadence:lang(en) .interval-full { @apply sr-only; }
  .cadence:lang(en) .interval-short { display: inline; }
}
@container policy-card (max-width: 255px) {
  .identity { grid-template-columns: 1.125rem minmax(0, 1fr) auto; }
  .avatar { display: none; }
  .scope { grid-column-start: 2; }
  .interval-full { @apply sr-only; }
  .interval-short { display: inline; }
}
@media (max-width: 639px), (pointer: coarse) {
  .attention > button { min-height: 32px; }
  /* Extend the touch target vertically without inflating the visible badge. */
  .state-button::after { content: ''; position: absolute; inset: -10px 0 -2px; }
  .actions .text-link, .actions .delete-button { min-height: 40px; }
}
</style>
