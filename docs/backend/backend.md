# Golang 后端开发规范

本文件用于约束 AI 在本仓库进行 Golang 后端开发时的代码风格、目录结构、架构与安全规范。

## 基础技术栈
- 语言：Go 1.22+（遵循项目 `go.mod` 声明版本）
- 数据库：PostgreSQL
- 数据访问：固定查询用 `sqlc`（`sql_package: "pgx/v5"`，开启 `emit_interface: true`、`emit_pointers_for_null_types: true`、`emit_empty_slices: true`）+ `pgx/v5`；变长/动态查询用 `squirrel`（`PlaceholderFormat(sq.Dollar)`）；禁止使用 ORM（如 GORM）
- Web 框架：优先使用 Gin

## 项目目录结构（平铺）
新项目遵循以下目录结构，存量项目沿用原有结构，不强行改造：
```text
├── cmd/
│   └── server/main.go       # 可执行入口，初始化、装配全局中间件并调用各 handler.RegisterRoutes
├── config/
│   └── config.go            # 单例配置加载（Init/Load + Get）
├── config.yaml              # 项目配置文件（固定使用 yaml）
├── consts/                  # 全局常量、状态枚举与业务错误码
│   ├── common/common.go     # 通用元数据（如 meta.code, meta.request_id）
│   ├── errcode/errcode.go   # 业务错误码统一定义与管理
│   └── demo.go
├── dal/                     # 数据访问层（sqlc + pgx 封装）
│   ├── dal.go               # pgxpool 初始化与仓储装配
│   ├── migrations/          # 建表/迁移 SQL，同时作为 sqlc schema 来源
│   │   └── 0001_init.sql
│   ├── query/               # 固定形状的命名查询（-- name: Xxx :one/:many）
│   │   └── resource.sql
│   └── gen/                 # sqlc generate 产物（禁止手改）
├── handler/                 # HTTP 请求处理层（按资源分目录单文件聚合 CRUD 与 RegisterRoutes）
│   ├── demo/demo.go
│   └── login/login.go
├── logger/
│   └── logger.go            # 基于 zap 二次封装的单例日志组件
├── middleware/
│   └── authn.go             # 认证中间件（含 JWT 签发/解析/校验）及其他 HTTP 中间件
├── pkg/                     # 第三方资源封装（遵循接口 + 单例模式）
├── service/                 # 业务逻辑层
│   ├── service.go
│   └── rule/rule.go
├── utils/                   # 通用工具函数（common.go 等）
├── scripts/                 # 构建、部署、数据库迁移等脚本
│   └── run_dev.sh
├── docs/specs/              # 可观察行为契约（README.md, IMPLEMENTATION.md, NNN-slug.md）
├── conformance/             # spec 对应的黑盒契约测试（specNNN_slug/）
├── Makefile                 # 统一构建、校验、测试与生成物检查入口
├── sqlc.yaml
├── go.mod
└── go.sum
```

## 分层与设计模式约束
- **依赖方向禁令**：严格遵循 `handler -> service -> dal`，**禁止 `handler` 直连 `dal`，禁止 `dal` 反向依赖 `service`**。
- **单例、接口与测试隔离**：
  - 除 `handler`、`utils`、`consts` 外，`dal`、`pkg` 采用「接口定义行为 + 单例客户端 + `Init` / `Get`」；`service` 顶层通过 `Registry` 统一做单例聚合（`service.Init` / `service.Get`），`service/<domain>` 子目录仅暴露领域接口与 `NewXxxService()` 构造函数（参考 `@dal.md`、`@service.md`）。
  - 单例组件须提供 `SetForTest`（返回恢复函数）供单元测试注入 mock（使用 `SetForTest` 的单测不开启 `t.Parallel()`，避免 `-race` 串扰）；涉及事务（`WithTx`/`BeginTx`）或 `squirrel` 动态查询（`dal.Pool()`）的逻辑直接连测试库跑集成测试，不强行 mock `pgxpool`；`conformance` 黑盒测试通过独立进程与独立数据库/临时目录隔离。
- **配置与日志**：
  - `config` 在 `main` 中调用 `Init`/`Load` 读取 `config.yaml`，业务统一通过 `config.Get().Xx` 获取。
  - `logger` 在 `main` 中 `Init`（`dev` 打印 `DEBUG`，`prod` 打印 `INFO`），通过 `logger.Xxx(ctx, ...)` 打印结构化日志并自动从 `ctx` 提取 `request_id`。
- **handler 层**：
  - 同一资源的 CRUD 及对应请求/响应/DTO 结构体收敛到同目录单文件，并提供 `RegisterRoutes(r gin.IRouter)` 注册本资源路由，由 `main` 统一调用。
  - 必须显式定义响应结构体，禁止直接返回 `gin.H` 或 `dal/gen.*` 数据库模型。
- **middleware 层**：认证及 JWT 相关逻辑（签发、解析、校验等），除调用已封装的 DB/Redis 外，全部收敛在 `middleware/authn.go` 中。
- **dal 与迁移**：改动 `dal/query/*.sql` 或 `dal/migrations/` 后必须重新执行 `sqlc generate`（CI 须通过 `sqlc generate && git diff --exit-code dal/gen/` 校验生成物新鲜度）；必须提供数据库 migrate 脚本。

## 数据库查询规范
- 固定查询写进 `dal/query/*.sql` 由 `sqlc` 生成；变长 `WHERE`/可选过滤/动态排序通过 `dal.Pool()` 用 `squirrel` 构建后交 `pgx` 执行；严禁字符串拼接 SQL（尤其禁止在循环中拼接）。
- 行不存在用 `errors.Is(err, pgx.ErrNoRows)` 判定。
- 列表分页默认使用 keyset/cursor（`(sort_key, id)` 严格比较）；仅在明确需要跳页时使用 `OFFSET`。

## 编码、错误与日志规范
- **命名**：包名纯小写、单数、无下划线（`consts`、`utils` 两个顶层目录为例外）；文件名 `snake_case.go`（测试 `xxx_test.go`）；接口名用 `动词+er` 或 `领域名+Repo/Service`；常量 `UpperCamelCase`，状态枚举优先 `iota` + 自定义类型并放在 `consts/`，禁止裸字符串。
- **注释**：可导出类型与函数必须有功能注释；禁止随意删除原有有效注释（被注释代码彻底删除时可同步清理）。
- **错误处理**：
  - 禁止忽略错误（不裸写 `_ = fn()`，特殊情况须注释原因）；禁止用 `panic` 替代正常错误返回（**启动期 `Init` 阶段初始化失败允许 `panic`**）。
  - 错误判定统一用 `errors.Is` / `errors.As`，禁止字符串匹配。
  - 业务错误码统一在 `consts/errcode` 定义与管理。
  - 跨层传递使用 `fmt.Errorf("...: %w", err)` 保留调用链。
- **日志边界（避免重复刷日志）**：
  - 底层包（`dal` / `service` / `pkg`）出错时**只包装返回 error，不打印 Error 日志**；在请求/任务入口边界层（`handler` / `middleware` / 异步 worker）统一打印一次 Error 日志并转换响应。
  - 禁止残留 `fmt.Println`；日志必须为结构化 key-value 且携带 `request_id`；严禁打印 token、密码、手机号、身份证等敏感信息。
- **并发**：所有 goroutine 必须受 `context.Context` 控制；禁止裸起 `go func()`，统一用 `errgroup` / `sync.WaitGroup`；共享状态优先 channel，其次 `sync.Mutex`，避免滥用 `sync.Map`；所有阻塞 I/O（DB/RPC/HTTP）必须传入带超时的 `ctx`。
- **依赖**：优先级 `标准库 > golang.org/x > 第三方库`；对接第三方服务优先用官方 SDK，不手写 HTTP 封装；新增依赖前必须评估安全性/活跃度/协议并**提前与用户确认**，在 PR 中说明 `go.mod` 变更原因。

## 性能与安全红线
- 禁止在 `handler` 中执行耗时或重计算逻辑，必须交给异步队列/worker。
- 禁止硬编码密钥、token、密码等敏感配置，统一通过配置中心/环境变量注入。
- 所有 HTTP 接口必须配置限流、超时、panic 恢复中间件；所有外部输入必须校验（`validator` 或手动校验）。

## 部署与多副本约束
设计方案前需先与用户确认是单副本还是多副本部署；多副本场景遵循以下红线：
- **无本地状态与本地盘**：session、缓存、去重、限流全部放 Redis（缓存失效应通过 Pub/Sub 广播）；共享文件禁写本地盘。
- **消息与队列选型**：Pub/Sub（`go-redis` `Subscribe`）与 Stream（`XAdd`/`XReadGroup`）按场景给出理由；异步任务队列使用 `github.com/hibiken/asynq`。
- **并发与一致性**：跨副本一致性用分布式锁；写接口必须幂等；DB 竞态用 `SELECT ... FOR UPDATE` 或乐观锁，且 `MaxConns × 副本数` 不超过 DB 上限。
- **定时任务与长连接**：定时任务防重复触发（选主 / 独立服务 / 消费组）；WebSocket/SSE 通过 Pub/Sub 跨副本广播或粘性会话。
- **发布、兼容性与运维**：
  - DB migration 须单独 job/init container 执行或保证幂等。
  - **兼容性优先级**：已上线的 API 与 DB schema 在灰度期必须保持向前/向后兼容，优先于「删除未定义行为」规则（废弃须先在 spec 标记废弃，经灰度过渡期后再删除）；未上线或未承诺的隐式行为不保留兼容。
  - 实现 `SIGTERM` 优雅关闭（`http.Server.Shutdown`）及 `liveness`/`readiness` 探针（DB 未就绪时 readiness 返回失败）。

## 提交检查与 AI 协作约定
- **提交前本地校验**：统一通过 `Makefile` 执行（`make fmt`、`make check`、`make test`、`make conformance`），底层覆盖 `go fmt ./...`、`go vet ./...`、`golangci-lint run`、`go test ./... -race` 及生成物新鲜度校验，无报错方可提交。
- **Commit 规范**：遵循 Conventional Commits 1.0.0（`<type>[optional scope]: <description>`，type 限 `feat|fix|refactor|perf|test|chore`，破坏性变更用 `!` 或 `BREAKING CHANGE`）。
- **AI 协作红线**：先读上下文再改、最小变更、对齐现有风格、改动后必做编译与测试验证；除按 spec-first 流程必须同步的 `docs/specs/` 契约文档外，无用户明确指令，不主动新增或修改其他 README/MD 文档。
