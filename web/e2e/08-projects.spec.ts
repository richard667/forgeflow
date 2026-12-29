import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { assertNoHorizontalOverflow, expect, getAuthToken, loginAsAdmin, test } from './helpers/fixtures'

test.describe('Module 8: Project Repository Management & Worker Spec/Git Proxy (TC-PROJECT)', () => {
  test('TC-PROJ-01: registers a git project inside allowed_roots, inspects git-info, atomically writes & previews specs, and rejects out-of-bounds paths', async ({
    page,
  }) => {
    await loginAsAdmin(page)
    const token = await getAuthToken(page)

    // Discover local-builtin worker's configured allowed_roots[0]
    const wResp = await page.request.get('/api/v1/workers', {
      headers: { Authorization: `Bearer ${token}` },
    })
    expect(wResp.ok()).toBeTruthy()
    const wJson = (await wResp.json()) as {
      data: { items: Array<{ id: number; name: string; is_builtin: boolean; allowed_roots: string[] }> }
    }
    const builtin = wJson.data.items.find((w) => w.is_builtin)
    expect(builtin).toBeTruthy()
    expect(builtin!.allowed_roots.length).toBeGreaterThan(0)

    const allowedRoot = builtin!.allowed_roots[0]
    const repoDir = path.join(allowedRoot, 'e2e-demo-repo')
    fs.mkdirSync(repoDir, { recursive: true })
    execFileSync('git', ['-C', repoDir, 'init', '-b', 'main'])
    fs.writeFileSync(path.join(repoDir, 'README.md'), '# E2E Demo Repo\n', 'utf8')
    execFileSync('git', ['-C', repoDir, 'add', 'README.md'])
    execFileSync('git', ['-C', repoDir, 'commit', '-m', 'init'], {
      env: {
        ...process.env,
        GIT_AUTHOR_NAME: 'E2E',
        GIT_AUTHOR_EMAIL: 'e2e@forgeflow.local',
        GIT_COMMITTER_NAME: 'E2E',
        GIT_COMMITTER_EMAIL: 'e2e@forgeflow.local',
      },
    })

    await page.locator('header nav').getByRole('link', { name: '项目仓库' }).click()
    await expect(page).toHaveURL(/\/projects$/)
    await expect(page.getByRole('heading', { name: /项目仓库/ })).toBeVisible()
    await assertNoHorizontalOverflow(page)

    // Reject path outside allowed_roots
    await page.getByRole('button', { name: '登记项目仓库' }).click()
    const modal = page.locator('.fixed.inset-0')
    await modal.getByPlaceholder('如 Forgeflow 后端主仓库').fill('E2E 越界测试项目')
    await modal.getByPlaceholder('/Users/dev/code/my-service').fill('/etc')
    await modal.getByRole('button', { name: '保存项目' }).click()
    await expect(modal.getByRole('alert')).toBeVisible()

    // Register valid project inside allowed_roots
    await modal.getByPlaceholder('如 Forgeflow 后端主仓库').fill('E2E 演示仓库')
    await modal.getByPlaceholder('/Users/dev/code/my-service').fill(repoDir)
    await modal.getByPlaceholder('main').fill('main')
    await modal.getByRole('button', { name: '保存项目' }).click()
    await expect(modal).toBeHidden()

    const card = page.locator('div.rounded-xl', { hasText: 'E2E 演示仓库' }).first()
    await expect(card).toBeVisible()
    await expect(card).toContainText('边界内')
    await expect(card).toContainText('docs/specs')

    // Open Specs / Git inspector
    await card.getByRole('button', { name: 'Specs / Git' }).click()
    const inspector = page.locator('.fixed.inset-0')
    await expect(inspector.getByText('当前分支：main')).toBeVisible()
    await expect(inspector.getByText('工作区干净')).toBeVisible()

    // Atomically write a new Spec via UI and preview it
    await inspector.getByPlaceholder('如 008-new-feature.md').fill('001-e2e-spec.md')
    await inspector.getByPlaceholder(/# Spec Title/).fill('# E2E Spec\n\nHello from Worker Control Channel!\n')
    await inspector.getByRole('button', { name: '原子写入' }).click()
    await expect(inspector.getByText(/已原子写入 docs\/specs\/001-e2e-spec\.md/)).toBeVisible()
    await expect(inspector.locator('pre')).toContainText('Hello from Worker Control Channel!')

    await inspector.locator('button').first().click()
    await expect(inspector).toBeHidden()

    // Delete project cleanly
    page.once('dialog', (dialog) => dialog.accept())
    await card.getByTitle('删除项目').click()
    await expect(page.getByText('已删除项目 E2E 演示仓库')).toBeVisible()
    await expect(page.getByText('暂无已登记的项目仓库')).toBeVisible()
  })
})
