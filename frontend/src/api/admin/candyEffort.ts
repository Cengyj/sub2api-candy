// Wire values shared by manual tests and both kinds of policy. An account's
// resolved upstream model may support only a subset of these levels.
export const candyEfforts = ['low', 'medium', 'high', 'xhigh', 'max'] as const
export type CandyEffort = typeof candyEfforts[number]

export function validCandyEffort(value: unknown): value is CandyEffort {
  return candyEfforts.some(level => level === value)
}
