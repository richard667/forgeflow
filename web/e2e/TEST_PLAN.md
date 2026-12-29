# forgeflow Frontend Playwright E2E Test Plan

本目录包含 forgeflow 前端全链路 Playwright E2E 自动化测试。测试始终运行在**隔离测试数据库 `forgeflow_test`** 与**本地 Mock SSE LLM 服务**之上，绝不触碰本地开发数据库 `forgeflow`。

## 运行方式

```sh
# 1. 构建最新嵌入式前端与后端二进制后，无头跑全量 E2E
make e2e

# 2. 仅跑 Playwright（假设 bin/forgeflow-server 已构建）
npm --prefix web run test:e2e

# 3. 有界面（Chrome 窗口可见）调试运行
npm --prefix web run test:e2e:headed
```

## 全局通用断言

每条用例均通过 [fixtures.ts](./helpers/fixtures.ts) 自动校验：
- 零未捕获页面异常（`pageerror`）
- 零意外 `console.error`
- 无横向视口溢出（`scrollWidth <= innerWidth + 2`）

## 测试用例矩阵（28 条）

| 模块 | 编号 | 文件 | 场景说明 |
|---|---|---|---|
| 认证与布局 | `TC-AUTH-01` | `01-auth-and-layout.spec.ts` | 未登录访问受保护页面自动重定向 `/login` |
| 认证与布局 | `TC-AUTH-02` | `01-auth-and-layout.spec.ts` | 错误密码登录在表单内提示错误 |
| 认证与布局 | `TC-AUTH-03` | `01-auth-and-layout.spec.ts` | 登录成功、1440px/1280px 顶栏 6 项单行不换行、退出清理登录态 |
| 节点管理 | `TC-WORKER-01` | `02-workers.spec.ts` | 内置本地节点在线展示及本机 CLI 自动发现 |
| 节点管理 | `TC-WORKER-02` | `02-workers.spec.ts` | 节点关键字搜索与在线状态筛选 |
| 节点管理 | `TC-WORKER-03` | `02-workers.spec.ts` | 接入远程节点弹窗生成一次性 Token 与启动命令 |
| 节点管理 | `TC-WORKER-04` | `02-workers.spec.ts` | 从已发现 CLI 卡片快捷跳转预填创建 Agent |
| Skill 管理 | `TC-SKILL-01` | `03-skills.spec.ts` | 新建弹窗空字段校验报错在弹窗内部可见 |
| Skill 管理 | `TC-SKILL-02` | `03-skills.spec.ts` | 创建 Skill、Markdown 真实排版预览与附属文件保存 |
| Skill 管理 | `TC-SKILL-03` | `03-skills.spec.ts` | 导入预置 Skill、搜索、编辑与删除确认 |
| CLI Agent | `TC-AGENT-01` | `04-agents.spec.ts` | 新建弹窗仅支持先选节点再选该节点已发现的 CLI 卡片（无动态匹配与自定义 CLI 输入） |
| CLI Agent | `TC-AGENT-02` | `04-agents.spec.ts` | 仅填名称创建固定节点 CLI Agent（自动生成随机 ID）并绑定 Skill/AGENTS.md |
| CLI Agent | `TC-AGENT-03` | `04-agents.spec.ts` | 同节点创建第二个 CLI Agent、按 CLI 筛选、编辑（无动态/自定义选项）与删除 |
| CLI Agent | `TC-AGENT-04` | `04-agents.spec.ts` | 弹窗滚动到底部提交空名称时，吸顶报错仍在视口内可见 |
| AI 小助手 | `TC-ASST-01` | `05-assistants-and-streaming.spec.ts` | 仅填名称创建小助手（自动随机 ID）、默认绑定 `grill-me` Skill 与 API Key 脱敏校验 |
| AI 小助手 | `TC-ASST-02` | `05-assistants-and-streaming.spec.ts` | 编辑小助手保留原加密 Key 与弹窗内表单校验 |
| AI 小助手 | `TC-ASST-03` | `05-assistants-and-streaming.spec.ts` | 真实流式 SSE、思考过程折叠、工具调用参数展开与 Markdown 排版 |
| AI 小助手 | `TC-ASST-04` | `05-assistants-and-streaming.spec.ts` | 刷新持久化与多会话新建、切换、删除隔离 |
| AI 小助手 | `TC-ASST-05` | `05-assistants-and-streaming.spec.ts` | 将生成的 Spec 直接写入绑定代码仓库目录并验证本地落盘文件 |
| AI 小助手 | `TC-ASST-06` | `05-assistants-and-streaming.spec.ts` | 切换会话流式气泡隔离、写入弹窗禁用远程节点与自定义 `spec_dir` 继承 |
| 工作流编排 | `TC-WF-01` | `06-workflow-editor.spec.ts` | 新建工作流弹窗校验与进入 React Flow 画布 |
| 工作流编排 | `TC-WF-02` | `06-workflow-editor.spec.ts` | 同类/同 Agent 节点重复添加、重命名 `step.key`、复制与删除 |
| 工作流编排 | `TC-WF-03` | `06-workflow-editor.spec.ts` | 节点正向连线与反向成环拦截提示 |
| 工作流编排 | `TC-WF-04` | `06-workflow-editor.spec.ts` | 全局配置（绑定 Worker/工作区模式/参数）与实时 IR JSON 预览 |
| 工作流编排 | `TC-WF-05` | `06-workflow-editor.spec.ts` | 载入直接读取仓库 Spec 的 6 节点 AI 模板、自动排版、保存与发布校验 |
| 运行与历史 | `TC-RUN-01` | `07-runs-and-pagination.spec.ts` | 触发 `approval -> command` 流水线、人工审批通过与 STDOUT 展示 |
| 运行与历史 | `TC-RUN-02` | `07-runs-and-pagination.spec.ts` | 运行中人工取消（状态流转 `cancelled`） |
| 运行与历史 | `TC-RUN-03` | `07-runs-and-pagination.spec.ts` | 运行历史前端分页（`pageSize`/`pageNumber`、翻页、切换每页条数与筛选） |
