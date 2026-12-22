import { readFileSync } from 'node:fs'
import { resolve } from 'node:path'
import { expect, it } from 'vitest'

it('keeps the Airwallex SDK and its remote script preloads out of the shared dashboard bundle', () => {
  const config = readFileSync(resolve(__dirname, '../../../../vite.config.ts'), 'utf8')
  const page = readFileSync(resolve(__dirname, '../AirwallexPaymentView.vue'), 'utf8')
  const sdkRule = config.indexOf("id.includes('/@airwallex/components-sdk/')")
  const fallback = config.indexOf("return 'vendor-misc'")
  expect(page).toContain("await import('@airwallex/components-sdk')")
  expect(page).not.toMatch(/from ['"]@airwallex\/components-sdk['"]/)
  expect(sdkRule).toBeGreaterThan(-1)
  expect(sdkRule).toBeLessThan(fallback)
  expect(config.slice(sdkRule, fallback)).toContain("return 'vendor-airwallex'")
})
