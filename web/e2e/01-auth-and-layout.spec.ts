import { assertNoHorizontalOverflow, expect, loginAsAdmin, test } from './helpers/fixtures'

test.describe('Module 1: Authentication & Navigation Layout (TC-AUTH)', () => {
  test('TC-AUTH-01: redirects unauthenticated visits to /login across protected routes', async ({ page }) => {
    for (const route of ['/workflows', '/agents', '/assistants']) {
      await page.goto(route)
      await expect(page).toHaveURL(/\/login$/)
      await expect(page.getByRole('heading', { name: 'forgeflow' })).toBeVisible()
    }
  })

  test('TC-AUTH-02: rejects invalid credentials with visible inline error', async ({ page }) => {
    await page.goto('/login')
    await page.getByPlaceholder('请输入用户名').fill('admin')
    await page.getByPlaceholder('请输入密码').fill('wrong-password')
    await page.getByRole('button', { name: '登录' }).click()
    await expect(page.locator('.text-rose-700')).toBeVisible()
    await expect(page).toHaveURL(/\/login$/)
  })

  test('TC-AUTH-03: logs in, keeps all 6 nav items on one row at 1440px and 1280px, and logs out cleanly', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await assertNoHorizontalOverflow(page)

    const navLabels = ['工作流编排', '节点管理', 'Skill 管理', 'Agent 管理', 'AI 小助手', '运行历史']
    for (const label of navLabels) {
      await expect(page.locator('header nav').getByRole('link', { name: label })).toBeVisible()
    }

    for (const width of [1440, 1280]) {
      await page.setViewportSize({ width, height: 860 })
      const navMetrics = await page.evaluate(() => {
        const links = Array.from(document.querySelectorAll('header nav a'))
        const rects = links.map((el) => el.getBoundingClientRect())
        return {
          count: rects.length,
          maxHeight: Math.max(...rects.map((r) => r.height)),
          topSpread: Math.max(...rects.map((r) => r.top)) - Math.min(...rects.map((r) => r.top)),
        }
      })
      expect(navMetrics.count).toBe(6)
      expect(navMetrics.maxHeight).toBeLessThanOrEqual(42)
      expect(navMetrics.topSpread).toBeLessThanOrEqual(4)
      await assertNoHorizontalOverflow(page)
    }

    await page.getByRole('button', { name: '退出' }).click()
    await expect(page).toHaveURL(/\/login$/)
    await page.goto('/agents')
    await expect(page).toHaveURL(/\/login$/)
  })
})
