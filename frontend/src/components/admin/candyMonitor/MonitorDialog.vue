<template>
  <BaseDialog
    ref="dialog"
    :show="show"
    :title="title"
    :width="width"
    :placement="placement"
    :close-label="closeLabel || t('common.close')"
    :close-on-click-outside="placement === 'right' && !writing"
    :show-close-button="!writing"
    :close-on-escape="!writing"
    trap-focus
    @close="requestClose"
  >
    <div ref="body" tabindex="-1" class="min-w-0 space-y-4 text-sm text-gray-900 outline-none [overflow-wrap:anywhere] dark:text-gray-100">
      <slot />
    </div>
    <template #footer>
      <div class="w-full min-w-0 space-y-3 [overflow-wrap:anywhere]">
        <p v-if="error" role="alert" class="rounded-xl bg-red-50 p-3 text-sm leading-5 text-red-800 dark:bg-red-900/30 dark:text-red-200">{{ error }}</p>
        <div class="flex flex-wrap items-center justify-end gap-2">
          <slot name="footerStart" />
          <button type="button" class="btn btn-secondary" :disabled="writing" @click="requestClose">
            {{ closeLabel || t('common.close') }}
          </button>
          <slot name="footer" />
        </div>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { ref, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'

const props = withDefaults(defineProps<{
  show: boolean
  title: string
  error?: string
  writing?: boolean
  width?: 'wide' | 'normal' | 'extra-wide'
  placement?: 'center' | 'right'
  closeLabel?: string
}>(), { width: 'wide', placement: 'center' })
const emit = defineEmits<{ close: [] }>()
const dialog = ref<InstanceType<typeof BaseDialog>>()
const body = ref<HTMLElement>()
const { t } = useI18n()

function requestClose() {
  if (!props.writing && dialog.value?.isTop()) emit('close')
}

watch(() => props.title, () => {
  if (!props.show || !dialog.value?.isTop()) return
  if (body.value?.parentElement) body.value.parentElement.scrollTop = 0
  body.value?.focus({ preventScroll: true })
}, { flush: 'post' })

watch(() => props.writing, () => {
  if (props.show && dialog.value?.isTop() && (document.activeElement === document.body || document.activeElement?.matches(':disabled'))) {
    body.value?.focus({ preventScroll: true })
  }
}, { flush: 'post' })
</script>
