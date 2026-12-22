<template>
  <MonitorDialog
    :show="show" width="normal" :title="t('admin.candyEditor.discardTitle')"
    :close-label="t('admin.candyEditor.keep')" @close="emit('keep')"
  >
    <p class="leading-6 text-gray-600 dark:text-gray-300">{{ t('admin.candyEditor.discardHint') }}</p>
    <template #footer>
      <button type="button" class="btn btn-danger" data-testid="monitor-discard" @click="emit('discard')">{{ t('admin.candyEditor.discard') }}</button>
    </template>
  </MonitorDialog>
</template>

<script setup lang="ts">
import { useI18n } from 'vue-i18n'
import MonitorDialog from './MonitorDialog.vue'

defineProps<{ show: boolean }>()
const emit = defineEmits<{ keep: [], discard: [] }>()
const { t } = useI18n()
</script>
