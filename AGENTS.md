# forgeflow repository guide

## Project

**forgeflow** 是一个面向研发生产流程的编排引擎与服务（R&D Workflow Orchestrator），用于统一定义、版本化管理与编排研发交付全链路流程（需求评审、代码检查、构建测试、人工审批门禁、灰度与发布）。

- 当前部署架构：**单副本部署**（PostgreSQL 为唯一持久化存储，含优雅关闭与 `liveness`/`readiness` 探针，暂不引入 Redis/asynq）。
- 核心不变量：**spec 不能落后于行为**；依赖方向严格单向 `handler -> service -> dal`。

## Repository map

- `cmd/server/`：可执行入口（配置/日志/DB/服务初始化、全局中间件装配、注册各 `handler.RegisterRoutes`、优雅关闭）
- `config/` & `config.yaml`：单例配置加载（固定 yaml）
- `consts/`：全局常量、状态枚举（`workflow.go`）、通用响应结构（`common/`）与业务错误码（`errcode/`）
- `dal/`：数据访问层（`migrations/`、`query/`、`gen/`、`dal.go`）
- `handler/`：HTTP 请求处理层（按资源分目录单文件聚合 CRUD、DTO 与 `RegisterRoutes`）
- `service/`：业务逻辑层（顶层 `Registry` 单例聚合 + `health/`、`workflow/` 等领域子包）
- `middleware/`：HTTP 中间件（认证与 JWT 收敛在 `authn.go`，其余中间件在 `middleware.go`）
- `logger/`：基于 zap 的结构化日志单例
- `pkg/`：第三方资源封装
- `utils/`：通用纯工具函数（如 cursor 编解码）
- `scripts/`：构建、启动、数据库迁移与 spec 校验脚本
- `docs/specs/`：可观察行为的契约（spec）
- `docs/backend/`：Go 后端实现规范与示例参考（`backend.md`、`dal.md`、`service.md`）
- `conformance/`：spec 的黑盒契约测试
- `Makefile`：统一构建、校验、测试与生成物检查入口

## Commands

```sh
make bin          # 构建 bin/forgeflow-server
make test         # 单元测试（含 -race）
make conformance  # 黑盒契约测试（需配置 TEST_DATABASE_URL）
make fmt          # 格式化（go fmt）
make check        # 只读校验（go vet、golangci-lint、spec 映射、生成物新鲜度；CI 用）
make gen          # 重新生成 sqlc 代码与 spec 索引
make migrate      # 执行数据库迁移
```

单包测试：`make test TEST_TARGET=./service/workflow`。

## Architecture

```text
HTTP 请求 → middleware → handler → service → dal (sqlc / squirrel + pgx) → PostgreSQL
```

- 依赖方向：`handler -> service -> dal`（`handler` 可调用 `middleware` 导出的认证工具函数）
- 禁止：`handler` 禁止直连 `dal`；`dal` 禁止反向依赖 `service`；`middleware` 禁止 import `handler`
- Go 语言实现细则见 `docs/backend/backend.md`

## 开发流程

行为契约在 `docs/specs/`，黑盒证明在 `conformance/`。
核心不变量：**spec 不能落后于行为。**

完整规则见 `docs/specs/IMPLEMENTATION.md`：什么时候需要 spec、目录与命名、
spec 模板、五种场景的流程、硬规则、Status 升级、粒度。

## Testing

- 单元测试：与源码同包 `*_test.go`；使用 `dal.SetForTest` / `service.SetForTest` 的单测不开启 `t.Parallel()`。
- 集成测试：涉及事务（`WithTx`/`BeginTx`）或 `squirrel` 动态 SQL（`dal.Pool()`）直接连测试 PostgreSQL。
- conformance：`make conformance`（独立编译并拉起进程、独立端口与临时配置）。

- 先跑最相关的测试，再跑受影响的包。
- bug fix 先写一个会失败的回归测试。
- 优先断言行为与公共契约，不断言实现细节。
- 在已有测试文件里扩展，不新建重复的。
- conformance 用例要能看出对应哪一条 spec：测试名带编号（`TestSpec001_B1_…`）或表驱动里加 `spec: "B1"` 列。

## 生成代码

- 源文件是唯一真相，生成物不许手改。
- 改 `dal/query/*.sql` 或 `dal/migrations/` 后跑 `sqlc generate`（更新 `dal/gen/`）；改 spec 状态后跑 `scripts/check_specs.sh --fix`（更新 `docs/specs/README.md`）。
- CI 会重新生成并执行 `git diff --exit-code` 校验新鲜度（含 `dal/gen/` 与 `docs/specs/README.md`）。

## Performance

- 初期规模假设：百级研发团队、千级 workflow 模板、日均万级流程执行实例。
- 算性能风险的改动：列表分页查询（必须走 keyset cursor）、DAG 轮询/调度频率、DB 连接池配置、大 JSONB definition 读写。

## Compatibility

涉及持久化数据、API、YAML 配置的变更，PR 里要说明：

- 旧版本能否读取新数据
- 能否降级
- 已上线 API / DB schema 灰度过渡期方案（灰度兼容优先于“删除未定义行为”）

## Pull request body

- `Summary`：问题是什么、为什么重要（2-3 句）
- `Changes`：改了哪些东西；用户可见行为 before / after
- `Core change`：决定新行为的机制（2-4 句）+ 关键代码（≤30 行，带文件行号）
- `Testing`：什么证明它有效；bug fix 要说出「哪个测试在修之前是失败的」
- `Performance`：不涉及写 `N/A`，涉及写风险
- 可选：`Compatibility`、`Review guide`（diff >300 行或改状态机时画图）、`Security`、`Out of scope`、`Agent`

## CI

| 档 | 触发 | 内容 |
|---|---|---|
| 强自动 | 每次 push | 格式化、lint、单测（含 `-race`）、spec 映射与生成物新鲜度 |
| 半自动 | 标签 / 条件 | 跨平台、conformance（连 PostgreSQL）、E2E |
| 人工 | PR 模板 + 评审 | 兼容性、性能、>300 行画状态图 |

draft PR 不跑检查；`main` 全量跑，PR 只跑轻检查。
