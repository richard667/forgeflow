# forgeflow

**forgeflow** 是一个面向 AI 研发生产流程的编排引擎与服务（R&D Workflow Orchestrator），提供版本化工作流模板、DAG 状态机调度、多轮需求对话定稿与 Spec Review 打回续聊、独立 CLI Agent 与远程 Worker 节点调度、Skill 管理库（`SKILL.md`）以及多会话流式 AI 小助手。

## 快速开始

```sh
# 1. 执行数据库迁移（需配置 DATABASE_URL）
make migrate

# 2. 构建前端与服务端/Worker 二进制
make web && make bin

# 3. 本地开发运行
make run

# 4. 本地校验与测试
make fmt && make check && make test
TEST_DATABASE_URL="postgres://..." make conformance
```

## 文档导航

- **开发总入口与编码红线**：[AGENTS.md](AGENTS.md)
- **1 分钟代码架构地图**：[ARCHITECTURE.md](ARCHITECTURE.md)
- **协作者上手指南**：[CONTRIBUTING.md](CONTRIBUTING.md)
- **架构设计提案（RFCs）**：[docs/rfcs/README.md](docs/rfcs/README.md)
- **可观察行为契约（Specs）**：[docs/specs/README.md](docs/specs/README.md) · [实施手册](docs/specs/IMPLEMENTATION.md)
- **黑盒契约测试**：[conformance/README.md](conformance/README.md)
