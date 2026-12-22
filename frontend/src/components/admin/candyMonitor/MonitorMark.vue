<template>
  <span class="mark" :class="style" :title="hint">
    <Icon :name="icon" size="xs" class="shrink-0" :stroke-width="2" aria-hidden="true" />
    <span>{{ text }}</span>
  </span>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { Icon } from '@/components/icons'

const props = defineProps<{ tone: 'active' | 'neutral' | 'warning' | 'wrong' | 'passed' | 'held' | 'review' | 'manual', text: string, hint?: string }>()
const icons = {
  active: 'sync', neutral: 'clock', warning: 'exclamationTriangle', wrong: 'xCircle',
  passed: 'checkCircle', held: 'ban', review: 'exclamationCircle', manual: 'user'
} as const
const icon = computed(() => icons[props.tone])
const style = computed(() => ({
  active: 'active', neutral: 'muted', warning: 'caution', wrong: 'miss', passed: 'badge-success',
  held: 'held', review: 'caution', manual: 'manual'
})[props.tone])
</script>

<style scoped>
.mark {
  @apply inline-flex max-w-full items-center gap-1 rounded-md px-1.5 py-0.5 text-xs font-medium leading-[1.125rem];
  vertical-align: middle;
  overflow-wrap: anywhere;
}
.active { @apply bg-sky-50 text-sky-800 dark:bg-sky-950/50 dark:text-sky-300; }
.muted { @apply bg-gray-100 text-gray-600 dark:bg-dark-700 dark:text-dark-200; }
.caution { @apply bg-amber-50 text-amber-800 dark:bg-amber-950/50 dark:text-amber-300; }
.miss { @apply bg-rose-50 text-rose-700 dark:bg-rose-950/50 dark:text-rose-300; }
.badge-success { @apply bg-emerald-50 text-emerald-800 dark:bg-emerald-950/50 dark:text-emerald-300; }
.held { @apply bg-orange-50 text-orange-800 dark:bg-orange-950/50 dark:text-orange-300; }
.manual { @apply bg-violet-50 text-violet-800 dark:bg-violet-950/50 dark:text-violet-300; }
</style>
