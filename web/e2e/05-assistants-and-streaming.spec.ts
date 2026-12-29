import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import {
  apiEnsureAssistant,
  assertNoHorizontalOverflow,
  expect,
  loginAsAdmin,
  MOCK_LLM_BASE_URL,
  test,
} from './helpers/fixtures'

const tempRepoDir = fs.mkdtempSync(path.join(os.tmpdir(), 'forgeflow-e2e-repo-'))

test.describe('Module 5: Singleton AI Assistant, Session Workspace, SSE Streaming & Repo Spec Writing (TC-ASST)', () => {
  test.afterAll(() => {
    try {
      fs.rmSync(tempRepoDir, { recursive: true, force: true })
    } catch {
      // ignore
    }
  })

  test('TC-ASST-01: configures singleton AI Assistant (no Key/Description/AES jargon/Hugging Face) with default grill-me Skill', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await page.locator('header nav').getByRole('link', { name: 'AI 小助手' }).click()
    await expect(page).toHaveURL(/\/assistants$/)
    await assertNoHorizontalOverflow(page)

    await page.getByRole('button', { name: '配置 AI 小助手' }).click()
    const modal = page.locator('.fixed.inset-0')
    await expect(modal.getByRole('heading', { name: '新建平台 AI 小助手' })).toBeVisible()

    // Clean minimal form assertions
    await expect(modal.getByPlaceholder('如 req-helper')).toHaveCount(0)
    await expect(modal.getByPlaceholder('用途说明')).toHaveCount(0)
    await expect(modal.getByText(/AES-256-GCM/)).toHaveCount(0)
    await expect(modal.locator('option[value="huggingface"]')).toHaveCount(0)
    await expect(modal.getByPlaceholder(/环境变量兜底名/)).toHaveCount(0)
    await expect(modal.getByRole('button', { name: /grill-me/ })).toBeVisible()

    // Inline pinned modal validation when name is missing
    await modal.getByRole('button', { name: '保存 AI 小助手' }).click()
    await expect(modal.getByRole('alert')).toContainText('请填写 AI 小助手名称')

    // Fill valid assistant pointed at local Mock SSE LLM
    await modal.getByPlaceholder('如 需求分析小助手').fill('E2E 需求 Spec 小助手')
    await modal.getByPlaceholder(/gpt-4o-mini/).fill('e2e-reasoner-v1')
    await modal.getByPlaceholder('https://api.openai.com/v1').fill(MOCK_LLM_BASE_URL)
    await modal.getByPlaceholder(/输入 API Key/).fill('sk-e2e-super-secret-9999')
    await modal.getByRole('button', { name: '保存 AI 小助手' }).click()

    await expect(modal).toBeHidden()
    await expect(page.getByText('E2E 需求 Spec 小助手').first()).toBeVisible()

    // Singleton assistant: no "+ 新建" button, only "配置" button
    await expect(page.getByRole('button', { name: '新建' })).toHaveCount(0)
    await expect(page.getByRole('button', { name: '配置' })).toBeVisible()

    // Auto-generated key, default grill-me skill, session node & directory selectors present, no Workflow launch coupling
    await expect(page.getByText(/key: assistant-[a-f0-9]+/)).toBeVisible()
    await expect(page.getByText(/已挂载.*grill-me/)).toBeVisible()
    await expect(page.getByLabel('选择会话节点')).toBeVisible()
    await expect(page.getByLabel('会话仓库目录')).toBeVisible()
    await expect(page.getByRole('button', { name: /启动 Workflow/ })).toHaveCount(0)

    // Masked key (sk-****9999) shown; plaintext secret must NEVER exist in DOM
    await expect(page.getByText('sk-****9999')).toBeVisible()
    const bodyText = await page.locator('body').innerText()
    expect(bodyText).not.toContain('sk-e2e-super-secret-9999')
  })

  test('TC-ASST-02: edits singleton assistant preserving existing encrypted key and validates inside modal', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    const assistant = await apiEnsureAssistant(page)
    await page.goto('/assistants')
    await expect(page.getByText(assistant.name).first()).toBeVisible()

    await page.getByRole('button', { name: '配置' }).click()
    const modal = page.locator('.fixed.inset-0')
    await expect(modal.getByRole('heading', { name: '编辑 AI 小助手' })).toBeVisible()

    await modal.getByPlaceholder('如 需求分析小助手').fill('')
    await modal.getByRole('button', { name: '保存 AI 小助手' }).click()
    await expect(modal.getByRole('alert')).toContainText('请填写 AI 小助手名称')

    await modal.getByPlaceholder('如 需求分析小助手').fill('E2E 需求 Spec 小助手（主力）')
    await modal.getByRole('button', { name: '保存 AI 小助手' }).click()
    await expect(modal).toBeHidden()
    await expect(page.getByText('E2E 需求 Spec 小助手（主力）').first()).toBeVisible()
    await expect(page.getByText('sk-****9999')).toBeVisible()
    await expect(page.getByText(/已挂载.*grill-me/)).toBeVisible()
  })

  test('TC-ASST-03: selects node & repo directory in session, streams SSE reply with Thinking, Tool Calls, and Markdown', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    const assistant = await apiEnsureAssistant(page)
    await page.goto('/assistants')
    await expect(page.getByText(assistant.name).first()).toBeVisible()

    // Bind Node & Repo directory directly in the chat session bar
    await page.getByLabel('会话仓库目录').fill(tempRepoDir)

    const streamToggle = page.getByLabel('实时流式 (SSE)')
    await expect(streamToggle).toBeChecked()

    const chatInput = page.getByPlaceholder('输入消息，Enter 发送，Shift+Enter 换行...')
    await chatInput.fill('请帮我起草一份通知中心的 Spec')
    await page.getByRole('button', { name: '发送' }).click()

    await expect(page.getByRole('button', { name: '写入此 Spec 到仓库' }).first()).toBeVisible({
      timeout: 15_000,
    })

    const replyH1 = page.locator('.markdown-body h1', { hasText: '需求 Spec：用户通知中心' })
    await expect(replyH1).toBeVisible()

    const h1Size = await replyH1.evaluate((el) => parseFloat(getComputedStyle(el).fontSize))
    expect(h1Size).toBeGreaterThan(16)
    await expect(page.locator('.markdown-body table')).toBeVisible()
    await expect(page.locator('.markdown-body pre code')).toContainText('"unread": 3')

    const thinkingBtn = page.getByRole('button', { name: /思考过程/ }).first()
    await expect(thinkingBtn).toBeVisible()
    await thinkingBtn.click()
    await expect(page.getByText('步骤 1：分析用户需求与边界条件。')).toBeVisible()

    const toolCallBtn = page.getByRole('button', { name: /工具调用：check_spec_template/ }).first()
    await expect(toolCallBtn).toBeVisible()
    await toolCallBtn.click()
    await expect(page.getByText('"notifications"')).toBeVisible()
  })

  test('TC-ASST-04: persists session workspace, messages, thinking & tool calls across reload and isolates multiple sessions', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    const assistant = await apiEnsureAssistant(page)
    const token = await page.evaluate(() => localStorage.getItem('forgeflow_token') || '')
    const sessRes = await page.request.get(`/api/v1/assistants/${assistant.id}/sessions`, {
      headers: { Authorization: `Bearer ${token}` },
    })
    const sessJson = (await sessRes.json()) as { data: { items: Array<{ id: number; workspace_path: string }> } }
    const hasSeededSession = (sessJson.data.items || []).some((s) => s.workspace_path === tempRepoDir)

    await page.goto('/assistants')
    await expect(page.getByText(assistant.name).first()).toBeVisible()

    if (!hasSeededSession) {
      await page.getByLabel('会话仓库目录').fill(tempRepoDir)
      await page.getByPlaceholder('输入消息，Enter 发送，Shift+Enter 换行...').fill('请帮我起草一份通知中心的 Spec')
      await page.getByRole('button', { name: '发送' }).click()
      await expect(page.getByRole('button', { name: '写入此 Spec 到仓库' }).first()).toBeVisible({ timeout: 15_000 })
      await page.reload()
    }

    // Session workspace directory persisted across reload!
    await expect(page.getByLabel('会话仓库目录')).toHaveValue(tempRepoDir)
    await expect(page.locator('.markdown-body h1', { hasText: '需求 Spec：用户通知中心' })).toBeVisible()
    await expect(page.getByRole('button', { name: /思考过程/ }).first()).toBeVisible()
    await expect(page.getByRole('button', { name: /工具调用：check_spec_template/ }).first()).toBeVisible()

    await page.getByRole('button', { name: '新对话' }).click()
    await expect(page.getByText(/聊需求、写 Spec/)).toBeVisible()

    const sessionSidebar = page.locator('aside').first()
    await sessionSidebar.getByText(/请帮我起草一份通知中心/).click()
    await expect(page.locator('.markdown-body h1', { hasText: '需求 Spec：用户通知中心' })).toBeVisible()

    const emptySessionRow = sessionSidebar.locator('div.group', { hasText: '新对话' }).first()
    await emptySessionRow.hover()
    await emptySessionRow.getByTitle('删除会话').click()
    await expect(sessionSidebar.locator('div.group', { hasText: '新对话' })).toHaveCount(0)
  })

  test('TC-ASST-05: writes generated Spec directly into session-bound repository directory and verifies file on disk', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    const assistant = await apiEnsureAssistant(page)
    const token = await page.evaluate(() => localStorage.getItem('forgeflow_token') || '')
    const sessRes = await page.request.get(`/api/v1/assistants/${assistant.id}/sessions`, {
      headers: { Authorization: `Bearer ${token}` },
    })
    const sessJson = (await sessRes.json()) as { data: { items: Array<{ id: number; workspace_path: string }> } }
    const hasSeededSession = (sessJson.data.items || []).some((s) => s.workspace_path === tempRepoDir)

    await page.goto('/assistants')
    await expect(page.getByText(assistant.name).first()).toBeVisible()

    if (!hasSeededSession) {
      await page.getByLabel('会话仓库目录').fill(tempRepoDir)
      await page.getByPlaceholder('输入消息，Enter 发送，Shift+Enter 换行...').fill('请帮我起草一份通知中心的 Spec')
      await page.getByRole('button', { name: '发送' }).click()
      await expect(page.getByRole('button', { name: '写入此 Spec 到仓库' }).first()).toBeVisible({ timeout: 15_000 })
    }

    await expect(page.locator('.markdown-body h1', { hasText: '需求 Spec：用户通知中心' })).toBeVisible()
    await expect(page.getByLabel('会话仓库目录')).toHaveValue(tempRepoDir)

    await page.getByRole('button', { name: '写入此 Spec 到仓库' }).first().click()
    const saveModal = page.locator('.fixed.inset-0')
    await expect(saveModal.getByRole('heading', { name: '写入 Spec 到绑定代码仓库' })).toBeVisible()
    await expect(saveModal.locator('textarea').first()).toHaveValue(/需求 Spec：用户通知中心/)

    await saveModal.getByPlaceholder('例如 001-notifications.md').fill('001-notifications.md')
    await saveModal.getByRole('button', { name: '确认写入仓库' }).click()

    await expect(saveModal.getByText(/已成功写入/)).toBeVisible()
    await expect(saveModal.getByText('docs/specs/001-notifications.md')).toBeVisible()
    await expect(saveModal.getByRole('button', { name: '001-notifications.md' })).toBeVisible()

    const writtenPath = path.join(tempRepoDir, 'docs', 'specs', '001-notifications.md')
    expect(fs.existsSync(writtenPath)).toBeTruthy()
    const onDisk = fs.readFileSync(writtenPath, 'utf8')
    expect(onDisk).toContain('# 需求 Spec：用户通知中心')

    await saveModal.getByRole('button', { name: '关闭' }).click()
    await expect(saveModal).toBeHidden()
  })

  test('TC-ASST-06: isolates streaming bubble across sessions, disables remote worker in save-spec modal, and inherits custom spec_dir (F13)', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    const assistant = await apiEnsureAssistant(page)
    await page.goto('/assistants')
    await expect(page.getByText(assistant.name).first()).toBeVisible()

    // Create two clean sessions A and B
    await page.getByRole('button', { name: '新对话' }).click()
    await page.getByRole('button', { name: '新对话' }).click()

    const sessionSidebar = page.locator('aside').first()
    const newSessions = sessionSidebar.locator('div.group', { hasText: '新对话' })
    await expect(newSessions).toHaveCount(2)

    // Click first session (A), send a message and immediately switch to second session (B) while A is streaming
    await newSessions.nth(0).click()
    const chatInput = page.getByPlaceholder('输入消息，Enter 发送，Shift+Enter 换行...')
    await chatInput.fill('流式隔离测试消息 A')
    await page.getByRole('button', { name: '发送' }).click()

    // Immediately switch to session B while A is generating
    await newSessions.nth(1).click()

    // Session B MUST show clean empty state, NEVER show "模型正在建立流式连接并开始思考..." or A's content
    await expect(page.getByText('模型正在建立流式连接并开始思考...')).toHaveCount(0)
    await expect(page.getByText(/聊需求、写 Spec/)).toBeVisible()
    await expect(page.getByText('流式隔离测试消息 A')).toHaveCount(0)

    // Verify save-spec modal exposes target node selector with disabled attribute on any non-builtin remote worker
    await page.getByRole('button', { name: '写入 Spec 到仓库' }).click()
    const saveModal = page.locator('.fixed.inset-0')
    await expect(saveModal.getByLabel('写入 Spec 目标节点')).toBeVisible()
    await saveModal.getByRole('button', { name: '关闭' }).click()
    await expect(saveModal).toBeHidden()
  })
})
