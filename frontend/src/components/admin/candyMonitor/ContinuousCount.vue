<template>
  <div class="counter" role="group" :aria-label="label" :aria-describedby="help">
    <button
      type="button" :disabled="locked || !valid || model === 1"
      :aria-label="decrease" @click="step(-1)"
    >−</button>
    <input
      :id="id" :name="name" :value="model" type="number" inputmode="numeric" :disabled="locked"
      min="1" max="100" step="1" :required="!locked" :aria-invalid="!locked && !valid" :aria-label="label"
      :aria-describedby="locked || valid ? undefined : error" @input="readNumber"
    />
    <button
      type="button" :disabled="locked || !valid || model === 100"
      :aria-label="increase" @click="step(1)"
    >+</button>
  </div>
</template>

<script setup lang="ts">
import { computed } from 'vue'
import { inRange } from './continuous'

const props = defineProps<{
  id: string
  name: string
  label: string
  increase: string
  decrease: string
  error: string
  help: string
  locked: boolean
}>()
const model = defineModel<number | undefined>({ required: true })
const valid = computed(() => inRange(model.value, 100))

function readNumber(event: Event) {
  if (props.locked || !(event.target instanceof HTMLInputElement)) return
  const value = event.target.valueAsNumber
  // An empty draft must stay invalid, never silently restore a default.
  model.value = Number.isFinite(value) ? value : undefined
}
function step(amount: -1 | 1) {
  if (!props.locked && valid.value && model.value && inRange(model.value + amount, 100)) {
    model.value += amount
  }
}
</script>

<style scoped>
.counter {
  @apply grid h-[34px] w-[118px] shrink-0 overflow-hidden rounded-lg border border-gray-200 bg-white focus-within:border-primary-500 focus-within:ring-2 focus-within:ring-primary-500/20 dark:border-dark-600 dark:bg-dark-800;
  grid-template-columns: 2rem minmax(0, 1fr) 2rem;
}
button { @apply text-base font-medium text-slate-600 enabled:hover:bg-gray-50 disabled:cursor-not-allowed disabled:opacity-40 dark:text-dark-200 dark:enabled:hover:bg-dark-700; }
button:focus-visible { @apply outline-none ring-2 ring-inset ring-primary-500; }
input {
  @apply h-full w-full min-w-0 border-x border-gray-100 bg-transparent text-center text-sm font-medium tabular-nums outline-none dark:border-dark-600;
  appearance: textfield;
}
.counter:has([aria-invalid="true"]) { @apply border-red-500; }
@media (pointer: coarse) {
  .counter { @apply h-[38px] w-32; grid-template-columns: 2.25rem minmax(0, 1fr) 2.25rem; }
}
</style>
