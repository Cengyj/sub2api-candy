<template>
  <Teleport to="body">
    <Transition name="modal">
      <div
        v-if="show"
        class="modal-overlay"
        :class="{ 'drawer-overlay': placement === 'right' }"
        :style="zIndexStyle"
        :inert="covered || undefined"
        :aria-labelledby="dialogId"
        role="dialog"
        aria-modal="true"
        @mousedown="pressInside = $event.target !== $event.currentTarget"
        @mouseup="pressInside ||= $event.target !== $event.currentTarget"
        @click.self="handleOverlayClick"
      >
        <!-- Modal panel -->
        <div
          ref="dialogRef"
          tabindex="-1"
          :class="['modal-content', placement === 'right' ? ['drawer-content', 'drawer-' + width] : widthClasses]"
          @click.stop="pressInside = false"
        >
          <!-- Header -->
          <div class="modal-header">
            <h3 :id="dialogId" class="modal-title">
              {{ title }}
            </h3>
            <button
              v-if="showCloseButton"
              type="button"
              @click="requestClose"
              class="-mr-2 rounded-xl p-2 text-gray-400 transition-colors hover:bg-gray-100 hover:text-gray-600 focus:outline-none focus-visible:ring-2 focus-visible:ring-primary-500/30 focus-visible:ring-offset-2 dark:text-dark-500 dark:hover:bg-dark-700 dark:hover:text-dark-300 dark:focus-visible:ring-offset-dark-900"
              :aria-label="closeLabel"
            >
              <Icon name="x" size="md" />
            </button>
          </div>

          <!-- Body -->
          <div ref="modalBodyRef" class="modal-body">
            <slot></slot>
          </div>

          <!-- Footer -->
          <div v-if="$slots.footer" class="modal-footer">
            <slot name="footer"></slot>
          </div>
        </div>
      </div>
    </Transition>
  </Teleport>
</template>

<script lang="ts">
let dialogIdCounter = 0
</script>

<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import Icon from '@/components/icons/Icon.vue'
import { useDialogLayer } from '@/composables/useDialogLayer'

// 生成唯一ID以避免多个对话框时ID冲突
const dialogId = `modal-title-${++dialogIdCounter}`

// 焦点管理
const dialogRef = ref<HTMLElement | null>(null)
const modalBodyRef = ref<HTMLElement | null>(null)

type DialogWidth = 'narrow' | 'normal' | 'wide' | 'extra-wide' | 'full'

interface Props {
  show: boolean
  title: string
  width?: DialogWidth
  placement?: 'center' | 'right'
  closeLabel?: string
  trapFocus?: boolean
  closeOnEscape?: boolean
  closeOnClickOutside?: boolean
  showCloseButton?: boolean
  zIndex?: number
}

interface Emits {
  (e: 'close'): void
}

const props = withDefaults(defineProps<Props>(), {
  width: 'normal',
  placement: 'center',
  closeLabel: 'Close modal',
  closeOnEscape: true,
  closeOnClickOutside: undefined,
  showCloseButton: true,
  zIndex: 50
})

const emit = defineEmits<Emits>()
const { isTop, zIndex, covered } = useDialogLayer({
  panel: dialogRef,
  open: () => props.show,
  zIndex: () => props.zIndex,
  trapFocus: () => props.placement === 'right' || props.trapFocus === true,
  escape: () => { if (props.closeOnEscape) requestClose() }
})

// Custom z-index style (overrides the default z-50 from CSS)
const zIndexStyle = computed(() => {
  return zIndex.value !== 50 ? { zIndex: zIndex.value } : undefined
})

const widthClasses = computed(() => {
  // Width guidance: narrow=confirm/short prompts, normal=standard forms,
  // wide=multi-section forms or rich content, extra-wide=analytics/tables,
  // full=full-screen or very dense layouts.
  const widths: Record<DialogWidth, string> = {
    narrow: 'max-w-md',
    normal: 'max-w-lg',
    wide: 'w-full sm:max-w-2xl md:max-w-3xl lg:max-w-4xl',
    'extra-wide': 'w-full sm:max-w-3xl md:max-w-4xl lg:max-w-5xl xl:max-w-6xl',
    full: 'w-full sm:max-w-4xl md:max-w-5xl lg:max-w-6xl xl:max-w-7xl'
  }
  return widths[props.width]
})

function requestClose() {
  if (props.show && isTop()) emit('close')
}

// A text selection dragged from the panel onto its backdrop also produces
// a click whose target is the overlay. Only a backdrop press should close.
let pressInside = false
function handleOverlayClick() {
  if (!pressInside && (props.closeOnClickOutside ?? props.placement === 'right')) requestClose()
  pressInside = false
}

watch(modalBodyRef, body => {
  pressInside = false
  if (body) body.scrollTop = 0
})
defineExpose({ isTop })
</script>

<style scoped>
.modal-overlay.drawer-overlay {
  justify-content: flex-end;
  align-items: stretch;
  padding: 0;
  overflow: hidden;
}
.modal-content.drawer-content {
  width: 100%;
  max-width: 480px;
  height: 100vh;
  height: 100dvh;
  max-height: none;
  margin: 0;
  border-radius: 0;
  border-width: 0 0 0 1px;
  padding-inline: env(safe-area-inset-left, 0px) env(safe-area-inset-right, 0px);
  padding-block: env(safe-area-inset-top, 0px) env(safe-area-inset-bottom, 0px);
  overflow-wrap: anywhere;
}
.drawer-content.drawer-wide { max-width: 680px; }
.drawer-content.drawer-extra-wide { max-width: 820px; }
.drawer-content.drawer-narrow { max-width: 448px; }
.drawer-content.drawer-full { max-width: none; }
.drawer-content > .modal-body {
  flex: 1 1 0;
  min-height: 0;
  overflow: auto;
  overscroll-behavior: contain;
}
.drawer-content > .modal-header,
.drawer-content > .modal-footer {
  flex: none;
  max-height: 35%;
  overflow-y: auto;
  overscroll-behavior: contain;
}
.drawer-content > .modal-header { max-height: 25%; gap: 0.5rem; align-items: flex-start; }
.drawer-content > .modal-header > * { margin-block: auto; }
.drawer-content > .modal-footer { flex-wrap: wrap; align-items: flex-start; }
.drawer-content > .modal-header button { flex-shrink: 0; }
@media (max-width: 639px) {
  .modal-content.drawer-content { max-width: none; border-left-width: 0; }
}
@media (max-height: 440px) {
  .drawer-content > .modal-header,
  .drawer-content > .modal-footer { padding-block: 0.375rem; }
  .drawer-content > .modal-body { padding-block: 0.5rem; }
}
@media (prefers-reduced-motion: no-preference) {
  .modal-enter-from .drawer-content,
  .modal-leave-to .drawer-content { transform: translateX(100%); }
}
@media (prefers-reduced-motion: reduce) {
  .drawer-overlay,
  .drawer-overlay .drawer-content { transition: none; transform: none; }
}
</style>
