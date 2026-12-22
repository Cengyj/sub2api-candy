<template>
  <MonitorDialog
    :show="!expired" :title="desk(rows.length > 1 ? 'deleteMany' : 'deleteTitle', { count: rows.length })" width="normal"
    :close-label="t(started ? 'common.close' : 'common.cancel')" :writing="submitting" :error="error" @close="close"
  >
    <div class="flex items-start gap-3">
      <span class="rounded-xl bg-red-50 p-2.5 text-red-600 dark:bg-red-900/30 dark:text-red-300">
        <Icon name="trash" aria-hidden="true" />
      </span>
      <div class="space-y-1 leading-6">
        <p>{{ desk('deleteDescription') }}</p>
        <p v-if="enabled" class="text-amber-800 dark:text-amber-300">{{ desk('deleteRunning', { count: enabled }) }}</p>
      </div>
    </div>
    <ul class="divide-y divide-gray-100 rounded-xl border border-gray-200 dark:divide-dark-700 dark:border-dark-600">
      <li v-for="row in rows" :key="row.id" class="flex items-start gap-2 px-3 py-2.5">
        <span class="min-w-0 flex-1">
          <span class="font-medium">{{ row.config.name }}</span>
          <span class="ml-1 text-xs text-gray-500 dark:text-dark-300">#{{ row.id }}</span>
        </span>
        <span v-if="started" class="shrink-0 text-xs leading-5" :class="{ 'text-red-600 dark:text-red-300': row.id === stopped }">
          {{ desk(deleted.includes(row.id) ? 'deleteDone' : row.id === stopped ? 'deleteFailed' : row.id === active ? 'deletePending' : 'deleteQueued') }}
        </span>
        <span v-else class="shrink-0 text-xs leading-5 text-gray-600 dark:text-dark-300">{{ label(row.state) }}</span>
      </li>
    </ul>
    <p v-if="started && rows.length > 1" role="status" class="text-xs text-gray-600 dark:text-dark-300">
      {{ desk('deleteProgress', { done: deleted.length, total: rows.length }) }}
      <span v-if="stopped">{{ desk('deleteInterrupted') }}</span>
    </p>
    <template #footer>
      <button
        v-if="!stopped && !protectedRows" type="button" class="btn btn-danger" :disabled="submitting"
        data-testid="monitor-delete-confirm" @click="submit"
      >{{ submitting ? t('common.processing') : desk('deleteConfirm') }}</button>
    </template>
  </MonitorDialog>
  <TotpStepUpDialog :controller="stepUp" />
</template>

<script setup lang="ts">
import { computed, onBeforeUnmount, ref } from 'vue'
import { useI18n } from 'vue-i18n'
import type { MonitorPolicy } from '@/api/admin/candyMonitor'
import { candyMonitorAPI as api, monitorOperationID } from '@/api/admin/candyMonitor'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import { Icon } from '@/components/icons'
import MonitorDialog from './MonitorDialog.vue'
import { useMonitorMessages, useMonitorRequest } from './useMonitor'
import { deletionBlocked } from './usePolicySignals'
import { usePolicyDraft } from './usePolicyDraft'

const props = defineProps<{ rows: MonitorPolicy[] }>()
const emit = defineEmits<{ close: [ids: number[], submitted: boolean] }>()
const { t } = useI18n()
const { label } = useMonitorMessages()
const desk = (key: string, args: Record<string, number> = {}) => t('admin.candyDesk.' + key, args)
const { request, message, failure, current, stepUp, expired } = useMonitorRequest()
const enabled = computed(() => props.rows.filter(p => p.state === 'enabled').length)
const protectedRows = computed(() => props.rows.some(deletionBlocked))
const submitting = ref(false)
const started = ref(false)
const deleted = ref<number[]>([])
const active = ref<number>()
const stopped = ref<number>()
const inUse = ref(false)
const error = computed(() => {
  if (inUse.value || protectedRows.value) return desk('deleteProtected')
  if (failure.value === 'missing') return desk('deleteMissing')
  if (failure.value === 'unconfirmed') return message.value + ' ' + desk('deleteCheck')
  return message.value
})
let disposed = false
onBeforeUnmount(() => { disposed = true })
usePolicyDraft({ active: () => !expired.value, writing: () => submitting.value, snapshot: () => '', close })

function close() {
  if (!disposed && !submitting.value && current()) emit('close', [...deleted.value], started.value)
}

// Bind each request to the confirmed version. Only a second-factor challenge
// may replay that particular request, using its original operation ID.
async function submit() {
  if (started.value || submitting.value || !current() || protectedRows.value || !props.rows.length) return
  submitting.value = started.value = true
  try {
    for (const row of props.rows) {
      if (disposed || !current()) return
      let op: string | undefined
      active.value = row.id
      await request(async () => {
        try {
          op ??= monitorOperationID()
          return await api.deletePolicy({ id: row.id, version: row.version }, op)
        } catch (error) {
          inUse.value = (error as { reason?: string } | null)?.reason === 'CANDY_MONITOR_POLICY_IN_USE'
          throw error
        }
      }, receipt => {
        if (receipt.deleted && receipt.id === row.id && receipt.version === row.version + 1) deleted.value.push(row.id)
      }, true)
      if (disposed || !current()) return
      if (!deleted.value.includes(row.id)) {
        if (!failure.value && !deleted.value.length) {
          // The user cancelled the first verification. No deletion occurred.
          started.value = false
        } else stopped.value = row.id
        return
      }
    }
  } finally {
    active.value = undefined
    submitting.value = false
  }
  close()
}
</script>
