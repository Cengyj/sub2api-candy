<template>
  <div v-if="error" role="alert" class="mx-3 my-2 flex flex-wrap items-center gap-2 rounded-lg bg-red-50 px-3 py-2 text-xs text-red-800 dark:bg-red-950/40 dark:text-red-200">
    <span class="min-w-0 flex-1">{{ error }} <span v-if="total !== undefined">{{ t('admin.candyDesk.stale') }}</span></span>
    <button type="button" class="shrink-0 font-medium underline" @click="emit('retry')">{{ t('admin.candyDesk.retry') }}</button>
  </div>
  <div
    ref="scrollEl" class="viewport" :aria-busy="busy" :aria-label="title" role="region" :data-testid="'monitor-scroll-' + list"
    tabindex="0" @scroll.passive="remember"
  >
    <div v-if="total === undefined && busy" class="space-y-3 p-4 motion-safe:animate-pulse" role="status">
      <span class="sr-only">{{ t('common.loading') }}</span>
      <div v-for="i in 4" :key="i" class="space-y-2 border-b border-gray-100 pb-4 dark:border-dark-700">
        <div class="h-4 w-1/2 rounded bg-gray-100 dark:bg-dark-600" />
        <div class="h-3 w-4/5 rounded bg-gray-50 dark:bg-dark-700" />
      </div>
    </div>
    <div v-else-if="total === 0 && !error" class="empty-list">
      <slot v-if="showEmptyTable" />
      <div class="blank">
        <Icon :name="filtered ? 'search' : 'inbox'" size="xl" class="text-gray-400 dark:text-dark-400" aria-hidden="true" />
        <h3 class="font-semibold text-gray-800 dark:text-dark-100">{{ filtered ? t('admin.candyDesk.noMatch') : empty }}</h3>
        <p class="max-w-sm text-xs leading-5">{{ hint || t('admin.candyDesk.noMatchHint') }}</p>
        <button v-if="filtered" class="text-link" type="button" @click="emit('reset')">{{ t('admin.candyDesk.clearAll') }}</button>
        <slot v-else name="empty" />
      </div>
    </div>
    <slot v-else-if="total !== undefined" />
  </div>
  <MonitorPager
    :page="page" :title="title" :list="list" :total="total || 0" :busy="busy" @go="emit('go', $event)"
  />
</template>

<script setup lang="ts">
import { nextTick, ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import MonitorPager from './MonitorPager.vue'

const props = defineProps<{
  list: string, title: string, empty: string, hint?: string, filtered: boolean,
  total?: number, page: number, showEmptyTable?: boolean, busy?: boolean, error?: string, scroll: number, visible?: boolean
}>()
const emit = defineEmits<{ go: [page: number], reset: [], retry: [], 'update:scroll': [value: number] }>()
const { t } = useI18n()
const scrollEl = ref<HTMLElement>()
function remember() {
  const el = scrollEl.value
  if (el?.clientHeight && props.total) emit('update:scroll', el.scrollTop)
}
// Restore after the requested page has rendered. A background refresh keeps
// the existing keyed rows in place, including focus and the current offset.
watch([() => props.page, () => props.total !== undefined, () => props.list, () => props.visible], async () => {
  await nextTick()
  if (scrollEl.value && props.total) scrollEl.value.scrollTop = props.scroll
}, { immediate: true, flush: 'post' })

// Applying a local target filter can reset the scroll point without a
// change of page or a loading state. Do not write back on normal scrolling.
watch(() => props.scroll, next => {
  if (next === 0 && scrollEl.value?.scrollTop) scrollEl.value.scrollTop = 0
}, { flush: 'post' })
</script>

<style scoped>
.viewport {
  @apply min-h-0 flex-1 overflow-y-auto overscroll-contain outline-offset-[-2px] focus-visible:outline focus-visible:outline-2 focus-visible:outline-primary-500;
  container: monitor-list / inline-size;
  scrollbar-width: thin;
  scrollbar-color: rgb(148 163 184 / 0.46) transparent;
  overflow-anchor: none;
  scroll-padding-block: 2.75rem 1rem;
}
.empty-list { @apply flex min-h-full flex-col; }
.blank { @apply flex flex-1 flex-col items-center justify-center gap-2 p-5 text-center text-sm text-gray-500 dark:text-dark-300; }
</style>
