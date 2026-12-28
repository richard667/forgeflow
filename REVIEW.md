# Forgeflow 全仓代码评审与回归测试建议

**评审基线**　2026-12-28，`main` 的全部 4 个提交，截至 `8ed8274`。

**建议暂缓部署。** 新库安装会缺列，旧库升级会丢失 Agent，原地执行还可能删除仓库中已有的 Skill 文件。共 45 项评审记录，其中 P0 有 6 项，P1 有 31 项，P2 有 8 项。6 项 P0 均已在隔离环境复现。

| 阅读目标 | 位置 |
|---|---|
| 决定能否部署 | 第 1 节，R01–R06 |
| 排查运行结果和文件一致性 | 第 2–3 节，R07–R21 |
| 核对助手、编辑器和 API 行为 | 第 4–5 节，R22–R38 |
| 评估运维风险、核对历史提交与测试证据 | 第 6–7 节，R39–R45 |
| 安排修复与回归 | 第 8 节，分批验收清单 |

本次对照 [001–006 行为契约](docs/specs/README.md) 评审了 Server、Worker、HTTP 与认证、配置和日志、服务与 SQL、模型及代理、前端、构建脚本、黑盒测试和 E2E。历史版本分别从 Git 导出。评审开始时的未提交内容随后成为第 4 个提交，已逐文件核对该提交的 191 个文件与评审副本一致。生成代码通过重新生成比对，前端产物通过重新构建比对。第三方依赖内部实现、真实云模型和真实部署环境不在验证范围内。

后文每项给出位置、影响和对应的回归断言。**实测**表示在临时数据库、临时工作区或本地模拟端点观察到，**静态**表示根据实现推导，**待定**表示需要先补充产品契约。优先级是本次评审建议，P0 阻断相关部署，P1 优先修复，P2 纳入下一轮。代码行号以 `8ed8274` 为准。

## 1. 会丢数据或执行错误任务的 P0 问题

### R01　正常迁移会撤销自己刚添加的列　· 实测 · 006 B1–B6

[迁移脚本](scripts/migrate.sh#L20) 将每个 SQL 文件整体交给 `psql -f`。[0008](dal/migrations/0008_assistant_workspace.sql#L7) 和 [0009](dal/migrations/0009_assistant_session_workspace.sql#L8) 同时包含 Up 和 Down。正向加列后立刻删列，脚本仍登记两次迁移成功。空库实测缺失 `assistants` 的 2 列和 `assistant_sessions` 的 3 列，助手创建返回 500，SQLSTATE 为 `42703`。这还会阻断工作流引用助手的测试。重跑脚本会跳过已登记的文件。

**修复与回归**　统一迁移格式，正向脚本只执行 Up。对已登记且缺列的库新增幂等修复迁移，不能只修改原文件。每个版本的变更与版本登记在同一事务提交。CI 分别用空库、已登记但缺列的库、已有正确字段和数据的库执行两遍正式迁移，核对 5 列、外键、原数据，再走创建助手、会话、对话和写 Spec。

### R02　升级删除旧 Agent，已发布模板和等待中的 Run 同时失效　· 实测 · 旧 004 B4/B5、新 003 B11

[0004](dal/migrations/0004_skills_workers_cli_agents.sql#L49) 直接删除并重建 `agents`。`37354f0` 的 `agent_ref` 指向模型档案，旧快照中已保存模型配置。新版本在 [chat 执行分支](service/run/chat.go#L197) 看到同名字段就要求 CLI Worker。

在旧版真实启动一个等待输入的 Run，再用新版原始迁移脚本升级，观察到以下结果。

| 检查 | 升级前 | 升级后 |
|---|---|---|
| 查询旧 Agent | 200 | 404，记录已删除 |
| 触发原 active 模板 | 201 | 400，找不到 CLI Agent |
| 已有 Run 继续对话 | 已在 `waiting_input` | 503，缺少绑定 Worker |

**修复与回归**　保留旧表并建立新旧标识映射。旧 LLM 档案可迁入助手，保留旧快照的解析分支，按定义版本区分两种引用。先让双读版本处理旧模板和未结束 Run，再考虑切换写入与清理。若明确所有环境皆可清空，也应单列重置操作并说明代价。当前旧版无法直接读取新版 Agent 表，直接回滚二进制无法找回被删数据。将上表三项放进跨版本升级测试，同时验证同名 key、已完成实例查询、未完成实例恢复和降级方案。

### R03　Skill 清理删除了仓库原有目录　· 实测 · 003 B12

[注入逻辑](pkg/workerclient/runner.go#L344) 对目录调用 `MkdirAll` 后，无条件把它记入 `CreatedPaths`。[清理逻辑](pkg/workerclient/runner.go#L391) 递归删除这些目录。临时仓库预置 `.agents/skills/demo/original.txt`，注入同名 Skill 后执行清理，原文件消失。`in_place` 下会直接影响用户仓库。现有单测验证了新建的 Skill 目录被清理以及已有的 `AGENTS.md` 得到恢复，未预置同名 Skill。

**修复与回归**　注入前预检冲突，优先使用独立副本，或逐文件记录原始内容、权限和新增项。清理只处理本次写入，支持中途失败及重复调用。在 [runner_test.go](pkg/workerclient/runner_test.go) 同时覆盖 `.claude`、`.agents` 的同名 Skill、已有脚本及无关文件。成功、CLI 失败、注入一半失败、取消之后均比较完整目录树。

### R04　异常退出后仍能领取已失败 Run 的任务　· 实测 · 002 B5/B14

[启动恢复](service/run/run.go#L262) 只处理 Run 和 StepRun。[领任务 SQL](dal/query/worker_task.sql#L15) 仅检查 Worker 和任务的 `queued` 状态。临时 Server 在任务入队后异常退出，重启后 Run 已为 `failed`，同一 Worker 仍领到了该 Run 的命令。正常 SIGTERM 的对照测试没有领到旧任务。构建或发布动作可能在页面已显示失败后继续发生。

**修复与回归**　启动时在同一事务内处理孤儿 Run、步骤和关联任务，领取时校验 Run、StepRun 和修订仍有效，恢复失败时禁止开始领取新任务。分开测试正常关停与异常退出，分别覆盖 queued、已领取、等待审批、等待输入。旧任务不可领取，旧执行结果不可推进状态，正常等待节点仍可恢复。

### R05　删除 Worker 后，已发布的远程命令会改在 Server 本机执行　· 实测 · 001 B9、002 B14、004 B4

[0006 外键](dal/migrations/0006_workflow_worker_dispatch.sql#L3) 使用 `ON DELETE SET NULL`，任务还会级联删除。[命令执行器](service/run/command.go#L55) 把没有 Worker 的 Run 交给本地 shell。实测先用远端节点发布纯 command 工作流，删除节点后模板的 `worker_id` 消失，再触发仍成功执行了测试命令。另一个实测中，已吊销的节点仍能接受新 Run，进入 `running`，却无法正常领取。固定绑定的 Agent 也可能失去节点。

**修复与回归**　显式区分“本来就选本机”和“原绑定已失效”。有引用时阻止删除，或使用保留标识的禁用状态。吊销、删除时同步处理排队及在途任务。测试纯 command、CLI Agent、等待审批后继续、已有排队任务四条路径，断言不会改在其他机器执行，且不会无限等待。

### R06　同一目录可以同时启动多个原地 Run　· 实测 · 002 B15

[创建 Run](service/run/run.go#L365) 先查数量，稍后才开启插入事务。[计数 SQL](dal/query/run.sql#L24) 与数据库索引都不能保证互斥。10 个同步起跑的请求中，实测 2 个返回 201、8 个返回 409。两个 Run 都可写同一目录。已有黑盒测试是在第一次创建成功后才发第二个请求。

**修复与回归**　对同一 Worker 的规范化工作区标识建立只覆盖非终态 `in_place` Run 的部分唯一索引，将冲突映射为 409。增加并发起跑屏障，跨两个模板共用同一目录，断言仅一个 201，其余为 409，数据库也只有一条活跃记录。覆盖等待输入、等待审批、终态释放、目录别名、不同 Worker 与隔离模式可并行。

## 2. 执行状态、重试和人工门禁

下表中的每一项建议直接扩展 [Spec 002 黑盒测试](conformance/spec002_workflow_execution/workflow_execution_test.go) 或 [Spec 003 黑盒测试](conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go)。模拟 Worker 上报结果时同时读取 Run、步骤、日志与下游行为，避免只检查 HTTP 200。

### R07　取消与成功回写相互覆盖　· P1 · 实测 · 002 B5/B12、003 B4/E4

[同步对话](service/run/chat.go#L138) 用请求上下文调用模型，[取消](service/run/run.go#L793) 只取消执行控制器，模型返回后又用[无状态前置条件的 SQL](dal/query/run.sql#L94) 写步骤。实测暂停第二轮模型响应，取消返回 200 后再放行模型，发送接口仍返回 200，Run 为 `cancelled`，步骤回到 `waiting_input`，历史由 1 条增至 3 条。审批和调度末尾的 [Run 更新](dal/query/run.sql#L37) 也缺少终态保护。

**修复与回归**　同步调用同时受 Run 取消和 HTTP 取消约束。提交消息、审批、步骤、Run 时在事务内检查期望状态和 revision，更新失败则回滚。测试用同步信号控制模型返回顺序，取消后不得产生新消息、产物或下游任务。两个审批请求、审批与取消、完成与取消并发时只允许一种合法结果。

### R08　评审打回后旧分支覆盖新修订　· P1 · 实测 · 003 B8

[打回处理](service/run/agent.go#L524) 重置所有后代，旧分支仍在运行。[完成回写](service/run/run.go#L1189) 不校验修订。实测 chat 定稿后并行启动评审和慢命令，评审拒绝，慢命令先被重置为 `revision=2, pending`，随后被第一版结果覆盖成 `revision=1, succeeded`。第二版可能跳过本该重跑的步骤。

**修复与回归**　将每次执行绑定到 `run_id + step_key + revision + attempt`。切换修订时取消过期任务，过期完成只能留在历史日志中。让第一版慢分支分别在第二版确认前后返回，断言新版本只使用自己的产物，重新执行一次，旧日志仍能查到。

### R09　打回失败时可能放行或卡住　· P1 · 静态 · 003 B8/E6

[Agent 执行](service/run/agent.go#L312) 先把结果设为成功，再附加打回动作。[handlePushBack](service/run/agent.go#L458) 在重置事务之外写反馈、调用追问模型，出错返回 false。[finishStep](service/run/run.go#L1134) 可能继续按成功落库。外层仅有 15 秒，内部追问超时设置为 30 秒，慢响应还会耗尽重置事务的上下文。自动追问路径只查 `def.Models`，仅配置 `assistant_ref` 或 `agent_ref` 的节点不会走对应的追问路径。

**修复与回归**　把拒绝和成功分为独立结果。反馈、修订递增和下游重置同事务完成，追问使用独立的时间预算。模拟追问超时、反馈写入失败、重置事务失败和两个评审同时拒绝，断言拒绝不会解锁发布，失败可恢复，反馈不重复。覆盖三种模型来源。

### R10　取消任务或非零退出码仍可令 Run 成功　· P1 · 实测 · 002 B5/B6/B10/B14

[命令分支](service/run/command.go#L73) 信任 Worker 的 status，[聚合逻辑](service/run/run.go#L1012) 漏掉 cancelled 步骤。实测单节点任务上报 `cancelled`，Run 却为 `succeeded`。另一次上报 `succeeded` 且退出码为 5，Run 也成功。存在待执行下游时，取消的上游还可能令其一直不就绪。

**修复与回归**　明确 Worker 自行取消、Step 超时和用户取消的不同含义。成功命令必须满足退出码契约，矛盾载荷拒收或按失败处理。测试单节点、带下游、并行分支三种拓扑，覆盖非零退出码、缺失 status、取消和重复完成，不允许失败任务解锁下游。

### R11　多次重试的编号跳号，日志过滤不完整　· P1 · 实测及静态 · 002 B8/B10

[本机命令](service/run/command.go#L127) 和 [Harness](service/run/harness.go#L162) 用不断回写的 `ec.Attempt` 加累计循环下标。实测 command 设置 `retry.limit=2`，实际执行 3 次，最终编号 4。按修订查询第 1、2、3、4 次日志分别得到 200、200、404、200。另外 [GetStepLogs](service/run/run.go#L573) 接受单独的 attempt 参数却走了默认查询，返回最新记录。

**修复与回归**　循环前固定起始编号。对 limit 为 0、1、2、3 的情况分别验证耗尽及末次成功，逐条核对日志、退出码和最终 attempt。明确单传 attempt 是查当前修订还是返回 400，不能静默忽略。

### R12　审批输出未按声明提取，汇总失败仍显示成功　· P1 · 实测 · 002 B3/B6/B11

[审批处理](service/run/run.go#L721) 直接保存 approved 和 comment。[顶层汇总](service/run/run.go#L1210) 遇到渲染错误就返回原表达式。实测审批输出将 `$.approved` 命名为 `accepted`，审批通过后 Run 成功，但 verdict 是字符串 `${steps.gate.outputs.accepted}`。

**修复与回归**　审批沿用统一提取规则。顶层必需输出无法解析时保留具体错误并阻止成功。断言别名可供下游与顶层引用，缺失字段不会被当作正常文本返回。

### R13　后续需求变更后仍可能定稿旧草案　· P1 · 实测 · 003 B4/B5

[查询草案](dal/query/run.sql#L209) 先过滤掉没有草案的轮次再取最新行。[定稿服务](service/run/chat.go#L373) 因此会跳过全历史汇总。实测首轮产生草案，下一轮补充要求后模型明确返回 `ready_to_complete=false`，空请求确认仍写入第一轮旧稿。

**修复与回归**　先获取当前修订最新一轮 AI 回复，再看是否带草案。增加“先有草案、再变更、无新草案、确认”的三轮场景，检查最终文件包含新增要求。人工 `spec_content` 仍应优先，汇总失败后应能重试。

### R14　内置 AI 模板没有消费评审拒绝结果　· P1 · 静态，门禁语义待定

[六节点模板](web/src/utils/graph.ts#L466) 提取 `approved` 和 `comments`，两个设计节点仅依赖评审步骤技术成功。按[当前执行规则](service/run/agent.go#L320)，没有 `on_reject` 的合法 JSON 即使为否决也会继续设计、编码和部署。该模板从仓库文件开始，没有可供现有打回机制使用的上游 chat。

**修复与回归**　若评审承担门禁，先在 Spec 003 定义文件型评审拒绝后的失败或等待人工处理策略。若只提供建议，在模板中明确提示。补一条真正运行内置模板的测试，模拟批准、拒绝、缺失布尔值、错误类型，记录部署替身的调用次数。现有 [TC-WF-05](web/e2e/06-workflow-editor.spec.ts#L125) 只验证发布成功。

## 3. Worker、文件和模型代理

### R15　执行目录与产物目录不一致　· P1 · 实测 · 002 B3/B9/B14/B15、003 B5/B7

[Run 创建](service/run/run.go#L400) 用同一字段表示仓库源目录和服务端产物目录。[Worker](pkg/workerclient/runner.go#L248) 将代码复制到按 Run 隔离的目录，但 [command](pkg/workerclient/runner.go#L319) 不回传声明文件。[Server](service/run/command.go#L93) 却在源目录校验。内置 Worker 在隔离副本中成功写出 `result.txt`，实测文件存在，Run 仍报必需产物不存在。如果原目录存在同名旧文件，还可能把旧产物当成新结果。

反方向也有问题。[定稿](service/run/chat.go#L456) 在 Server 写文件，Worker 的已有副本或另一台机器无法自动看到它。[回传文件](service/run/worker_dispatch.go#L352) 则可能把隔离副本的内容写回原目录，并且忽略写入失败。[Harness](service/run/harness.go#L48) 只在同时绑定 CLI Agent 时派发，模板仅选 Worker 和 provider 时仍在 Server 执行。

**修复与回归**　分开源仓库、执行副本和每次 Run 的归档目录。明确哪些节点在哪台机器读写，传输声明的输入和输出，在校验与落盘完成后确认成功。测试两端使用不同临时根目录，覆盖空目录、同名旧文件、两次并发运行、先创建副本再确认 Spec、上传失败。下载必须得到本次内容，源仓库保持不变。至少有一条用例运行真实 Runner，不能只模拟 complete。

### R16　任务结果可能已入库，但调度器永久等待　· P1 · 静态 · 002 B14

[派发](service/run/worker_dispatch.go#L162) 先插入可领取记录，再注册内存等待通道。快速任务可能在两者之间完成，通知没有接收者。Worker [上报失败只记日志](pkg/workerclient/runner.go#L200)，没有补偿。未配 timeout 时，后台步骤也没有到期检查。节点失联、HTTP 回包丢失或完成后文件落盘中断都可能使两侧状态分叉。

**修复与回归**　以 PostgreSQL 中的任务和结果为准，内存通道只负责唤醒。注册等待后复查状态，超时和失联时有确定的收敛策略，完成接口支持相同结果幂等重报。用同步屏障让 complete 比注册更早，分别模拟请求未送达、结果已提交但响应丢失、执行进程退出。每项均断言仅推进一次或明确失败。

### R17　迟到日志能覆盖最终记录　· P1 · 实测 · 002 B8/B14

[追加 SQL](dal/query/worker_task.sql#L33) 允许向终态任务继续写入，服务再用[当前步骤的修订和尝试号](service/run/worker_dispatch.go#L270) 覆盖日志。实测先完成并返回 `stdout=first` 和退出码，再上传 `late`，接口返回 200，日志变为 `late`，退出码也不再返回。重试或打回后还可能写到另一轮。

**修复与回归**　入队时记录 revision 和 attempt，分片按序去重，完成后冻结结果。测试乱序、重发、完成后迟到、跨修订迟到，检查日志、退出码、产物、结束时间和输出均不被重置。当前 Runner 在任务结束后才上传整段日志，若要求实时可见，应在任务尚未结束时查询首段日志。

### R18　换成 Worker 后丢失重试和降级行为　· P1 · 实测及静态 · 002 B10、003 B9/E3/E5

[command](service/run/command.go#L55)、[CLI Agent](service/run/agent.go#L42) 和 [Harness](service/run/harness.go#L48) 的派发分支均提前返回。实测配置两次重试，远程命令首轮失败就结束，attempt 为 1。Worker 载荷也不包含 Harness 的 fallback 候选。当前 [Runner](pkg/workerclient/runner.go#L126) 串行领取，Server 从入队即开始计时，第二个就绪步骤还没执行便可能超时。

**修复与回归**　统一尝试调度策略，明确排队与执行超时的边界。分别在本机与 Worker 运行“失败、失败、成功”、非法 JSON 后恢复、主 CLI 不可用后备成功的用例，核对次数、退避、历史与日志。另用长任务占满节点，确认等待中的短任务按定义处理。

### R19　Worker 超时不能及时结束进程组　· P1 · 实测 · 002 B12/E5、003 E7

[Worker command](pkg/workerclient/runner.go#L296) 和 [CLI](pkg/workerclient/runner.go#L600) 等 `cmd.Run()` 返回后才清理进程组。子进程持有输出管道时会拖延返回。临时单测将超时设为 200 毫秒，命令包含 2 秒子进程，约 2.01 秒后才返回 cancelled。本机 [runShellCommand](service/run/command.go#L233) 已有先取消进程组再等待的实现。另外 [Worker 入口](cmd/worker/main.go#L104) 收到退出信号即返回，未等待执行协程清理。

**修复与回归**　复用统一的进程生命周期处理，区分超时与主动取消。子进程持有 stdout 时触发超时、取消及 Worker 退出，断言进程组及时退出、临时注入已恢复且无后续写入。

### R20　CLI 输入、会话恢复与写入约束存在偏差　· P1 · 实测及静态 · 003 B7/B9/B12

| 路径 | 观察 | 建议与用例 |
|---|---|---|
| [输入拼接](pkg/workerclient/runner.go#L622) | 实测缺失必需输入时仍生成普通提示词，文件被静默略过。 | 启动 CLI 前检查全部文件，缺失时失败并指出相对路径。对比本机和 Worker 的行为。 |
| [会话复用](pkg/workerclient/runner.go#L452) 与 [CLI 返回值](pkg/workerclient/runner.go#L612) | 首轮返回传入的空 session ID，未解析新 ID。后续原生续聊分支通常进不去。 | 用假 CLI 首轮签发 ID，第二轮核对使用该 ID，恢复失败时检查完整历史只拼一次。 |
| [文件差异](pkg/workerclient/runner.go#L480) 与 [白名单](pkg/workerclient/runner.go#L766) | 仅在特定权限模式下检查，差异只遍历执行后的文件。删除未被记录，失败前已写入原地目录。 | 明确工作流约束与 Agent 权限谁更严格。测试只读、删除、改名、越界写入、CLI 非零退出，校验失败不把变更同步回仓库。 |
| [工作区缓存](pkg/workerclient/runner.go#L222) 与 [复制](pkg/workerclient/runner.go#L704) | 只按 run ID 缓存，复制到已有目录不清理过期文件。未见终态释放、worktree 移除或保留期限。 | 同一等待任务重启 Worker 后应保留有效工作成果。新运行不能混入旧文件。按归档保留策略回收目录、Git 登记和内存记录。 |

### R21　跨协议代理仅覆盖部分请求能力　· P1 · 静态 · 003 B9/B10

[Anthropic 转 OpenAI](pkg/proxy/proxy.go#L155) 和 [反向转换](pkg/proxy/proxy.go#L257) 主要映射文本消息、模型与少数采样参数，未转换工具定义、工具结果和流式事件。同协议转发也会[缓冲并限制响应体](pkg/proxy/proxy.go#L144)。纯文本模拟成功不足以确认 Coding CLI 能完成工具调用循环。

**修复与回归**　明确支持的协议子集，无法保真的请求应显式拒绝或实现对应转换。用本地协议替身跑“请求工具、返回工具调用、提交工具结果、继续生成”两种方向，并测试长响应、首个事件延迟和中途失败。确认错误码可用且日志不回显测试凭据。

## 4. AI 小助手与模型调用

本节合并了单独评审 Spec 006 时复现的 9 个场景。用例建议扩展 [006 黑盒](conformance/spec006_ai_assistant/ai_assistant_test.go)、[003 工作流](conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go#L623)、[LLM 单测](pkg/llm/llm_test.go) 和 [助手 E2E](web/e2e/05-assistants-and-streaming.spec.ts)。

### R22　流内异常被作为完整回答保存　· P1 · 实测 · 006 B5/E4

[OpenAI 兼容解析](pkg/llm/stream.go#L150) 跳过无法解析或没有 choices 的数据，[Anthropic 分支](pkg/llm/stream.go#L332) 忽略 error 事件。两条路径都可能将没有成功结束信号的普通 EOF 当作成功。[对话服务](service/assistant/assistant.go#L680) 随后保存两条消息，[接口](handler/assistant/assistant.go#L516) 发送 done。

| 补测输入 | 实测 | 建议断言 |
|---|---|---|
| 第一个 delta 后上游发错误帧 | done，历史增加 2 条 | 下游只发一次终止 error，不发 done |
| 仅半段正文后正常关闭连接，无完成标志 | done，历史增加 2 条 | 按协议判定未完成，历史不变 |
| Anthropic 仅发送错误事件 | done，历史增加 2 条 | 尚未向客户端输出时返回 503 或 504 |

**修复与回归**　按 provider 区分完成、错误、终止和非内容事件。E4 需写清响应头提交前的 HTTP 错误和首个事件发出后的 SSE 错误。两者均不持久化失败轮次。补测上游只发首段后等待客户端确认，证明没有缓存整段再回放。再验证仅用 Accept、仅用 body 开启流式时超时一致，当前 [middleware](middleware/middleware.go#L71) 只检查 Accept。

### R23　小助手配置快照没有锁定　· P1 · 实测 · 003 B11/B12

[引用解析](service/ir/ir.go#L994) 只在缺省时填入 system prompt，[真正调用模型](service/run/worker_dispatch.go#L409) 每次按 key 读最新配置。实测同一 Run 的两轮请求分别使用 v1 和 v2。更新技能、提示词或删除助手也可能改变在途行为。旧提示词与新提示词还可能被拼在同一次请求里。

**修复与回归**　锁定非敏感配置与有序 Skill 内容，凭据通过受控标识在调用时加载，单独约定轮换与删除语义。测试在等待输入时修改模型、端点、参数和技能，旧 Run 保持原配置，新 Run 使用新配置。检查快照、接口与日志均不含明文密钥。

### R24　凭据缺失和密钥轮换的行为不完整　· P1 · 实测及静态 · 006 B1/B3/E4

[ResolveAPIKey](pkg/llm/llm.go#L165) 在环境变量名也为空时返回成功。实测两种凭据都未提供，请求仍到达允许匿名的模拟端点，返回 200 并新增两条消息。另一个问题是 [配置默认值](config/config.go#L220) 在生产环境也把 JWT 签名密钥用作助手加密主密钥，未单独配置时轮换 JWT 会影响历史助手解密。

**修复与回归**　先明确免密模型是否允许。按当前 E4，在助手调用前检查有效凭据。补测密钥省略、空串、轮换、显式清空、环境变量兜底、主密钥轮换和重启。让模拟端点返回带虚构测试密钥的错误并核对日志、响应与数据库。生产配置应明确分开两类密钥与重加密流程。

### R25　会话更新和目录继承会改变写入目的地　· P1 · 实测 · 006 B4/B6

[更新 SQL](dal/query/assistant.sql#L97) 仅对 title 保留旧值，其余字段无条件覆盖。只传标题，实测 workspace_path 被清空，spec_dir 恢复成 `docs/specs`。[新建会话](service/assistant/assistant.go#L526) 又提前填入默认目录，导致[解析时](service/assistant/assistant.go#L760) 无法继承助手的自定义子目录。助手被配置为 `design/proposals`，无覆盖的会话实际写入 `docs/specs/design.md`。

**修复与回归**　区分缺省、显式清空和赋值，在最终解析时才填全局默认值。明确同时提供请求、会话、助手三层配置时的优先级。覆盖仅更新标题、仅改节点、无绑定、跨助手 session ID、GET 与 POST 的目录一致性，并验证实际文件内容。

### R26　网页可选择远程节点，Spec 仍读写 Server 本机　· P1 · 静态，目标语义待定 · 006 B6

[写入弹窗](web/src/pages/AssistantPage.tsx#L897) 可选择 Worker，但[目录解析](service/assistant/assistant.go#L745) 没有使用 WorkerID，列表和写入都调用本机文件系统。绑定保存失败后 [persistSessionWorkspace](web/src/pages/AssistantPage.tsx#L249) 只显示错误，[后续写入](web/src/pages/AssistantPage.tsx#L438) 仍继续。

**修复与回归**　若只支持服务端本机，应在界面和 API 明确限定。若支持远端，要由目标节点执行并返回结果，绑定失败后停止写入。使用两个独立根目录模拟同名仓库，验证只有目标目录发生变化。补测不存在的节点、目录只读、已有同名文件、覆盖确认及链接边界。

### R27　切换会话会显示其他会话的流式回答　· P1 · 实测 · 006 B4/B5

[历史请求](web/src/pages/AssistantPage.tsx#L232) 和[流式回调](web/src/pages/AssistantPage.tsx#L332) 共同写入页面级状态。实测 A 正在生成时切换至 B，B 历史接口返回空数组，界面仍显示 A 的正文。此次没有观察到数据库把 A 的消息写入 B。

**修复与回归**　以助手和会话 ID 隔离历史、增量、发送中状态和错误。暂停 A 的流，切至 B，再让 A 结束或失败，检查 B 的消息、输入框和待写入 Spec 内容不受影响。另测两次历史请求逆序返回。

### R28　改名丢失网页未展示的助手配置　· P1 · 实测 · 006 B3

[表单初始化](web/src/pages/AssistantPage.tsx#L473) 把除 anthropic 之外的协议改为 openai_compatible。[保存请求](web/src/pages/AssistantPage.tsx#L518) 没有保留部分字段。用 API 创建 huggingface 助手，仅在网页改名，实测协议改变，api_key_env 清空，temperature 与 max_tokens 消失。页面还[固定选择列表第一项](web/src/pages/AssistantPage.tsx#L195)，多助手环境中旧会话入口可能随新增助手而改变。

**修复与回归**　只提交已编辑的字段或原样保留未展示配置。用三类 provider 和多助手数据测试改名，再回读全部配置，并检查当前选中的助手和会话。明确网页是单助手还是可选多个助手。

## 5. 工作流 API、资源管理和前端编辑

| 编号与级别 | 问题和影响 | 修复与建议回归 |
|---|---|---|
| R29 · P2 · 实测 · 001 B3/B6/E3 | [请求校验](handler/workflow/workflow.go#L21) 在 TrimSpace 前检查长度，[服务](service/workflow/workflow.go#L118) 直接存裁剪值。全空格名称返回 201，持久化为空字符串。 | 创建和更新统一先裁剪再校验。测试空格、制表符、中文及长度边界，非法输入返回 400/100400，失败更新不改变版本。 |
| R30 · P1 · 实测 · 002 B2/B11 | [步骤 key](service/ir/ir.go#L216) 仅校验非空和唯一，路由和[引用解析](service/ir/ir.go#L17) 使用不同规则。实测带斜线、首尾有空格的审批 key 均可发布，按原键调用审批返回 404，Run 停留在等待态。 | 定义一致、可寻址的键语法，包括输出名。发布前拒绝不可用键，兼容历史有效键。测试发布、审批、查日志和引用完整往返。 |
| R31 · P1 · 实测 · 002 B2/E2 | [引用检查](service/ir/ir.go#L669) 遍历 with 和顶层 outputs，遗漏步骤自身的文件输出路径。引用不存在的 `ghost` 步骤仍可激活，执行完命令才报路径渲染失败。 | 将所有可模板化字段纳入统一检查。测试不存在、非上游、未声明输出、合法间接依赖。非法引用发布时即应返回 400，禁止先执行命令。 |
| R32 · P1 · 实测 · 001 B6、002 B1/B4 | [全局设置](web/src/components/GlobalSettingsModal.tsx#L46) 将所有参数转为字符串。仅打开、应用配置并保存后，`false` 变为字符串，`2` 变成 `"2"`，对象变 `"[object Object]"`，数组变成逗号拼接文本。 | 未编辑值保持原类型，复杂值用类型化控件或 JSON 编辑。创建带布尔、数值、数组、对象、null 的草稿，保存、刷新、触发后比对参数深相等。 |
| R33 · P1 · 静态 · 002 B4/B7 | [运行详情](web/src/pages/RunDetailPage.tsx#L128) 获取工作流最新定义，[构图时](web/src/pages/RunDetailPage.tsx#L181) 用它展示历史 Run。修改模板后，旧图节点与真实步骤会不一致。 | 返回该 Run 冻结的非敏感图数据。运行 v1 后发布删除或改名节点的 v2，旧运行页和日志仍只对应 v1。 |
| R34 · P1 · 静态 · 003 B5/B8 | [定稿面板](web/src/pages/RunDetailPage.tsx#L161) 取全部历史中最近的非空草案，页面只维护一份 draftSpec。切换 chat 或被打回后，[确认](web/src/pages/RunDetailPage.tsx#L215) 会把旧值当成人工指定内容提交。 | 按 Run、步骤、修订隔离输入，区分人工编辑和自动预填。测试两个并行 chat 互切、第一版打回第二版、逆序返回的历史请求。只在用户明确修改后传 spec_content。 |
| R35 · P1 · 静态 · 004 B5/B7 | [编辑 Agent](web/src/pages/AgentListPage.tsx#L165) 在原 CLI 不可用时自动选择其他 CLI。extra_args 先用空格连接再[按空白切分](web/src/pages/AgentListPage.tsx#L236)，单个带空格参数被拆散。 | 保留原绑定并要求明确选择替代项，参数用数组控件。让心跳移除原 CLI，再只改名，断言不会静默迁移节点、CLI 或更改参数边界。 |
| R36 · P2 · 实测及静态 · 005 B1/B3/E2 | [Skill 校验](service/skill/skill.go#L244) 只查完全重复。实测同时包含文件 `a` 和 `a/b` 仍返回 201，物化时 `a` 无法同时充当目录。`SKILL.md` 作为目录前缀也有类似问题。 | 在保存前检查路径树，覆盖相反输入顺序、规范化重复、保留文件前缀和多层合法目录。创建与更新均应避免保存无法物化的数据。 |
| R37 · P2 · 静态 · 005 B4、006 B1 | [网页预置](web/src/pages/SkillListPage.tsx#L9) 与[服务端内置](service/skill/builtin.go#L47) 各自定义 grill-me。服务端按 key 复用已有内容，导入顺序会改变默认指令。[批量导入](web/src/pages/SkillListPage.tsx#L192) 吞掉所有错误。 | 统一内置内容来源，明确用户能否覆盖。分别先导入、先建助手、删除再创建，验证注入正文。只忽略已知冲突，其他错误展示失败项。 |
| R38 · P2 · 静态 · 001 B6、002 B4 | [编辑器](web/src/pages/WorkflowEditorPage.tsx#L440) 按上一次保存的 active 状态允许触发，当前未保存的图不会一同提交。[更新 SQL](dal/query/workflow.sql#L27) 只自增版本，不检测旧版本覆盖。 | 展示将运行的已发布版本和未保存提示。考虑可选预期版本，先明确冲突契约。双标签页同时编辑时测试版本冲突，编辑后未保存直接运行应能识别实际版本。 |

## 6. 基础设施、性能与可重复验证

### R39　测试数据库隔离存在缺口　· P1 · 静态

[Go 测试框架](conformance/harness/harness.go#L118) 和 [E2E 重置工具](scripts/e2e_db_reset/main.go#L18) 将库名包含 test 视为可清表的充分条件。子进程又继承了父进程环境，[配置覆盖](config/config.go#L172) 可能令应用所连接的数据库与刚重置的数据库不同。此次测试显式隔离了连接配置。

**建议用例**　优先使用一次性库或专用 schema 和受限测试账号。分别给出相似库名、缺失 URL、不同环境变量，使用连接配置解析单测或隔离库验证，断言在第一条破坏性 SQL 和服务启动之前拒绝不一致的目标。不要在真实业务库做反例测试。

### R40　探针、启动恢复和密钥边界需要防回归　· P1 · 静态

- [全局限流](cmd/server/main.go#L65) 同时覆盖 Worker 长轮询、业务流量和健康探针。流量耗尽时健康检查也能收到 429。[恢复失败](cmd/server/main.go#L54) 只打印告警，[readiness](service/health/health.go#L24) 只做 Ping。建议将存活与业务流量隔开，明确初始化失败时的接单条件。测试低限流、数据库短暂不可用后恢复、启动恢复失败再重试。
- [本地 Harness](service/run/harness.go#L489) 有模型凭据隔离逻辑，Worker [command](pkg/workerclient/runner.go#L287) 和 [CLI](pkg/workerclient/runner.go#L594) 则继承整个进程环境，内置 Worker 与 Server 共进程。应区分 CLI 登录所需环境和平台服务配置。用虚构标记验证两条执行路径，平台数据库、JWT 与主密钥配置不应传给业务子进程。
- [JWT 解析](middleware/authn.go#L66) 接受 HMAC 方法族，签发端固定 HS256。建议明确允许算法和是否必须有过期时间。扩展 [001 E2](conformance/spec001_workflow_api/workflow_api_test.go#L92) 的过期、错误 issuer、缺失必要声明、无效签名用例。核对响应与结构化日志不包含完整令牌。

### R41　运行历史、列表查询和空闲轮询的成本会随规模增长　· P2 · 静态，未做压测

| 位置 | 风险 | 建议基准 |
|---|---|---|
| [Run 列表](service/run/run.go#L456) 和[历史页](web/src/pages/RunHistoryPage.tsx#L20) | 按 002 B13 全量返回并在浏览器过滤。按日均一万次执行估算，一个月约 30 万行。 | 用 1 万、10 万、30 万行测响应字节、首屏耗时和内存。先补兼容的游标接口契约，再迁移前端，保留过渡期。 |
| [Workflow 前端](web/src/api/client.ts#L117) | 连续读取至多 50 页，每页 100 条且含 definition，超过上限时静默截断。 | 模拟第 50 页仍有 next_cursor，确认能继续访问或明确提示。列表按需取页，详情按 ID 加载。 |
| [Agent 列表](service/agent/agent.go#L286) 和[助手列表](service/assistant/assistant.go#L415) | 逐项加载 Skill，Agent 还逐项查 Worker。查询次数随条数线性增加。 | 1、100、1000 条比较数据库往返和返回体，改用批量加载并保持原排序。 |
| [Worker 轮询](service/run/worker_dispatch.go#L234) | 每个空闲长轮询约每 400 毫秒尝试一次数据库领取。100 个一直等待的节点仅定时器理论上就约 250 次查询/秒。 | 测空闲查询量、连接池等待和入队到领取的分位延迟。利用已有通知，降低兜底轮询频率。 |
| [Worker 日志](pkg/workerclient/runner.go#L292) 和[追加 SQL](dal/query/worker_task.sql#L33) | 整段输出保存在内存，多次追加拼接旧文本，每次还返回完整行。 | 用长构建和分片日志测内存、数据库写入量及日志可读性。按任务序号存分片，并保留最终检索能力。 |

## 7. 历史版本对照与验证记录

### 7.1　按提交回看

每一版分别使用其自身迁移和独立 PostgreSQL 16 测试库。下列通过数按 Go 顶层测试函数统计，不重复计算子测试。一个函数可能覆盖多条契约。这些数字描述已有测试的执行结果，补充复现实验另计。

| 提交 | 该版主要内容 | 在该版观察到的结果 | 和当前版本的关系 |
|---|---|---|---|
| `0a9d5db` | 工作流 CRUD、游标、探针、认证框架 | 原始 checkout 缺 go.sum，默认测试在依赖解析阶段失败。仅在临时副本用 `-mod=mod` 补齐后 8/8 通过。 | 后续已提交依赖元数据，首版构建问题不再计入当前缺陷。名称先校验后裁剪的逻辑延续至 R29。 |
| `0409387` | DAG、状态持久化、审批、重试、对话、模型与 Harness | 原样 24/24 通过。 | R11 的累计重试编号和 R13 的历史草案选择可追溯至这一版。现有重试样例只重试一次，无法暴露第三次编号跳号。 |
| `37354f0` | 登录、运行历史、内嵌前端和 LLM Agent | 原样 29/29 通过。用该版再创建 Agent、模板和等待输入的 Run 作为升级样本。 | 旧 `agent_ref` 的含义影响 R02。参数字符串化、历史图和草案状态问题 R32–R34 已存在于此版。 |
| `8ed8274` | Worker、CLI Agent、Skill、助手、E2E | 按原始脚本新建库，48 个顶层测试有 41 个通过、7 个失败。临时库补加缺失字段后全套复跑 48/48 通过。 | 其中 6 项为 R01，另 1 项是 CLI 探测波动。复跑成功仅覆盖仓库已有用例，本文记录的补测问题仍存在。 |

**第 4 版验证细节**

- 首轮失败包含 `TestSpec003_B11_B12_DualModeAssistantAndCLIAgent`，以及 Spec 006 中除 E1 外的 5 个测试，均有缺列错误。仅在临时库执行 0008 和 0009 的正向部分用于对照，没有改项目迁移。
- `TestDiscoverCustomCLIAndHostInfo` 首轮约 5 秒后得到 `version=unknown`，单独重复 3 次及全套复跑均通过。根因未确认。[发现逻辑](pkg/discovery/discovery.go#L52) 会扫描宿主机 CLI，建议把探测目录与执行器做成可控输入，独立覆盖成功、不可执行、超时和取消。常规单测不应依赖开发机已安装的工具。
- 当前 `go vet ./...`、`golangci-lint run`、`make bin`、前端类型检查和打包通过。重新生成的 sqlc 目录与提交内容一致，前端构建产物比对一致。4 个版本的 `check_specs.sh` 均通过。
- 在具有正确表结构的隔离库上，现有 7 组 Playwright 测试共 27/27 通过。另行用临时测试验证隐藏配置保存、流中切换会话、参数类型往返均失败。真实外部 LLM、生产 CLI 登录态、真实远程机器与线上负载未测试。
- 补充验证使用临时副本、模拟 HTTP 模型、模拟 Worker 上报、真实内置 Worker、本机临时工作区，以及分别启动旧版和新版的升级实验。仅评审，未将这些临时测试写入项目，也未改业务代码、数据库脚本、规范或生成物。

### 7.2　现有测试为何会漏报

| 编号 | 已观察到的不足 | 建议 |
|---|---|---|
| R42 · P1 · 实测 | [TC-WF-02](web/e2e/06-workflow-editor.spec.ts#L34) 依赖 TC-WF-01 创建的工作流和其他模块的 Agent。在空 E2E 库单独选择 TC-WF-02，约 10 秒后因找不到预置工作流而失败。助手组也依赖前序名称与消息。 | 每条用例单独准备数据，复用 API fixture。把确实需要连续状态的流程放在同一个 test 内，用 test.step 拆段。验收每条可单跑、可重试、不同顺序结果一致。 |
| R43 · P2 · 静态 | [Worker 快捷创建](web/e2e/02-workers.spec.ts#L56) 和[画布 Agent 用例](web/e2e/06-workflow-editor.spec.ts#L43) 用条件分支绕过关键断言。[计划](web/e2e/TEST_PLAN.md) 写 25 条，实际 27 条。全局 fixture 也没有为每条页面测试自动执行横向溢出检查。 | 固定假 CLI 和节点，先断言前置项存在。单独覆盖无 CLI 的空状态。用 Playwright 列举结果维护清单，计划里声明的全局断言放入共享 fixture。 |
| R44 · P2 · 静态 | [Spec 校验](scripts/check_specs.sh#L71) 只搜索编号文本。[006 测试](conformance/spec006_ai_assistant/ai_assistant_test.go#L306) 等位置有仅为匹配编号而创建的空赋值。反向检查覆盖目录，不校验每个引用编号是否存在。 | 扩展对多编号测试名的识别，把编号放进实际执行的表驱动行或命名子测试。为脚本补“无断言仅占位”“不存在的编号”“失效链接”反例。通过映射校验不能证明全部行为已覆盖。 |
| R45 · P2 · 静态 | [Makefile](Makefile#L21) 的默认 `make test` 使用 `./...`，会执行必须连接数据库的 conformance。仓库指南把它列为纯单元测试入口。仓库内只见 PR 模板，未见 `.github/workflows` 的检查配置，外部 CI 是否存在未核实。 | 明确分层测试入口。无数据库的单测环境可直接运行单测，有独立数据库的阶段从空库执行正式迁移后跑黑盒，再单独跑升级和 E2E。不要为通过检查而静默跳过缺库的契约测试。 |

## 8. 建议补测顺序与验收标准

| 批次 | 添加到现有测试的位置 | 最小验收集合 |
|---|---|---|
| 第一批，部署前 | 迁移集成检查、[Spec 002](conformance/spec002_workflow_execution/workflow_execution_test.go)、[Worker 单测](pkg/workerclient/runner_test.go) | R01–R06。空库和旧库都能升级，原文件可恢复，失效节点不换机执行，重启无旧任务，同目录只允许一个原地 Run。 |
| 第二批，调度与交付 | [Spec 002](conformance/spec002_workflow_execution/workflow_execution_test.go)、[Spec 003](conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go)、[命令单测](service/run/command_test.go)、[代理单测](pkg/proxy/proxy_test.go) | R07–R21。用可控的模型、进程和 Worker 屏障制造取消、重启、晚回包和打回。断言数据库状态、下游调用次数、文件和日志一致。 |
| 第三批，资源与配置 | [001](conformance/spec001_workflow_api/workflow_api_test.go)、[004](conformance/spec004_agent_management/agent_management_test.go)、[005](conformance/spec005_skill_management/skill_management_test.go)、[006](conformance/spec006_ai_assistant/ai_assistant_test.go)、[前端 E2E](web/e2e) | R22–R38。覆盖错误流、配置继承、跨会话、工作流版本和表单无损往返。另测两个请求同时消费一个注册令牌仅一次成功，删除同一 Skill 后多个 Agent 和助手均解除关联，旧 Run 的已冻结内容仍可用。 |
| 第四批，持续验证 | [测试框架](conformance/harness/harness.go)、[E2E fixture](web/e2e/helpers/fixtures.ts)、[Makefile](Makefile)、[契约校验脚本](scripts/check_specs.sh) | R39–R45。验证库隔离、限流与探针、单跑和重跑，建立列表及轮询性能基线。 |

**建议先明确的契约**　[002 的 Scope](docs/specs/002-workflow-execution.md#L5) 仍把跨机 Worker 调度列在范围外，B14/B15 已经定义相关行为。[004](docs/specs/004-agent-management.md) 在同一编号下替换了旧 LLM Agent 语义。先标明替换与过渡边界，再写清取消任务如何映射到 Run、文件型评审拒绝如何处理、远端 Spec 写入目的地、SSE 开始后的错误语义，以及无凭据模型是否受支持。按 [实施指南](docs/specs/IMPLEMENTATION.md) 将每项确定的行为绑定到可单独识别的回归用例，先验证它在修复前失败。
