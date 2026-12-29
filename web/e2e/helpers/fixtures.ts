import { execFileSync } from 'node:child_process'
import fs from 'node:fs'
import path from 'node:path'
import { test as base, expect, type Page } from '@playwright/test'

export const MOCK_LLM_BASE_URL = `http://127.0.0.1:${process.env.E2E_LLM_PORT || 18089}/v1`

export async function loginAsAdmin(page: Page) {
  await page.goto('/login')
  await page.getByPlaceholder('请输入用户名').fill('admin')
  await page.getByPlaceholder('请输入密码').fill('admin123')
  await page.getByRole('button', { name: '登录' }).click()
  await expect(page).toHaveURL(/\/workflows$/)
  await expect(page.getByRole('heading', { name: '工作流模板' })).toBeVisible()
}

export async function assertNoHorizontalOverflow(page: Page) {
  const overflow = await page.evaluate(() => {
    return document.documentElement.scrollWidth - window.innerWidth
  })
  expect(overflow, 'Page should not have horizontal viewport overflow').toBeLessThanOrEqual(2)
}

export async function getAuthToken(page: Page): Promise<string> {
  const token = await page.evaluate(() => localStorage.getItem('forgeflow_token') || '')
  expect(token, 'Expected authenticated forgeflow_token in localStorage').toBeTruthy()
  return token
}

export async function apiEnsureGitProject(
  page: Page,
  name = 'E2E 主测试仓库',
): Promise<{ id: number; key: string; name: string; repoDir: string; workerId: number }> {
  const token = await getAuthToken(page)

  // Check if project with same name already exists
  const projListResp = await page.request.get('/api/v1/projects', {
    headers: { Authorization: `Bearer ${token}` },
  })
  expect(projListResp.ok(), `GET /api/v1/projects failed: ${projListResp.status()}`).toBeTruthy()
  const projListJson = (await projListResp.json()) as {
    data: { items: Array<{ id: number; key: string; name: string; repo_path: string; worker_id: number }> }
  }
  const existing = (projListJson.data.items || []).find((p) => p.name === name)
  if (existing) {
    return {
      id: existing.id,
      key: existing.key,
      name: existing.name,
      repoDir: existing.repo_path,
      workerId: existing.worker_id,
    }
  }

  // Locate local-builtin worker and its allowed_roots[0]
  const wResp = await page.request.get('/api/v1/workers', {
    headers: { Authorization: `Bearer ${token}` },
  })
  expect(wResp.ok(), `GET /api/v1/workers failed: ${wResp.status()}`).toBeTruthy()
  const wJson = (await wResp.json()) as {
    data: { items: Array<{ id: number; is_builtin: boolean; allowed_roots: string[] }> }
  }
  const builtin = (wJson.data.items || []).find((w) => w.is_builtin)
  expect(builtin, 'Expected local-builtin worker').toBeTruthy()
  expect(builtin!.allowed_roots.length, 'Expected builtin worker allowed_roots').toBeGreaterThan(0)

  const repoDir = path.join(builtin!.allowed_roots[0], `e2e-proj-${Date.now()}-${Math.floor(Math.random() * 1000)}`)
  fs.mkdirSync(path.join(repoDir, 'docs', 'specs'), { recursive: true })
  execFileSync('git', ['-C', repoDir, 'init', '-b', 'main'])
  fs.writeFileSync(path.join(repoDir, 'README.md'), '# E2E Git Project\n', 'utf8')
  fs.writeFileSync(
    path.join(repoDir, 'docs', 'specs', '001-e2e-feature.md'),
    '# Spec 001: E2E Feature\n\nVerify Stage 3 workflow delivery.\n',
    'utf8',
  )
  execFileSync('git', ['-C', repoDir, 'add', '.'])
  execFileSync('git', ['-C', repoDir, 'commit', '-m', 'init e2e repo'], {
    env: {
      ...process.env,
      GIT_AUTHOR_NAME: 'E2E',
      GIT_AUTHOR_EMAIL: 'e2e@forgeflow.local',
      GIT_COMMITTER_NAME: 'E2E',
      GIT_COMMITTER_EMAIL: 'e2e@forgeflow.local',
    },
  })

  const createResp = await page.request.post('/api/v1/projects', {
    headers: { Authorization: `Bearer ${token}` },
    data: {
      name,
      worker_id: builtin!.id,
      repo_path: repoDir,
      default_branch: 'main',
      spec_dir: 'docs/specs',
      workspace_mode: 'git_worktree',
    },
  })
  expect(
    createResp.ok(),
    `POST /api/v1/projects failed: ${createResp.status()} ${await createResp.text()}`,
  ).toBeTruthy()
  const created = (await createResp.json()) as {
    data: { id: number; key: string; name: string; repo_path: string; worker_id: number }
  }
  return {
    id: created.data.id,
    key: created.data.key,
    name: created.data.name,
    repoDir: created.data.repo_path,
    workerId: created.data.worker_id,
  }
}

export async function apiCreateWorkflow(
  page: Page,
  payload: {
    name: string
    description?: string
    definition?: Record<string, unknown>
    default_project_id?: number | null
  },
): Promise<{ id: number; key: string; name: string; version: number }> {
  const token = await getAuthToken(page)
  const resp = await page.request.post('/api/v1/workflows', {
    headers: { Authorization: `Bearer ${token}` },
    data: {
      name: payload.name,
      description: payload.description || 'e2e seeded workflow',
      definition: payload.definition || {},
      ...(payload.default_project_id !== undefined ? { default_project_id: payload.default_project_id } : {}),
    },
  })
  expect(resp.ok(), `POST /api/v1/workflows failed: ${resp.status()} ${await resp.text()}`).toBeTruthy()
  const body = (await resp.json()) as { data: { id: number; key: string; name: string; version: number } }
  return body.data
}

export async function apiEnsureWorkerWithCLI(page: Page): Promise<{ workerId: number; cliType: string }> {
  const token = await getAuthToken(page)
  const listResp = await page.request.get('/api/v1/workers', {
    headers: { Authorization: `Bearer ${token}` },
  })
  expect(listResp.ok(), `GET /api/v1/workers failed: ${listResp.status()}`).toBeTruthy()
  const listJson = (await listResp.json()) as {
    data: { items: Array<{ id: number; status: string; runtimes: Array<{ cli_type: string; available: boolean }> }> }
  }
  for (const w of listJson.data.items || []) {
    if (w.status !== 'online') continue
    const avail = (w.runtimes || []).find((r) => r.available)
    if (avail) {
      return { workerId: w.id, cliType: avail.cli_type }
    }
  }

  // Deterministic fallback when host lacks installed CLI binaries: enroll an online worker with a fake claude CLI.
  const etResp = await page.request.post('/api/v1/workers/enroll-tokens', {
    headers: { Authorization: `Bearer ${token}` },
    data: { note: 'e2e-cli-seed', labels: ['e2e'] },
  })
  expect(etResp.ok(), `POST /api/v1/workers/enroll-tokens failed: ${etResp.status()}`).toBeTruthy()
  const etJson = (await etResp.json()) as { data: { token: string } }

  const enrollResp = await page.request.post('/api/v1/workers/enroll', {
    data: {
      enroll_token: etJson.data.token,
      name: `e2e-cli-worker-${Date.now()}`,
      labels: ['e2e'],
      work_root: `/tmp/forgeflow-e2e-worker-${Date.now()}`,
      runtimes: [{ cli_type: 'claude', binary_path: '/usr/local/bin/claude', version: 'e2e-1.0', available: true }],
    },
  })
  expect(enrollResp.ok(), `POST /api/v1/workers/enroll failed: ${enrollResp.status()}`).toBeTruthy()
  const enrollJson = (await enrollResp.json()) as { data: { worker_id: number } }
  return { workerId: enrollJson.data.worker_id, cliType: 'claude' }
}

export async function apiEnsureCLIAgent(
  page: Page,
  name: string,
): Promise<{ id: number; key: string; name: string; pinned_worker_id?: number | null; cli_type: string }> {
  const token = await getAuthToken(page)
  const listResp = await page.request.get('/api/v1/agents', {
    headers: { Authorization: `Bearer ${token}` },
  })
  expect(listResp.ok(), `GET /api/v1/agents failed: ${listResp.status()}`).toBeTruthy()
  const listJson = (await listResp.json()) as {
    data: { items: Array<{ id: number; key: string; name: string; pinned_worker_id?: number | null; cli_type: string }> }
  }
  const existing = (listJson.data.items || []).find((a) => a.name === name)
  if (existing) return existing

  const { workerId, cliType } = await apiEnsureWorkerWithCLI(page)
  const createResp = await page.request.post('/api/v1/agents', {
    headers: { Authorization: `Bearer ${token}` },
    data: {
      name,
      pinned_worker_id: workerId,
      cli_type: cliType,
      permission_mode: 'write_paths',
    },
  })
  expect(createResp.ok(), `POST /api/v1/agents failed: ${createResp.status()} ${await createResp.text()}`).toBeTruthy()
  const created = (await createResp.json()) as {
    data: { id: number; key: string; name: string; pinned_worker_id?: number | null; cli_type: string }
  }
  return created.data
}

export async function apiEnsureAssistant(page: Page): Promise<{ id: number; key: string; name: string }> {
  const token = await getAuthToken(page)
  const listResp = await page.request.get('/api/v1/assistants', {
    headers: { Authorization: `Bearer ${token}` },
  })
  expect(listResp.ok(), `GET /api/v1/assistants failed: ${listResp.status()}`).toBeTruthy()
  const listJson = (await listResp.json()) as {
    data: { items: Array<{ id: number; key: string; name: string }> }
  }
  if ((listJson.data.items || []).length > 0) {
    return listJson.data.items[0]
  }
  const createResp = await page.request.post('/api/v1/assistants', {
    headers: { Authorization: `Bearer ${token}` },
    data: {
      name: 'E2E 需求 Spec 小助手',
      provider: 'openai_compatible',
      model: 'e2e-reasoner-v1',
      base_url: MOCK_LLM_BASE_URL,
      api_key: 'sk-e2e-super-secret-9999',
    },
  })
  expect(createResp.ok(), `POST /api/v1/assistants failed: ${createResp.status()} ${await createResp.text()}`).toBeTruthy()
  const created = (await createResp.json()) as { data: { id: number; key: string; name: string } }
  return created.data
}

export const test = base.extend({
  page: async ({ page }, use) => {
    const consoleErrors: string[] = []
    const pageErrors: string[] = []

    page.on('console', (msg) => {
      if (msg.type() === 'error') {
        const text = msg.text()
        if (text.includes('Failed to load resource: the server responded with a status of')) {
          return
        }
        consoleErrors.push(text)
      }
    })
    page.on('pageerror', (err) => {
      pageErrors.push(String(err))
    })

    await use(page)

    if (!page.isClosed() && page.url().startsWith('http')) {
      await assertNoHorizontalOverflow(page)
    }

    expect(pageErrors, `Uncaught page errors:\n${pageErrors.join('\n')}`).toEqual([])
    expect(consoleErrors, `Unexpected console.error:\n${consoleErrors.join('\n')}`).toEqual([])
  },
})

export { expect, type Page }
