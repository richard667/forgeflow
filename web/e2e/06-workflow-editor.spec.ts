import {
  apiCreateWorkflow,
  apiEnsureCLIAgent,
  apiEnsureWorkerWithCLI,
  assertNoHorizontalOverflow,
  expect,
  loginAsAdmin,
  test,
} from './helpers/fixtures'

test.describe('Module 6: Workflow Drag-and-Drop Editor (TC-WF)', () => {
  test('TC-WF-01: validates create modal inline with name only (no manual Key input) and opens blank canvas', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await assertNoHorizontalOverflow(page)

    await page.getByRole('button', { name: '新建空白工作流' }).click()
    const modal = page.locator('.fixed.inset-0')
    await expect(modal.getByRole('heading', { name: '新建空白工作流' })).toBeVisible()

    // Empty name triggers visible inline alert inside modal (no manual Key input exists)
    await modal.locator('input').first().fill('')
    await modal.getByRole('button', { name: '创建并进入画布' }).click()
    await expect(modal.getByRole('alert')).toContainText('请填写工作流名称')

    await modal.locator('input').first().fill(`E2E 新建画布-${Date.now()}`)
    await modal.getByRole('button', { name: '创建并进入画布' }).click()
    await expect(page).toHaveURL(/\/workflows\/\d+$/)
    await expect(page.locator('.react-flow')).toBeVisible()
  })

  test('TC-WF-02: allows repeated nodes/agents, editing node name, duplicating, and deleting', async ({ page }) => {
    await loginAsAdmin(page)
    const agent = await apiEnsureCLIAgent(page, 'E2E 编排独立 CLI Agent')
    const wf = await apiCreateWorkflow(page, {
      name: `E2E 节点重复测试-${Date.now()}`,
      definition: {},
    })

    await page.goto(`/workflows/${wf.id}`)
    await expect(page.locator('.react-flow')).toBeVisible()

    const sidebar = page.locator('aside').first()
    await sidebar.getByText('命令执行 (command)', { exact: true }).click()
    await sidebar.getByText('命令执行 (command)', { exact: true }).click()
    await expect(page.locator('.react-flow__node')).toHaveCount(2)

    // F19/R43: CLI Agent is deterministically seeded; assert unconditionally (no conditional bypass).
    const cliAgentItem = sidebar.getByText(agent.name, { exact: true })
    await expect(cliAgentItem).toBeVisible()
    await cliAgentItem.click()
    await cliAgentItem.click()
    await expect(page.locator('.react-flow__node')).toHaveCount(4)

    // Select first node -> edit node name (step key is auto-generated, no manual Key input)
    await page.locator('.react-flow__node').first().click()
    const inspector = page.locator('aside').last()
    await expect(inspector.getByText('基础属性')).toBeVisible()
    await expect(inspector.getByText('节点 Key（工作流内唯一）')).toHaveCount(0)

    const nameInput = inspector.locator('input').first()
    await nameInput.fill('自定义构建步骤')
    await expect(page.locator('.react-flow__node').first()).toContainText('自定义构建步骤')

    // Duplicate & Delete
    await inspector.getByRole('button', { name: '复制' }).click()
    await expect(page.locator('.react-flow__node')).toHaveCount(5)

    await inspector.getByRole('button', { name: '删除' }).click()
    await expect(page.locator('.react-flow__node')).toHaveCount(4)

    await page.getByRole('button', { name: '保存草稿' }).click()
    await expect(page.getByText(/草稿已保存/)).toBeVisible()
  })

  test('TC-WF-03: connects two nodes in DAG and rejects cyclic reverse connection', async ({ page }) => {
    await loginAsAdmin(page)
    // F19/R42: Self-contained deterministic 2-node workflow; passes standalone & in any order.
    const wf = await apiCreateWorkflow(page, {
      name: `E2E DAG 连线测试-${Date.now()}`,
      definition: {
        schema_version: 'v1',
        steps: [
          { key: 'step_a', name: '步骤 A', type: 'command', with: { cmd: 'echo A' } },
          { key: 'step_b', name: '步骤 B', type: 'command', with: { cmd: 'echo B' } },
        ],
      },
    })

    await page.goto(`/workflows/${wf.id}`)
    await expect(page.locator('.react-flow')).toBeVisible()
    await expect(page.locator('.react-flow__node')).toHaveCount(2)

    await page.getByRole('button', { name: '自动排版' }).click()
    await page.waitForTimeout(200)

    const nodeA = page.locator('.react-flow__node').nth(0)
    const nodeB = page.locator('.react-flow__node').nth(1)
    const sourceA = nodeA.locator('.react-flow__handle.source')
    const targetB = nodeB.locator('.react-flow__handle.target')

    await sourceA.dragTo(targetB)
    await expect(page.locator('.react-flow__edge')).toHaveCount(1)

    const sourceB = nodeB.locator('.react-flow__handle.source')
    const targetA = nodeA.locator('.react-flow__handle.target')
    await sourceB.dragTo(targetA)
    await expect(page.getByText(/禁止成环/)).toBeVisible()
    await expect(page.locator('.react-flow__edge')).toHaveCount(1)
  })

  test('TC-WF-04: configures Global Settings (Worker, workspace mode, params) and previews live IR JSON', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await apiEnsureWorkerWithCLI(page)
    // F19/R42: Self-contained workflow containing the expected step name; passes standalone & in any order.
    const wf = await apiCreateWorkflow(page, {
      name: `E2E 全局配置测试-${Date.now()}`,
      definition: {
        schema_version: 'v1',
        steps: [{ key: 'build_step', name: '自定义构建步骤', type: 'command', with: { cmd: 'echo build' } }],
      },
    })

    await page.goto(`/workflows/${wf.id}`)
    await expect(page.locator('.react-flow')).toBeVisible()
    await expect(page.locator('.react-flow__node')).toHaveCount(1)

    await page.getByRole('button', { name: '全局配置' }).click()
    const settingsModal = page.locator('.fixed.inset-0')
    await expect(settingsModal.getByRole('heading', { name: /工作流全局配置/ })).toBeVisible()

    const workerSelect = settingsModal.locator('select').first()
    const optionCount = await workerSelect.locator('option').count()
    expect(optionCount, 'Expected at least 1 worker option in Global Settings').toBeGreaterThan(1)
    await workerSelect.selectOption({ index: 1 })
    await settingsModal.locator('select').nth(1).selectOption('isolated_copy')
    await settingsModal.getByRole('button', { name: '添加参数' }).click()
    await settingsModal.getByPlaceholder('参数名 (如 deploy_env)').last().fill('env_name')
    await settingsModal.getByPlaceholder('默认值').last().fill('staging')
    await settingsModal.getByRole('button', { name: '应用配置' }).click()
    await expect(settingsModal).toBeHidden()

    await page.getByRole('button', { name: 'JSON' }).click()
    const jsonModal = page.locator('.fixed.inset-0')
    await expect(jsonModal.getByRole('heading', { name: '实时生成的 Workflow IR JSON' })).toBeVisible()
    await expect(jsonModal.locator('pre')).toContainText('自定义构建步骤')
    await expect(jsonModal.locator('pre')).toContainText('staging')
    await jsonModal.getByRole('button', { name: '关闭' }).click()
  })

  test('TC-WF-05: loads 6-step repo-Spec AI template, auto-layouts, saves draft, and verifies publish validation', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    const wf = await apiCreateWorkflow(page, {
      name: `E2E 模板发布测试-${Date.now()}`,
      definition: {},
    })

    await page.goto(`/workflows/${wf.id}`)
    await expect(page.locator('.react-flow')).toBeVisible()

    await page.getByRole('button', { name: '载入 AI 模板' }).click()
    await expect(page.getByText('已载入完整 6 节点 AI 研发交付流模板')).toBeVisible()
    await expect(page.locator('.react-flow__node')).toHaveCount(6)
    await expect(page.locator('.react-flow__node', { hasText: 'review_spec' })).toBeVisible()

    await page.getByRole('button', { name: '自动排版' }).click()
    await page.getByRole('button', { name: '保存草稿' }).click()
    await expect(page.getByText(/草稿已保存/)).toBeVisible()

    await page.getByRole('button', { name: '校验并发布' }).click()
    await expect(page.getByText(/已发布上线/)).toBeVisible()
    await expect(page.getByRole('button', { name: '触发运行' })).toBeVisible()
  })
})
