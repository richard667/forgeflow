# forgeflow Repository Guide

> 本文件是给 AI Agent 和开发者的仓库总入口：包含项目定位、目录地图、Go 后端编码与架构红线、开发流程导航、验证命令与 PR/CI 门禁。

## Project

**forgeflow** 是一个面向研发生产流程的编排引擎与服务（R&D Workflow Orchestrator），用于统一定义、版本化管理与编排研发交付全链路流程（需求多轮对话写 Spec、独立 Spec 评审与打回续聊、并行方案设计、外部 Coding Agent / Harness 编码与测试、人工审批门禁、远程 Worker 调度以及独立 AI 小助手与 Skill 库管理）。

- **部署模式**：**单副本部署**（PostgreSQL 为唯一持久化存储，含 `SIGTERM` 优雅关闭与 `/healthz`、`/readyz` 探针，进程内限流，暂不引入 Redis/asynq；若演进为多副本须严格遵守下方多副本红线）。
- **核心不变量**：
  1. **契约先行**：`docs/specs/` 不能落后于外部可观察行为（详见 [docs/specs/IMPLEMENTATION.md](docs/specs/IMPLEMENTATION.md)）。
  2. **不保未定义兼容**：现有行为与 Spec 冲突时 Spec 赢；Spec 未定义的旧行为一律不为了兼容而保留，直接删除旧代码与旧测试，严禁暗中写 fallback 或兼容适配器（确需保留的过渡行为必须明文写入归属 Spec）。
  3. **单向依赖**：严格遵循 `handler -> service -> dal`。

## Document Map（文档路由）

| 文档 | 职责（唯一真相源） | 何时阅读 / 修改 |
|---|---|---|
| [AGENTS.md](AGENTS.md)（本文件） | 仓库总入口、Go 后端红线、命令、PR/CI 规则 | 每次开发必读；架构/命令/规范变更时更新 |
| [ARCHITECTURE.md](ARCHITECTURE.md) | 1 分钟代码主链路与 Day-1 阅读地图 | 首次熟悉仓库或新增核心子系统时 |
| [CONTRIBUTING.md](CONTRIBUTING.md) | 人类协作者环境搭建、测试与提 PR 上手指南 | 新成员加入或外部贡献时 |
| [docs/rfcs/README.md](docs/rfcs/README.md) | 复杂特性前置设计（Why / 不变量 / 失败模式 / 取舍） | 跨模块、状态机、并发锁、存储或破坏性变更前 |
| [docs/specs/IMPLEMENTATION.md](docs/specs/IMPLEMENTATION.md) | Spec 编写模板、5 问穷举清单、10 条硬规则、5 种场景流程 | 涉及任何外部可观察行为的新增/修改/修 bug 前 |
| [docs/specs/README.md](docs/specs/README.md) | 所有 Spec 编号与状态索引（**脚本自动生成，禁止手改**） | 定位某个行为归属哪份 Spec 时 |
| [docs/backend/dal.md](docs/backend/dal.md) / [service.md](docs/backend/service.md) | `dal.go` / `service.go` 单例与事务标准代码骨架 | 新增数据访问或领域服务时参考 |
| [.github/pull_request_template.md](.github/pull_request_template.md) | 每次 PR 的审查检查表 | 提交 PR 时 |

## Repository Map（平铺目录结构）

```text
├── cmd/
│   ├── server/main.go       # Server 可执行入口：初始化、全局中间件、路由注册、内置本地 Worker、优雅关闭
│   └── worker/main.go       # 独立远程 Worker 入口：注册/心跳、CLI 自动发现、长轮询任务执行
├── config/config.go         # 单例配置加载（Init/Load + Get）
├── config.yaml              # 项目配置文件（固定使用 YAML，敏感项支持环境变量覆盖）
├── consts/                  # 全局常量、状态枚举（iota + 自定义类型，workflow.go）
│   ├── common/common.go     # 通用响应壳与元数据（code, message, request_id, data）
│   └── errcode/errcode.go   # 业务错误码统一定义与管理
├── dal/                     # 数据访问层（sqlc + pgx/v5 + squirrel）
│   ├── dal.go               # pgxpool 单例、WithTx/BeginTx、SetForTest（见 docs/backend/dal.md）
│   ├── migrations/          # 建表/迁移 SQL，同时作为 sqlc schema 来源
│   ├── query/               # 固定形状的命名查询（-- name: Xxx :one/:many）
│   └── gen/                 # sqlc generate 生成产物（禁止手改）
├── handler/<resource>/      # HTTP 层：agent/assistant/auth/health/run/skill/webui/worker/workflow
├── logger/logger.go         # 基于 zap 二次封装的结构化日志单例
├── middleware/              # HTTP 中间件（认证与 JWT 收敛在 authn.go，其余在 middleware.go）
├── pkg/                     # 第三方与基础设施封装（discovery / llm / proxy / workerclient）
├── service/                 # 业务逻辑层
│   ├── service.go           # 顶层 Registry 单例聚合（见 docs/backend/service.md）
│   └── <domain>/            # agent/assistant/health/ir/run/skill/worker/workflow
├── utils/                   # 通用纯工具函数（cursor 编解码、加密脱敏、环境变量、ID 生成）
├── web/                     # 嵌入式 React + TypeScript + React Flow 前端与 Playwright E2E
├── scripts/                 # 构建、迁移、E2E 重置与 spec 校验脚本（含 check_specs.sh）
├── docs/
│   ├── rfcs/                # 复杂特性设计提案（NNN-slug.md）
│   ├── specs/               # 外部可观察行为契约（README.md, IMPLEMENTATION.md, 001–006）
│   └── backend/             # dal.go / service.go 代码骨架参考
├── conformance/             # spec 对应的黑盒契约测试（harness/ 与 spec001–006/testdata/）
├── .github/                 # CI 工作流（ci.yml）与 pull_request_template.md
├── Makefile                 # 统一构建、校验、测试与生成物检查入口
├── sqlc.yaml
└── go.mod / go.sum
```

## Commands

```sh
make bin          # 构建 bin/forgeflow-server 与 bin/forgeflow-worker
make web          # 构建前端静态产物（web/dist，供 Go embed）
make fmt          # 格式化（go fmt）
make gen          # 重新生成 sqlc 代码与 docs/specs/README.md 索引
make check        # 只读校验（go vet、golangci-lint、spec 映射与 AST 编号校验、生成物新鲜度；CI 用）
make test         # 单元测试（含 -race，不含 conformance）
make conformance  # 黑盒契约测试（需配置 TEST_DATABASE_URL）
make e2e          # 构建前端与二进制并运行 Playwright E2E
make migrate      # 执行数据库迁移
```

单包快速验证：`make test TEST_TARGET=./service/workflow`。

## Go 后端技术栈与架构红线

### 技术栈
- **语言与数据库**：Go 1.25（遵循 `go.mod`）、PostgreSQL 16。
- **Web 框架**：Gin。
- **数据访问**：
  - 固定查询用 `sqlc`（`sql_package: "pgx/v5"`，已开启 `emit_interface: true`、`emit_pointers_for_null_types: true`、`emit_empty_slices: true`）+ `pgx/v5`。
  - 变长 `WHERE` / 可选过滤 / 动态排序通过 `dal.Pool()` 使用 `squirrel`（`PlaceholderFormat(sq.Dollar)`）。
  - **禁止使用 ORM（如 GORM）**；**严禁字符串拼接 SQL**（尤其禁止在循环中拼接）。

### 分层与设计模式
```text
HTTP 请求 → middleware → handler → service → dal (sqlc / squirrel + pgx) → PostgreSQL
```
- **依赖方向禁令**：`handler -> service -> dal`（`handler` 可调用 `middleware` 导出的认证工具函数）。**禁止 `handler` 直连 `dal`，禁止 `dal` 反向依赖 `service`，禁止 `middleware` import `handler`**。
- **单例与测试隔离**：
  - `dal`、`pkg` 采用「接口 + 单例 + `Init` / `Get`」；`service` 顶层通过 `Registry` 聚合（`service.Init` / `service.Get`），代码骨架见 [docs/backend/dal.md](docs/backend/dal.md) 与 [docs/backend/service.md](docs/backend/service.md)。
  - 单例组件必须提供 `SetForTest`（返回 `reset func()`）供单测注入 mock；**使用 `SetForTest` 的单测不得开启 `t.Parallel()`**。
  - 涉及事务（`WithTx`/`BeginTx`）或 `squirrel` 动态查询（`dal.Pool()`）的逻辑直接连测试 PostgreSQL 跑集成测试，不强行 mock `pgxpool`。
- **各层约束**：
  - `config`：在 `main` 中 `Init`/`Load` 读取 `config.yaml`，业务统一通过 `config.Get()` 读取。
  - `logger`：在 `main` 中 `Init`（`dev` 为 `DEBUG`，`prod` 为 `INFO`），通过 `logger.Xxx(ctx, ...)` 打印结构化日志并自动从 `ctx` 提取 `request_id`。
  - `handler`：必须显式定义请求/响应/DTO 结构体，**禁止返回 `gin.H` 或直接暴露 `dal/gen.*` 模型**；空列表序列化必须为 `[]` 而非 `null`。
  - `middleware`：认证与 JWT（严格 `HS256` + 必填 `exp`）除调用已封装的 DB 外，全部收敛在 `middleware/authn.go`。
- **数据库查询**：
  - 行不存在统一用 `errors.Is(err, pgx.ErrNoRows)` 判定。
  - 列表分页默认使用 **keyset/cursor 分页**（`(sort_key, id)` 严格比较）；仅在契约明确声明或需跳页时使用全量/限条返回或 `OFFSET`。

### 编码、错误、日志与并发
- **命名与注释**：包名纯小写单数无下划线（`consts`、`utils` 例外）；文件 `snake_case.go`；接口 `动词+er` 或 `领域名+Repo/Service`；常量 `UpperCamelCase`，状态枚举用 `iota` + 自定义类型放 `consts/`（禁止裸字符串）。可导出类型/函数必须写注释，不随意删原有有效注释。
- **错误处理**：
  - 禁止忽略错误（不裸写 `_ = fn()`，确需忽略须写明原因）；禁止用 `panic` 替代正常错误返回（**启动期 `Init` 初始化失败允许 `panic`**）。
  - 错误判定统一用 `errors.Is` / `errors.As`，禁止字符串匹配；跨层用 `fmt.Errorf("...: %w", err)` 包装；业务错误码收敛在 `consts/errcode`。
- **日志边界（避免重复刷日志）**：
  - 底层包（`dal` / `service` / `pkg`）出错时**只 wrap 返回 error，不打 Error 日志**；在请求/任务入口边界层（`handler` / `middleware` / 后台异步调度边界）统一打一次 Error 日志并转换响应。
  - 禁止残留 `fmt.Println`；日志必须结构化且带 `request_id`；**严禁打印 token、密码、API Key、宿主机敏感路径等敏感信息**。
- **并发与依赖**：
  - 所有 goroutine 必须受 `context.Context` 控制；禁止裸起无生命周期追踪的 `go func()`，统一用 `errgroup` / `sync.WaitGroup`；共享状态优先 channel，其次 `sync.Mutex`，避免滥用 `sync.Map`；所有阻塞 I/O（DB/RPC/HTTP）必须带超时 `ctx`。
  - 依赖优先级：`标准库 > golang.org/x > 第三方库`；对接外部服务优先官方 SDK；**新增第三方依赖前须评估安全性/活跃度/协议并提前与用户确认**，在 PR 中说明 `go.mod` 变更原因。

### 性能、安全与多副本红线
- **通用红线**：禁止在 `handler` 中执行耗时/重计算逻辑（异步调度交给 `service/run` 或 Worker）；禁止硬编码密钥/token/密码；HTTP 入口必须配限流、超时、panic 恢复中间件（`/healthz`、`/readyz` 豁免全局限流，同步 LLM/SSE 接口按需放开短全局 `WriteTimeout`）；所有外部输入与文件路径必须严格防穿越与防符号链接逃逸；实现 `SIGTERM` 优雅关闭。
- **多副本红线**（后续演进为多副本部署时生效）：
  - 无本地状态与本地盘：session、缓存、去重、限流全部放 Redis（缓存失效走 Pub/Sub 广播）；共享文件禁写本地盘。
  - 队列与消息：Pub/Sub vs Stream 须给出选型理由；异步任务队列使用 `github.com/hibiken/asynq`。
  - 并发一致性：跨副本一致性用分布式锁；写接口必须幂等；DB 竞态用 `SELECT ... FOR UPDATE` 或乐观锁；`MaxConns × 副本数` 不超过 DB 上限。
  - 定时任务与长连接：定时任务防重复触发；WebSocket/SSE 通过 Pub/Sub 或粘性会话；DB migration 独立执行且幂等。

## 开发流程（RFC → Spec → Conformance → Code）

完整规则、模板、5 问穷举 Checklist 与 10 条硬规则见 [docs/specs/IMPLEMENTATION.md](docs/specs/IMPLEMENTATION.md) 和 [docs/rfcs/README.md](docs/rfcs/README.md)，核心纪律速查：

1. **大改动先走 RFC**：跨模块边界、新状态机、并发锁、持久化模型或破坏性变更，先在 `docs/rfcs/NNN-slug.md` 盘清 `Guarantees / Failure Behavior / Compatibility / Security / Open Questions` 并达成共识，再落 spec。
2. **改行为先改 Spec**：凡涉及外部可观察行为（HTTP API、CLI、Worker 协议、配置语义、持久化格式、状态机转移），**必须先写/改 `docs/specs/NNN-slug.md`**，再写会失败的黑盒 conformance 测试，最后写实现与单测。
3. **禁止靠复用旧编号绕过更新 Spec**：Bug Fix 或 Code Review 新增/收紧任何可观察边界（如新参数 `expected_version`、新校验、新 409 冲突条件）时，**禁止只把测试挂在已有 `B*/E*` 编号下而不回写 spec 正文**。
4. **纯重构不改 Spec**：不改变外部可观察行为的重构，直接跑 `conformance` + 单测证明行为未变。

## 生成代码新鲜度

源文件是唯一真相，生成物**严禁手改**：
- 改动 `dal/query/*.sql` 或 `dal/migrations/` → 跑 `sqlc generate`（更新 `dal/gen/`）。
- 改动 `docs/specs/` 标题或状态 → 跑 `./scripts/check_specs.sh --fix`（更新 `docs/specs/README.md`）。
- 统一入口：`make gen`。CI 会重新生成并执行 `git diff --exit-code`，有未同步差异即失败。

## Testing

- **验证顺序**：先跑最相关的单包测试 → 受影响的包 → 提交前跑全量 `make fmt && make check && make test && make conformance`。
- **Bug Fix**：先写一个会失败的回归测试，确认失败后再修。
- **断言原则**：优先断言可观察行为与公共契约，不断言内部实现细节；在已有测试文件里扩展，不新建重复文件。
- **Conformance 映射**：测试函数名带编号（`TestSpec001_B1_...`）或表驱动加 `spec: "B1"` 列；静态 fixture 放 `testdata/`，禁止在测试代码里动态拼接复杂配置。

## Performance & Compatibility

- **初期规模假设**：百级研发团队、千级 workflow 模板、日均万级流程执行实例。
- **性能风险触发项**：列表分页查询（`workflows` 走 keyset cursor，`runs` 支持可选 `limit`）、Worker 长轮询唤醒与心跳频率、DB 连接池配置、大 JSONB `definition` / `definition_snapshot` 读写、SSE 并发连接。
- **兼容性说明**：参考 Dagu，Spec 未定义的旧行为直接删除、不兜底；若变更涉及持久化数据、API、Worker 协议或 YAML 配置，PR 的 `Compatibility` 段须如实说明：旧版本能否读取新数据、能否安全降级、不同版本的 Server 与 Worker 能否互通。

## Commit、PR 与 CI 门禁

- **Commit**：遵循 Conventional Commits 1.0.0（`<type>[optional scope]: <description>`，type 限 `feat|fix|refactor|perf|test|chore`，破坏性变更用 `!` 或 `BREAKING CHANGE`）。
- **PR 正文**：遵循 [.github/pull_request_template.md](.github/pull_request_template.md)。
- **CI 三档门禁**（见 [.github/workflows/ci.yml](.github/workflows/ci.yml)）：

| 档 | 触发条件 | 内容 |
|---|---|---|
| 强自动 | 每次 push / 非 draft PR | 格式化、go vet、golangci-lint、单测（`-race`）、spec 映射与 AST 编号双向校验、生成物新鲜度、前端 Typecheck |
| 半自动 | `main` 推送 / `run-conformance` 标签 / 手动触发 | 连 PostgreSQL 16 执行迁移与全量 `make conformance`（`-race`） |
| 人工 | PR 模板 + 评审 | 兼容性、性能、Spec 是否同步更新、>300 行画状态图 |

> 注：仅修改 `docs/rfcs/` 的 PR 不触发构建与重检查；draft PR 不跑检查。

## AI 协作红线

- 先读相关上下文与归属 Spec 再改代码；最小变更、对齐现有风格；改动后必须做编译与测试验证。
- 除按流程必须同步的 `docs/rfcs/`、`docs/specs/` 外，无用户明确指令，不主动新增或修改其他无关 README/MD 文档。
