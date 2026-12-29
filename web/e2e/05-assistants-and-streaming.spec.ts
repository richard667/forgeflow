import fs from 'node:fs'
import path from 'node:path'
import {
  apiConfigureLLMAPIAsst,
  apiEnsureGitProject,
  assertNoHorizontalOverflow,
  expect,
  loginAsAdmin,
  MOCK_LLM_BASE_URL,
  test,
} from './helpers/fixtures'

test.describe('Module 5: Singleton Spec Assistant (CLI / LLM API), Member Isolation, SSE Streaming & Spec 007 Save (TC-ASST)', () => {
  test('TC-ASST-01: loads default singleton CLI assistant with grill-me and configures LLM API mode with masked key (no Hugging Face)', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await page.locator('header nav').getByRole('link', { name: 'AI 小助手' }).click()
    await expect(page).toHaveURL(/\/assistants$/)
    await assertNoHorizontalOverflow(page)

    // Singleton default config auto-initialized: CLI · claude + grill-me
    await expect(page.getByText('CLI · claude')).toBeVisible()
    await expect(page.getByText(/已挂载 Skills.*grill-me/)).toBeVisible()
    await expect(page.getByRole('button', { name: '配置' })).toBeVisible()

    // Open admin config modal
    await page.getByRole('button', { name: '配置' }).click()
    const modal = page.locator('.fixed.inset-0')
    await expect(modal.getByRole('heading', { name: /配置平台需求小助手/ })).toBeVisible()

    // Switch to LLM API mode -> verify no huggingface option & inline validation
    await modal.getByRole('button', { name: /LLM API 轻量模式/ }).click()
    await expect(modal.locator('option[value="huggingface"]')).toHaveCount(0)

    await modal.getByPlaceholder('如 forgeflow 需求小助手').fill('')
    await modal.getByRole('button', { name: '保存配置' }).click()
    await expect(modal.getByRole('alert')).toContainText('请填写需求小助手名称')

    await modal.getByPlaceholder('如 forgeflow 需求小助手').fill('E2E 需求 Spec 小助手')
    await modal.getByPlaceholder(/gpt-4o-mini/).fill('e2e-reasoner-v1')
    await modal.getByPlaceholder('https://api.openai.com/v1').fill(MOCK_LLM_BASE_URL)
    await modal.getByPlaceholder(/输入 API Key/).fill('sk-e2e-super-secret-9999')
    await modal.getByRole('button', { name: '保存配置' }).click()

    await expect(modal).toBeHidden()
    await expect(page.getByText('E2E 需求 Spec 小助手').first()).toBeVisible()
    await expect(page.getByText('sk-****9999')).toBeVisible()
    const bodyText = await page.locator('body').innerText()
    expect(bodyText).not.toContain('sk-e2e-super-secret-9999')
  })

  test('TC-ASST-02: edits singleton assistant preserving encrypted key and validates inside modal', async ({ page }) => {
    await loginAsAdmin(page)
    await apiConfigureLLMAPIAsst(page)
    await page.goto('/assistants')
    await expect(page.getByText('E2E 需求 Spec 小助手').first()).toBeVisible()

    await page.getByRole('button', { name: '配置' }).click()
    const modal = page.locator('.fixed.inset-0')
    await modal.getByPlaceholder('如 forgeflow 需求小助手').fill('')
    await modal.getByRole('button', { name: '保存配置' }).click()
    await expect(modal.getByRole('alert')).toContainText('请填写需求小助手名称')

    await modal.getByPlaceholder('如 forgeflow 需求小助手').fill('E2E 需求 Spec 小助手（主力）')
    await modal.getByRole('button', { name: '保存配置' }).click()
    await expect(modal).toBeHidden()
    await expect(page.getByText('E2E 需求 Spec 小助手（主力）').first()).toBeVisible()
    await expect(page.getByText('sk-****9999')).toBeVisible()
  })

  test('TC-ASST-03: binds Project repository, streams SSE Thinking + Tool Calls + Markdown, writes Spec via Spec 007 & launches Workflow shortcut', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await apiConfigureLLMAPIAsst(page)
    const proj = await apiEnsureGitProject(page, 'E2E 小助手绑定仓库')
    await page.goto('/assistants')

    // Bind project repository in session bar
    await page.getByLabel('绑定项目仓库').selectOption(String(proj.id))

    const streamToggle = page.getByLabel('实时流式 (SSE)')
    await expect(streamToggle).toBeChecked()

    const chatInput = page.getByPlaceholder('输入需求描述或问题，Enter 发送，Shift+Enter 换行...')
    await chatInput.fill('请帮我起草一份通知中心的 Spec')
    await page.getByRole('button', { name: '发送' }).click()

    await expect(page.getByRole('button', { name: '保存此 Spec 到项目仓库' }).first()).toBeVisible({
      timeout: 15_000,
    })

    const replyH1 = page.locator('.markdown-body h1', { hasText: '需求 Spec：用户通知中心' })
    await expect(replyH1).toBeVisible()
    await expect(page.locator('.markdown-body table')).toBeVisible()
    await expect(page.locator('.markdown-body pre code')).toContainText('"unread": 3')

    // Verify Thinking & Tool Calls blocks expand
    const thinkingBtn = page.getByRole('button', { name: /思考过程/ }).first()
    await expect(thinkingBtn).toBeVisible()
    await thinkingBtn.click()
    await expect(page.getByText('步骤 1：分析用户需求与边界条件。')).toBeVisible()

    const toolCallBtn = page.getByRole('button', { name: /工具调用：check_spec_template/ }).first()
    await expect(toolCallBtn).toBeVisible()
    await toolCallBtn.click()
    await expect(page.getByText('"notifications"')).toBeVisible()

    // Save Spec atomically into bound Project repository via Spec 007 modal
    await page.getByRole('button', { name: '保存此 Spec 到项目仓库' }).first().click()
    const saveModal = page.locator('.fixed.inset-0')
    await expect(saveModal.getByRole('heading', { name: '保存 Spec 到绑定项目仓库' })).toBeVisible()
    await saveModal.getByPlaceholder('例如 001-notifications.md').fill('001-notifications.md')
    await saveModal.getByRole('button', { name: '确认写入仓库' }).click()

    await expect(saveModal.getByText(/已原子写入/)).toBeVisible()
    await expect(saveModal.getByText('docs/specs/001-notifications.md')).toBeVisible()

    const writtenPath = path.join(proj.repoDir, 'docs', 'specs', '001-notifications.md')
    expect(fs.existsSync(writtenPath)).toBeTruthy()
    expect(fs.readFileSync(writtenPath, 'utf8')).toContain('# 需求 Spec：用户通知中心')

    // Shortcut "基于此 Spec 启动 Workflow" carries project_id & spec_path to /workflows
    await saveModal.getByRole('button', { name: '基于此 Spec 启动 Workflow' }).click()
    await expect(page).toHaveURL(/\/workflows\?.*spec_path=docs%2Fspecs%2F001-notifications\.md/)
    await expect(page.getByText(/已从需求小助手带入 Spec/)).toBeVisible()
  })

  test('TC-ASST-04: persists session project binding, messages, thinking & tool calls across reload and isolates multiple sessions', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await apiConfigureLLMAPIAsst(page)
    const proj = await apiEnsureGitProject(page, 'E2E 小助手绑定仓库')
    await page.goto('/assistants')

    // Reload to verify session history & project binding persist
    await page.reload()
    await expect(page.getByLabel('绑定项目仓库')).toHaveValue(String(proj.id))
    await expect(page.locator('.markdown-body h1', { hasText: '需求 Spec：用户通知中心' })).toBeVisible()
    await expect(page.getByRole('button', { name: /思考过程/ }).first()).toBeVisible()

    // Create a second isolated session and switch back & forth
    await page.getByRole('button', { name: '新对话' }).click()
    await expect(page.getByText('聊需求、读代码、写 Spec')).toBeVisible()

    const sessionSidebar = page.locator('aside').first()
    await sessionSidebar.getByText(/请帮我起草一份通知中心/).click()
    await expect(page.locator('.markdown-body h1', { hasText: '需求 Spec：用户通知中心' })).toBeVisible()

    // Delete empty session cleanly
    const emptySessionRow = sessionSidebar.locator('div.group', { hasText: '新对话' }).first()
    await emptySessionRow.hover()
    await emptySessionRow.getByTitle('删除会话').click()
    await expect(sessionSidebar.locator('div.group', { hasText: '新对话' })).toHaveCount(0)
  })

  test('TC-ASST-05: isolates streaming bubble across sessions without cross-session bleed', async ({ page }) => {
    await loginAsAdmin(page)
    await apiConfigureLLMAPIAsst(page)
    await page.goto('/assistants')

    await page.getByRole('button', { name: '新对话' }).click()
    await page.getByRole('button', { name: '新对话' }).click()

    const sessionSidebar = page.locator('aside').first()
    const newSessions = sessionSidebar.locator('div.group', { hasText: '新对话' })
    await expect(newSessions).toHaveCount(2)

    await newSessions.nth(0).click()
    await page.getByPlaceholder('输入需求描述或问题，Enter 发送，Shift+Enter 换行...').fill('流式隔离测试消息 A')
    await page.getByRole('button', { name: '发送' }).click()

    // Immediately switch to session B while A is streaming
    await newSessions.nth(1).click()
    await expect(page.getByText('正在建立流式连接并分析仓库上下文...')).toHaveCount(0)
    await expect(page.getByText('聊需求、读代码、写 Spec')).toBeVisible()
    await expect(page.getByText('流式隔离测试消息 A')).toHaveCount(0)
  })
})
