import { computed, shallowRef, watch, type Ref } from 'vue'
import { useI18n } from 'vue-i18n'
import { candyEfforts, validCandyEffort } from '@/api/admin/candyEffort'
import { candyMonitorAPI, type MonitorConfig, type MonitorEffortOptions, type MonitorPolicy } from '@/api/admin/candyMonitor'
import { useMonitorRequest, type MonitorSession } from './useMonitor'

// A capability estimate is advisory. A dynamic group can acquire new members
// and an unavailable account may return. Never rewrite the selected level or
// use these counts to authorize a save, a start or a dispatch.
export function useContinuousEffort(
  session: MonitorSession, config: Ref<MonitorConfig>, editing: Ref<MonitorPolicy | undefined>, active: Ref<boolean>
) {
  const { t, locale } = useI18n()
  const { request, clear, busy, failure, expired } = useMonitorRequest(session)
  const options = shallowRef<MonitorEffortOptions>()
  const key = computed(() => {
    if (!active.value || expired.value) return
    const c = config.value
    // One read covers every level. Renaming or changing cadence and question
    // type cannot change the set of eligible accounts in an editable policy.
    return JSON.stringify([editing.value?.id, editing.value?.version, c.model, c.group_id, c.account_type,
      c.account_ids, c.failure_action, c.target_group_id])
  })
  function load() {
    if (!key.value || busy.value) return
    request(signal => candyMonitorAPI.effortOptions(config.value, signal, editing.value), data => { options.value = data })
  }
  watch(key, (value, _, onCleanup) => {
    options.value = undefined
    clear()
    if (!value) return
    const timer = setTimeout(load, 250)
    onCleanup(() => clearTimeout(timer))
  }, { immediate: true })

  const choices = computed(() => candyEfforts.map(value => {
    const label = t('admin.candyEvaluation.levels.' + value)
    const data = options.value
    const count = data?.efforts[value] ?? 0
    const name = locale.value.startsWith('zh') ? label + ' (' + value + ')' : label
    // Keep the selected text compact even for counts such as 99/100. Its
    // breakdown is already announced below the controls.
    const suffix = value !== config.value.effort && data?.available && count < data.available
      ? ' · ' + count + '/' + data.available : ''
    return { value, label: name + suffix }
  }))
  const hint = computed(() => {
    if (failure.value) return t('admin.candyEditor.effortReadFailed')
    const data = options.value
    const level = config.value.effort
    if (!data || !validCandyEffort(level)) return ''
    const { available, sampled, members } = data
    if (!members) {
      const type = config.value.account_type
      return type ? t('admin.candyEditor.noMatches', { type: type === 'oauth' ? 'OAuth' : 'API Key' })
        : t('admin.candyMonitor.continuous.emptyGroup')
    }
    const count = data.efforts[level] ?? 0
    const notes: string[] = []
    if (sampled < members) notes.push(t('admin.candyEditor.effortSample', { sampled, members }))
    if (!available) notes.push(t('admin.candyEditor.effortUnavailable', { sampled }))
    else if (count < available) notes.push(t('admin.candyEditor.effortPartial', { count, available, sampled }))
    else if (available < sampled || sampled < members) notes.push(t('admin.candyEditor.effortAvailable', { available, sampled }))
    return notes.join(' ')
  })
  // In a mixed scope, keep the feedback row in place when switching back
  // to a supported level. A uniform scope needs no extra line.
  const coverage = computed(() => {
    const data = options.value
    if (hint.value || !data?.available || !validCandyEffort(config.value.effort) ||
        candyEfforts.every(e => data.efforts[e] === data.available)) return ''
    return t('admin.candyEditor.effortAvailable', { available: data.available, sampled: data.sampled })
  })
  return { choices, hint, coverage, busy, failure, retry: load }
}
