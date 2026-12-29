import {
  apiEnsureGitProject,
  assertNoHorizontalOverflow,
  expect,
  getAuthToken,
  loginAsAdmin,
  test,
} from './helpers/fixtures'

test.describe('Module 7: Project-bound Run, Approval Gate, Git Delivery & Run History Pagination (TC-RUN)', () => {
  test('TC-RUN-01: triggers approval -> command workflow via Project modal, approves via UI, verifies STDOUT & Git Merge delivery', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    const token = await getAuthToken(page)
    const proj = await apiEnsureGitProject(page, 'E2E 流水线交付仓库')

    const wfResp = await page.request.post('/api/v1/workflows', {
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
      data: {
        key: 'e2e-approval-cmd-wf',
        name: 'E2E 审批与交付流水线',
        description: '验证审批门禁、日志预览与 Git Worktree 交付闭环',
        default_project_id: proj.id,
        definition: {
          schema_version: 'v1',
          params: {},
          steps: [
            {
              key: 'gate_approval',
              name: '发布前人工审批',
              type: 'approval',
              with: { message: '确认写入交付标记并发布？', show_git_diff: true },
            },
            {
              key: 'run_deploy',
              name: '执行交付命令',
              type: 'command',
              depends_on: ['gate_approval'],
              with: { cmd: 'echo "DEPLOY_SUCCESS_E2E" && echo "delivered=ok" > delivered.txt' },
            },
          ],
        },
      },
    })
    expect(wfResp.ok(), `create workflow failed: ${wfResp.status()} ${await wfResp.text()}`).toBeTruthy()
    const wf = (await wfResp.json()) as { data: { id: number; definition: unknown } }
    const approvalWfId = wf.data.id

    const actResp = await page.request.put(`/api/v1/workflows/${approvalWfId}`, {
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
      data: {
        name: 'E2E 审批与交付流水线',
        description: '验证审批门禁、日志预览与 Git Worktree 交付闭环',
        status: 'active',
        default_project_id: proj.id,
        definition: wf.data.definition,
      },
    })
    expect(actResp.ok(), `activate workflow failed: ${actResp.status()} ${await actResp.text()}`).toBeTruthy()

    // Trigger from /workflows list via TriggerRunModal (Project-bound)
    await page.goto('/workflows')
    const wfRow = page.locator('tbody tr', { hasText: 'E2E 审批与交付流水线' })
    await expect(wfRow).toBeVisible()
    await wfRow.getByRole('button', { name: '运行' }).click()

    const triggerModal = page.locator('.fixed.inset-0')
    await expect(triggerModal.getByRole('heading', { name: '触发执行实例' })).toBeVisible()
    await triggerModal.getByRole('button', { name: '立即触发运行' }).click()
    await expect(page).toHaveURL(/\/runs\/\d+$/)
    await assertNoHorizontalOverflow(page)

    // Approve step with new decision="approve"
    await expect(page.getByText('当前节点等待人工审批')).toBeVisible({ timeout: 15_000 })
    await page.getByPlaceholder(/填写审批意见/).fill('LGTM from Playwright')
    await page.getByRole('button', { name: '同意并继续' }).click()

    // Downstream command step succeeds and STDOUT renders
    const deployNode = page.locator('.react-flow__node', { hasText: 'run_deploy' })
    await expect(deployNode).toBeVisible()
    await deployNode.click()
    await expect(page.getByText('DEPLOY_SUCCESS_E2E')).toBeVisible({ timeout: 15_000 })

    // Verify Git Worktree Delivery Panel appears -> view Diff -> Merge to main
    await expect(page.getByText('Git 分支交付闭环')).toBeVisible({ timeout: 15_000 })
    await page.getByRole('button', { name: '查看实时 Diff' }).click()
    await expect(page.getByText('delivered.txt').first()).toBeVisible({ timeout: 10_000 })

    await page.getByRole('button', { name: '安全合并 Merge' }).click()
    await expect(page.getByText(/已安全合并/)).toBeVisible({ timeout: 15_000 })
    await expect(page.getByText('已合并').first()).toBeVisible()
  })

  test('TC-RUN-02: cancels an in-progress run waiting for approval', async ({ page }) => {
    await loginAsAdmin(page)
    const token = await getAuthToken(page)
    const proj = await apiEnsureGitProject(page, 'E2E 流水线交付仓库')
    const listResp = await page.request.get('/api/v1/workflows?page=1&page_size=100', {
      headers: { Authorization: `Bearer ${token}` },
    })
    const listBody = (await listResp.json()) as { data: { items: Array<{ id: number; key: string }> } }
    const targetWf = listBody.data.items.find((w) => w.key === 'e2e-approval-cmd-wf')
    expect(targetWf).toBeTruthy()
    const approvalWfId = targetWf!.id

    const runResp = await page.request.post(`/api/v1/workflows/${approvalWfId}/runs`, {
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
      data: { project_id: proj.id, workspace_mode: 'isolated_copy', trigger_type: 'manual', params: {} },
    })
    expect(runResp.ok(), `create run failed: ${runResp.status()} ${await runResp.text()}`).toBeTruthy()
    const run = (await runResp.json()) as { data: { id: number } }

    await page.goto(`/runs/${run.data.id}`)
    await expect(page.getByText('当前节点等待人工审批')).toBeVisible({ timeout: 15_000 })
    await page.getByRole('button', { name: '取消运行' }).click()
    await expect(page.getByText('已取消').first()).toBeVisible({ timeout: 10_000 })
    await expect(page.getByRole('button', { name: '取消运行' })).toBeHidden()
  })

  test('TC-RUN-03: paginates Run History server-side with pageSize, pageNumber, and filters', async ({ page }) => {
    await loginAsAdmin(page)
    const token = await getAuthToken(page)
    const proj = await apiEnsureGitProject(page, 'E2E 流水线交付仓库')

    const fastWfResp = await page.request.post('/api/v1/workflows', {
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
      data: {
        key: 'e2e-fast-echo-wf',
        name: 'E2E 快速分页测试流',
        description: '快速产生多条运行记录',
        default_project_id: proj.id,
        definition: {
          schema_version: 'v1',
          steps: [{ key: 'echo_step', name: 'Echo', type: 'command', with: { cmd: 'echo ok' } }],
        },
      },
    })
    expect(fastWfResp.ok()).toBeTruthy()
    const fastWf = (await fastWfResp.json()) as { data: { id: number; definition: unknown } }
    await page.request.put(`/api/v1/workflows/${fastWf.data.id}`, {
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
      data: {
        name: 'E2E 快速分页测试流',
        description: '快速产生多条运行记录',
        status: 'active',
        default_project_id: proj.id,
        definition: fastWf.data.definition,
      },
    })

    for (let i = 0; i < 11; i++) {
      const r = await page.request.post(`/api/v1/workflows/${fastWf.data.id}/runs`, {
        headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
        data: { project_id: proj.id, workspace_mode: 'isolated_copy', trigger_type: 'manual', params: {} },
      })
      expect(r.ok(), `seed run ${i} failed: ${r.status()} ${await r.text()}`).toBeTruthy()
    }

    await page.locator('header nav').getByRole('link', { name: '运行历史' }).click()
    await expect(page).toHaveURL(/\/runs$/)
    await expect(page.getByRole('heading', { name: '运行历史' })).toBeVisible()
    await assertNoHorizontalOverflow(page)

    // Default pageSize=10 -> 10 rows on page 1, >=2 pages
    await expect(page.locator('tbody tr')).toHaveCount(10)
    await expect(page.getByText(/第 1 \/ 2 页/)).toBeVisible()

    // Navigate to last page
    await page.getByRole('button', { name: '末页' }).click()
    await expect(page.getByText(/第 2 \/ 2 页/)).toBeVisible()
    const page2Rows = await page.locator('tbody tr').count()
    expect(page2Rows).toBeGreaterThanOrEqual(3)

    // Switch pageSize to 20 -> resets to page 1 / 1
    await page.getByLabel('每页').selectOption('20')
    await expect(page.getByText(/第 1 \/ 1 页/)).toBeVisible()

    // Keyword filter
    await page.getByPlaceholder('按 Run ID、工作流名称、Key 或触发人筛选...').fill('e2e-approval-cmd-wf')
    await expect(page.locator('tbody tr')).toHaveCount(2)

    // Status filter: cancelled
    await page.getByLabel('按状态筛选').selectOption('cancelled')
    await expect(page.locator('tbody tr')).toHaveCount(1)
  })
})
