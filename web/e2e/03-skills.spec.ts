import { assertNoHorizontalOverflow, expect, loginAsAdmin, test } from './helpers/fixtures'

test.describe('Module 3: Skill Library Management (TC-SKILL)', () => {
  test('TC-SKILL-01: shows pinned validation error inside modal when submitting empty name (no manual Key input)', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await page.locator('header nav').getByRole('link', { name: 'Skill 管理' }).click()
    await expect(page).toHaveURL(/\/skills$/)
    await assertNoHorizontalOverflow(page)

    await page.getByRole('button', { name: '新建 Skill' }).click()
    const modal = page.locator('.fixed.inset-0')
    await expect(modal.getByRole('heading', { name: '新建 Skill' })).toBeVisible()
    await expect(modal.getByPlaceholder('如 go-code-review')).toHaveCount(0)

    await modal.getByRole('button', { name: '保存 Skill' }).click()
    await expect(modal.getByRole('alert')).toContainText('请填写 Skill 名称')
    await modal.getByRole('button', { name: '取消' }).click()
  })

  test('TC-SKILL-02: creates Skill with name only (auto random key), styled Markdown preview, and supporting file', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    await page.goto('/skills')

    await page.getByRole('button', { name: '新建 Skill' }).click()
    const modal = page.locator('.fixed.inset-0')
    await modal.getByPlaceholder(/如 Go 代码评审规范/).fill('E2E Go 规范')
    await modal.getByPlaceholder('简要说明该 Skill 的适用场景与目标').fill('用于 Playwright 回归验证的 Skill')
    await modal.locator('textarea').first().fill('# E2E 标题\n\n- 规范条目 A\n- 规范条目 B\n\n`go test -race ./...`')

    await modal.getByRole('button', { name: '预览 Markdown' }).click()
    const previewH1 = modal.locator('.markdown-body h1', { hasText: 'E2E 标题' })
    await expect(previewH1).toBeVisible()
    const h1FontSize = await previewH1.evaluate((el) => parseFloat(getComputedStyle(el).fontSize))
    expect(h1FontSize, 'Markdown h1 should be visibly styled larger than body text').toBeGreaterThan(16)
    await modal.getByRole('button', { name: '返回编辑' }).click()

    await modal.getByRole('button', { name: '添加附属文件' }).click()
    await modal.getByPlaceholder('文件内容...').fill('- Check 1\n- Check 2')
    await modal.getByRole('button', { name: '保存 Skill' }).click()

    await expect(modal).toBeHidden()
    const skillCard = page.locator('div.rounded-xl', { hasText: 'E2E Go 规范' }).first()
    await expect(skillCard).toBeVisible()
    await expect(skillCard).toContainText(/skill-[a-f0-9]+/)
    await expect(skillCard).toContainText('附属文件：1 个')
  })

  test('TC-SKILL-03: imports preset skills, searches, edits, and deletes Skill cleanly', async ({ page }) => {
    await loginAsAdmin(page)
    await page.goto('/skills')

    await page.getByRole('button', { name: '导入预置 Skill' }).click()
    await expect(page.getByText('grill-me', { exact: true })).toBeVisible()
    await expect(page.getByText('go-backend-standards', { exact: true })).toBeVisible()
    await expect(page.getByText('spec-driven-review', { exact: true })).toBeVisible()

    // Search filter
    const search = page.getByPlaceholder('搜索 Skill 名称、Key 或描述...')
    await search.fill('E2E Go 规范')
    await expect(page.getByText('E2E Go 规范')).toBeVisible()
    await expect(page.getByText('spec-driven-review', { exact: true })).toBeHidden()
    await search.fill('')

    // Edit
    const card = page.locator('div.rounded-xl', { hasText: 'E2E Go 规范' }).first()
    await card.getByTitle('编辑').click()
    const modal = page.locator('.fixed.inset-0')
    await expect(modal.getByRole('heading', { name: '编辑 Skill' })).toBeVisible()
    await modal.getByPlaceholder(/如 Go 代码评审规范/).fill('E2E Go 规范（已更新）')
    await modal.getByRole('button', { name: '保存 Skill' }).click()
    await expect(page.getByText('E2E Go 规范（已更新）')).toBeVisible()

    // Delete temporary skill (keep presets for Agent/Assistant binding tests)
    page.once('dialog', (dialog) => dialog.accept())
    await page.locator('div.rounded-xl', { hasText: 'E2E Go 规范（已更新）' }).first().getByTitle('删除').click()
    await expect(page.getByText('E2E Go 规范（已更新）')).toBeHidden()
  })
})
