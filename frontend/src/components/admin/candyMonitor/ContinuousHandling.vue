<template>
  <section class="handling" aria-labelledby="monitor-failure">
    <div class="setting action-line">
      <h4 id="monitor-failure" class="section-title">{{ editText('action') }}</h4>
      <div class="choices control" role="radiogroup" aria-labelledby="monitor-failure">
        <label
          v-for="value in actions" :key="value" class="choice"
          :class="{ current: action === value, unavailable: value === 'move' && !moveAllowed }"
        >
          <input
            v-model="action" type="radio" name="failure_action" :value="value"
            :aria-labelledby="'handling-action-' + value" :aria-describedby="'handling-note-' + value"
            :disabled="locked || (value === 'move' && !moveAllowed)"
          />
          <span :id="'handling-action-' + value">{{ editText(value + 'Title') }}</span>
        </label>
      </div>
      <div class="impact note">
        <span
          v-for="value in actions" :id="'handling-note-' + value" :key="value"
          :class="{ reason: value === 'move' && !moveAllowed, 'text-red-600 dark:text-red-400': value === 'move' && targetError }"
          :style="{ visibility: action === value || (value === 'move' && !moveAllowed) ? 'visible' : 'hidden' }"
        >{{ value === 'move' ? moveHint : editText(value + 'Summary') }}</span>
      </div>
    </div>

    <div class="setting threshold-line" v-bind="handling ? undefined : reserved">
      <label class="field-title" for="monitor-threshold">{{ editText('trigger') }}</label>
      <div class="control quantity">
        <ContinuousCount
          id="monitor-threshold" v-model="threshold" name="failure_threshold" class="stepper"
          :locked="locked || !handling" :label="editText('triggerCount')" help="monitor-technical" error="monitor-threshold-error"
          :decrease="editText('decrease')" :increase="editText('increase')"
        />
        <span class="unit">{{ t('admin.candyEditor.afterStreak', threshold ?? 0) }}</span>
      </div>
      <p id="monitor-technical" class="note stable-note" :data-reserve="editText('triggerNote')">
        <span v-if="handling && !validThreshold" id="monitor-threshold-error" class="input-error-text">{{ text('thresholdRange') }}</span>
        <span v-else>{{ editText('triggerNote') }}</span>
      </p>
    </div>

    <div v-if="moveAllowed || moving" class="setting destination" v-bind="moving ? undefined : reserved">
      <label class="field-title" for="monitor-target">{{ text('target') }}</label>
      <div class="control movement">
        <span v-if="source && !groupsBusy" id="monitor-move-source" class="source" data-testid="monitor-move-source">
          <span class="sr-only">{{ editText('fromGroup') }}</span>
          <span class="truncate" :title="source.name">{{ source.name }}</span>
          <span class="shrink-0 tabular-nums">#{{ source.id }}</span>
          <Icon name="arrowRight" size="sm" aria-hidden="true" class="shrink-0" />
        </span>
        <div class="select-control">
          <select
            id="monitor-target" v-model="target" class="input" name="target_group_id"
            :disabled="locked || !moving || !moveAllowed || groupsBusy" :required="moving"
            :aria-invalid="!!targetError"
            :aria-describedby="moving ? moveDescription : undefined"
          >
            <option :value="0" disabled>{{ groupsBusy ? t('common.loading') : editText('destinationPlaceholder') }}</option>
            <option v-for="group in destinations" :key="group.id" :value="group.id">{{ group.name }} · #{{ group.id }}</option>
          </select>
          <Icon name="chevronDown" size="sm" aria-hidden="true" />
        </div>
      </div>
    </div>

    <section class="recovery" v-bind="handling ? undefined : reserved" data-testid="monitor-recovery" aria-labelledby="monitor-recovery-title">
      <div class="setting restore-option">
        <h4 id="monitor-recovery-title" class="section-title">{{ editText('restoreLabel') }}</h4>
        <label class="control check-restore">
          <input
            id="monitor-restore" v-model="restoring" type="checkbox" name="auto_restore" data-testid="monitor-auto-restore"
            :disabled="locked || !handling" aria-describedby="monitor-restore-help"
          />
          {{ editText('autoRestore') }}
        </label>
        <p
          id="monitor-restore-help" class="note stable-note"
          :data-reserve="t('admin.candyEditor.restoreCountHelp', { count: 100 })"
        >
          <span v-if="restoring && !validPasses" id="monitor-passes-error" class="input-error-text">{{ editText('passRange') }}</span>
          <span v-else>{{ restoreHelp }}</span>
        </p>
      </div>
      <div class="setting passes-line" v-bind="restoring ? undefined : reserved">
        <label class="field-title" for="monitor-passes">{{ editText('consecutive') }}</label>
        <div class="control pass-count quantity">
          <div
            class="restore-choices" role="radiogroup" data-testid="monitor-recovery-mode"
            :aria-label="editText('restoreWhen')"
          >
            <label v-for="choice in recoveryChoices" :key="choice.value" :class="{ current: restoring && passes === choice.count }">
              <input
                type="radio" name="recovery_mode" :value="choice.value"
                :disabled="locked || !restoring" :checked="restoring && passes === choice.count"
                @change="passes = choice.count"
              />
              <span class="sr-only">{{ editText(choice.label) }}</span>
              <span aria-hidden="true">{{ t('admin.candyEditor.passPreset', { count: choice.count }, choice.count) }}</span>
            </label>
          </div>
          <ContinuousCount
            id="monitor-passes" v-model="passes" name="recovery_passes" class="pass-stepper"
            :locked="locked || !restoring" :label="editText('passThreshold')" help="monitor-restore-help" error="monitor-passes-error"
            :decrease="editText('decreasePasses')" :increase="editText('increasePasses')"
          />
          <span class="unit">{{ t('admin.candyEditor.passUnit', passes ?? 0) }}</span>
        </div>
      </div>
    </section>
  </section>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import type { MonitorConfig } from '@/api/admin/candyMonitor'
import ContinuousCount from './ContinuousCount.vue'
import { Icon } from '@/components/icons'
import { inRange } from './continuous'

const props = defineProps<{
  moveAllowed: boolean
  standard: boolean
  groupsBusy: boolean
  source?: { id: number, name: string }
  destinations: { id: number, name: string }[]
  locked: boolean
}>()
const action = defineModel<MonitorConfig['failure_action']>('action', { required: true })
const threshold = defineModel<number | undefined>('threshold', { required: true })
const target = defineModel<number | undefined>('target', { required: true })
const autoRestore = defineModel<boolean>('autoRestore', { required: true })
const passes = defineModel<number | undefined>('passes', { required: true })
const { t } = useI18n()
const text = (key: string) => t('admin.candyMonitor.continuous.' + key)
const editText = (key: string) => t('admin.candyEditor.' + key)
const actions = ['none', 'pause', 'move'] as const
const recoveryChoices = [
  { value: 'next_pass', label: 'nextPass', count: 1 },
  { value: 'three_passes', label: 'threePasses', count: 3 }
] as const
// Keep the same grid tracks and draft inputs across selections, out of the tab order when hidden.
const reserved = { inert: true, style: { visibility: 'hidden' } } as const
const handling = computed(() => action.value !== 'none')
const moving = computed(() => action.value === 'move')
// Keep the preference in the draft when record-only temporarily disables recovery.
const restoring = computed({
  get: () => handling.value && autoRestore.value,
  set: value => { if (handling.value) autoRestore.value = value }
})
const validThreshold = computed(() => inRange(threshold.value, 100))
const validPasses = computed(() => inRange(passes.value, 100))
const restoreHelp = computed(() => {
  if (!autoRestore.value) return editText('manualHelp')
  if (passes.value === 1) return editText('restoreHelp')
  return t('admin.candyEditor.restoreCountHelp', { count: passes.value })
})
const hasTarget = computed(() => props.destinations.some(group => group.id === target.value))
const targetError = computed(() => {
  if (!moving.value || !props.moveAllowed || props.groupsBusy) return ''
  if (!props.destinations.length) return editText('noDestination')
  return target.value && !hasTarget.value ? text('missingGroup') : ''
})
const moveDescription = computed(() => props.source && !props.groupsBusy
  ? 'monitor-move-source handling-note-move'
  : 'handling-note-move')
const moveHint = computed(() => props.moveAllowed
  ? targetError.value || editText('moveSummary')
  : text(props.standard ? 'moveScope' : 'moveMode'))
</script>

<style scoped>
.handling, .recovery {
  @apply grid min-w-0 grid-cols-1 border-t border-gray-100 dark:border-dark-700;
  gap: var(--row-gap);
  padding-top: var(--section-gap);
}
.setting {
  @apply grid min-w-0 items-center gap-x-5 gap-y-0.5;
  grid-template-columns: minmax(0, 1fr) auto;
}
.section-title { @apply text-[15px] font-semibold leading-6; }
.control { @apply col-start-2 row-start-1 min-w-0 justify-self-end; }
.note { @apply col-start-1 text-xs font-normal leading-[1.125rem] text-gray-500 dark:text-dark-300; }
/* Reserve the same space for every outcome without adding an empty paragraph. */
.impact, .stable-note { @apply grid; }
.impact > span, .stable-note > span, .stable-note::after { grid-area: 1 / 1; }
.stable-note::after { content: attr(data-reserve); visibility: hidden; }
.stable-note .input-error-text { margin-top: 0; }
.impact > .reason { grid-area: 2 / 1; }
.choices { @apply grid grid-cols-3 gap-1 rounded-lg bg-gray-100 p-[3px] dark:bg-dark-700; }
.choice, .restore-choices label {
  @apply relative inline-flex min-h-8 min-w-0 items-center justify-center rounded-md text-center text-[13px] font-medium leading-4 text-gray-600 dark:text-gray-300;
}
.choice { @apply min-w-28 px-2; }
input[type="radio"] { @apply absolute inset-0 m-0 h-full w-full cursor-pointer appearance-none rounded-md disabled:cursor-not-allowed; }
input[type="radio"] + span, .restore-choices label span { @apply pointer-events-none relative; }
.choice:not(.unavailable):hover { @apply text-primary-800 dark:text-primary-200; }
.choice.current { @apply bg-white text-primary-700 shadow-sm dark:bg-dark-900 dark:text-primary-300; }
.choice.unavailable { @apply text-gray-400 dark:text-dark-400; }
input:focus-visible { @apply outline outline-2 outline-offset-2 outline-primary-500; }
.movement { @apply flex w-full items-center justify-end gap-3; }
.destination { grid-template-columns: auto minmax(0, 1fr); }
.source { @apply flex min-w-0 items-center gap-1.5 text-[13px] text-gray-600 dark:text-dark-200; }
.source > svg { @apply ml-1 text-gray-400; }
.movement .select-control { width: min(15rem, 68%); flex: none; }
.movement .input {
  @apply h-9 min-w-0 rounded-lg py-1 pl-3 text-[13px] dark:[color-scheme:dark];
  /* The shared input transitions all properties, including inherited visibility. */
  transition-property: background-color, border-color, color, box-shadow;
}
.input[aria-invalid="true"] { @apply border-red-500; }
.quantity { @apply flex items-center justify-end gap-2 text-[13px]; }
.unit { @apply text-gray-600 dark:text-gray-300; width: 1em; }
.unit:lang(en) { width: 3rem; }
.check-restore { @apply inline-flex min-h-9 cursor-pointer items-center gap-2 text-[13px] font-medium; }
.check-restore input { @apply h-4 w-4 shrink-0 cursor-pointer rounded accent-primary-600 disabled:cursor-not-allowed; }
.restore-choices { @apply mr-1 flex gap-1.5; }
.restore-choices label { @apply min-w-14 px-2 text-xs; }
.restore-choices input { @apply border border-gray-200 bg-white enabled:hover:border-primary-300 dark:border-dark-600 dark:bg-dark-800 dark:enabled:hover:border-primary-700; }
.restore-choices .current { @apply text-primary-800 dark:text-primary-300; }
.restore-choices .current input { @apply border-primary-200 bg-primary-50 dark:border-primary-700 dark:bg-primary-900/40; }
@media (prefers-reduced-motion: no-preference) {
  :is(.threshold-line, .destination, .recovery, .passes-line) { transition: opacity 140ms ease-out; }
  :is(.setting, .recovery)[inert] { opacity: 0; }
}

@container policy-editor (min-width: 640px) {
  :is(.action-line, .threshold-line, .restore-option) .control { grid-row: 1 / span 2; }
  .action-line:lang(en) .impact, #monitor-restore-help:lang(en) { min-height: 2lh; }
}
@container policy-editor (max-width: 639px) {
  .setting { @apply gap-x-3 gap-y-1; }
  .note { grid-column: 1 / -1; }
  .action-line { grid-template-columns: minmax(0,1fr); gap: 0.375rem; }
  .action-line .choices { grid-area: auto; @apply w-full; }
  .choice { @apply min-h-9 min-w-0 px-1; }
  #monitor-restore-help:lang(en) { min-height: 2lh; }
  .movement { @apply gap-1.5; }
  .source + .select-control { width: min(15rem, 58%); }
  .source { @apply gap-1 text-xs; }
  .source > svg { @apply ml-0; }
  .restore-choices { @apply mr-0 gap-1; }
  .restore-choices label { @apply min-h-9 min-w-12 px-1.5; }
  .quantity { @apply gap-1.5; }
}
@container policy-editor (max-width: 400px) {
  #monitor-restore-help { min-height: 2lh; }
}
@container policy-editor (max-width: 440px) {
  .restore-option:lang(en), .passes-line:lang(en), .destination:lang(en) { grid-template-columns: minmax(0, 1fr); }
  .setting:lang(en) :is(.check-restore, .pass-count, .movement) { grid-area: auto; }
  .restore-option:lang(en) .check-restore { min-height: 1.875rem; }
  .check-restore:lang(en) { justify-self: start; }
  .pass-count:lang(en) { width: 100%; }
  .restore-choices:lang(en) { @apply mr-auto; }
  .choice:lang(en) { @apply text-xs; }
}
@container policy-editor (max-width: 350px) {
  .setting { @apply gap-x-2; }
  .restore-choices label { @apply min-w-10 px-1; }
  .quantity { @apply gap-x-1; }
  .quantity :is(.stepper, .pass-stepper) { width: 7.375rem; }
  #monitor-restore-help:lang(en) { min-height: 3lh; }
}
@container policy-editor (max-width: 310px) {
  .handling, .recovery { gap: 0.5rem; padding-top: 0.625rem; }
  .passes-line, .destination { grid-template-columns: minmax(0,1fr); }
  .pass-count, .movement { grid-area: auto; }
  .pass-count { width: 100%; }
  .restore-choices { @apply mr-auto; }
}
</style>
