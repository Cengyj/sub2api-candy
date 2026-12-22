<template>
  <footer v-if="total" class="pager">
    <span>{{ t('admin.candyDesk.pageTotal', { count: total }) }}</span>
    <nav v-if="pages > 1" class="inline-flex items-center gap-1" :aria-label="title">
      <button
        type="button" :disabled="busy || page <= 1" :aria-label="t('admin.candyDesk.prevPage')"
        :data-testid="'monitor-prev-' + list" @click="emit('go', page - 1)"
      ><Icon name="chevronLeft" size="sm" aria-hidden="true" /></button>
      <form class="inline-flex items-center gap-1" @submit.prevent="jump">
        <input
          :value="page" type="text" inputmode="numeric" class="page" :aria-label="t('admin.candyDesk.toPage')"
          :disabled="busy" @change="jump" @focus="($event.target as HTMLInputElement).select()"
        /> / {{ pages }}
      </form>
      <button
        type="button" :disabled="busy || page >= pages" :aria-label="t('admin.candyDesk.nextPage')"
        :data-testid="'monitor-next-' + list" @click="emit('go', page + 1)"
      ><Icon name="chevronRight" size="sm" aria-hidden="true" /></button>
    </nav>
    <span v-else-if="busy" role="status">{{ t('admin.candyDesk.update') }}</span>
  </footer>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { useI18n } from 'vue-i18n'
import { Icon } from '@/components/icons'
import { pageSize } from './useMonitorPage'

const props = defineProps<{ page: number, total: number, busy?: boolean, title: string, list: string }>()
const emit = defineEmits<{ go: [page: number] }>()
const pages = computed(() => Math.ceil(props.total / pageSize))
const { t } = useI18n()
function jump(event: Event) {
  const input = event.target instanceof HTMLInputElement ? event.target : (event.target as HTMLFormElement).querySelector('input')
  if (!input) return
  const n = Number(input.value)
  input.value = String(props.page)
  if (Number.isInteger(n) && n !== props.page && n > 0 && n <= pages.value) emit('go', n)
}
</script>

<style scoped>
.pager {
  @apply flex min-h-[38px] shrink-0 flex-wrap items-center justify-between gap-1 border-t border-gray-100 px-3.5 py-1 text-xs tabular-nums text-gray-600 dark:border-dark-700 dark:text-dark-300;
}
.pager button { @apply inline-flex h-8 w-8 items-center justify-center rounded-lg hover:bg-gray-100 disabled:opacity-40 dark:hover:bg-dark-700; }
.page { @apply h-7 w-9 rounded-md border border-gray-200 bg-transparent p-0 text-center text-xs focus:ring-primary-500 dark:border-dark-600; }
</style>
