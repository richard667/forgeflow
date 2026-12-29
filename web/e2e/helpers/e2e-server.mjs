import { execFileSync, spawn } from 'node:child_process'
import fs from 'node:fs'
import os from 'node:os'
import path from 'node:path'
import { fileURLToPath } from 'node:url'
import { startMockLLMServer } from './mock-llm.mjs'

const __dirname = path.dirname(fileURLToPath(import.meta.url))
const repoRoot = path.resolve(__dirname, '../../..')

const SERVER_PORT = Number(process.env.E2E_SERVER_PORT || 18088)
const LLM_PORT = Number(process.env.E2E_LLM_PORT || 18089)
const TEST_DB_URL =
  process.env.TEST_DATABASE_URL ||
  'postgres://postgres:postgres@127.0.0.1:5433/forgeflow_test?sslmode=disable'

const dbName = new URL(TEST_DB_URL).pathname.replace(/^\//, '')
if (!/^(test|test_.+|.+_test)$/i.test(dbName)) {
  console.error(`[e2e-server] REFUSING to run against non-test DB "${dbName}"`)
  process.exit(1)
}

const cleanBaseEnv = { ...process.env }
delete cleanBaseEnv.FORGEFLOW_DB_DSN
delete cleanBaseEnv.FORGEFLOW_DATABASE_DSN

const mockServer = await startMockLLMServer(LLM_PORT)
console.log(`[e2e-server] Mock SSE LLM listening on http://127.0.0.1:${LLM_PORT}`)

// Reset isolated forgeflow_test database before starting server
execFileSync('go', ['run', './scripts/e2e_db_reset'], {
  cwd: repoRoot,
  env: { ...cleanBaseEnv, TEST_DATABASE_URL: TEST_DB_URL },
  stdio: 'inherit',
})

const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'forgeflow-e2e-'))
const workRoot = fs.realpathSync(fs.mkdirSync(path.join(tmpDir, 'workroot'), { recursive: true }) || path.join(tmpDir, 'workroot'))
const allowedReposRoot = fs.realpathSync(fs.mkdirSync(path.join(tmpDir, 'projects-root'), { recursive: true }) || path.join(tmpDir, 'projects-root'))
const artifactsDir = path.join(tmpDir, 'artifacts')
fs.mkdirSync(artifactsDir, { recursive: true })

const cfgPath = path.join(tmpDir, 'config.e2e.yaml')
const cfgContent = `env: dev
server:
  addr: "127.0.0.1:${SERVER_PORT}"
  read_timeout_sec: 15
  write_timeout_sec: 30
  request_timeout_sec: 20
  shutdown_timeout_sec: 5
  rate_limit_rps: 500
  rate_limit_burst: 500
database:
  dsn: "${TEST_DB_URL}"
  max_conns: 10
auth:
  jwt_secret: "e2e-test-jwt-secret"
  jwt_issuer: "forgeflow"
  jwt_ttl_hours: 4
  login_rate_limit_rps: 500
  login_rate_limit_burst: 500
worker:
  builtin_local: true
  heartbeat_timeout_sec: 60
  public_url: "http://127.0.0.1:${SERVER_PORT}"
  work_root: "${workRoot}"
  allowed_roots:
    - "${allowedReposRoot}"
storage:
  artifacts_dir: "${artifactsDir}"
`
fs.writeFileSync(cfgPath, cfgContent, 'utf8')

const serverBin = path.join(repoRoot, 'bin/forgeflow-server')
if (!fs.existsSync(serverBin)) {
  console.error(`[e2e-server] Missing binary ${serverBin}. Run "make web && make bin" first.`)
  process.exit(1)
}

const child = spawn(serverBin, ['-config', cfgPath], {
  cwd: repoRoot,
  env: {
    ...cleanBaseEnv,
    FORGEFLOW_JWT_SECRET: 'e2e-test-jwt-secret',
    FORGEFLOW_MASTER_KEY: 'e2e-test-master-key-for-aes-256-gcm',
  },
  stdio: 'inherit',
})

let stopping = false
const shutdown = (signal) => {
  if (stopping) return
  stopping = true
  console.log(`[e2e-server] Received ${signal}, shutting down...`)
  child.kill('SIGTERM')
  mockServer.close()
  try {
    fs.rmSync(tmpDir, { recursive: true, force: true })
  } catch {
    // ignore
  }
}

process.on('SIGINT', () => shutdown('SIGINT'))
process.on('SIGTERM', () => shutdown('SIGTERM'))

child.on('exit', (code) => {
  mockServer.close()
  process.exit(code ?? 0)
})
