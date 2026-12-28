import { test as base, expect, type Page } from '@playwright/test'

export const MOCK_LLM_BASE_URL = `http://127.0.0.1:${process.env.E2E_LLM_PORT || 18089}/v1`

export async function loginAsAdmin(page: Page) {
  await page.goto('/login')
  await page.getByPlaceholder('请输入用户名').fill('admin')
  await page.getByPlaceholder('请输入密码').fill('admin123')
  await page.getByRole('button', { name: '登录' }).click()
  await expect(page).toHaveURL(/\/workflows$/)
  await expect(page.getByRole('heading', { name: '工作流模板' })).toBeVisible()
}

export async function assertNoHorizontalOverflow(page: Page) {
  const overflow = await page.evaluate(() => {
    return document.documentElement.scrollWidth - window.innerWidth
  })
  expect(overflow, 'Page should not have horizontal viewport overflow').toBeLessThanOrEqual(2)
}

export const test = base.extend({
  page: async ({ page }, use) => {
    const consoleErrors: string[] = []
    const pageErrors: string[] = []

    page.on('console', (msg) => {
      if (msg.type() === 'error') {
        const text = msg.text()
        // Ignore expected HTTP 400/401/409/404 browser resource logs triggered by negative-path assertions
        if (text.includes('Failed to load resource: the server responded with a status of')) {
          return
        }
        consoleErrors.push(text)
      }
    })
    page.on('pageerror', (err) => {
      pageErrors.push(String(err))
    })

    await use(page)

    expect(pageErrors, `Uncaught page errors:\n${pageErrors.join('\n')}`).toEqual([])
    expect(consoleErrors, `Unexpected console.error:\n${consoleErrors.join('\n')}`).toEqual([])
  },
})

export { expect, type Page }
