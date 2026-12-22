<template>
  <AppLayout defer-tour>
    <div v-if="expired" role="alert" class="card p-5 text-sm text-red-700 dark:text-red-300">{{ t('admin.candyMonitor.error.session') }}</div>
    <div v-else class="monitor-desk text-sm text-gray-900 dark:text-gray-100">
      <CandyMonitorSettings
        ref="sitePanel" :key="'site-' + routeKey" dashboard class="shrink-0" :refreshing="refreshing || writing" :cannot-create="invalid || writing"
        @loaded="settings = $event" @changed="siteChanged" @unresolved="unresolved" @create="create" @refresh="refresh"
      />
      <div v-if="invalid" role="alert" class="card flex flex-wrap items-center justify-between gap-3 p-4">
        {{ t('admin.candyMonitor.error.ids') }}
        <button type="button" class="btn btn-secondary btn-sm" @click="clearLink">{{ desk('resetLink') }}</button>
      </div>
      <template v-else>
        <div v-if="message && !pending" role="alert" class="panel-message text-red-700 dark:text-red-300">
          <span>{{ message }}</span>
          <button type="button" class="text-link shrink-0" :disabled="refreshing" @click="refresh">{{ t('common.refresh') }}</button>
        </div>
        <div v-else-if="notice && !notice.quiet" role="status" class="panel-message text-primary-800 dark:text-primary-200">
          <span class="min-w-0 flex-1">{{ notice.text }}</span>
          <button
            v-if="savedPolicy && !policies.busy && !savedOnPage" type="button"
            class="text-link shrink-0" data-testid="monitor-locate-policy" @click="locatePolicy(savedPolicy.id)"
          >{{ t('admin.candyEditor.locatePolicy') }}</button>
          <button type="button" class="shrink-0 rounded p-1" :aria-label="desk('dismiss')" @click="notice = undefined">
            <Icon name="x" size="sm" aria-hidden="true" />
          </button>
        </div>
        <nav class="desk-mobile" :aria-label="t('admin.candyMonitor.title')">
          <button type="button" :aria-pressed="onLeft" data-testid="monitor-tab-policies" @click="onLeft = true">
            {{ desk('tabsPolicies') }}
          </button>
          <button v-if="board.selectedId.value" type="button" :aria-pressed="!onLeft && pane === 'targets'" @click="board.show('targets')">
            {{ desk('tabsTargets') }}
          </button>
          <button type="button" :aria-pressed="!onLeft && pane === 'runs'" @click="board.show('runs')">{{ desk('tabsRuns') }}</button>
          <button type="button" :aria-pressed="!onLeft && pane === 'actions'" @click="board.show('actions')">{{ desk('tabsActions') }}</button>
        </nav>
        <div :key="routeKey" class="desk-grid" :inert="writing || undefined">
          <MonitorPolicies
            :board="board" :settings="settings" :blocked="writing || blocked" :pending-id="pending?.id"
            @manage="policyId = $event" @edit="edit" @run="openRun" @create="create" @toggle="card.toggle"
            @editing="filterDialog = $event" @remove="deleting = $event"
          />
          <MonitorHistory
            :board="board" :settings="settings" @action="actionId = $event" @run="openRun" @editing="filterDialog = $event"
          />
        </div>
      </template>
      <ContinuousPolicyEditor
        v-if="editor && !legacy" :key="routeKey" :existing="existing" :accounts="seedAccounts" :group="seedGroup" :settings="settings"
        @close="closeEditor" @saved="saved" @refreshed="refresh"
      />
      <PolicyEditor
        :key="'legacy-' + routeKey" :show="editor && legacy" :existing="existing" :accounts="seedAccounts" :group="seedGroup"
        @close="closeEditor" @saved="saved"
      />
      <PolicyDeleteDialog
        v-if="deleting.length" :key="'delete-' + routeKey" :rows="deleting" @close="finishDelete"
      />
      <PolicyDialog
        :id="policyId" :settings="settings" @close="policyId = undefined" @edit="edit"
        @runs="policyRuns" @run="openRun" @changed="policyChanged"
      />
      <ActionDialog
        :id="actionId" :settings="settings" :covered="!!runId" @close="actionId = undefined" @run="openRun"
        @refresh-site="refreshDetailSite" @observed="details.observedAction" @changed="actionChanged"
      />
      <RunDialog
        :id="runId" :previous-id="adjacent.previous" :next-id="adjacent.next"
        @navigate="runId = $event" @close="runId = undefined" @observed="details.observedRun"
        @expired="details.expiredRun" @changed="runChanged"
      />
      <TotpStepUpDialog :controller="stepUp" />
    </div>
  </AppLayout>
</template>

<script setup lang="ts">
import { computed, nextTick, onBeforeUnmount, ref, shallowRef, watch } from 'vue'
import { useRoute, useRouter, type LocationQuery } from 'vue-router'
import { useI18n } from 'vue-i18n'
import { useDocumentVisibility, useIntervalFn } from '@vueuse/core'
import type { MonitorPolicy, MonitorPolicyOp, MonitorPreview, MonitorSettings } from '@/api/admin/candyMonitor'
import AppLayout from '@/components/layout/AppLayout.vue'
import { Icon } from '@/components/icons'
import TotpStepUpDialog from '@/components/auth/TotpStepUpDialog.vue'
import CandyMonitorSettings from '@/components/admin/candyMonitor/CandyMonitorSettings.vue'
import MonitorPolicies from '@/components/admin/candyMonitor/MonitorPolicies.vue'
import MonitorHistory from '@/components/admin/candyMonitor/MonitorHistory.vue'
import PolicyDeleteDialog from '@/components/admin/candyMonitor/PolicyDeleteDialog.vue'
import ContinuousPolicyEditor from '@/components/admin/candyMonitor/ContinuousPolicyEditor.vue'
import PolicyEditor from '@/components/admin/candyMonitor/PolicyEditor.vue'
import PolicyDialog from '@/components/admin/candyMonitor/PolicyDialog.vue'
import ActionDialog from '@/components/admin/candyMonitor/ActionDialog.vue'
import RunDialog from '@/components/admin/candyMonitor/RunDialog.vue'
import { selectedIDs, singleID, useMonitorMessages, useMonitorSession } from '@/components/admin/candyMonitor/useMonitor'
import { useMonitorBoard } from '@/components/admin/candyMonitor/useMonitorBoard'
import { useMonitorReturn } from '@/components/admin/candyMonitor/useMonitorReturn'
import { useMonitorToggle } from '@/components/admin/candyMonitor/useMonitorToggle'
import '@/components/admin/candyMonitor/monitorTables.css'

const { t } = useI18n()
const route = useRoute()
const router = useRouter()
const desk = (key: string) => t('admin.candyDesk.' + key)
const session = useMonitorSession()
const { expired } = session
const { reason } = useMonitorMessages()
const board = useMonitorBoard(session)
const { policies, runs, onLeft, history, pane, scopeBusy } = board
const settings = shallowRef<MonitorSettings>()
const sitePanel = ref<InstanceType<typeof CandyMonitorSettings>>()
const notice = shallowRef<{ text: string, quiet?: boolean, policy?: Pick<MonitorPolicy, 'id' | 'state'> }>()
const savedPolicy = computed(() => notice.value?.policy)
const savedOnPage = computed(() => policies.data?.items.some(row => row.id === savedPolicy.value?.id))
const invalid = ref(false)
const routeKey = ref(0)
const filterDialog = ref(false)
const policyId = ref<number>()
const runId = ref<number>()
const actionId = ref<number>()
const fromRuns = ref(false)
const editor = ref(false)
const deleting = shallowRef<MonitorPolicy[]>([])
const legacy = ref(false)
const existing = shallowRef<MonitorPolicy>()
const seedAccounts = ref<number[]>()
const seedGroup = ref<number>()
const visible = useDocumentVisibility()
const card = useMonitorToggle(session, board, settings, (policy, preview) => {
  const receipt = saveNotice(policy, preview, true)
  notice.value = receipt
  void reload()?.then(() => {
    // The state button is the receipt unless a filter removed the card or
    // the subsequent read failed. Never restore notices after navigation.
    if (!receipt.quiet || notice.value !== receipt) return
    notice.value = policies.data && (policies.failure || !savedOnPage.value)
      ? { ...receipt, quiet: false } : undefined
  })
})
const { pending, writing, message, stepUp, blocked } = card
watch(() => sitePanel.value?.dialog, dialog => {
  if (dialog === 'stop') card.interrupt()
}, { flush: 'sync' })
const refreshing = computed(() => policies.busy || (pane.value !== 'targets' && history.value.busy) || scopeBusy.value)
const paused = computed(() => expired.value || invalid.value || !!pending.value || writing.value || editor.value || filterDialog.value ||
  !!policyId.value || !!runId.value || !!actionId.value || !!sitePanel.value?.dialog || deleting.value.length > 0)
const details = useMonitorReturn(board, paused, refreshing, visible, session.current, () => {
  void sitePanel.value?.refreshSnapshot()
})
const adjacent = computed(() => {
  const rows = runs.data?.items || []
  const i = fromRuns.value ? rows.findIndex(row => row.id === runId.value) : -1
  return i < 0 ? {} : { previous: rows[i - 1]?.id, next: rows[i + 1]?.id }
})

let returnFocus: string | undefined
watch(pending, policy => {
  if (!policy) return
  notice.value = undefined
  const id = 'monitor-toggle-' + policy.id
  returnFocus = document.activeElement?.id === id ? id : undefined
}, { flush: 'sync' })
watch([pending, () => policies.busy], ([policy, busy]) => {
  if (policy || busy || !returnFocus) return
  const opener = document.getElementById(returnFocus)
  returnFocus = undefined
  if (paused.value || document.activeElement !== document.body) return
  const destination = opener && !opener.matches(':disabled') ? opener : document.getElementById('monitor-policy-list-title')
  destination?.focus({ preventScroll: true })
}, { flush: 'post' })

function openRun(id: number, siblings = false) {
  fromRuns.value = siblings
  runId.value = id
}
function reload() {
  if (expired.value || invalid.value) return
  return Promise.all([sitePanel.value?.refresh(), board.refresh()])
}
async function refresh() {
  if (expired.value || writing.value) return
  if (invalid.value) return sitePanel.value?.refresh()
  const problem = card.failure.value
  await reload()
  if (problem && problem === card.failure.value && !policies.failure && policies.data && settings.value) card.clear()
}
function refreshDetailSite() {
  // A slow settings read must be allowed to finish, even when a second
  // action refresh fires before its response arrives.
  if (!sitePanel.value?.busy && !expired.value && !writing.value) void sitePanel.value?.refresh()
}
function siteChanged() {
  notice.value = undefined
  if (!invalid.value) void board.refresh()
}
async function finishDelete(ids: number[], submitted: boolean) {
  const requested = deleting.value.length
  const context = routeKey.value
  deleting.value = []
  if (!submitted || !requested || !session.current()) return
  const index = policies.data?.items.findIndex(row => ids.includes(row.id)) ?? -1
  board.forgetPolicies(ids)
  details.acknowledge()
  notice.value = {
    text: ids.length === requested ? t('admin.candyDesk.deleteResult', { count: ids.length }) : desk('deleteInterrupted')
  }
  await reload()
  await nextTick()
  if (disposed || routeKey.value !== context || !session.current() || paused.value || index < 0) return
  // The dialog's opener may have disappeared. Restore focus locally without
  // moving either pane, unless the administrator already moved elsewhere.
  if (document.activeElement === document.body) {
    const items = policies.data?.items || []
    const next = items[Math.min(index, items.length - 1)]
    const destination = next && document.getElementById('monitor-title-' + next.id)
    ;(destination || document.getElementById('monitor-policy-list-title'))?.focus({ preventScroll: true })
  }
}
function unresolved() {
  if (!invalid.value) board.unresolved()
}
function policyRuns(id: number) {
  policyId.value = undefined
  board.select(id, 'runs')
}
// A multi-account selection launches the editor even without create=1.
// Only a single account can also act as a persistent list filter.
function launchesEditor(query: LocationQuery, accounts: number[]) {
  return query.create === '1' || accounts.length > 1
}
let consuming: { path: string, hash: string, query: LocationQuery } | undefined
let disposed = false
onBeforeUnmount(() => { disposed = true })
function dismissEditor() {
  editor.value = legacy.value = false
  existing.value = undefined
  seedAccounts.value = seedGroup.value = undefined
}
async function closeEditor() {
  dismissEditor()
  const source = route.query
  const accounts = selectedIDs(source.account_ids) || []
  if (!launchesEditor(source, accounts)) return true
  const query = { ...source }
  delete query.create
  delete query.legacy
  if (accounts.length > 1) delete query.account_ids
  // Unmount the editor and its unsaved-changes guard before navigating.
  await nextTick()
  if (disposed || route.query !== source || !session.current()) return false
  const destination = { path: route.path, hash: route.hash, query }
  consuming = destination
  try {
    return !await router.replace(destination)
  } catch {
    // Navigation can be cancelled by an unrelated route guard. Never retry a save.
    return false
  } finally {
    if (consuming === destination) consuming = undefined
  }
}
function edit(policy: MonitorPolicy) {
  policyId.value = undefined
  existing.value = policy
  legacy.value = !policy.config.interval_seconds
  editor.value = true
}
function create() {
  if (invalid.value || writing.value || !session.current()) return
  const scope = onLeft.value || pane.value === 'targets' ? policies.applied : history.value.applied
  seedAccounts.value = scope.account_id ? [scope.account_id] : undefined
  seedGroup.value = scope.group_id
  existing.value = undefined
  editor.value = true
}
function saveNotice(policy: MonitorPolicy, preview?: MonitorPreview, toggled = false) {
  const annotations = preview ? previewNotes(policy, preview) : []
  const { id, state } = policy
  const result = toggled
    ? t(state === 'enabled' ? 'admin.candyDesk.enabledReceipt' : 'admin.candyDesk.pausedReceipt', { id })
    : t(state === 'enabled' ? 'admin.candyMonitor.continuous.on' : 'admin.candyMonitor.continuous.off', { id })
  return { text: [result, ...annotations].join(' '), policy: { id, state }, quiet: toggled && !annotations.length }
}
function previewNotes(policy: MonitorPolicy, preview: MonitorPreview) {
  const annotations: string[] = []
  if (preview.config.group_id && preview.members === 0 && !preview.targets.length) {
    const type = preview.config.account_type
    annotations.push(type
      ? t('admin.candyEditor.noMatches', { type: type === 'oauth' ? 'OAuth' : 'API Key' })
      : t('admin.candyMonitor.continuous.emptyGroup'))
  }
  if (preview.retest_targets && policy.state === 'enabled') {
    annotations.push(t('admin.candyEditor.retestCount', {
      count: preview.retest_targets, extra: preview.retests_outside_scope ?? 0
    }))
  }
  const skipped = preview.targets.filter(row => !row.eligible)
  if (!skipped.length) return annotations
  const causes = [...new Set(skipped.map(row => reason(row.reason)).filter(Boolean))].slice(0, 2)
  return [...annotations, t('admin.candyMonitor.continuous.preflight', { sample: preview.targets.length, skipped: skipped.length }), ...causes]
}
async function saved(policy: MonitorPolicy, preview?: MonitorPreview) {
  const old = legacy.value
  const created = !existing.value
  const scope = routeKey.value
  if (!await closeEditor() || disposed || scope !== routeKey.value || !session.current()) return
  if (old) policyId.value = policy.id
  else {
    if (created) board.select(policy.id)
    // On narrow displays the activation control lives on the list tab.
    onLeft.value = true
  }
  notice.value = old ? { text: t('admin.candyMonitor.draftSaved') } : saveNotice(policy, preview)
  await reload()
  await nextTick()
  if (created && savedPolicy.value?.id === policy.id && savedOnPage.value) revealPolicy(policy.id, scope)
}
function revealPolicy(id: number, scope: number) {
  if (disposed || scope !== routeKey.value || paused.value || !onLeft.value ||
    board.selectedId.value !== id || !session.current()) return
  const title = document.getElementById('monitor-title-' + id)
  title?.closest('li')?.scrollIntoView?.({ block: 'nearest' })
  if (document.activeElement === document.body) title?.focus({ preventScroll: true })
}
async function locatePolicy(id: number) {
  if (paused.value || !session.current() || policies.busy) return
  const scope = routeKey.value
  // Preserve the operator's filters and page until they ask to leave them.
  board.select(id)
  onLeft.value = true
  await policies.apply({ policy_id: id })
  await nextTick()
  revealPolicy(id, scope)
}
function policyChanged(op: MonitorPolicyOp, id: number) {
  policyId.value = undefined
  if (op === 'observe-once') {
    policyRuns(id)
    void sitePanel.value?.refresh()
    void policies.read()
  } else void reload()
  notice.value = { text: t('admin.candyMonitor.updated') }
}
function runChanged() {
  details.acknowledge()
  void refresh()
}
function actionChanged() {
  details.acknowledge()
  actionId.value = undefined
  notice.value = { text: t('admin.candyMonitor.updated') }
  void reload()
}

// A confirmation belongs to the operation and its scope. It must not
// contradict a newer site or policy snapshot, even after an external stop.
watch([board.selectedId, pane, onLeft, () => policies.applied, () => history.value.applied],
  () => { notice.value = undefined }, { flush: 'sync' })
watch(() => {
  const selected = board.selected.value
  return [selected?.id, selected?.state, selected?.version] as const
}, ([id, state]) => {
  const saved = savedPolicy.value
  if (saved && id === saved.id && state && state !== saved.state) notice.value = undefined
}, { flush: 'sync' })
watch([settings, () => policies.data], ([site, page], [oldSite, oldPage]) => {
  const saved = savedPolicy.value
  if (!saved) return
  const fresh = page !== oldPage && page?.items.find(row => row.id === saved.id)
  if ((fresh && fresh.state !== saved.state) ||
    (site !== oldSite && saved.state === 'enabled' && (!site?.enabled || !site.fleet_ready))) notice.value = undefined
})

function resetContext() {
  consuming = undefined
  details.reset()
  routeKey.value++
  settings.value = undefined
  returnFocus = undefined
  card.clear()
  pending.value = undefined
  deleting.value = []
  policyId.value = runId.value = actionId.value = undefined
  filterDialog.value = invalid.value = false
  notice.value = undefined
  dismissEditor()
}
function clearLink() {
  if (router) void router.replace({ path: route.path, query: {} })
  else {
    invalid.value = false
    board.reset()
    void board.refresh()
  }
}
watch(expired, revoked => {
  if (!revoked) return
  resetContext()
  board.reset()
  settings.value = undefined
}, { flush: 'sync' })

watch(() => route.query, query => {
  if (expired.value) return
  // Consuming launch-only parameters must not discard either panel's state.
  // A concurrent deep link still owns its own fresh board and session scope.
  if (consuming && route.path === consuming.path && route.hash === consuming.hash &&
    JSON.stringify(query) === JSON.stringify(consuming.query)) {
    consuming = undefined
    return
  }
  resetContext()
  const tab = query.tab === 'runs' || query.tab === 'actions' ? query.tab : 'policies'
  const accounts = query.account_ids === undefined ? [] : selectedIDs(query.account_ids)
  const group = query.group_id === undefined ? undefined : singleID(query.group_id)
  if (!accounts || group === null || (accounts.length > 1 && tab !== 'policies')) {
    board.reset()
    invalid.value = true
    return
  }
  board.reset({
    ...(accounts.length === 1 ? { account_id: accounts[0] } : {}),
    ...(group ? { group_id: group } : {})
  }, tab)
  void board.refresh()
  if (launchesEditor(query, accounts)) {
    legacy.value = query.legacy === '1'
    seedAccounts.value = accounts
    seedGroup.value = group
    editor.value = true
  }
}, { immediate: true })

function poll() {
  if (visible.value !== 'visible' || paused.value || blocked.value) return
  void sitePanel.value?.refreshSnapshot()
  void board.refresh(true)
}
watch(paused, active => { if (active) board.interruptReads(true) }, { flush: 'sync' })
watch(visible, state => {
  if (state === 'hidden') board.interruptReads()
  else if (state === 'visible') poll()
})
useIntervalFn(poll, 15000)
</script>

<style scoped>
.monitor-desk {
  --space: 12px;
  container: monitor-desk / inline-size;
  @apply -m-1 flex min-w-0 flex-col gap-3;
  height: calc(100vh - 65px - 2 * var(--space));
  height: calc(100dvh - 65px - 2 * var(--space));
  min-height: 34rem;
}
@screen md {
  .monitor-desk { --space: 16px; @apply -m-2; }
}
@screen lg {
  .monitor-desk { --space: 24px; margin: -8px; gap: 1rem; }
}
.desk-grid { @apply grid flex-1 grid-cols-1 gap-4; grid-template-rows: minmax(min-content, 1fr); min-height: min-content; }
/* Preserve a useful first row even with wrapped filters and scope warnings.
   Only the list is size-contained. The controls can raise the grid minimum. */
@media (min-height: 521px) {
  .desk-grid :deep(.viewport) { contain: size; min-height: 10rem; }
  .desk-grid :deep(.target-pane) { min-height: min-content; }
}
.monitor-desk :deep(.card) { @apply rounded-2xl border-gray-200/80 shadow-sm dark:border-dark-700 dark:bg-dark-900 dark:shadow-none; }
.monitor-desk :deep(.panel) { @apply flex min-h-0 min-w-0 flex-col overflow-hidden; }
.monitor-desk :deep(.panel-head) { @apply shrink-0 space-y-1.5 px-3.5 py-2.5; }
.monitor-desk :deep(.panel-title) { @apply text-base font-semibold leading-7; }
.panel-message { @apply flex shrink-0 items-center justify-between gap-2 rounded-lg bg-primary-50/70 px-3 py-1 text-[13px] leading-5 dark:bg-dark-800; }
.desk-mobile { @apply hidden; }
@container monitor-desk (min-width: 910px) {
  .desk-grid { grid-template-columns: clamp(328px, 30%, 480px) minmax(0, 1fr); }
  .desk-grid :deep(.panel-head) { @apply space-y-3 px-4 pb-3 pt-4; }
  .desk-grid :deep(.panel-head:has(.history-filters:last-child)) { padding-bottom: 0; }
}
@container monitor-desk (max-width: 909.99px) {
  .desk-grid > :not(.is-mobile), .desk-grid :deep(.switcher), .desk-grid :deep(.all-scopes) { display: none; }
  .desk-grid :deep(.all-scopes + .history-filters) { margin-top: 0; }
  .desk-grid :deep(.panel-head:has(.active-scope) > :nth-child(2)) { margin-top: 0.375rem; }
  .desk-mobile {
    @apply grid shrink-0 auto-cols-fr grid-flow-col rounded-xl border border-gray-200 bg-white p-1 text-[13px] text-gray-600 dark:border-dark-700 dark:bg-dark-800 dark:text-dark-300;
  }
  .desk-mobile button { @apply inline-flex min-h-8 items-center justify-center gap-2 rounded-lg px-1.5; }
  .desk-mobile button[aria-pressed="true"] { @apply bg-primary-50 font-medium text-primary-800 dark:bg-primary-900/35 dark:text-primary-300; }
  .desk-grid :deep(.panel-head) { @apply px-3 py-2.5; }
  .desk-grid :deep(.panel-head.with-targets) { padding-bottom: 0; }
}
@media (min-width: 1024px) and (max-height: 780px) {
  .monitor-desk { --space: 16px; margin: -16px; gap: 0.75rem; }
  .desk-grid :deep(.panel-head) { @apply space-y-2 pb-2 pt-3; }
}
@media (max-height: 630px) {
  .monitor-desk { @apply gap-2; }
  .monitor-desk :deep(.panel-head) { @apply space-y-1.5 py-2; }
  .desk-grid :deep(.viewport) { min-height: 8.5rem; }
}
/* Compact landscape screens need one scroll path. Keep room for the
   table below the sticky application header and the mobile view switch. */
@media (max-height: 520px) {
  .monitor-desk { height: auto; min-height: 0; }
  .desk-mobile { position: sticky; top: 65px; z-index: 3; }
  .desk-grid { @apply flex-none items-start; grid-template-rows: auto; min-height: 0; }
  .desk-grid :deep(.panel) { overflow: visible; }
  .desk-grid :deep(.viewport) { overflow: visible; flex: none; min-height: 0; }
  .desk-grid :deep(.monitor-table th) { top: 65px; }
  @container monitor-desk (max-width: 909.99px) {
    .desk-grid :deep(.monitor-table th) { top: 107px; }
  }
}
</style>
