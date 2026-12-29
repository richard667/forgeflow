import { apiEnsureWorkerWithCLI, assertNoHorizontalOverflow, expect, loginAsAdmin, test } from './helpers/fixtures'

test.describe('Module 2: Worker Nodes & CLI Auto-Discovery (TC-WORKER)', () => {
  test('TC-WORKER-01: displays builtin local worker, online status, and discovered CLIs', async ({ page }) => {
    await loginAsAdmin(page)
    await page.locator('header nav').getByRole('link', { name: '节点管理' }).click()
    await expect(page).toHaveURL(/\/workers$/)
    await expect(page.getByRole('heading', { name: /节点管理/ })).toBeVisible()
    await assertNoHorizontalOverflow(page)

    await expect(page.getByText('local-builtin')).toBeVisible()
    await expect(page.getByText('内置本地节点')).toBeVisible()
    await expect(page.getByText('在线', { exact: true }).first()).toBeVisible()
    await expect(page.getByText(/自动发现的 CLI 工具/)).toBeVisible()
  })

  test('TC-WORKER-02: filters worker list by keyword and status', async ({ page }) => {
    await loginAsAdmin(page)
    await page.goto('/workers')
    await expect(page.getByText('local-builtin')).toBeVisible()

    // Status filter: offline should hide online builtin worker
    await page.locator('select').first().selectOption('offline')
    await expect(page.getByText('暂无匹配节点')).toBeVisible()
    await page.locator('select').first().selectOption('online')
    await expect(page.getByText('local-builtin')).toBeVisible()

    // Keyword filter
    const search = page.getByPlaceholder('搜索节点名称、标签或 CLI 类型...')
    await search.fill('non-existent-worker-xyz')
    await expect(page.getByText('暂无匹配节点')).toBeVisible()
    await search.fill('local-builtin')
    await expect(page.getByText('local-builtin')).toBeVisible()
  })

  test('TC-WORKER-03: generates one-time enroll token and install command in modal', async ({ page }) => {
    await loginAsAdmin(page)
    await page.goto('/workers')

    await page.getByRole('button', { name: '接入远程节点' }).click()
    await expect(page.getByRole('heading', { name: '接入远程 Worker 节点' })).toBeVisible()
    await page.getByPlaceholder('例如：测试环境 GPU 构建机').fill('e2e-remote-node')
    await page.getByRole('button', { name: '生成一次性接入命令' }).click()

    await expect(page.getByText(/一次性接入 Token 已生成/)).toBeVisible()
    await expect(page.locator('pre')).toContainText('forgeflow-worker')
    await expect(page.locator('pre')).toContainText('--enroll-token')
    await page.getByRole('button', { name: '完成并刷新列表' }).click()
    await expect(page.getByRole('heading', { name: '接入远程 Worker 节点' })).toBeHidden()
  })

  test('TC-WORKER-04: quick-creates CLI Agent from discovered CLI card via deep link', async ({ page }) => {
    await loginAsAdmin(page)
    // F19/R43: Deterministically ensure at least one online worker exposes an available CLI before asserting.
    await apiEnsureWorkerWithCLI(page)
    await page.goto('/workers')

    const createAgentFromCLI = page.getByRole('button', { name: '基于此 CLI 创建 Agent →' }).first()
    await expect(createAgentFromCLI).toBeVisible()
    await createAgentFromCLI.click()
    await expect(page).toHaveURL(/\/agents/)
    await expect(page.getByRole('heading', { name: '新建独立 CLI Agent' })).toBeVisible()
    await page.getByRole('button', { name: '取消' }).click()
  })
})
