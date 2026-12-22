export type MonitorRecoveryMode = 'manual' | 'next_pass' | 'three_passes' | `after_${number}_passes`

// One and three passes retain their original wire values. A signed preview
// must never acquire a second spelling for the same threshold.
export function automaticRecoveryMode(count: number): Exclude<MonitorRecoveryMode, 'manual'> | undefined {
  if (!Number.isSafeInteger(count) || count < 1 || count > 100) return undefined
  if (count === 1) return 'next_pass'
  if (count === 3) return 'three_passes'
  return `after_${count}_passes`
}

// Only omission means the historical three-pass default. Unknown values
// cannot authorize automatic recovery, even if their numeric part is valid.
export function recoveryThreshold(mode?: MonitorRecoveryMode): number {
  if (mode === undefined || mode === 'three_passes') return 3
  if (mode === 'next_pass') return 1
  if (typeof mode !== 'string' || mode === 'manual') return 0
  const match = /^after_([1-9]\d{0,2})_passes$/.exec(mode)
  if (!match) return 0
  const count = Number(match[1])
  return automaticRecoveryMode(count) === mode ? count : 0
}

export function validRecoveryMode(mode: MonitorRecoveryMode): boolean {
  return mode === 'manual' || (mode !== undefined && recoveryThreshold(mode) > 0)
}
