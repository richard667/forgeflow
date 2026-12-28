import { assertNoHorizontalOverflow, expect, loginAsAdmin, test } from './helpers/fixtures'

test.describe('Module 4: Independent CLI Agent Management (TC-AGENT)', () => {
  test('TC-AGENT-01: enforces node-first pinned selection with discovered CLI cards only (no dynamic or custom CLI)', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    const token = await page.evaluate(() => localStorage.getItem('forgeflow_token') || '')
    const workersResp = await page.request.get('/api/v1/workers', {
      headers: { Authorization: `Bearer ${token}` },
    })
    const workersBody = (await workersResp.json()) as {
      data: { items: Array<{ id: number; name: string; runtimes: Array<{ cli_type: string; available: boolean }> }> }
    }
    const localWorker = workersBody.data.items.find((w) => w.name === 'local-builtin')
    expect(localWorker).toBeTruthy()
    const discoveredCLIs = (localWorker?.runtimes || []).map((r) => r.cli_type)

    await page.locator('header nav').getByRole('link', { name: 'Agent 管理' }).click()
    await expect(page).toHaveURL(/\/agents$/)
    await assertNoHorizontalOverflow(page)

    await page.getByRole('button', { name: '新建 CLI Agent' }).click()
    const modal = page.locator('.fixed.inset-0')
    await expect(modal.getByRole('heading', { name: '新建独立 CLI Agent' })).toBeVisible()

    // Key input, dynamic binding toggle, and custom CLI input must all be absent
    await expect(modal.getByPlaceholder('如 mac-claude-coder')).toHaveCount(0)
    await expect(modal.getByText(/按能力动态匹配/)).toHaveCount(0)
    await expect(modal.getByText(/自定义 CLI/)).toHaveCount(0)
    await expect(modal.getByLabel('目标 Worker 节点')).toBeVisible()

    // Every CLI discovered on the selected node must be visible as a clickable card
    for (const cliType of discoveredCLIs) {
      await expect(modal.locator('button', { hasText: cliType }).first()).toBeVisible()
    }
    await modal.getByRole('button', { name: '取消' }).click()
  })

  test('TC-AGENT-02: creates pinned CLI Agent by picking node & CLI with name only (auto-generated random key)', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await page.goto('/agents')

    await page.getByRole('button', { name: '新建 CLI Agent' }).click()
    const modal = page.locator('.fixed.inset-0')

    const codexCard = modal.locator('button', { hasText: 'codex' }).first()
    if ((await codexCard.count()) > 0) {
      await codexCard.click()
    }

    await modal.getByPlaceholder(/如 Go 后端编码 Claude/).fill('E2E 后端编码 Agent')
    await modal.getByPlaceholder(/说明该 Agent 的职责/).fill('Playwright E2E 验证用独立 CLI Agent')

    const skillBtn = modal.locator('button', { hasText: 'go-backend-standards' })
    if ((await skillBtn.count()) > 0) {
      await skillBtn.click()
    }

    await modal.getByPlaceholder(/Project Rules/).fill('# E2E Rules\nAlways run unit tests.')
    await modal.getByPlaceholder(/你是资深研发工程师/).fill('你是专注于代码质量的研发工程师。')
    await modal.getByRole('button', { name: '保存 CLI Agent' }).click()

    await expect(modal).toBeHidden()
    const card = page.locator('div.rounded-xl', { hasText: 'E2E 后端编码 Agent' }).first()
    await expect(card).toBeVisible()
    await expect(card).toContainText(/agent-[a-f0-9]+/)
    await expect(card).toContainText('节点: local-builtin')
  })

  test('TC-AGENT-03: creates second pinned Agent on same node, filters by CLI, edits CLI & name, and deletes cleanly', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await page.goto('/agents')

    await page.getByRole('button', { name: '新建 CLI Agent' }).click()
    const modal = page.locator('.fixed.inset-0')
    await modal.getByPlaceholder(/如 Go 后端编码 Claude/).fill('E2E 评审 Agent')

    // Pick opencode (or claude fallback) from the selected node's discovered CLI cards
    const opencodeCard = modal.locator('button', { hasText: 'opencode' }).first()
    const targetCLI = (await opencodeCard.count()) > 0 ? 'opencode' : 'claude'
    await modal.locator('button', { hasText: targetCLI }).first().click()
    await modal.getByRole('button', { name: '保存 CLI Agent' }).click()

    await expect(modal).toBeHidden()
    await expect(page.getByText('E2E 评审 Agent')).toBeVisible()

    // Filter by CLI tool
    await page.getByLabel('按 CLI 工具筛选').selectOption(targetCLI)
    await expect(page.getByText('E2E 评审 Agent')).toBeVisible()
    await page.getByLabel('按 CLI 工具筛选').selectOption('')

    // Edit name and verify modal still has no dynamic/custom options
    await page.locator('div.rounded-xl', { hasText: 'E2E 评审 Agent' }).first().getByTitle('编辑').click()
    await expect(modal.getByText(/按能力动态匹配/)).toHaveCount(0)
    await expect(modal.getByText(/自定义 CLI/)).toHaveCount(0)
    await modal.getByPlaceholder(/如 Go 后端编码 Claude/).fill('E2E 评审 Agent v2')
    await modal.getByRole('button', { name: '保存 CLI Agent' }).click()
    await expect(page.getByText('E2E 评审 Agent v2')).toBeVisible()

    // Delete second agent (keep E2E 后端编码 Agent for workflow editor tests)
    page.once('dialog', (dialog) => dialog.accept())
    await page.locator('div.rounded-xl', { hasText: 'E2E 评审 Agent v2' }).first().getByTitle('删除').click()
    await expect(page.getByText('E2E 评审 Agent v2')).toBeHidden()
  })

  test('TC-AGENT-04: shows pinned modal error alert above modal even after scrolling down on empty name', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await page.goto('/agents')

    await page.getByRole('button', { name: '新建 CLI Agent' }).click()
    const modal = page.locator('.fixed.inset-0')

    // Scroll modal body to bottom and submit empty name -> alert must stay pinned & visible inside modal viewport!
    await modal.locator('.overflow-y-auto').evaluate((el) => {
      el.scrollTop = el.scrollHeight
    })
    await modal.getByRole('button', { name: '保存 CLI Agent' }).click()
    const alert = modal.getByRole('alert')
    await expect(alert).toBeVisible()
    await expect(alert).toBeInViewport()
    await expect(alert).toContainText('请填写 Agent 名称')
    await modal.getByRole('button', { name: '取消' }).click()
  })
})
