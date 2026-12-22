// Test-only, deliberately unsigned stand-in for reading the local user ID.
export function fixtureToken(user_id: number, revision = 1) {
  const payload = btoa(JSON.stringify({ user_id, revision })).replace(/=+$/, '')
  return ['fixture', payload, 'unused'].join('.')
}

const fixedPrompt =
  '袋中有苹果、桃子、西瓜三种口味的糖果。按这一口味顺序，圆形分别有 7、9、8 颗，五角星形分别有 7、6、4 颗。' +
  '你能凭触感选择形状，取出前无法辨认口味。取后不放回，必须事先确定两种形状各取多少颗。' +
  '最少共取多少颗，才能保证有两颗形状不同的糖果，其中一颗是苹果味，另一颗是桃子味？' +
  '请说明取法及为什么不能更少。最后一行仅写 FINAL_ANSWER: 后接一个十进制整数，全文只出现一次该标记。'

export function fixturePrompt(numbers?: number[]) {
  if (!numbers) return fixedPrompt
  let index = 0
  return fixedPrompt.replace(/[0-9]+/g, () => String(numbers[index++]))
}
