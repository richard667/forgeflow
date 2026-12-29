# Contributing to forgeflow

欢迎参与 forgeflow 开发！不需要读完整个仓库也能提交高质量的第一个 PR。

## 环境准备

- Go 1.25（与 `go.mod` 一致）
- PostgreSQL 16（用于运行迁移、集成测试与 `conformance` 黑盒测试）
- Node.js 22+（仅修改 `web/` 前端或跑 E2E 时需要）
- `sqlc`（修改 SQL 后运行 `make gen`）
- `golangci-lint`（运行 `make check`）

## 15 分钟快速上手

1. 先读 [ARCHITECTURE.md](ARCHITECTURE.md) 了解主链路，再读 [AGENTS.md](AGENTS.md) 了解编码与架构红线。
2. 确认本次改动是否涉及外部可观察行为：
   - **只改内部实现/重构**：不需要改 spec，跑对应包测试 + `make conformance` 证明行为没变。
   - **改 API / Worker 协议 / 配置 / 状态机 / 持久化格式**：先查 [docs/specs/README.md](docs/specs/README.md) 找到归属 Spec，严格遵循 [docs/specs/IMPLEMENTATION.md](docs/specs/IMPLEMENTATION.md)（先改 Spec → 写红测试 → 改实现）。
   - **跨模块大特性 / 新状态机 / 破坏性变更**：先在 [docs/rfcs/](docs/rfcs/README.md) 提 RFC 对齐设计。

## 运行测试与本地校验

开发期优先跑最窄范围的测试，缩短反馈回路：

```sh
# 单个包测试
make test TEST_TARGET=./service/run

# 单个 spec 的黑盒契约测试（需配置 TEST_DATABASE_URL）
go test -v -race ./conformance/spec001_workflow_api/...
```

提交 PR 前执行完整本地校验：

```sh
make fmt          # 格式化
make gen          # 若改了 SQL/迁移或 Spec 状态，刷新生成物
make check        # vet + lint + spec 映射与 AST 编号校验 + 生成物新鲜度
make test         # 全量单测（含 -race）
make conformance  # 黑盒契约测试（需配置 TEST_DATABASE_URL）
```

## Commit 与 PR 检查清单

- Commit 信息遵循 Conventional Commits 1.0.0（如 `feat(workflow): support optimistic lock`、`fix(api): reject whitespace-only name`）。
- PR 正文严格按 [.github/pull_request_template.md](.github/pull_request_template.md) 填写：
  - [ ] 涉及外部可观察行为的改动，已同步更新 `docs/specs/`（未通过复用旧 `B*/E*` 编号绕过更新）
  - [ ] 新增/修改的行为有对应的黑盒 `conformance` 用例与静态 `testdata/`
  - [ ] Bug fix 先复现并指明了修之前失败的回归测试名
  - [ ] 生成物（`dal/gen/`、`docs/specs/README.md`）已通过 `make gen` 更新且无手改
  - [ ] `make check` 与相关测试全部通过
