<template>
  <BaseDialog :show="show && !!account" :title="t('admin.candyEvaluation.title')" width="wide" @close="close">
    <div v-if="account" ref="body" class="space-y-4 text-sm text-gray-900 outline-none dark:text-gray-100" tabindex="-1">
      <div class="flex items-center justify-between gap-3">
        <div class="flex min-w-0 items-center gap-2">
          <span class="shrink-0 rounded-lg bg-primary-50 p-2 text-primary-600 dark:bg-primary-900/30 dark:text-primary-300">
            <Icon name="beaker" aria-hidden="true" />
          </span>
          <div class="min-w-0">
            <p class="break-words font-semibold [overflow-wrap:anywhere]">{{ account.name }}</p>
            <p class="text-xs text-gray-500 dark:text-gray-400">OpenAI · #{{ account.id }}</p>
          </div>
        </div>
        <button
          v-if="!inHistory || report"
          type="button"
          data-testid="candy-history"
          class="btn btn-sm btn-secondary shrink-0"
          :disabled="!!operation"
          @click="loadHistory()"
        >
          <Icon :name="inHistory ? 'arrowLeft' : 'clock'" size="sm" aria-hidden="true" />
          {{ t('admin.candyEvaluation.history') }}
        </button>
        <button
          v-else
          type="button"
          data-testid="candy-refresh"
          class="btn btn-sm btn-secondary shrink-0"
          :disabled="!!operation"
          @click="loadHistory()"
        >
          <Icon name="refresh" size="sm" aria-hidden="true" />
          {{ t('common.refresh') }}
        </button>
      </div>

      <div v-if="error" role="alert" class="rounded-xl bg-red-50 p-3 text-red-800 dark:bg-red-900/30 dark:text-red-200">
        {{ failureMessage(error) }}
        <button
          v-if="!report && !inHistory && !unconfirmed"
          type="button"
          class="ml-2 underline"
          :disabled="!!operation"
          @click="configure"
        >{{ t('common.tryAgain') }}</button>
      </div>
      <p v-if="operation" role="status" class="flex items-center gap-2 text-primary-700 dark:text-primary-300">
        <Icon name="refresh" size="sm" class="motion-safe:animate-spin" aria-hidden="true" />
        {{ progress }}
      </p>

      <CandyEvaluationReport v-if="report" :key="report.id" :report="report" />
      <p v-else-if="unconfirmed" class="break-all text-xs text-gray-600 dark:text-gray-300">
        {{ t('admin.candyEvaluation.reportID') }} · {{ unconfirmed }}
      </p>
      <section v-else-if="inHistory" class="space-y-3">
        <h4 class="font-semibold">{{ t('admin.candyEvaluation.history') }}</h4>
        <p v-if="!operation && !error && !history?.items.length" class="py-8 text-center text-gray-500 dark:text-gray-400">
          {{ t('admin.candyEvaluation.emptyHistory') }}
        </p>
        <ul v-if="history?.items.length" class="divide-y divide-gray-100 rounded-xl border border-gray-200 dark:divide-dark-700 dark:border-dark-600">
          <li v-for="item in history.items" :key="item.id">
            <button
              type="button"
              :data-testid="`candy-report-${item.id}`"
              class="flex w-full items-center gap-3 rounded-xl p-3 text-left hover:bg-gray-50 focus-visible:ring-2 focus-visible:ring-primary-500 dark:hover:bg-dark-700"
              :disabled="!!operation"
              @click="details(item.id)"
            >
              <span class="flex min-w-0 flex-1 flex-col gap-2 sm:flex-row sm:items-center sm:justify-between">
                <span class="min-w-0 break-words">
                  <span class="font-medium">
                    {{ item.model }}<span v-if="item.upstream_model !== item.model"> → {{ item.upstream_model }}</span> · {{ item.effort }}
                  </span>
                  <time :datetime="item.created_at" class="mt-1 block text-xs text-gray-500 dark:text-gray-400">
                    {{ formatDateTime(item.created_at) }} · {{ t(`admin.candyEvaluation.mode.${item.mode}`) }}
                  </time>
                </span>
                <span class="flex flex-wrap items-center gap-x-3 gap-y-1 text-xs tabular-nums sm:flex-col sm:items-end">
                  <strong v-if="item.stats.scored && item.stats.accuracy != null">
                    {{ (item.stats.accuracy * 100).toFixed(2) }}% ({{ item.stats.correct }} / {{ item.stats.scored }})
                  </strong>
                  <span v-else>{{ t('admin.candyEvaluation.noScore') }}</span>
                  <span class="text-gray-500 dark:text-gray-400">
                    {{ t(`admin.candyEvaluation.status.${item.status}`) }} · {{ item.stats.completed }} / {{ item.planned }}
                  </span>
                </span>
              </span>
              <Icon name="chevronRight" size="sm" aria-hidden="true" />
            </button>
          </li>
        </ul>
        <fieldset v-if="history && history.pages > 1" class="min-w-0 overflow-x-auto" :disabled="!!operation">
          <Pagination
            :page="history.page"
            :page-size="history.page_size"
            :total="history.total"
            :show-page-size-selector="false"
            class="px-0 sm:px-0"
            @update:page="loadHistory"
          />
        </fieldset>
      </section>

      <template v-else-if="!running && !cancelling && options?.models.length && !options.unavailable_reason">
        <div class="grid gap-4 sm:grid-cols-5">
          <div class="min-w-0 sm:col-span-3">
            <div class="mb-1.5 flex min-h-5 items-center justify-between gap-2">
              <label :for="modelId" class="font-medium">{{ t('admin.candyEvaluation.model') }}</label>
              <button
                type="button" data-testid="candy-input-toggle" :aria-controls="modelId"
                class="text-xs font-medium text-primary-700 hover:underline dark:text-primary-300"
                @click="toggleInput"
              >{{ t(manual ? 'admin.candyEvaluation.chooseModel' : 'admin.candyEvaluation.enterModel') }}</button>
            </div>
            <template v-if="manual">
              <input
                :id="modelId" ref="modelControl" v-model.trim="model" type="text" name="model"
                class="input" :class="{ 'input-error': !selected }" autocomplete="off" autocapitalize="none"
                :spellcheck="false" :list="modelId + '-models'" :placeholder="t('admin.candyEvaluation.modelPlaceholder')"
                :aria-invalid="!selected" :aria-describedby="modelId + '-source'"
              />
              <datalist :id="modelId + '-models'">
                <option v-for="item in options.models" :key="item.id" :value="item.id" />
              </datalist>
            </template>
            <select
              v-else :id="modelId" ref="modelControl" v-model="model" name="model"
              :aria-describedby="modelId + '-source'" class="input dark:[color-scheme:dark]"
            >
              <option value="" disabled>{{ t('common.selectOption') }}</option>
              <option v-for="item in options.models" :key="item.id" :value="item.id">
                {{ item.id === item.upstream_model ? item.id : item.id + ' → ' + item.upstream_model }}
              </option>
            </select>
            <p :id="modelId + '-source'" class="input-hint [overflow-wrap:anywhere]" aria-live="polite">
              <template v-if="selected">
                {{ t('admin.candyEvaluation.modelSource') }} · {{ t('admin.candyEvaluation.source.' + (selected.source ?? 'available')) }}
                <span class="mx-1" aria-hidden="true">·</span>
                <template v-if="selected.id === selected.upstream_model">{{ t('admin.candyEvaluation.sameModel') }}</template>
                <template v-else>{{ t('admin.candyEvaluation.upstream') }} · {{ selected.upstream_model }}</template>
              </template>
              <span v-else class="text-red-600 dark:text-red-400">{{ t('admin.candyEvaluation.modelRequired') }}</span>
            </p>
            <p v-if="selected && !defaultModel" role="status" class="input-hint [overflow-wrap:anywhere]">
              {{ t('admin.candyEvaluation.modelFallback', { preferred: DEFAULT_CANDY_MODEL, selected: selected.id }) }}
            </p>
          </div>
          <label class="min-w-0 sm:col-span-2">
            <span class="mb-1.5 block min-h-5 font-medium">{{ t('admin.candyEvaluation.effort') }}</span>
            <select v-model="effort" name="effort" class="input dark:[color-scheme:dark]" :disabled="!efforts.length">
              <option value="" disabled>{{ t('common.selectOption') }}</option>
              <option v-for="item in efforts" :key="item" :value="item">
                {{ effortLabel(item) }}
              </option>
            </select>
            <span v-if="selected && !effort" class="input-hint block" role="status">{{ t('admin.candyEvaluation.selectEffort') }}</span>
          </label>
          <fieldset class="min-w-0 sm:col-span-3">
            <legend class="input-label">{{ t('admin.candyEvaluation.questionType') }}</legend>
            <div class="grid grid-cols-3 gap-1 rounded-xl bg-gray-100 p-1 dark:bg-dark-900">
              <label v-for="value in modes" :key="value" class="cursor-pointer">
                <input v-model="mode" type="radio" class="peer sr-only" name="candy-mode" :value="value" />
                <span class="block rounded-lg px-1 py-2 text-center text-xs font-medium text-gray-600 peer-checked:bg-white peer-checked:text-primary-700 peer-checked:shadow-sm peer-focus-visible:ring-2 peer-focus-visible:ring-primary-500 dark:text-gray-400 dark:peer-checked:bg-dark-700 dark:peer-checked:text-primary-300 sm:text-sm">
                  {{ t(`admin.candyEvaluation.mode.${value}`) }}
                </span>
              </label>
            </div>
          </fieldset>
          <div class="min-w-0 sm:col-span-2">
            <div class="mb-1.5 flex flex-wrap items-center justify-between gap-x-2 gap-y-1">
              <label :for="roundsId" class="font-medium text-gray-700 dark:text-gray-300">{{ t('admin.candyEvaluation.rounds') }}</label>
              <span
                :id="roundsId + '-estimate'" data-testid="candy-estimate" aria-live="polite" aria-atomic="true"
                class="text-xs tabular-nums text-gray-500 dark:text-gray-400"
              >{{ validRounds ? t('admin.candyEvaluation.estimatedCalls', { count: rounds }) : '' }}</span>
            </div>
            <input
              :id="roundsId"
              v-model.number="rounds"
              type="number"
              name="rounds"
              min="1"
              max="20"
              step="1"
              required
              class="input"
              :aria-invalid="!validRounds"
              :aria-describedby="roundsId + (validRounds ? '-estimate' : '-error')"
              :class="{ 'input-error': !validRounds }"
            />
            <p v-if="!validRounds" :id="roundsId + '-error'" class="input-error-text" role="alert">{{ t('admin.candyEvaluation.invalidRounds') }}</p>
          </div>
        </div>
        <div class="space-y-1 text-sm leading-6">
          <p class="font-medium" aria-live="polite">{{ modeHint }}</p>
          <p class="text-xs leading-5 text-gray-500 dark:text-gray-400">{{ t('admin.candyEvaluation.rules') }}</p>
        </div>
        <div class="flex items-start gap-2 rounded-xl bg-amber-50 p-3 text-sm leading-6 text-amber-900 dark:bg-amber-900/20 dark:text-amber-200">
          <Icon name="infoCircle" size="sm" class="mt-1 shrink-0" aria-hidden="true" />
          <p>{{ t('admin.candyEvaluation.costHint') }}</p>
        </div>
      </template>
      <p v-if="report?.status === 'running' && !running && !cancelling" class="text-xs leading-5 text-gray-600 dark:text-gray-300">
        {{ t('admin.candyEvaluation.inactiveHint') }}
      </p>
    </div>
    <template #footer>
      <div v-if="running || cancelling" class="flex w-full flex-wrap items-center justify-between gap-2">
        <button data-testid="candy-cancel" class="btn btn-danger" type="button" :disabled="cancelling" @click="cancel()">
          {{ cancelling ? t('admin.candyEvaluation.status.cancelling') : t('admin.candyEvaluation.cancel') }}
        </button>
        <p class="min-w-0 flex-1 text-right text-xs leading-5 text-gray-600 dark:text-gray-300">{{ t('admin.candyEvaluation.cancelHint') }}</p>
      </div>
      <div v-else class="flex flex-wrap justify-end gap-2">
        <button v-if="!report" type="button" class="btn btn-secondary" @click="close">{{ t('common.close') }}</button>
        <button v-if="report" data-testid="candy-export" class="btn btn-secondary" type="button" :disabled="!!operation" @click="download(report.id)">
          <Icon name="download" size="sm" aria-hidden="true" />
          {{ t('admin.candyEvaluation.export') }}
        </button>
        <button v-if="!report && !inHistory && !unconfirmed" type="button" data-testid="candy-start" class="btn btn-primary" :disabled="!canStart" @click="start">
          <Icon name="play" size="sm" aria-hidden="true" />
          {{ t('admin.candyEvaluation.start') }}
        </button>
        <template v-else-if="unconfirmed || report?.status === 'running' || report?.status === 'cancelling'">
          <button class="btn btn-secondary" data-testid="candy-refresh-report" type="button" :disabled="!!operation" @click="details(report?.id ?? unconfirmed)">{{ t('common.refresh') }}</button>
          <button v-if="report?.status !== 'cancelling'" data-testid="candy-cancel" class="btn btn-danger" type="button" :disabled="!!operation" @click="cancel()">
            {{ t('admin.candyEvaluation.cancel') }}
          </button>
        </template>
        <template v-else>
          <button type="button" data-testid="candy-new" class="btn btn-primary" :disabled="!!operation" @click="newEvaluation">
            {{ t('admin.candyEvaluation.new') }}
          </button>
        </template>
      </div>
    </template>
  </BaseDialog>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, useId, watch } from 'vue'
import { useI18n } from 'vue-i18n'
import BaseDialog from '@/components/common/BaseDialog.vue'
import Pagination from '@/components/common/Pagination.vue'
import { Icon } from '@/components/icons'
import type { Account } from '@/types'
import { formatDateTime } from '@/utils/format'
import { DEFAULT_CANDY_MODEL } from '../candyMonitor/modelChoices'
import CandyEvaluationReport from './CandyEvaluationReport.vue'
import { useCandyEvaluation } from './useCandyEvaluation'

const props = defineProps<{
  show: boolean
  account: Pick<Account, 'id' | 'name'> | null
  sameSession?: () => boolean
}>()
const emit = defineEmits<{ close: [settled?: Promise<void>] }>()
const { t, te, locale } = useI18n()
const modes = ['fixed', 'random', 'mixed'] as const
const {
  model, effort, mode, rounds, options, selected, defaultModel, efforts, validRounds, canStart,
  history, report, unconfirmed, inHistory, operation, current, error,
  configure, newEvaluation, leave, start, cancel, loadHistory, details, download
} = useCandyEvaluation(
  () => props.show ? props.account?.id : undefined,
  () => emit('close'),
  props.sameSession
)

function effortLabel(value: string) {
  const label = t('admin.candyEvaluation.levels.' + value)
  const name = locale.value.startsWith('zh') ? label + ' (' + value + ')' : label
  return value === selected.value?.default_effort ? name + ' · ' + t('admin.candyEvaluation.recommended') : name
}

const modelId = useId()
const roundsId = useId()
const manual = ref(false)
const modelControl = ref<HTMLInputElement | HTMLSelectElement>()
watch(() => props.show ? props.account?.id : undefined, () => { manual.value = false })

async function toggleInput() {
  manual.value = !manual.value
  if (!manual.value && !selected.value) model.value = ''
  await nextTick()
  modelControl.value?.focus()
  if (modelControl.value instanceof HTMLInputElement) modelControl.value.select()
}

const running = computed(() => operation.value === 'run')
const cancelling = computed(() => operation.value === 'cancel')
const modeHint = computed(() => mode.value === 'mixed' && rounds.value === 1
  ? t('admin.candyEvaluation.fixedOnly')
  : t(`admin.candyEvaluation.hint.${mode.value}`))
const progress = computed(() => {
  if (cancelling.value) return t('admin.candyEvaluation.status.cancelling')
  if (!running.value) return t('common.loading')
  if (!current.value) return t('common.creating')
  const row = report.value?.rounds?.[current.value - 1]
  return t(row && row.status !== 'running' ? 'admin.candyEvaluation.roundDone' : 'admin.candyEvaluation.progress',
    { current: current.value, total: rounds.value })
})

function failureMessage(code: string) {
  const key = `admin.candyEvaluation.errors.${code}`
  return /^[a-z_]+$/.test(code) && te(key) ? t(key) : t('admin.candyEvaluation.errors.internal_error')
}

const body = ref<HTMLElement>()
watch([inHistory, () => report.value?.id, () => history.value?.page, running], () => {
  if (!body.value) return
  if (body.value.parentElement) body.value.parentElement.scrollTop = 0
}, { flush: 'post' })
watch(operation, () => {
  const active = document.activeElement
  const dialog = body.value?.closest('[role="dialog"]')
  // Chrome can blur a newly disabled button after Vue's post-update hook.
  if (dialog && (active === document.body || (active?.matches(':disabled') && dialog.contains(active)))) {
    body.value?.focus({ preventScroll: true })
  }
}, { flush: 'post' })

// BaseDialog handles Escape and restores focus. Keep Tab navigation inside
// this dialog, skipping hidden pagination controls and collapsed answers.
function cycleFocus(event: KeyboardEvent) {
  const dialog = body.value?.closest('[role="dialog"]')
  if (event.key !== 'Tab' || !dialog || event.defaultPrevented) return
  if (document.activeElement === document.body) {
    // Recover focus after asynchronous blur only for the topmost modal.
    const dialogs = document.querySelectorAll('[role="dialog"][aria-modal="true"]')
    if (dialogs[dialogs.length - 1] !== dialog) return
  } else if (!dialog.contains(document.activeElement)) return
  const targets = Array.from(dialog.querySelectorAll<HTMLElement>(
    'button:enabled, select:enabled, input:enabled:not([type="radio"]), input:checked, summary, [tabindex="0"]'
  )).filter(node => node.getClientRects().length > 0)
  if (!targets.length) return
  const first = targets[0]
  const last = targets[targets.length - 1]
  if (!targets.some(node => node === document.activeElement)) {
    event.preventDefault()
    first.focus()
  } else if (document.activeElement === (event.shiftKey ? first : last)) {
    event.preventDefault()
    const next = event.shiftKey ? last : first
    next.focus()
  }
}
watch(() => props.show, visible => {
  if (visible) document.addEventListener('keydown', cycleFocus)
  else document.removeEventListener('keydown', cycleFocus)
}, { immediate: true })
onBeforeUnmount(() => document.removeEventListener('keydown', cycleFocus))

function close() {
  emit('close', leave())
}
</script>
