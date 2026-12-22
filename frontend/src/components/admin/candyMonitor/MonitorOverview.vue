<template>
  <div class="overview" data-testid="monitor-overview">
    <div class="summary">
      <div class="site-status">
        <h1 class="text-base font-semibold lg:hidden">{{ t('admin.candyMonitor.title') }}</h1>
        <template v-if="site">
          <div class="site-label" :class="{ online: site.enabled }" data-testid="monitor-site-state">
            <span class="indicator" aria-hidden="true" />{{ desk(site.enabled ? 'siteOn' : 'siteOff') }}
          </div>
          <div class="safeguards">
            <span>{{ label(site.mode) }}</span>
            <span class="inline-flex items-center gap-1" :class="{ 'text-amber-700 dark:text-amber-300': !site.fleet_ready }">
              <Icon :name="site.fleet_ready ? 'shield' : 'exclamationTriangle'" size="xs" aria-hidden="true" />
              {{ !site.fleet_ready ? desk('checkGuard') : site.guard_ready ? desk('shielding') : t('admin.candyMonitor.settings.fleetReady') }}
            </span>
          </div>
        </template>
        <div v-else-if="busy" class="h-5 w-28 animate-pulse rounded bg-gray-100 dark:bg-dark-700" role="status">
          <span class="sr-only">{{ t('common.loading') }}</span>
        </div>
        <span v-else class="font-medium text-amber-700 dark:text-amber-300">{{ desk('noSettings') }}</span>
      </div>
      <div class="controls">
        <time v-if="site" class="timestamp" :datetime="site.as_of" :title="formatDateTime(site.as_of)">
          {{ t('admin.candyDesk.updated', { time: eventTime(site.as_of) }) }}
        </time>
        <div class="toolbar">
          <button
            type="button" class="btn btn-secondary" data-testid="monitor-refresh" :disabled="refreshing || writing || expired"
            :aria-label="t('common.refresh')" :title="t('common.refresh')" @click="emit('refresh')"
          ><Icon name="refresh" size="sm" :class="{ 'animate-spin': busy || refreshing }" aria-hidden="true" /><span class="refresh-label">{{ t('common.refresh') }}</span></button>
          <button
            type="button" class="btn btn-secondary stop" data-testid="monitor-emergency"
            :disabled="writing || expired" @click="emit('stop')"
          ><Icon name="xCircle" size="sm" aria-hidden="true" />{{ t('admin.candyMonitor.settings.stop') }}</button>
          <button type="button" class="btn btn-primary" data-testid="monitor-create" :disabled="cannotCreate || expired" @click="emit('create')">
            <Icon name="plus" size="sm" aria-hidden="true" />{{ t('admin.candyMonitor.create') }}
          </button>
        </div>
      </div>
      <div v-if="site" class="metrics">
        <div class="metric" :title="desk('visibleRange')" data-testid="monitor-policy-count">
          <span class="metric-icon"><Icon name="users" size="md" aria-hidden="true" /></span>
          <div>
            <span class="caption">{{ desk('visiblePolicies') }}</span>
            <strong>{{ site.visible_policies ?? '—' }}</strong>
          </div>
        </div>
        <div class="metric" :title="desk('visibleRange')" data-testid="monitor-enabled-count">
          <span class="metric-icon enabled"><Icon name="play" size="md" aria-hidden="true" /></span>
          <div>
            <span class="caption">{{ desk('enabledPolicies') }}</span>
            <strong>{{ site.enabled_policies ?? '—' }}</strong>
          </div>
        </div>
        <div class="metric" :title="desk('siteTasks')" data-testid="monitor-running-count">
          <span class="metric-icon running"><Icon name="clock" size="md" aria-hidden="true" /></span>
          <div>
            <span class="caption">{{ desk('inProgress') }}</span>
            <strong>{{ site.running }}</strong>
          </div>
        </div>
        <button
          type="button" class="metric unresolved" :class="{ flagged: site.unresolved > 0 }"
          :title="desk('unresolvedRange')" data-testid="monitor-unresolved" @click="emit('unresolved')"
        >
          <span class="metric-icon attention"><Icon name="exclamationCircle" size="md" aria-hidden="true" /></span>
          <span>
            <span class="caption">{{ desk('siteUnresolved') }}</span>
            <strong>{{ site.unresolved }}<Icon name="chevronRight" size="xs" aria-hidden="true" /></strong>
          </span>
        </button>
      </div>
      <div v-else-if="busy" class="metrics animate-pulse" />
    </div>
    <p v-if="hint" class="hint text-amber-800 dark:text-amber-300"><Icon name="infoCircle" size="sm" class="shrink-0" aria-hidden="true" />{{ hint }}</p>
    <p v-if="error" class="hint text-red-700 dark:text-red-300" role="alert">
      {{ error }}<button v-if="!expired" type="button" class="shrink-0 underline" @click="emit('retry')">{{ desk('retry') }}</button>
    </p>
    <p v-if="notice && !expired" class="hint text-primary-800 dark:text-primary-200" role="status">{{ t('admin.candyMonitor.settings.' + notice) }}</p>
  </div>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import type { MonitorSettings } from '@/api/admin/candyMonitor'
import { formatDateTime } from '@/utils/format'
import { eventTime } from './usePolicySignals'
import { useMonitorMessages } from './useMonitor'

defineProps<{
  site?: MonitorSettings, error?: string, hint: string, notice?: string, busy: boolean, writing: boolean,
  refreshing?: boolean, cannotCreate?: boolean, expired: boolean
}>()
const emit = defineEmits<{ stop: [], create: [], refresh: [], retry: [], unresolved: [] }>()
const { t } = useI18n()
const desk = (key: string) => t('admin.candyDesk.' + key)
const { label } = useMonitorMessages()
</script>

<style scoped>
.overview { container: overview / inline-size; }
.summary {
  @apply grid grid-cols-[minmax(0,1fr)_auto] items-center gap-x-4 gap-y-4;
}
.site-status { @apply flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1; }
.site-label { @apply flex items-center gap-2.5 text-xl font-semibold tracking-tight; }
.indicator { @apply mx-1 h-2.5 w-2.5 rounded-full bg-gray-400 ring-4 ring-gray-200/70 dark:bg-dark-400 dark:ring-dark-700; }
.online .indicator { @apply bg-emerald-500 ring-emerald-100 dark:ring-emerald-900/70; }
.safeguards { @apply flex w-full flex-wrap items-center gap-x-3 gap-y-1 text-[13px] leading-5 text-gray-500 dark:text-dark-300; }
.safeguards > span + span { @apply border-l border-gray-300 pl-3 leading-4 dark:border-dark-600; }
.controls, .toolbar { @apply flex flex-wrap items-center justify-end gap-2; }
.toolbar .btn { @apply inline-flex min-h-10 items-center gap-2 px-4 py-2 text-sm; }
.toolbar .stop { @apply border-red-200 text-red-700 hover:bg-red-50 dark:border-red-900/70 dark:text-red-300 dark:hover:bg-red-900/25; }
.caption, .timestamp { @apply block text-xs font-normal leading-5 text-gray-500 dark:text-dark-300; }
.timestamp { @apply mr-2 tabular-nums; }
.metrics { @apply col-span-full grid min-h-[78px] grid-cols-4 rounded-2xl border border-gray-200/80 bg-white shadow-sm dark:border-dark-700 dark:bg-dark-900; }
.metric { @apply flex min-w-0 items-center gap-3 px-5 py-3 text-left; }
.metric + .metric { @apply border-l border-gray-100 dark:border-dark-700; }
.metric-icon { @apply grid h-10 w-10 shrink-0 place-items-center rounded-xl bg-slate-100 text-slate-500 dark:bg-dark-800 dark:text-dark-200; }
.metric-icon.attention { @apply bg-amber-50 text-amber-600 dark:bg-amber-900/25 dark:text-amber-300; }
.enabled { @apply bg-emerald-50 text-emerald-700 dark:bg-emerald-900/30 dark:text-emerald-300; }
.running { @apply bg-sky-50 text-sky-700 dark:bg-sky-900/25 dark:text-sky-300; }
.metric strong { @apply mt-0.5 flex items-center gap-1 text-2xl font-semibold tabular-nums leading-7 tracking-tight; }
.flagged strong { @apply text-amber-700 dark:text-amber-300; }
.unresolved:hover .caption, .unresolved:hover strong { @apply text-primary-700 dark:text-primary-300; }
.hint { @apply mt-2 flex items-center gap-2 text-xs leading-5; }
@media (max-height: 780px) {
  .summary { @apply gap-y-3; }
  .metrics { @apply min-h-0; }
  .metric { @apply py-2; }
  .metric strong { @apply mt-0 text-xl leading-6; }
  .site-status { @apply gap-y-0.5; }
  .site-label { @apply text-lg; }
}
@container overview (max-width: 909px) {
  .summary { @apply gap-3; }
  .site-label { @apply text-sm; }
  .metric { @apply gap-2 px-3 py-2; }
  .metric-icon { @apply h-8 w-8 rounded-lg; }
  .metrics { @apply min-h-0; }
  .metric strong { @apply mt-0 text-lg; }
  .controls { @apply flex-col-reverse items-end gap-1; }
  .toolbar .btn { @apply min-h-9 gap-1.5 px-3 py-1.5 text-[13px]; }
  .timestamp { @apply mr-0; }
  .refresh-label { display: none; }
}
@container overview (max-width: 610px) {
  .summary { @apply gap-x-1 gap-y-2; }
  .site-status, .controls { display: contents; }
  .site-status h1 { grid-area: 1 / 1; }
  .site-label { grid-area: 1 / 2; justify-self: end; }
  .indicator { @apply h-2 w-2 ring-2; }
  .safeguards { grid-area: 2 / 1; @apply gap-x-1.5 text-xs; }
  .safeguards > span + span { @apply pl-1.5; }
  .timestamp { grid-area: 2 / 2; @apply justify-self-end; }
  .toolbar { @apply col-span-full gap-2; }
  .toolbar .btn { @apply px-2.5; }
  .toolbar button:last-child { @apply ml-auto; }
  .metrics { @apply rounded-xl; }
  .metric { @apply justify-center px-1 py-1.5 text-center; }
  .metric-icon { display: none; }
  .metric strong { @apply justify-center gap-0 text-base leading-5; }
}
@container overview (max-width: 354px) {
  .toolbar { @apply gap-1; }
  .toolbar .btn { @apply px-2; }
  .metric { @apply px-0; }
  .caption { @apply text-[11px]; }
}
</style>
