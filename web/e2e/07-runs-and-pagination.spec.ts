import { assertNoHorizontalOverflow, expect, loginAsAdmin, test } from './helpers/fixtures'

test.describe('Module 7: Run Detail, Approval Gate, Cancellation & Run History Pagination (TC-RUN)', () => {
  test('TC-RUN-01: triggers approval -> command workflow, approves via UI, and verifies STDOUT', async ({ page }) => {
    await loginAsAdmin(page)
    const token = await page.evaluate(() => localStorage.getItem('forgeflow_token') || '')

    const wfResp = await page.request.post('/api/v1/workflows', {
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
      data: {
        key: 'e2e-approval-cmd-wf',
        name: 'E2E 审批与部署流水线',
        description: '验证审批门禁与日志/产物预览',
        definition: {
          schema_version: 'v1',
          params: {},
          steps: [
            {
              key: 'gate_approval',
              name: '发布前人工审批',
              type: 'approval',
              with: { message: '确认发布到测试环境？' },
            },
            {
              key: 'run_deploy',
              name: '执行部署脚本',
              type: 'command',
              depends_on: ['gate_approval'],
              with: { cmd: 'echo "DEPLOY_SUCCESS_E2E"' },
            },
          ],
        },
      },
    })
    expect(wfResp.ok()).toBeTruthy()
    const wf = (await wfResp.json()) as { data: { id: number; definition: unknown } }
    const approvalWfId = wf.data.id

    await page.request.put(`/api/v1/workflows/${approvalWfId}`, {
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
      data: {
        name: 'E2E 审批与部署流水线',
        description: '验证审批门禁与日志/产物预览',
        status: 'active',
        definition: wf.data.definition,
      },
    })

    // Trigger from /workflows list
    await page.goto('/workflows')
    const wfRow = page.locator('tbody tr', { hasText: 'E2E 审批与部署流水线' })
    await expect(wfRow).toBeVisible()
    await wfRow.getByRole('button', { name: '运行' }).click()
    await expect(page).toHaveURL(/\/runs\/\d+$/)
    await assertNoHorizontalOverflow(page)

    // Approve step
    await expect(page.getByText('当前节点等待人工审批')).toBeVisible({ timeout: 15_000 })
    await page.getByPlaceholder('填写审批意见（可选）...').fill('LGTM from Playwright')
    await page.getByRole('button', { name: '同意并继续' }).click()

    // Downstream command step succeeds and STDOUT renders
    const deployNode = page.locator('.react-flow__node', { hasText: 'run_deploy' })
    await expect(deployNode).toBeVisible()
    await deployNode.click()
    await expect(page.getByText('DEPLOY_SUCCESS_E2E')).toBeVisible({ timeout: 15_000 })
  })

  test('TC-RUN-02: cancels an in-progress run waiting for approval', async ({ page }) => {
    await loginAsAdmin(page)
    const token = await page.evaluate(() => localStorage.getItem('forgeflow_token') || '')
    const listResp = await page.request.get('/api/v1/workflows?page=1&page_size=100', {
      headers: { Authorization: `Bearer ${token}` },
    })
    const listBody = (await listResp.json()) as { data: { items: Array<{ id: number; key: string }> } }
    const targetWf = listBody.data.items.find((w) => w.key === 'e2e-approval-cmd-wf')
    expect(targetWf).toBeTruthy()
    const approvalWfId = targetWf!.id

    const runResp = await page.request.post(`/api/v1/workflows/${approvalWfId}/runs`, {
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
      data: { trigger_type: 'manual', params: {} },
    })
    expect(runResp.ok()).toBeTruthy()
    const run = (await runResp.json()) as { data: { id: number } }

    await page.goto(`/runs/${run.data.id}`)
    await expect(page.getByText('当前节点等待人工审批')).toBeVisible({ timeout: 15_000 })
    await page.getByRole('button', { name: '取消运行' }).click()
    await expect(page.getByText('已取消').first()).toBeVisible({ timeout: 10_000 })
    await expect(page.getByRole('button', { name: '取消运行' })).toBeHidden()
  })

  test('TC-RUN-03: paginates Run History client-side with pageSize, pageNumber, and filters', async ({ page }) => {
    await loginAsAdmin(page)
    const token = await page.evaluate(() => localStorage.getItem('forgeflow_token') || '')

    const fastWfResp = await page.request.post('/api/v1/workflows', {
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
      data: {
        key: 'e2e-fast-echo-wf',
        name: 'E2E 快速分页测试流',
        description: '快速产生多条运行记录',
        definition: {
          schema_version: 'v1',
          steps: [{ key: 'echo_step', name: 'Echo', type: 'command', with: { cmd: 'echo ok' } }],
        },
      },
    })
    const fastWf = (await fastWfResp.json()) as { data: { id: number; definition: unknown } }
    await page.request.put(`/api/v1/workflows/${fastWf.data.id}`, {
      headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
      data: {
        name: 'E2E 快速分页测试流',
        description: '快速产生多条运行记录',
        status: 'active',
        definition: fastWf.data.definition,
      },
    })

    for (let i = 0; i < 11; i++) {
      const r = await page.request.post(`/api/v1/workflows/${fastWf.data.id}/runs`, {
        headers: { Authorization: `Bearer ${token}`, 'Content-Type': 'application/json' },
        data: { trigger_type: 'manual', params: {} },
      })
      expect(r.ok()).toBeTruthy()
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
    await page.locator('select').first().selectOption('cancelled')
    await expect(page.locator('tbody tr')).toHaveCount(1)
  })
})
