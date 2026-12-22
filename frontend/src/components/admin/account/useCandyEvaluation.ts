import { computed, onBeforeUnmount, onMounted, ref, shallowRef, watch } from 'vue'
import { saveAs } from 'file-saver'
import { candyEvaluationAPI as api } from '@/api/admin/candyEvaluation'
import { candyAdminID } from '@/api/admin/candyEvaluationSession'
import type { CandyCreateRequest, CandyMode, CandyOptions, CandyReport } from '@/api/admin/candyEvaluation'
import { checkContinuation, InvalidSnapshot, validRounds as isValidCount } from '@/api/admin/candyEvaluationValidation'
import type { PaginatedResponse } from '@/types'
import { CANDY_MODEL_CHOICES, DEFAULT_CANDY_MODEL } from '../candyMonitor/modelChoices'

type Operation = 'options' | 'history' | 'details' | 'run' | 'cancel' | 'export'
type Plan = { account: number; settings: CandyCreateRequest; upstream: string }
type Run = Plan & { admin: number | null; sameSession?: () => boolean; creation: Promise<CandyReport> }

const DEFAULT_MODE: CandyMode = 'fixed'
const DEFAULT_ROUNDS = 1

function reportID(): string {
  if (crypto.randomUUID) return crypto.randomUUID()
  // On non-HTTPS intranets randomUUID may be unavailable. Still use a secure v4 ID.
  const bytes = crypto.getRandomValues(new Uint8Array(16))
  bytes[6] = (bytes[6] & 0x0f) | 0x40
  bytes[8] = (bytes[8] & 0x3f) | 0x80
  const hex = Array.from(bytes, b => b.toString(16).padStart(2, '0')).join('')
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join('-')
}

function errorCode(error: unknown, fallback: string): string {
  const { reason, code, status } = (error ?? {}) as { reason?: string; code?: string; status?: number }
  if (status === 401 || status === 403) return 'forbidden'
  if (status === 423) return 'compliance'
  if (status === 429) return 'admin_rate_limited'
  const key = reason || code
  if (typeof key === 'string' && /^CANDY_[A-Z_]+$/.test(key)) return key.slice(6).toLowerCase()
  if (status === 409) return 'account_busy'
  return fallback
}

function pause(ms: number, signal?: AbortSignal) {
  return new Promise<void>(resolve => {
    const timer = setTimeout(done, ms)
    function done() {
      clearTimeout(timer)
      signal?.removeEventListener('abort', done)
      resolve()
    }
    if (signal?.aborted) done()
    else signal?.addEventListener('abort', done, { once: true })
  })
}

function checkRun(run: Plan, result: CandyReport, previous?: CandyReport) {
  const { settings, account, upstream } = run
  if (result?.account_id !== account || result.id !== settings.report_id || result.model !== settings.model ||
      result.effort !== settings.effort || result.mode !== settings.mode || result.planned !== settings.rounds ||
      result.upstream_model !== upstream || !result.rounds) throw new InvalidSnapshot()
  checkContinuation(previous, result)
}

// A creation request never calls a model. Let it settle before sending an
// independent cancel, including when the originating component has unmounted.
async function cancelRun(run: Run, pageHide = false) {
  const id = run.settings.report_id
  const send = () => pageHide ? api.cancel(run.account, id, undefined, 'pagehide') : api.cancel(run.account, id)
  const current = () => run.sameSession?.() !== false && run.admin !== null && run.admin === candyAdminID()
  let uncertain = false
  try {
    await run.creation
  } catch (err) {
    const status = (err as { status?: number })?.status
    if (status && status >= 400 && status < 500) throw err
    uncertain = true
  }
  if (!current()) throw new InvalidSnapshot()
  try {
    return await send()
  } catch (err) {
    // A dropped creation response can precede commit. Only repeat the
    // idempotent cancellation after a read confirms this reservation exists.
    if (!uncertain || (err as { status?: number })?.status !== 404) throw err
    for (const ms of [250, 500, 1000, 2000, 4000]) {
      await pause(ms)
      if (!current()) throw err
      const saved = await api.get(run.account, id).catch(readError => {
        if (readError?.status !== 404) throw readError
      })
      if (!saved) continue
      if (!current()) throw err
      return saved.status === 'running' ? send() : saved
    }
    throw err
  }
}

export function useCandyEvaluation(
  visibleAccount: () => number | undefined,
  closeSession: () => void,
  sameSession?: () => boolean
) {
  const model = ref('')
  const effort = ref('')
  const mode = ref<CandyMode>(DEFAULT_MODE)
  const rounds = ref<number>(DEFAULT_ROUNDS)
  const options = shallowRef<CandyOptions>()
  const history = shallowRef<PaginatedResponse<CandyReport>>()
  const report = shallowRef<CandyReport>()
  const pendingPlan = shallowRef<Plan>()
  const unconfirmed = computed(() => pendingPlan.value?.settings.report_id ?? '')
  const inHistory = ref(false)
  const operation = ref<Operation>()
  const current = ref(0)
  const error = ref('')
  const selected = computed(() => options.value?.models.find(item => item.id === model.value))
  const defaultModel = computed(() => options.value?.models.find(item => item.id === DEFAULT_CANDY_MODEL))
  const efforts = computed(() => selected.value?.efforts ?? [])
  const validRounds = computed(() => isValidCount(rounds.value))
  const canStart = computed(() => !operation.value && !inHistory.value && !report.value && !unconfirmed.value &&
    !options.value?.unavailable_reason && validRounds.value && !!selected.value?.upstream_model &&
    ['mixed', 'fixed', 'random'].includes(mode.value) && efforts.value.includes(effort.value))

  let controller: AbortController | undefined
  let active: Run | undefined
  let cancelSettled: Promise<void> | undefined
  let admin = candyAdminID()
  let signedOut = false

  function endSession() {
    if (signedOut || !visibleAccount()) return
    signedOut = true
    // Never send the former administrator's cancellation under a new
    // identity. Abort our waits and let the scoped server lease expire.
    interrupt()
    report.value = undefined
    history.value = undefined
    pendingPlan.value = undefined
    options.value = undefined
    closeSession()
  }

  function onStorage(event: StorageEvent) {
    if (event.storageArea && event.storageArea !== localStorage) return
    if (event.key === null || ((event.key === 'auth_token' || event.key === 'auth_user') &&
      (admin === null || candyAdminID(event) !== admin))) endSession()
  }

  // Check at each continuation too. The browser's storage event can be
  // delivered after the next microtask or a download response.
  function stale(signal?: AbortSignal) {
    if (signal?.aborted || signedOut) return true
    if (sameSession?.() !== false && admin !== null && admin === candyAdminID()) return false
    endSession()
    return true
  }

  // Only one foreground operation owns the view. A stale continuation must
  // never change the new account, even when a transport ignores AbortSignal.
  async function perform(action: Operation, work: (account: number, signal: AbortSignal) => Promise<void>) {
    const account = visibleAccount()
    if (!account || operation.value || stale()) return
    controller = new AbortController()
    const { signal } = controller
    operation.value = action
    error.value = ''
    try {
      await work(account, signal)
    } catch (err) {
      if (!stale(signal)) error.value = err instanceof InvalidSnapshot ? 'invalid_snapshot' : errorCode(err, action)
    } finally {
      if (!stale(signal)) {
        active = undefined
        operation.value = undefined
        controller = undefined
      }
    }
  }

  function interrupt() {
    controller?.abort()
    controller = undefined
    operation.value = undefined
    const run = active
    active = undefined
    return run
  }

  function leave(pageHide = false) {
    const run = interrupt()
    // The server lease also covers tab termination, when no browser can
    // guarantee delivery of the independent POST.
    const pending = cancelSettled
    cancelSettled = undefined
    if (!run) return pending
    // Only signal settlement. The list must read the authoritative summary
    // under its own session, never display an old response from this modal.
    return cancelRun(run, pageHide).then(() => undefined, () => undefined)
  }

  function onPageHide() {
    leave(true)
  }

  function newEvaluation() {
    mode.value = DEFAULT_MODE
    rounds.value = DEFAULT_ROUNDS
    return configure()
  }

  function configure() {
    return perform('options', async (account, signal) => {
      report.value = undefined
      history.value = undefined
      pendingPlan.value = undefined
      inHistory.value = false
      options.value = undefined
      const data = await api.options(account, signal)
      if (stale(signal)) return
      options.value = data
      if (!selected.value) {
        // Rank only locally authorized candidates. Never add models to the account's list.
        const preferred = defaultModel.value ?? CANDY_MODEL_CHOICES
          .map(id => data.models.find(item => item.id === id && item.id === item.upstream_model)).find(Boolean) ??
          data.models.find(item => item.id === 'gpt-5.4' && item.id === item.upstream_model) ??
          data.models.find(item => item.id === item.upstream_model) ?? data.models[0]
        model.value = preferred?.id ?? ''
        effort.value = preferred?.default_effort ?? (efforts.value.includes('medium') ? 'medium' : efforts.value[0] ?? '')
      } else if (!efforts.value.includes(effort.value)) {
        effort.value = ''
      }
      if (!data.models.length || data.unavailable_reason) error.value = data.unavailable_reason || 'unsupported_model'
    })
  }

  watch(model, () => {
    // A partial typed ID cannot be submitted. Recheck the effort once the ID matches.
    if (selected.value && !efforts.value.includes(effort.value)) effort.value = ''
  })
  watch(visibleAccount, account => {
    leave()
    // A queued menu click can precede the next Vue update and a complete
    // switch of JWT + profile. Only a standalone dialog may adopt a new owner.
    if (!sameSession) admin = candyAdminID()
    signedOut = false
    options.value = undefined
    report.value = undefined
    history.value = undefined
    pendingPlan.value = undefined
    model.value = ''
    effort.value = ''
    if (account) void newEvaluation()
  }, { immediate: true, flush: 'sync' })
  onMounted(() => {
    window.addEventListener('pagehide', onPageHide)
    window.addEventListener('storage', onStorage)
  })
  onBeforeUnmount(() => {
    window.removeEventListener('pagehide', onPageHide)
    window.removeEventListener('storage', onStorage)
    leave()
  })

  function loadHistory(page = history.value?.page ?? 1) {
    return perform('history', async (account, signal) => {
      inHistory.value = true
      report.value = undefined
      pendingPlan.value = undefined
      let data = await api.list(account, page, 10, signal)
      if (!stale(signal) && page > data.pages) data = await api.list(account, data.pages, 10, signal)
      if (!stale(signal)) history.value = data
    })
  }

  function details(id: string) {
    return perform('details', async (account, signal) => {
      const data = await api.get(account, id, signal)
      if (!stale(signal)) {
        if (pendingPlan.value) checkRun(pendingPlan.value, data)
        checkContinuation(report.value ?? history.value?.items.find(item => item.id === id), data)
        pendingPlan.value = undefined
        report.value = data
      }
    })
  }

  function download(id: string) {
    return perform('export', async (account, signal) => {
      const data = await api.exportJSON(account, id, signal)
      if (stale(signal)) return
      checkContinuation(report.value, data)
      report.value = data
      const blob = new Blob([JSON.stringify(data, null, 2)], { type: 'application/json;charset=utf-8' })
      saveAs(blob, `candy-evaluation-${account}-${id}.json`)
    })
  }

  function cancel(failure = '') {
    const run = active
    const id = run?.settings.report_id ?? report.value?.id ?? unconfirmed.value
    if (!id || (!run && operation.value)) return
    if (run) interrupt()
    return perform('cancel', async (account, signal) => {
      // Only the read-backs use the view's signal. A second close or account
      // switch must not revoke the cancellation intent.
      let result: CandyReport
      try {
        const request = run ? cancelRun(run) : api.cancel(account, id)
        const settled = Promise.resolve(request).then(() => undefined, () => undefined)
        cancelSettled = settled
        void settled.then(() => {
          if (cancelSettled === settled) cancelSettled = undefined
        })
        result = await request
      } catch (err) {
        if (stale(signal)) return
        const status = (err as { status?: number })?.status
        if (status && status >= 400 && status < 500 && status !== 409) throw err
        if (!report.value && run) pendingPlan.value = { account, settings: run.settings, upstream: run.upstream }
        result = await api.get(account, id, signal)
      }
      if (stale(signal)) return
      const plan = run ?? pendingPlan.value
      if (plan) checkRun(plan, result)
      checkContinuation(report.value, result)
      report.value = result
      pendingPlan.value = undefined
      if (result.status === 'cancelling') {
        // Keep both the read count and the wall-clock wait bounded. On a
        // timeout, leave the cancelling snapshot and manual refresh visible.
        const poll = new AbortController()
        const stop = () => poll.abort()
        const limit = setTimeout(stop, 20_000)
        signal.addEventListener('abort', stop, { once: true })
        try {
          for (const delay of [250, 500, 1000, 1500, 2000, 3000, 4000, 5000]) {
            await pause(delay, poll.signal)
            if (stale(poll.signal)) return
            result = await api.get(account, id, poll.signal)
            if (stale(poll.signal)) return
            checkContinuation(report.value, result)
            report.value = result
            if (result.status !== 'cancelling') break
          }
        } catch (err) {
          if (!poll.signal.aborted) throw err
        } finally {
          signal.removeEventListener('abort', stop)
          clearTimeout(limit)
        }
      }
      error.value = result.status === 'running' ? 'cancel' : failure
    })
  }

  // One delayed read shows confirmed calls during a slow round. It cannot
  // schedule another round, outlive its owning POST or replace a newer result.
  async function runRound(run: Run, number: number, previous: CandyReport, signal: AbortSignal) {
    const id = run.settings.report_id
    const monitor = new AbortController()
    const stop = () => monitor.abort()
    signal.addEventListener('abort', stop, { once: true })
    const timer = setTimeout(async () => {
      if (stale(signal)) return
      try {
        const snapshot = await api.get(run.account, id, monitor.signal)
        if (stale(monitor.signal)) return
        checkRun(run, snapshot, previous)
        report.value = snapshot
        // A different tab can have advanced or stopped this plan while the
        // original POST response is still in transit. Yield control to it.
        if (snapshot.status !== 'running' || (snapshot.rounds?.length ?? 0) > number) interrupt()
      } catch (err) {
        if (!stale(monitor.signal) && err instanceof InvalidSnapshot) void cancel('invalid_snapshot')
      }
    }, 1500)
    try {
      return await api.runRound(run.account, id, number, signal)
    } finally {
      clearTimeout(timer)
      signal.removeEventListener('abort', stop)
      stop()
    }
  }

  function start() {
    const upstream = selected.value?.upstream_model
    if (!canStart.value || !upstream) return
    return perform('run', async (account, signal) => {
      current.value = 0
      const id = reportID()
      const settings = {
        report_id: id, model: model.value, effort: effort.value, mode: mode.value, rounds: rounds.value
      }
      const run = { admin, sameSession, account, settings, upstream, creation: api.create(account, settings) }
      active = run
      try {
        let result = await run.creation
        if (stale(signal)) return
        checkRun(run, result)
        report.value = result
        // A replay can return an already progressed plan. Never resume it.
        if (result.rounds?.length) return
        for (let n = 1; n <= settings.rounds && result.status === 'running'; n++) {
          // Give an administrator a chance to stop between fast responses.
          if (n > 1) await pause(350, signal)
          if (stale(signal)) return
          current.value = n
          result = await runRound(run, n, result, signal)
          if (stale(signal)) return
          checkRun(run, result, report.value)
          const last = result.rounds?.[n - 1]
          if (last?.number !== n || last.status === 'running') throw new InvalidSnapshot()
          report.value = result
          if (result.rounds?.length !== n) return
          if (result.status === 'running' && !last.called) {
            error.value = 'preflight'
            return
          }
        }
      } catch (err) {
        if (stale(signal)) return
        if (err instanceof InvalidSnapshot) return cancel('invalid_snapshot')
        const status = (err as { status?: number })?.status
        if (status && status !== 409 && status < 500) throw err
        // A conflict or lost response is not an administrator cancellation.
        // Read this ID only, then stop. Never resend or resume automatically.
        try {
          const saved = await api.get(account, id, signal)
          if (stale(signal)) return
          checkRun(run, saved, report.value)
          report.value = saved
          if (saved.status !== 'running') return
        } catch (readError) {
          if (stale(signal)) return
          if (!report.value && status !== 409) pendingPlan.value = { account, settings, upstream }
          if (readError instanceof InvalidSnapshot) throw readError
        }
        error.value = errorCode(err, 'run')
      }
    })
  }

  return {
    model, effort, mode, rounds, options, selected, defaultModel, efforts, validRounds, canStart,
    history, report, unconfirmed, inHistory, operation, current, error,
    configure, newEvaluation, leave, start, cancel, loadHistory, details, download
  }
}
