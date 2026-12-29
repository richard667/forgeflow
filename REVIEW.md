# Forgeflow 复审 · 待解决问题与回归用例

**建议暂缓部署。** 先处理任务领取、评审门禁、工作区隔离和升级问题。当前已确认存在评审结果不合法仍放行、旧产物被当成新结果、延迟启动恢复误伤新任务等情况。

**当前清单共 37 项**，原清单保留 24 项，本轮新增 13 项。按严重程度分为 6 项 P0、24 项 P1、7 项 P2。优先处理的 6 项都在隔离环境复现过。

| 阻断范围 | 编号 | 最小验收条件 |
|---|---|---|
| 未提交的任务调度改动 | R55 | 首次派发和重试的任务都能领取，任务与步骤的执行代次一致。 |
| 存量库升级和启动恢复 | R46、R48 | 历史冲突有可执行的处置方案，首次轮询不会终止本次启动后创建的任务。 |
| 自动评审门禁 | R51 | 无效的批准结论不能派发下游。 |
| 仓库和节点隔离 | R15、R26 | 副本内能读取定稿，源仓库不受污染，删除远程节点不能令写入转向本机。 |

复审范围为 `8ed8274` 之后的修复，已提交基线为 `1c25c98`。另检查工作区中的 0011 迁移与配套 SQL。只保留待解决项，沿用原编号，新增项从 R46 开始。编号缺口表示该条已从清单移除。**实测**来自隔离环境的复现，**静态**来自代码路径分析。P0 阻断相应部署，P1 优先修复，P2 为后续改进建议。每项均附可验收的测试条件。

## 一、优先处理

### R55 · P0 · 仅未提交快照 · 实测 · 002 B14　新任务写入第 0 版，Worker 无法领取

[0011 迁移](dal/migrations/0011_worker_task_revision_attempt.sql#L3) 为任务增加 revision 和 attempt。[入队 SQL](dal/query/worker_task.sql#L1) 显式写入这两个值，但[派发代码](service/run/worker_dispatch.go#L165) 未赋值。Go 的零值覆盖了数据库默认值。[领取条件](dal/query/worker_task.sql#L29) 又要求任务与步骤修订相等。

在含 0011 的独立副本中触发单步 command。数据库中任务为 `(0,0)`，步骤为 `(1,1)`。轮询返回 `task: null`，Run 和步骤均为 running。该问题只在上述工作区组合复现。

**修复与回归**　派发时显式传递当前执行的 revision 和 attempt，为无效编号增加约束。使用正式迁移后的空库，按 command、CLI Agent、Harness、chat_turn 分别覆盖首轮、重试和打回后的再次领取，核对任务、日志与步骤三者的编号。

### R46 · P0 · 实测 · 002 B15　上版遗留冲突会阻断整个 0010 迁移

[0010](dal/migrations/0010_p0_hardening.sql#L13) 在已有表直接创建唯一索引。旧版允许并发写入重复活跃记录。在 `8ed8274` 库中，同一 Worker 和目录预置一条等待审批、一条等待输入的原地 Run，再执行新版迁移，PostgreSQL 报唯一键重复。该版本登记数为 0，同一事务中的助手缺列修复也回滚。

**修复与回归**　升级前扫描冲突并列出 Run ID，明确保留或终止的运维决策，避免自动删除历史或随意放行两条流程。分别测试无冲突、重复活跃、仅历史终态、处置后重跑。最终核对索引、助手字段、版本登记和两条历史记录。

### R48 · P0 · 实测 · 001 B2、002 B5/B14　首次轮询把本次启动后创建的 Run 当成孤儿

[Server 初始化](cmd/server/main.go#L54) 恢复失败后继续接单。[恢复函数](service/run/run.go#L273) 会处理库内全部相关非终态数据，[补偿入口](service/run/worker_dispatch.go#L265) 在 Worker 首次 poll，[创建 Run](service/run/run.go#L359) 不等待恢复。

实测关闭内置 Worker，先启动服务再完成迁移。`/readyz` 返回 200，创建的新 Run 进入 running。第一次远程 poll 没有领到任务，Run 变为 failed，原因是 `interrupted by server restart`。这期间没有第二次重启。

**修复与回归**　恢复结束前只开放存活探针与必要只读接口，或者用启动代次限定恢复范围。所有能发起或恢复执行的入口遵循同一条件。测试启动时库不可用、迁移稍后完成、首次 poll 迟到，保证新 Run 不会被清理，旧孤儿任务不可领取。

### R51 · P0 · 实测 · 003 B8/E5　打回型评审收到非布尔结论仍放行

[CLI 分支](service/run/agent.go#L188) 和 [LLM 分支](service/run/agent.go#L388) 在启用 `on_reject` 时，只有成功提取布尔值且值为 false 才打回。实测评审返回合法 JSON，`approved` 为字符串 `"false"`。评审被标为 succeeded，模拟 Worker 已领到下游 command。验证只检查派发，没有执行真实部署。

**修复与回归**　明确两种评审模式的最小输出结构。只有布尔 true 可以放行，布尔 false 进入拒绝处理，缺失、null、字符串及数字按照无效评审结果重试或失败。两种执行器都要检查下游领取次数为 0。

### R15 · P0 · 实测 · 002 B14/B15、003 B5/B7　混合流程的定稿写入源仓库，隔离副本拿不到文件

[Worker 创建并缓存副本](pkg/workerclient/runner.go#L224)，[Server 定稿](service/run/chat.go#L515) 仍向 `runRow.WorkspaceDir` 写入。[模型步骤](service/run/agent.go#L215) 也从该目录读输入。实测 `isolated_copy` 运行“命令先建副本 → chat 人工定稿 → 命令读 file.md”，源仓库出现 `file.md`，后一个命令报文件不存在，Run 失败。相反方向上，上传的文件在独立归档目录，服务端读输入时未优先取这份归档。

**修复与回归**　区分源仓库、执行副本和归档目录，明确跨端产物传输及版本。让两端使用不同临时目录，分别验证 Server → Worker、Worker → Server 和两次同路径并行运行。断言内容逐字节一致，源目录没有新增或更改文件。

### R26 · P0 · 实测 · 004 B4、006 B4/B6　删除节点会把远程会话的写入目标改为本机

[引用计数](dal/query/worker.sql#L87) 不包含助手会话。[会话外键](dal/migrations/0009_assistant_session_workspace.sql#L4) 删除时置空 worker_id，[目录解析](service/assistant/assistant.go#L807) 只在 ID 还存在时拒绝远程节点。实测同一会话写 Spec 先返回 400，删除节点返回 200，再次原样写入返回 200，文件落在 Server 的临时本地目录。

另外，[写入弹窗](web/src/pages/AssistantPage.tsx#L946) 仍可选远程，未创建会话时[提交路径](web/src/pages/AssistantPage.tsx#L467) 没有传递节点身份。初始节点还可能来自列表第一项。

**修复与回归**　阻止删除仍被会话引用的节点，或明确标记绑定失效并要求重新选择。会话栏与弹窗统一可选节点。覆盖节点删除、无会话、远端排首、同名目录、绑定失败五种情况，断言未明确选择本机时本地文件不变。

## 二、升级兼容、状态机与工作区

### R02 · P1 · 实测 · 旧 004 B4/B5、新 003 B11　旧 LLM 引用依赖同名查找，升级语义不稳定

[0005 数据迁移](dal/migrations/0005_assistants.sql#L55) 按 key 复制部分字段，[运行时](service/ir/ir.go#L1078) 先查询 CLI Agent，找不到才在无 Worker 时尝试同名助手。没有区分旧模板和新模板，也没有迁移原角色和默认输出格式。

- `37354f0` 中可调用本地免密端点的模板升级后，旧 Run 可继续对话，同一模板新触发的 Run 却因[助手凭据要求](service/run/worker_dispatch.go#L602)失败。
- 创建同 key 的 CLI Agent 后，原模板再次触发返回 400。反过来，新模板引用一个不存在的 CLI Agent，仅因某助手同名就能发布，实测返回 200。

**修复与回归**　使用显式版本或持久化迁移映射重写旧引用，保留旧模型覆盖、默认输出和凭据语义。若不再支持免密配置，应在升级前列出处置项。覆盖旧运行恢复、新运行、两种资源同名、旧版自定义模型和新模板拼错引用。

### R47 · P1 · 实测 · 002 B5、003 B4　新 key 规则阻塞旧等待实例

[新规则](service/ir/ir.go#L233) 同时用于新模板和[旧快照解析](service/run/chat.go#L662)。旧版创建 `_ask` 并进入 waiting_input，升级后给该步骤发消息返回 500，日志为 `invalid step key "_ask"`。原模板重新触发返回 400。新规则也影响已有输出键。

**修复与回归**　将新建校验与旧快照读取分开。若选择改名迁移，应同步更新依赖、输出引用、步骤记录和历史消息。对旧版可访问的下划线、长键、旧输出名做续聊、定稿和日志回读测试，新版仍应拒绝无法路由的键。

### R49 · P1 · 实测 · 001 B9、002 B15　远端路径被 Server 本机文件系统改写

[创建 Run](service/run/run.go#L397) 对所有 Worker 调用[本机路径解析](service/run/run.go#L1489)。在 Server 临时目录创建一个合法目录别名，用该路径绑定模拟远程节点。poll 收到的是 Server 上链接目标的绝对路径，原始远端路径丢失。两台机器的路径含义可能不同。

**修复与回归**　远端节点负责解析实际路径并返回稳定目录标识，调度器用该标识互斥。验证 Server 有同名链接而远端没有、两端链接目标不同、远端两个别名指向同一目录。

### R50 · P1 · 实测 · 002 B6、003 B8　一次打回取消了无关 Worker 分支

[打回事务](service/run/agent.go#L592) 按后代列表重置步骤，随后按整个 run_id 取消 Worker 任务。实测一个独立 command 与 chat 并行，Worker 已领取该命令。评审拒绝 chat 后，chat 进入第 2 版，独立命令仍是第 1 版却被置为 cancelled，任务状态接口也返回 cancelled。

**修复与回归**　只取消受影响步骤及其旧修订的任务。并行放置一条独立分支、一条依赖 chat 的分支，分别在排队和已领取时打回，独立分支必须继续且只执行一次。

### R05 · P1 · 实测及静态 · 004 B4　吊销只处理当时已存在的任务

已绑定 Worker 的 Run 等待人工审批时吊销节点，吊销和随后审批均返回 200。下游仍入队并进入 running，但[领取 SQL](dal/query/worker_task.sql#L25) 已排除 revoked 节点。未指定超时时，[派发等待](service/run/worker_dispatch.go#L165) 没有新的终止条件。另一个静态风险是运行中的 Worker 在吊销后查询状态只会得到 401，[本地取消逻辑](pkg/workerclient/runner.go#L193) 只识别成功响应中的 cancelled。

**修复与回归**　在同一事务中确认节点可用并入队。测试等待审批、等待输入、重试间隔、任务已领取四个时点吊销。要求后续不产生无法领取的任务，执行中的假进程能在有限时间内停止。删除检查也应与[删除事务](service/worker/worker.go#L490)同步，防止检查后新增引用。

### R07 · P1 · 静态 · 002 B5/B12　部分状态更新仍可覆盖取消或新修订

[调度](service/run/run.go#L1021)、[本地 Agent 重试](service/run/agent.go#L278)、[Harness 重试](service/run/harness.go#L223) 和[达到修订上限](service/run/agent.go#L518) 仍有不带预期状态与修订的更新。确认步骤还会在[提交状态前写出最终文件](service/run/chat.go#L525)。在最后检查和写入之间完成取消时，状态保护无法撤销已发生的文件操作。

**修复与回归**　用统一条件更新校验 Run、步骤原状态和执行代次，失败时退出后续处理。给调度、重试与文件发布增加可控屏障，交错取消和修订切换，检查终态、产物、下游调用次数及历史日志。

### R54 · P1 · 实测 · 002 E4　并发取消偶发返回 500

8 个请求同时取消同一等待审批的 Run，实测 1 个 200、6 个 409、1 个 500。日志为 `update cancelled run state: no rows in result set`。[取消事务](service/run/run.go#L878) 没有把终态条件更新未命中映射为业务冲突。

**修复与回归**　先锁定并检查 Run，或将条件更新未命中按真实状态映射成 409/100409。并发取消及取消对完成两组测试均应只有一个合法终态，不应出现 500。

### R09 · P1 · 静态 · 003 B8　自动追问没有覆盖 CLI 对话，晚到追问也缺少状态保护

[打回后的追问](service/run/agent.go#L624) 走模型解析，纯 CLI chat 没有 model_ref 或 assistant_ref，无法派发追问。该调用使用独立后台上下文，写消息前未再次确认修订和等待状态。用户已经取消、确认或开始新一轮时，迟到内容可能仍被追加。

**修复与回归**　复用 chat 的模型和 CLI 路由，追问与 Run 取消关联。模拟慢追问与立即续聊、取消、再次定稿交错，确认反馈只保留一次，过期追问不写入新一轮。

### R10 · P1 · 实测 · 002 B5/B12/B14　取消后遗留 pending，部分执行器仍接受矛盾结果

单个 Worker 命令自报 cancelled 后，Run 已取消，下游仍为 pending。[状态汇总](service/run/run.go#L1132) 没有同步终结其他未完成步骤。[CLI chat](service/run/chat.go#L94) 还只检查 status。模拟上报 succeeded 和退出码 7，节点仍进入 waiting_input 并接受失败输出。另有[空 status 默认成功](service/run/worker_dispatch.go#L371)的分支。

**修复与回归**　明确用户取消、节点取消和超时语义，统一验证 complete 的必填字段、退出码和状态。用 command、chat 首轮与续聊、agent、harness 跑同一组异常载荷，检查终态 Run 不含未结束步骤，失败输出不能成为有效回答。

## 三、任务结果、归档与模型调用

### R52 · P1 · 实测 · 002 B3/B9/B14　失败的产物上传仍会留下半成品

[完成接口](service/run/worker_dispatch.go#L415) 逐个写最终路径，之后才进入数据库事务。实测同时上传文件 `doc` 和 `doc/child`，后者写入失败，HTTP 500，任务仍可重报，但归档里已有 `doc`。重报成功后第一批的半成品仍可能被读取。相同 status 的重复请求只按状态判断，无法发现正文或产物不同。

**修复与回归**　先检查路径树冲突，在独立暂存目录写完整批次，再按执行代次发布。测试路径前缀冲突、第二个文件失败、取消与上传交错、不同内容并发重报。失败批次不能出现在下载接口中，最终文件与获胜结果必须一致。

### R53 · P1 · 实测 · 002 B3/B10　第二次尝试沿用了失败尝试的文件

[归档根目录](service/run/worker_dispatch.go#L521) 只按 Run 区分，[提取输出](service/run/command.go#L190) 只检查文件存在。第一次完成上报 failed 并携带 `result.txt`，第二次上报成功却不带文件，最终 Run 仍成功并发布第一次的路径。不同修订或不同步骤写同名文件时也存在歧义。

**修复与回归**　为每个任务及尝试记录产物清单，必需输出按本次执行结果校验。分别测试重试、打回和并行步骤同名输出，断言历史文件可以追溯，但不能替代当前输出。

### R17 · P1 · 实测 · 002 B8/B14　远程重试日志写到了上一次尝试

在 `1c25c98` 上让 CLI Agent 第一次失败输出 `old try`，第二次先追加 `new try` 再成功。[追加日志](service/run/worker_dispatch.go#L331) 读取步骤当前编号，[远程重试](service/run/agent.go#L84) 未先同步该编号。按 attempt 1、2 分别查询，两次都返回 `new try`。0011 工作区的入队问题见 R55。

**修复与回归**　任务创建时固定执行代次，日志读取任务自身的编号，并保护最终记录。模拟两次执行分片交错、重试后第一轮迟到、打回后旧日志到达，逐条核对内容、退出码及时间。

### R16 · P1 · 静态 · 002 B14　节点失联后仍可能永久等待

[等待循环](service/run/worker_dispatch.go#L190) 能发现数据库已进入终态的任务，但未配置 timeout 时，没有处理永远停留在 queued 或 running 的任务。[Worker 重报](pkg/workerclient/runner.go#L1007) 连续失败后仅记日志。节点崩溃、领取响应丢失、上报始终失败，都可能令 Run 长期占用原地目录。

**修复与回归**　定义领取与执行的最长等待时间、失联判定及人工恢复方式。模拟领取后进程退出、丢失响应、连续 5xx，检查任务有限时间内收敛，非幂等命令不自动重复执行。

### R18 · P1 · 静态 · 002 B14、003 B9　远端 Harness 降级与排队时间仍未定义清楚

[Harness 派发](service/run/harness.go#L48) 要求存在 Agent，只有 Worker 和 provider 时仍在 Server 本机执行。绑定 Agent 后的载荷未带 fallback 列表。[Worker](pkg/workerclient/runner.go#L127) 串行领取，Server 从入队开始计算超时，后一个就绪步骤可能未领取就到期。

**修复与回归**　约定每种组合的执行机器、支持的降级方式与超时起点。不支持的组合在发布时明确拒绝。用两个不同临时根目录、一条长任务和一个缺失的主 CLI 验证实际执行位置、候选顺序和排队耗时。

### R20 · P1 · 静态 · 003 B9/B12　原生续聊、失败写入和副本生命周期仍有缺口

- [CLI 调用](pkg/workerclient/runner.go#L872) 返回输入的 resumeSessionID，未提取首轮生成的 ID。用假 CLI 签发 ID，验证第二轮实际续接，失败后只拼接一次历史。
- [只读及写入检查](pkg/workerclient/runner.go#L786) 在 CLI 操作之后执行，失败没有还原原地修改；输出文件兜底还在检查之后。应使用暂存副本或限制实际写入。测试删除、修改、命令非零退出及超时，比较原目录文件和权限。
- [目录缓存](pkg/workerclient/runner.go#L224) 仅按 Run ID 记录，复制目标可能已有旧文件，未见终态回收。测试 Worker 重启、相同 run ID 对应不同服务端、worktree 回收和归档保留期限。

### R21 · P1 · 静态 · 003 B10　代理缓冲与多工具调用仍有边界问题

[同协议转发](pkg/proxy/proxy.go#L144) 读取最多 8 MiB，忽略读取错误，可能带着成功状态返回截断内容。跨协议转换时，[并行工具结果](pkg/proxy/proxy.go#L393) 被拆成多条用户消息，[混合内容](pkg/proxy/proxy.go#L226) 会先写文本再追加工具结果，顺序可能改变。

**修复与回归**　验证首段的交付时机、超限显式失败、上游中途断流，以及同一轮两个工具调用和返回值的 ID、分组与顺序。跨协议不支持的能力应写入契约。

### R56 · P1 · 静态 · 003 B11　冻结端点与实时凭据可能属于不同助手

[助手配置解析](service/run/worker_dispatch.go#L601) 从快照取模型和端点，却按可复用的 key 获取当前凭据。删除后用同 key 重建，旧 Run 可能使用新记录的凭据访问原端点。改变端点并轮换密钥时也缺少明确边界。

**修复与回归**　凭据绑定不可复用的资源 ID 和受控版本，明确同端点轮换与跨端点替换的区别。使用两个本机模拟端点及虚构凭据，覆盖同 key 重建和端点切换，断言凭据不会被发送给不匹配的目标，日志及快照保持脱敏。

## 四、前端、配置和兼容性

| 编号与级别 | 剩余问题与依据 | 建议回归 |
|---|---|---|
| R24 · P1 · 静态 | [生产默认值](config/config.go#L220) 在未指定独立主密钥时仍使用 JWT 签名密钥加密助手凭据。轮换 JWT 会影响旧数据解密。 | 明确独立主密钥和轮换策略。用虚构凭据跨重启验证只轮换 JWT、显式轮换主密钥和旧数据迁移。 |
| R25 · P1 · 静态 | API 有继承语义，但[网页](web/src/pages/AssistantPage.tsx#L241) 将缺省目录显示为 `docs/specs`，又在[新建会话](web/src/pages/AssistantPage.tsx#L292) 和写入时主动发送该值。助手自定义目录仍可能被覆盖。[服务](service/assistant/assistant.go#L553) 先读再整行写，两个局部更新可能互相覆盖。 | UI 区分继承与显式覆盖。设置助手目录 `design/proposals`，不编辑目录就新建会话并写入，检查磁盘位置。同步发起改名与改路径，检查两处修改都保留。 |
| R28 · P2 · 待定 | [助手页](web/src/pages/AssistantPage.tsx#L196) 始终选列表第一项。后端支持多个助手，新建或迁移后旧助手和会话可能没有入口。 | 明确产品是否限定单助手。至少用两个助手验证选择、刷新和删除后的会话归属。 |
| R34 · P1 · 静态 | [运行页](web/src/pages/RunDetailPage.tsx#L163) 的聊天历史和日志仍写入共享状态，没有检查请求返回时当前步骤；旧请求可能覆盖新选择。 | 先请求 A，再请求 B，让 A 最后返回。聊天记录、日志、草稿预览和提交目标必须始终属于 B。 |
| R35 · P2 · 实测 | [参数格式化与解析](web/src/pages/AgentListPage.tsx#L21) 不是互逆操作。直接执行页面函数，`C:\work\repo` 保存后变成 `C:workrepo`，换行变成字母 n。 | 未编辑时保留原数组，编辑时使用可逆格式。覆盖空格、反斜线、换行和引号，改名后逐项比较。 |
| R37 · P2 · 静态 | [导入预置 Skill](web/src/pages/SkillListPage.tsx#L205) 设置错误后立即调用 [loadSkills](web/src/pages/SkillListPage.tsx#L86) 清空错误。网页预置和[后端内置](service/skill/builtin.go#L48) 的 grill-me 正文仍不同。 | 一项 500、其余成功时，刷新列表后应保留失败明细。分别先导入和先创建助手，核对默认正文一致。 |
| R38 · P1 · 静态 | [弹窗](web/src/pages/WorkflowEditorPage.tsx#L782) 声明运行当前显示的版本，但[触发](web/src/pages/WorkflowEditorPage.tsx#L440) 没有传入预期版本。另一窗口发布新版后，Server 会读最新版。[更新 SQL](dal/query/workflow.sql#L27) 同样没有版本条件。 | 双窗口同时加载 v1，B 发布 v2 后 A 再触发或保存。若版本变化，要求确认实际版本或明确返回冲突，防止静默覆盖。 |
| R57 · P2 · 静态 | [Agent](service/agent/agent.go#L453)、[Skill](service/skill/skill.go#L247)、[助手](service/assistant/assistant.go#L1100) 和 [Worker](service/worker/worker.go#L184) 以 UTF-8 字节数校验 128 字符，工作流按字符数。43 个常用汉字就可能被拒绝。 | 明确统一单位。覆盖中英文混合、43 个汉字、128 和 129 个字符，在创建和更新上核对。 |
| R58 · P1 · 静态 | [助手请求超时](middleware/middleware.go#L67) 放宽到 5 分钟，[全局 HTTP 写超时](cmd/server/main.go#L89) 默认配置为 30 秒。只有流式分支清除写截止时间。慢速普通 JSON 回复可能已入库，客户端却收不到成功响应。 | 统一模型、请求与写入预算。用 1 秒写超时、2 秒模拟回复分别验证普通 JSON 与 SSE，避免客户端失败后重发造成双份历史。 |

## 五、测试可靠性与容量风险

### R42 · P1 · 实测　编辑器端到端测试仍依赖顺序，且会选中空白模板

本轮全量 Playwright 为 **26/27 通过**。失败的是 `TC-WF-04`，在不运行前置编辑器用例时也失败。期待的“自定义构建步骤”不存在，实际 JSON 含 `env_name=staging`，但 `steps=[]`。

[openCanvasWorkflow](web/e2e/06-workflow-editor.spec.ts#L3) 在异步列表加载前用 count 判空，可能重复创建同名空模板，再用 first 选择。即使没有竞态，空模板也不满足 [TC-WF-03](web/e2e/06-workflow-editor.spec.ts#L82) 的四节点要求和 [TC-WF-04](web/e2e/06-workflow-editor.spec.ts#L129) 的改名要求。[助手组](web/e2e/05-assistants-and-streaming.spec.ts#L68) 仍依赖前序数据。

**修复与回归**　每条用例通过 API 创建自己需要的确定性数据，校验响应后按返回 ID 打开。分别单跑、逆序运行、限速列表加载和全量运行，不能靠重复点击或额外等待修复。

| 编号与级别 | 风险 | 建议回归 |
|---|---|---|
| R39 · P1 · 静态 | [E2E 启动器](web/e2e/helpers/e2e-server.mjs#L68) 给重置工具传入 TEST_DATABASE_URL，应用子进程却继承父环境中的 FORGEFLOW_DB_DSN。[覆盖逻辑](config/config.go#L172) 可使二者连接不同库。 | 统一解析实际目标并剥离冲突变量。用两个一次性空库检查两端实际连接一致，不以真实业务库做反例。 |
| R41 · P2 · 静态 | [历史](service/run/run.go#L490) 仍全量返回，[工作流](web/src/api/client.ts#L117) 最多读取 50 页。[Agent](service/agent/agent.go#L286) 和[助手](service/assistant/assistant.go#L415) 列表仍逐项查关联。Runner 在[结束后](pkg/workerclient/runner.go#L201) 才发整段日志。 | 以 1 万至 30 万条历史测首屏、响应体与内存，验证第 51 页可访问。记录关联查询次数和长构建期间的首段日志时间。002 B13 规定全量返回，改变分页前先补兼容契约。 |
| R43 · P2 · 静态 | [Worker 快捷入口](web/e2e/02-workers.spec.ts#L56) 和[画布 Agent](web/e2e/06-workflow-editor.spec.ts#L52) 用条件分支跳过关键断言；[共享 fixture](web/e2e/helpers/fixtures.ts#L22) 未自动执行测试计划声明的全局横向溢出检查。 | 固定假 CLI 和 Agent，先断言前置资源存在，空状态另测。统一执行布局检查并验证负例能报错。 |
| R44 · P2 · 静态 | [校验脚本](scripts/check_specs.sh#L71) 搜索编号文本，[空赋值](conformance/spec006_ai_assistant/ai_assistant_test.go#L306) 也能通过。反向校验只覆盖目录。 | 识别多编号测试名和实际测试表，加入占位条目、失效路径、无效编号三种反例。 |

## 六、复审证据与验收顺序

- `5514660` 的构建、静态检查、生成物比对、`make test` 和 37 个顶层契约测试通过。27 个仓库 E2E 中 1 个失败，见 R42。另用临时用例验证了助手与编辑器边界。
- 复审过程中新增 `1c25c98`，对受影响路径补跑了 9 个定向 Go 测试，均通过。跨版升级使用 `37354f0` 建立等待中的实例，冲突迁移样本来自 `8ed8274`。文中标注实测的场景来自真实 Server、内置 Worker 或受控的 HTTP 模拟 Worker 和模型。未接入真实外部模型，未做生产压测。
- 0011 与相关 SQL 的未提交组合使用单独数据库验证。上述各版本测试成绩不能直接视为该组合的全量结果。仅更新本评审文档，临时复现代码没有加入仓库。
- 先验证第一节中的迁移、调度、文件隔离和门禁，再按 [002](conformance/spec002_workflow_execution/workflow_execution_test.go)、[003](conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go)、[004](conformance/spec004_agent_management/agent_management_test.go)、[006](conformance/spec006_ai_assistant/ai_assistant_test.go) 扩展现有黑盒用例。将旧引用迁移、任务取消、SSE 已输出后的错误、远端 Spec 读写和允许的步骤键写清楚，避免仅依赖实现推断契约。最后在同一待发布版本上从正式迁移开始重跑全部测试。
