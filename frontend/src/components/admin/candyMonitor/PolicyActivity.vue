<template>
  <div class="activity" :class="{ shared }">
    <div v-if="shared" class="owner" :title="latestName" aria-hidden="true">
      <Icon name="user" size="xs" class="shrink-0" />
      <span class="truncate">{{ latestName }}</span>
      <span v-if="multiple && latest?.name" class="account-id" :title="'#' + latest.account_id">#{{ latest.account_id }}</span>
    </div>
    <component
      :is="attempt.run_id ? 'button' : 'div'" v-if="attempt && mark"
      class="line latest" :type="attempt.run_id ? 'button' : undefined"
      :title="latestTitle" :aria-haspopup="attempt.run_id ? 'dialog' : undefined"
      @click="attempt.run_id && emit('run', attempt.run_id)"
    >
      <span v-if="shared" aria-hidden="true">{{ desk('latestShort') }}</span>
      <span :class="shared ? 'sr-only' : 'who'">{{ desk('latestBy', latestName) }}</span>
      <span v-if="multiple && latest?.name" :class="shared ? 'sr-only' : 'account-id'" :title="'#' + latest.account_id">#{{ latest.account_id }}</span>
      <MonitorMark
        v-bind="mark"
        :hint="attempt.scored ? t('admin.candyMonitor.score', { ...attempt }) : undefined"
      />
      <time :datetime="attempt.at" :title="formatDateTime(attempt.at)">
        <span v-if="lastDate">{{ lastDate }}</span>{{ eventTime(attempt.at) }}
      </time>
    </component>
    <div v-else class="line latest">{{ desk('lastEmpty') }}</div>
    <div v-if="next?.next_due" class="line next" :title="nextName">
      <span v-if="shared" aria-hidden="true">{{ desk('nextShort') }}</span>
      <span :class="shared ? 'sr-only' : 'who'">{{ desk('nextBy', nextName) }}</span>
      <span v-if="multiple && next.name" :class="shared ? 'sr-only' : 'account-id'" :title="'#' + next.account_id">#{{ next.account_id }}</span>
      <time :datetime="next.next_due" :title="formatDateTime(next.next_due)">
        <span v-if="nextDate">{{ nextDate }}</span>{{ eventTime(next.next_due) }}
      </time>
    </div>
    <div v-else-if="waiting" class="line next" :class="{ 'text-amber-700 dark:text-amber-300': fleetPending }">{{ waiting }}</div>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import type { MonitorTarget } from '@/api/admin/candyMonitor'
import { formatDateOnly, formatDateTime } from '@/utils/format'
import { eventTime, usePolicySignals } from './usePolicySignals'
import MonitorMark from './MonitorMark.vue'

const props = defineProps<{
  latest?: MonitorTarget
  mark?: Pick<InstanceType<typeof MonitorMark>['$props'], 'tone' | 'text'>
  next?: MonitorTarget
  waiting: string
  fleetPending?: boolean
  multiple: boolean
  now: number
}>()
const emit = defineEmits<{ run: [id: number] }>()
const { t } = useI18n()
const desk = (key: string, who = '') => t('admin.candyDesk.' + key, { who })
const { accountName } = usePolicySignals()
const attempt = computed(() => props.latest?.last_attempt)
const latestName = computed(() => props.latest ? accountName(props.latest) : '')
const latestTitle = computed(() => attempt.value && [
  attempt.value.run_id && t('admin.candyMonitor.runDetails') + ' #' + attempt.value.run_id,
  latestName.value, formatDateTime(attempt.value.at)
].filter(Boolean).join(' · '))
const nextName = computed(() => props.next ? accountName(props.next) : '')
// A matching display name is not enough to merge two accounts. Keep both
// accessible labels self-contained even if the visible account is shared.
const different = computed(() => !!props.next && !!props.latest && props.latest.account_id !== props.next.account_id)
const shared = computed(() => !!props.latest?.account_id && !!attempt.value && !different.value)
function otherDay(at?: string) {
  return at && new Date(at).toDateString() !== new Date(props.now).toDateString() ? formatDateOnly(at) : ''
}
const lastDate = computed(() => otherDay(attempt.value?.at))
const nextDate = computed(() => otherDay(props.next?.next_due))
</script>

<style scoped>
.activity { @apply mt-2.5 grid min-w-0 grid-cols-1 items-start gap-y-1 text-xs leading-5 text-slate-500 dark:text-dark-300; }
.activity.shared { @apply flex flex-wrap items-center justify-between gap-x-3; }
.owner { @apply flex w-full min-w-0 items-center gap-1.5 text-slate-700 dark:text-dark-200; }
.owner svg { @apply h-3.5 w-3.5 text-slate-400 dark:text-dark-300; }
.line { @apply flex min-w-0 items-center gap-1.5 rounded text-left; }
.who { @apply min-w-0 truncate; }
.account-id { @apply max-w-[25%] shrink-0 truncate text-[11px] tabular-nums; }
.owner .account-id { @apply text-slate-500 dark:text-dark-300; }
.activity:not(.shared) .latest .mark, .activity:not(.shared) .next time { @apply ml-auto; }
.line time { @apply shrink-0 text-right font-medium tabular-nums text-slate-700 dark:text-dark-100; }
.line time span { @apply block text-[11px] font-normal leading-4 text-slate-500 dark:text-dark-300; }
.line .mark { @apply min-w-0 shrink-0 gap-1 bg-transparent p-0 dark:bg-transparent; }
.shared .latest { @apply flex-wrap; }
.shared .mark { @apply order-last; }
button.latest time { @apply underline decoration-slate-300 decoration-dotted underline-offset-2 dark:decoration-dark-400; }
button.latest:hover time { @apply text-primary-700 decoration-solid dark:text-primary-300; }
button.latest:hover .who { @apply text-primary-700 dark:text-primary-300; }
</style>
