# forgeflow Architecture

> 给第一次读代码的开发者（或 AI）的 1 分钟仓库地图：先看主链路和核心包，不需要一次读完整个仓库就能做出聚焦改动。

## Request & Execution Flow

```text
Browser (web/ React Flow) / API Client / Remote Worker
  │
  ▼
middleware/          (RequestID、Panic Recovery、限流、超时、JWT HS256 鉴权)
  │
  ▼
handler/<resource>/  (参数绑定、DTO 校验、错误码与响应壳转换、边界层 Error 日志)
  │
  ▼
service/
  ├── workflow/      (模板 CRUD、版本递增、乐观锁、发布静态预检)
  ├── ir/            (definition 静态校验、DAG 无环检查、变量引用与路径安全)
  ├── run/           (Run/StepRun 状态机、DAG 并行调度、chat/agent/harness/command/approval、Worker 派发)
  ├── worker/        (Worker 注册、心跳、CLI 发现与吊销防护)
  ├── agent/         (三层模型独立 CLI Agent 档案管理)
  ├── skill/         (SKILL.md 技能库管理与路径树校验)
  └── assistant/     (AES-256-GCM 密钥托管、多会话流式推理、仓库 Spec 读写)
  │
  ▼
dal/                 (sqlc 固定查询 / squirrel 动态查询 + pgxpool / WithTx)
  │
  ▼
PostgreSQL 16
```

远程 Worker 侧链路：`cmd/worker`（或 `cmd/server` 内置本地 Worker）→ `pkg/discovery` 扫描本地 CLI → `pkg/workerclient` 长轮询领取任务、隔离注入 Skills/`AGENTS.md`、通过 `pkg/proxy` 密钥隔离代理执行并上报日志与产物。

## Day-One Packages（第一天先看哪里）

- `cmd/server/main.go`：装配入口，按顺序初始化 `config -> logger -> dal -> service -> router -> 内置 Worker`，并处理 `SIGTERM` 优雅关闭与孤儿任务恢复。
- `consts/`：业务状态枚举（`workflow.go`）与错误码表（`consts/errcode/`）。
- `service/ir/`：工作流定义 JSON 结构、静态校验、DAG 拓扑排序与安全路径解析。
- `service/run/`：执行引擎核心（状态机、并行调度、`push_back`、`command`/`chat`/`agent`/`harness` 与 Worker 协议）。
- `handler/<resource>/`：单个资源的完整 HTTP 接口面（路由注册 + 请求/响应 DTO）。
- `dal/`：`migrations/` 看表结构，`query/` 看固定 SQL，`dal.go` 看事务封装（`WithTx`）。
- `docs/specs/`：每个外部可观察接口与状态机的**唯一行为真相源**。

## Ignore Until Needed（初期可先忽略）

- `dal/gen/`：由 `sqlc generate` 自动生成，阅读接口看 `Querier`，禁止手改。
- `web/`：React + TypeScript + React Flow 前端与 Playwright E2E，仅做后端改动时可不看。
- `pkg/proxy/` 与 `pkg/llm/`：跨协议 LLM 代理与流式解析，改动 AI 节点或小助手时再看。
- `scripts/` 与 `.github/`：构建、迁移、E2E 重置与 CI 门禁脚本。

## Import Rules（依赖红线）

- 允许：`cmd -> handler -> service -> dal`，`handler -> middleware`（仅导出的认证工具函数），各层可依赖 `consts` / `config` / `logger` / `utils`。
- 禁止：`handler` 直连 `dal`；`dal` 反向依赖 `service`；`middleware` import `handler`。

完整编码规范、测试要求与开发流程见 [AGENTS.md](AGENTS.md)；设计背景看 [docs/rfcs/](docs/rfcs/README.md)，行为契约看 [docs/specs/](docs/specs/README.md)。
