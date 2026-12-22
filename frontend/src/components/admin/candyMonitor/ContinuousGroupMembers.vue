<template>
  <div class="contents">
    <button
      type="button" data-testid="monitor-show-members" class="members-toggle"
      :disabled="locked || !validGroup || expired" :aria-expanded="expanded" :aria-controls="expanded ? panelID : undefined"
      @click="expanded = !expanded"
    >
      {{ t(expanded ? 'admin.candyEditor.hideMembers' : 'admin.candyEditor.showMembers') }}
      <Icon :name="expanded ? 'chevronUp' : 'chevronDown'" size="xs" aria-hidden="true" />
    </button>
    <div
      v-if="expanded" :id="panelID" ref="panel" data-testid="monitor-group-members" :aria-busy="busy"
      :style="{ minHeight: loadingHeight }" :tabindex="returnFocus ? 0 : undefined" @blur="returnFocus = false"
      class="members col-span-full mt-2 min-w-0 rounded-lg border border-gray-200 text-xs text-gray-600 dark:border-dark-600 dark:text-gray-300"
    >
      <div v-if="message" role="alert" class="px-3 py-2 text-red-700 dark:text-red-300">
        {{ message }}
        <button ref="destination" type="button" class="ml-1 underline" :disabled="locked" @click="navigate(page, $event)">{{ t('admin.candyDesk.retry') }}</button>
      </div>
      <p v-else-if="!result" role="status" class="p-3 text-center">{{ t('common.loading') }}</p>
      <template v-else>
        <div class="space-y-0.5 px-3 py-2 leading-5">
          <p role="status" class="font-medium tabular-nums text-gray-900 dark:text-gray-100">
            {{ t('admin.candyEditor.memberCount', { count: result.total }) }}
          </p>
          <p v-if="result.total">{{ t('admin.candyEditor.memberHint') }}</p>
          <p v-else ref="destination" tabindex="0">
            {{ type ? t('admin.candyEditor.noMatches', { type: typeName(type) }) : t('admin.candyMonitor.continuous.emptyGroup') }}
          </p>
        </div>
        <ul
          v-if="result.items.length" ref="destination" tabindex="0" :aria-label="t('admin.candyEditor.memberCount', { count: result.total })"
          class="max-h-52 overflow-y-auto overscroll-contain focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-primary-500"
        >
          <li v-for="member in result.items" :key="member.id" class="member-row">
            <span class="min-w-0 truncate text-[13px] text-gray-800 dark:text-gray-100" :title="member.name">{{ member.name }}</span>
            <span class="flex shrink-0 items-center justify-between gap-3">
              <span class="tabular-nums">#{{ member.id }}</span>
              <span class="rounded bg-gray-100 px-1.5 py-0.5 text-[11px] font-medium dark:bg-dark-700">{{ typeName(member.type) }}</span>
            </span>
          </li>
        </ul>
        <div v-if="result.pages > 1" class="member-pager">
          <button type="button" :disabled="locked || page <= 1" data-testid="monitor-members-prev" @click="navigate(page - 1, $event)">
            <Icon name="chevronLeft" size="xs" aria-hidden="true" />{{ t('admin.candyEditor.previous') }}
          </button>
          <span class="tabular-nums" aria-live="polite">{{ page }} / {{ result.pages }}</span>
          <button type="button" :disabled="locked || page >= result.pages" data-testid="monitor-members-next" @click="navigate(page + 1, $event)">
            {{ t('admin.candyEditor.next') }}<Icon name="chevronRight" size="xs" aria-hidden="true" />
          </button>
        </div>
      </template>
    </div>
  </div>
</template>

<script setup lang="ts">
import { computed, nextTick, ref, shallowRef, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import { list as listAccounts } from '@/api/admin/accounts'
import { Icon } from '@/components/icons'
import type { AccountListItem } from '@/types'
import { useMonitorRequest } from './useMonitor'

type Member = Pick<AccountListItem, 'id' | 'name' | 'type'>
const props = defineProps<{ group: number, type: '' | 'oauth' | 'apikey', locked: boolean }>()
const { t } = useI18n()
const { request, clear, message, busy, expired, current } = useMonitorRequest()
const panelID = useId()
const panel = ref<HTMLElement>()
const destination = ref<HTMLElement>()
const loadingHeight = ref<string>()
const returnFocus = ref(false)
const expanded = ref(false)
const validGroup = computed(() => Number.isSafeInteger(props.group) && props.group > 0)
const pageSize = 10
const page = ref(1)
const result = shallowRef<{ total: number, pages: number, items: Member[] } | null>(null)

function typeName(type: Member['type']) {
  switch (type) {
    case 'oauth': return 'OAuth'
    case 'apikey': return 'API Key'
    case 'setup-token': return 'Setup Token'
    case 'bedrock': return 'AWS Bedrock'
    case 'service_account': return 'Service Account'
    case 'upstream': return 'Upstream'
    default: return t('common.unknown')
  }
}

function resetNavigation() {
  returnFocus.value = false
  loadingHeight.value = undefined
}

function canFocus(region: HTMLElement) {
  return returnFocus.value && expanded.value && !props.locked && !document.hidden && region.isConnected &&
    !region.closest('[hidden], [inert], [aria-hidden="true"], :disabled') && current()
}

async function navigate(number: number, event: Event) {
  const region = panel.value
  const trigger = event.currentTarget
  if (!region || !(trigger instanceof HTMLButtonElement) || busy.value || props.locked || !current()) return
  // Keep the drawer anchored without keeping the previous page of names visible.
  loadingHeight.value = region.offsetHeight + 'px'
  returnFocus.value = document.activeElement === trigger
  load(number)
  if (!returnFocus.value) return
  await nextTick()
  // A real tab stop during the read keeps the dialog's focus trap local.
  if (!trigger.isConnected && document.activeElement === document.body && canFocus(region)) {
    region.focus({ preventScroll: true })
  }
}

watch(busy, loading => {
  if (loading) return
  const region = panel.value
  if (region && document.activeElement === region && canFocus(region)) {
    destination.value?.focus({ preventScroll: true })
  }
  resetNavigation()
}, { flush: 'post' })

function load(number: number) {
  if (!expanded.value || !validGroup.value || props.locked || expired.value) return
  page.value = number
  result.value = null
  // Match ContinuousScope membership, including currently unavailable accounts.
  // Eligibility is checked separately when saving and dispatching the policy.
  request(signal => listAccounts(number, pageSize, {
    group: String(props.group), lite: '1', sort_by: 'id', sort_order: 'asc',
    ...(props.type && { type: props.type })
  }, { signal }), data => {
    const pages = Math.max(1, Math.ceil(data.total / pageSize))
    // The group may have shrunk since the previous page was displayed.
    if (number > pages) return load(1)
    result.value = {
      total: data.total, pages,
      items: data.items.map(({ id, name, type }) => ({ id, name, type }))
    }
  })
}

watch([expanded, () => props.group, () => props.type, expired], () => {
  resetNavigation()
  clear()
  page.value = 1
  result.value = null
  if (!validGroup.value || expired.value) expanded.value = false
  else if (expanded.value) load(1)
})
watch(() => props.locked, locked => {
  if (locked) {
    resetNavigation()
    if (busy.value) clear()
  }
  if (!locked && expanded.value && !busy.value && !result.value && !message.value) load(page.value)
})
</script>

<style scoped>
.members-toggle {
  @apply inline-flex items-center justify-self-end gap-1 whitespace-nowrap text-xs font-medium leading-5 text-teal-700 enabled:hover:underline dark:text-teal-300;
}
.members {
  container: members / inline-size;
}
.member-row {
  @apply flex min-w-0 flex-col gap-1 border-t border-gray-100 px-3 py-2 dark:border-dark-700;
}
.member-pager {
  @apply flex flex-wrap items-center justify-between gap-1 border-t border-gray-100 px-2 py-0.5 dark:border-dark-700;
}
.member-pager button {
  @apply inline-flex min-h-8 items-center gap-1 rounded-md px-1.5 enabled:hover:bg-gray-100 dark:enabled:hover:bg-dark-700;
}
button:disabled {
  @apply cursor-not-allowed opacity-50;
}
button:focus-visible {
  @apply rounded outline-none ring-2 ring-primary-500;
}
@container members (min-width: 340px) {
  .member-row {
    @apply flex-row items-center justify-between gap-3;
  }
}
</style>
