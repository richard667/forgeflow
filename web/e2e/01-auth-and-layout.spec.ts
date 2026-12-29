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

  test('TC-AUTH-03: logs in as admin, keeps all 8 nav items on one row at 1440px and 1280px, manages team member, and logs out cleanly', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await assertNoHorizontalOverflow(page)

    const navLabels = ['项目仓库', '工作流编排', '节点管理', 'Skill 管理', 'Agent 管理', 'AI 小助手', '运行历史', '团队成员']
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
      expect(navMetrics.count).toBe(8)
      expect(navMetrics.maxHeight).toBeLessThanOrEqual(42)
      expect(navMetrics.topSpread).toBeLessThanOrEqual(4)
      await assertNoHorizontalOverflow(page)
    }

    // Verify Team Users page loads and shows seeded admin
    await page.locator('header nav').getByRole('link', { name: '团队成员' }).click()
    await expect(page).toHaveURL(/\/users$/)
    await expect(page.getByRole('heading', { name: '团队成员管理' })).toBeVisible()
    await expect(page.getByText('@admin')).toBeVisible()
    await assertNoHorizontalOverflow(page)

    await page.getByRole('button', { name: '退出' }).click()
    await expect(page).toHaveURL(/\/login$/)
    await page.goto('/agents')
    await expect(page).toHaveURL(/\/login$/)
  })

  test('TC-AUTH-04: admin creates member user, member sees scoped UI and changes own password', async ({ page }) => {
    await loginAsAdmin(page)
    await page.locator('header nav').getByRole('link', { name: '团队成员' }).click()
    await expect(page).toHaveURL(/\/users$/)

    await page.getByRole('button', { name: '添加成员' }).click()
    await page.getByPlaceholder('alice', { exact: true }).fill('alice_e2e')
    await page.getByPlaceholder('Alice', { exact: true }).fill('Alice Dev')
    await page.getByPlaceholder('至少 8 位密码').fill('alicepass1')
    await page.getByRole('button', { name: '确认创建' }).click()
    await expect(page.getByText('@alice_e2e')).toBeVisible()

    await page.getByRole('button', { name: '退出' }).click()
    await expect(page).toHaveURL(/\/login$/)

    // Login as member alice_e2e
    await page.getByPlaceholder('请输入用户名').fill('alice_e2e')
    await page.getByPlaceholder('请输入密码').fill('alicepass1')
    await page.getByRole('button', { name: '登录' }).click()
    await expect(page).toHaveURL(/\/workflows$/)

    // Member does not see admin-only nav link or Worker enroll button
    await expect(page.locator('header nav').getByRole('link', { name: '团队成员' })).toHaveCount(0)
    await page.locator('header nav').getByRole('link', { name: '节点管理' }).click()
    await expect(page.getByRole('button', { name: '接入远程节点' })).toHaveCount(0)

    // Member changes own password via header modal
    await page.getByTitle('修改本人密码').click()
    const pwDialog = page.locator('div.fixed.inset-0')
    await pwDialog.locator('input[type="password"]').nth(0).fill('alicepass1')
    await pwDialog.locator('input[type="password"]').nth(1).fill('alicepass2')
    await pwDialog.getByRole('button', { name: '确认修改' }).click()
    await expect(pwDialog.getByText('密码已修改')).toBeVisible()
    await expect(pwDialog).toBeHidden({ timeout: 5_000 })

    // Re-login with new password succeeds
    await page.getByRole('button', { name: '退出' }).click()
    await page.getByPlaceholder('请输入用户名').fill('alice_e2e')
    await page.getByPlaceholder('请输入密码').fill('alicepass2')
    await page.getByRole('button', { name: '登录' }).click()
    await expect(page).toHaveURL(/\/workflows$/)
  })
})
