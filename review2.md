# Forgeflow 全仓二次代码评审与修复指引（Review 2）

**评审基线**：2026-12-28，`main` 截至 `5514660`（覆盖 `983451b`、`dee588c`、`c929c20`、`5514660` 四次修复提交后的全仓状态）。

**基线检查结论**：`go build ./...`、`go vet ./...`、`golangci-lint run`（0 issues）、`sqlc generate` 新鲜度、`./scripts/check_specs.sh`、`web/dist` 同步性、`tsc --noEmit` 与全部非 conformance 单元测试（含 `-race`）均通过；架构分层严格满足 `handler -> service -> dal` 单向依赖。

但逐路径代码审计后，仍发现 **20 项明确问题**（**P0 共 4 项、P1 共 10 项、P2 共 6 项**），包含：
- 上一轮 [REVIEW.md](REVIEW.md)（R01–R45）中 **修复不完整或存在拼写/边界漏洞的项**；
- 修复 R23 时 **新引入的回归 Bug**；
- 此前未覆盖的 **新安全漏洞、并发死锁与超时截断缺陷**。

| 阅读/修复目标 | 位置 |
|---|---|
| 必须立即修复的阻断项（密钥泄漏、软链逃逸、死锁、产物竞态） | 第 1 节，F01–F04（P0） |
| 核心正确性、状态机竞态、Worker/Proxy 与前端缺陷 | 第 2 节，F05–F14（P1） |
| 性能瓶颈、边界校验与测试/CI 工程卫生 | 第 3 节，F15–F20（P2） |
| 上一轮 R01–R45 修复核验状态汇总 | 第 4 节 |
| 给执行修复的 AI 的分批清单与验收命令 | 第 5 节 |

---

## 1. P0 问题（安全漏洞 / 死锁 / 核心结果竞态）

### F01　平台核心敏感环境变量仍泄漏给业务子进程　· P0 · 关联 R40（修复不完整 + 拼写错误）

**位置**
- [pkg/workerclient/runner.go](pkg/workerclient/runner.go#L404-L415)（`sanitizeChildEnv`）
- [service/run/command.go](service/run/command.go#L41)（`commandExecutor.Execute`）
- [service/run/harness.go](service/run/harness.go#L492-L541)（`buildIsolatedHarnessEnv`）
- 对照配置注入源：[config/config.go](config/config.go#L171-L197)

**问题与影响**
1. `sanitizeChildEnv` 过滤的是 `FORGEFLOW_ASSISTANT_MASTER`，但 `config/config.go:188` 实际读取的变量名是 **`FORGEFLOW_MASTER_KEY`**（拼写错误导致主密钥未过滤）；同时遗漏了 **`FORGEFLOW_ADMIN_PASSWORD`** 与 **`FORGEFLOW_ADMIN_USER`**（`config/config.go:180`）。内置本地 Worker 与 Server 同进程，任何工作流命令或 CLI Agent 子进程执行 `env` 即可直接获取主密钥并解密全部 AI 小助手的 API Key，或窃取管理员密码。
2. 本地 `commandExecutor` 直接继承 `os.Environ()`，未过滤任何 `FORGEFLOW_*` 服务端敏感变量（DB DSN、JWT Secret、Master Key、Admin Password 全量暴露）。
3. 本地 `harnessExecutor` 的 `buildIsolatedHarnessEnv` 只剥离了工作流模型 API Key，同样未剥离平台服务端凭据（`FORGEFLOW_DB_DSN`、`FORGEFLOW_JWT_SECRET`、`FORGEFLOW_MASTER_KEY`、`FORGEFLOW_ADMIN_*`）。

**修复方案**
- 抽取统一的平台环境剥离函数（或在 `utils/` 中导出 `SanitizePlatformEnv(env []string) []string` 供 `service/run` 和 `pkg/workerclient` 复用），统一剥离以下前缀/精确名：
  - `FORGEFLOW_DB_`、`FORGEFLOW_DATABASE_`、`FORGEFLOW_JWT_`、`FORGEFLOW_MASTER_KEY`、`FORGEFLOW_ASSISTANT_MASTER`、`FORGEFLOW_ADMIN_`、`TEST_DATABASE_URL`；
  - 如有配置实例中的敏感值（如非空的 `MasterKey`、`JWTSecret`），也应禁止出现在任何环境变量值中。
- 在 `commandExecutor.Execute`、`harnessExecutor.buildIsolatedHarnessEnv`、`workerclient.runCommandTask`、`workerclient.invokeCLI` 全部强制调用该函数。

**回归测试**
- 扩展 [service/run/command_test.go](service/run/command_test.go) 与 [pkg/workerclient/runner_test.go](pkg/workerclient/runner_test.go)：在测试环境中设置虚构的 `FORGEFLOW_MASTER_KEY`、`FORGEFLOW_DB_DSN`、`FORGEFLOW_JWT_SECRET`、`FORGEFLOW_ADMIN_PASSWORD`，分别运行本地 `command`、本地 `harness`、Worker `command` 和 Worker CLI 任务并打印 `env`，断言输出中绝不包含任何上述变量名或值，同时保留常规开发变量（如 `PATH`、`HOME`）。

---

### F02　符号链接逃逸（Symlink Escape）导致服务端与 Worker 任意文件读写　· P0 · 新问题

**位置**
- [service/ir/ir.go](service/ir/ir.go#L803-L818)（`ResolveWorkspacePath`）
- [service/run/agent.go](service/run/agent.go#L203) & [L304](service/run/agent.go#L304)
- [service/run/chat.go](service/run/chat.go#L467)
- [service/run/harness.go](service/run/harness.go#L165)
- [service/run/worker_dispatch.go](service/run/worker_dispatch.go#L387)
- [service/assistant/assistant.go](service/assistant/assistant.go#L870-L954)（`ListSpecs` / `WriteSpec` / `resolveSafeSpecDir`）
- [pkg/workerclient/runner.go](pkg/workerclient/runner.go#L479)（`writeFileTracked`）、[L689-L694](pkg/workerclient/runner.go#L689-L694)、[L902-L933](pkg/workerclient/runner.go#L902-L933)（`copyDirClean`）

**问题与影响**
1. `ir.ResolveWorkspacePath` 注释声明“防止符号链接或路径穿越逃逸”，但实际仅做词法级的 `filepath.Clean` + `filepath.Rel`，**完全未调用 `filepath.EvalSymlinks`**（全仓仅 `ReadArtifact` 做了 `EvalSymlinks`）。
2. 当工作区包含指向外部的符号链接（如 `docs/secret.txt -> /etc/passwd` 或 `out -> /tmp/outside`）时：
   - `agentExecutor` / `harnessExecutor` 会读取宿主机敏感文件并发送给外部 LLM；
   - `ConfirmChatStep`、`agentExecutor`（`output_file`）、`CompleteWorkerTask`（上传产物）会通过软链向工作区外部写入任意文件。
3. `assistant.WriteSpec` / `ListSpecs` 同样缺少 `EvalSymlinks` 校验（且 `WriteSpec` 接受任意 `workspace_path` 写入 `.md`，建议同时校验符号链接并确认是否需支持可配置的允许目录白名单）。
4. Worker 的 `copyDirClean` 对非目录项直接调用 `os.ReadFile(path)`，既会跟随指向仓库外的软链把敏感文件复制到工作区，遇到断链还会直接让整个任务失败；`InjectAgentOverlay` 使用 `os.Stat` 同样跟随软链。

**修复方案**
- 在 `ir.ResolveWorkspacePath` 中（以及 `assistant.resolveSafeSpecDir` / `WriteSpec` 中）增加真实的符号链接边界校验：
  - 对 `workspaceDir` 解析真实路径（`EvalSymlinks`；若目录尚未存在则逐级向上找到已存在的祖先目录解析后再拼回剩余路径）；
  - 对目标路径（含父目录链）逐级检查 `os.Lstat` / `EvalSymlinks`，任何已存在的中间目录或目标文件本身若指向 `realRoot` 之外，必须拒绝并返回 `InvalidParam` 错误；写入时检查目标本身不得为符号链接（`Lstat` 检测 `ModeSymlink`）。
- 在 `pkg/workerclient/runner.go`：
  - `copyDirClean` 跳过符号链接（`d.Type()&os.ModeSymlink != 0` 直接 `return nil`，或仅保留安全相对软链）；
  - `InjectAgentOverlay` 的 `mkdirAllTracked` / `writeFileTracked` 使用 `os.Lstat` 并拒绝穿越 `WorkDir` 边界的软链；同时对 `sk.Key`、`f.Path`、`task.OutputFile` 做安全相对路径校验。

**回归测试**
- 在 [service/ir/ir_test.go](service/ir/ir_test.go) 新增单测：构造指向工作区外文件/目录的软链（包括目标存在、目标尚不存在但父目录是外部软链两种情况），断言 `ResolveWorkspacePath` 拒绝读写。
- 在 [pkg/workerclient/runner_test.go](pkg/workerclient/runner_test.go) 测试仓库内存在外部软链、断链、`.agents/skills/demo` 为外部软链时，`copyDirClean` 和 `InjectAgentOverlay` 均安全处理、不读写工作区外文件。
- 在 `service/assistant` 补测 `WriteSpec` 遇到 `spec_dir` 或目标 `.md` 为外部软链时返回 400。

---

### F03　评审打回（Push-Back）与并行步骤并发时触发永久死锁　· P0 · 关联 R08（遗留缺陷）

**位置**
- [service/run/run.go](service/run/run.go#L986)、[L1132-L1136](service/run/run.go#L1132-L1136)、[L1217-L1226](service/run/run.go#L1217-L1226)
- [service/run/agent.go](service/run/agent.go#L530-L601)（`handlePushBack`）

**问题与触发路径**
1. `chat` 定稿后并行启动 `review` 和慢节点 `slow_cmd`（`revision=1`），`ctrl.inFlight["slow_cmd"] = true`。
2. `review` 拒绝，`handlePushBack` 重置 `chat` 为 `waiting_input (rev=2)`、`slow_cmd` 为 `pending (rev=2)` 并取消 `worker_tasks`，但**未取消本地在途协程**，且 `ctrl.inFlight` 仅按 `step_key` 记 bool（没有按 `(step_key, revision)` 隔离）。
3. 用户在 `slow_cmd (rev=1)` 尚未结束前再次定稿 `chat (rev=2)`。
4. `dispatch` 扫描到 `slow_cmd (rev=2)` 为 `pending`，但因 `ctrl.inFlight["slow_cmd"] == true` 而跳过启动；`recomputeAndPersistRunState` 见 `hasPending == true` 保持 Run 为 `running`。
5. 待 `slow_cmd (rev=1)` 结束时，`finishStep` 执行 `UpdateStepRunStateIfActive` 因 DB `revision=2 != 1` 返回 `pgx.ErrNoRows`，直接 `return` 且**不再调用 `s.dispatch(runID)`**。
6. **结果**：`slow_cmd (rev=2)` 永远处于 `pending`，Run 永久卡死在 `running`。

**修复方案**
- 在 `runController` 中为每个在途步骤维护独立子上下文及 revision：`inFlight map[string]stepFlight{revision int32; cancel context.CancelFunc}`（或按 `step_key` 存当前运行项与 `cancel`）。
- `handlePushBack` 重置 `descKeys` 时，持有 `ctrl.mu` 立即调用被重置下游步骤的 `cancel()` 终止旧修订的本地进程/请求，并将其从 `inFlight` 摘除（注意 `launchStep` 的 `defer` 删除 `inFlight` 时仅当 `cur.revision == myRevision` 才删除，避免误删新修订的登记！）。
- 此外，即使旧修订协程返回后被 `UpdateStepRunStateIfActive` 判定为 stale，若发现 `ctrl.inFlight` 刚释放且 Run 未终态，也应安全触发一次 `s.dispatch(runID)` 兜底。

**回归测试**
- 在 [conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go](conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go) 或 `service/run` 单测中构造并行 `review + slow_cmd` 场景：在 `slow_cmd (rev=1)` 仍阻塞时触发 `review` 打回，随即立刻确认 `chat (rev=2)`，最后释放 `slow_cmd (rev=1)`；断言 `slow_cmd (rev=2)` 被真正启动并完成，最终 Run 进入 `succeeded` 且不会卡死。

---

### F04　`CompleteWorkerTask` 先提交 DB 成功再写产物文件，导致竞态误判失败与不可重试　· P0 · 关联 R15 / R16

**位置**
- [service/run/worker_dispatch.go](service/run/worker_dispatch.go#L349-L403)（`CompleteWorkerTask`）
- [service/run/worker_dispatch.go](service/run/worker_dispatch.go#L186-L232)（`dispatchWorkerTask` 的 `checkDBTerminal`）

**问题与影响**
1. **写盘与状态提交顺序倒置**：第 362 行先调用 `dal.Get().CompleteWorkerTask` 把 DB 中的 `worker_tasks.status` 改为 `succeeded`，第 379–400 行才把 `comp.Artifacts` 写入磁盘。在此窗口期内，`dispatchWorkerTask` 每秒运行的 `checkDBTerminal()` 一旦读到 `succeeded`，立即进入 `extractStepOutputs` 检查产物文件，触发“required artifact file not found”误判失败。
2. **写盘失败后状态不可逆**：若第 387–396 行路径校验或落盘出错，HTTP 返回错误，但 DB 行已经终态，Worker 重试 `CompleteWorkerTask` 会收到 `404`。
3. **流式日志丢失**：第 357 行在合并 `row.Stdout`/`row.Stderr` **之前**就将 `comp` 序列化存入 `worker_tasks.result`；当调度器走 `checkDBTerminal()` 兜底唤醒时，解出的 `comp` 不含之前通过 `AppendWorkerTaskLogs` 上传的日志。
4. **缺少幂等重报**：若 DB 已提交完成但 HTTP 回包因网络丢失，Worker 重试相同终态上报目前返回 `404` 而非幂等成功。

**修复方案**
1. 在 `CompleteWorkerTask` 中先查询任务行（`GetWorkerTaskByID`）：
   - 若任务已处于终态（`succeeded`/`failed`/`cancelled`），且上报状态与已存终态一致，视为幂等重报，直接 `notifyTaskWaiter`（使用 DB 已存的 `result`）并返回 `nil`（HTTP 200）；若终态冲突则返回 `409`。
   - 若任务仍处于 `queued`/`running`：**先校验并落盘所有 `comp.Artifacts`** 到目标目录（落盘成功后再更新 DB！）。
2. 将流式累计日志 `row.Stdout`/`row.Stderr` 合并到 `comp` 中，再将合并后的完整 `comp` 序列化为 `resBytes` 写入 `dal.Get().CompleteWorkerTask`（或在 SQL 中同时返回最新日志并回写完整 `result`）。
3. 确认 DB 提交成功后再调用 `s.notifyTaskWaiter(row.ID, comp)`。

**回归测试**
- 扩展 `service/run` 测试与 Spec 002 黑盒测试：
  1. 模拟 `CompleteWorkerTask` 携带非法产物路径返回 400 时，断言 `worker_tasks.status` 仍为 `running`，后续传合法载荷可成功完成。
  2. 模拟重复提交相同的 `CompleteWorkerTask` 请求，断言第二次也返回 HTTP 200 且步骤状态只推进一次。
  3. 模拟先调 `AppendWorkerTaskLogs` 再提交 `comp.Stdout == ""` 的 `CompleteWorkerTask`，并通过 DB 兜底路径读取 `worker_tasks.result`，断言流式日志完整保留。

---

## 2. P1 问题（功能回归、状态机竞态、Worker/Proxy 缺陷与前端问题）

### F05　R23 引入新回归：`chat` / `agent` 引用 `assistant_ref` 时系统提示词与所有 Skills 被重复发送两遍　· P1 · 关联 R23（回归）

**位置**
- [service/ir/ir.go](service/ir/ir.go#L1005-L1007)
- [service/run/chat.go](service/run/chat.go#L118)、[L278](service/run/chat.go#L278)
- [service/run/agent.go](service/run/agent.go#L614)
- [service/run/worker_dispatch.go](service/run/worker_dispatch.go#L416-L435)

**问题与原因**
- `ir.ResolveWorkflowBindings` 在冻结 `assistant_ref` 时，同时把完整的 `meta.SystemPrompt`（含 `ComposeSystemPrompt` 拼接的全部 Skills）写入了 `doc["assistants"][ref].SystemPrompt` 和步骤的 `with.system_prompt`。
- 运行时 `chat.go` 对 `cw.SystemPrompt` 拼接了 `+ chatFormatInstruction` 后作为 `stepSystemPrompt` 传入 `resolveLLMRequestForStep`。
- `resolveLLMRequestForStep` 判断 `override != strings.TrimSpace(frozen.SystemPrompt)` 恒为真，于是执行 `sysPrompt = frozen.SystemPrompt + "\n\n" + override` —— **把整个系统提示词 + 所有绑定 Skills 正文完整拼接了两次**（含模板变量的 `agent` 节点在渲染后同样会触发重复拼接）。
- 此外，`worker_dispatch.go:419` 静默吞掉了 `ResolveRuntimeConfig` 的错误；若小助手已被删除或主密钥解密失败，仅在 `frozen.APIKeyEnv` 为空时产生令人困惑的匿名调用或缺少凭据错误。

**修复方案**
- `ResolveWorkflowBindings` 在冻结 `doc["assistants"][ref]` 后，**不要再把 `meta.SystemPrompt` 拷贝进步骤的 `with.system_prompt`**（`with.system_prompt` 仅保留步骤自身显式填写的额外指令覆写；若需兼容旧快照中已拷贝的情况，在 `resolveLLMRequestForStep` 中检查 `strings.HasPrefix(override, strings.TrimSpace(frozen.SystemPrompt))`，若已包含前缀则直接取 `override` 而不重复前置）。
- `resolveLLMRequestForStep` 调用 `ResolveRuntimeConfig` 失败时：若是解密错误或 DB 错误直接返回错误；若小助手已被删除（`NotFound`）且 `frozen.APIKeyEnv != ""` 则回退使用冻结的 `APIKeyEnv`，否则明确返回 `assistant credentials unavailable`。
- 同时改用 `service.Get().Assistant`（或在 `runService` 中注入，兜底 `NewAssistantService()`）避免绕过单测 mock。

**回归测试**
- 在 [service/run/ai_helpers_test.go](service/run/ai_helpers_test.go) 或 Spec 003 测试中用 Mock LLM 断言：引用带 Skill 的 `assistant_ref` 执行 `chat` 首轮、续聊和打回追问时，`req.System` 中 Skill 标题与小助手基础系统提示词**仅出现一次**，且同时包含 `chatFormatInstruction` 与步骤自定义覆写（如有）。

---

### F06　取消、调度、审批、重试与打回仍存在多处无保护并发写回　· P1 · 关联 R07 / R09（修复不完整）

**位置**
- [service/run/run.go](service/run/run.go#L838-L888)（`CancelRun`）、[L959-L1045](service/run/run.go#L959-L1045)（`dispatch`）、[L740-L780](service/run/run.go#L740-L780)（`ApproveStep`）
- [service/run/agent.go](service/run/agent.go#L258)、[L511](service/run/agent.go#L511)、[L561-L643](service/run/agent.go#L561-L643)
- [service/run/harness.go](service/run/harness.go#L220)
- [service/run/chat.go](service/run/chat.go#L487-L504)

**问题**
1. **`CancelRun` 与 `dispatch` 竞态**：`CancelRun` 未获取 `ctrl.mu`，且 `dispatch` 第 959、1007、1025 行调用的是无终态检查的 `UpdateStepRunState`；并发取消时，`dispatch` 可能把刚被取消的步骤覆写回 `running`/`waiting_approval`/`skipped` 并启动新协程。
2. **重试与上限分支无终态保护**：`agent.go:258`、`agent.go:511`、`harness.go:220` 仍调用无保护的 `UpdateStepRunState`。
3. **`handlePushBack` 与 `CancelRun` 竞态**：`handlePushBack` 事务内锁的是 `succeeded` 状态的 `chat` 行，而 `CancelRun` 的 `CancelIncompleteStepRuns` 只改 `status IN (1,2,3,7)`，两者锁不同行；并发时可能让已 `cancelled` 的 Run 出现 `waiting_input` 步骤和 `pending` 下游。
4. **`handlePushBack` 自动追问阻塞调度、Turn 碰撞且漏 CLI Agent**：
   - 第 607–643 行在 `s.dispatch(runRow.ID)` 之前同步等 20 秒调模型，期间目标 chat 已变为 `waiting_input`，用户随时可发消息导致 `feedbackTurn + 1` 冲突/乱序；
   - 第 614 行仅调 `resolveLLMRequestForStep`，不支持 `agent_ref`（CLI Agent chat 打回无追问，R09 要求覆盖三种模型来源）。
5. **`ApproveStep` 与 `ConfirmChatStep` 非事务提交**：先 CAS 置 `running`，再单独写终态；若第二步遇瞬时 DB 错误，步骤永久卡死在 `running`（`ConfirmChatStep` 第 487–504 行报错时也未调用 `revertToWaiting`）。

**修复方案**
- 将 `dispatch`、`agent.go:258,511`、`harness.go:220` 中的步骤状态更新全部替换为带 Run 非终态与 revision 校验的 `UpdateStepRunStateIfActive`（返回 `pgx.ErrNoRows` 时立刻中止，绝不 `launchStep`）；`CancelRun` 执行 DB 事务前或后配合 `ctrl.mu` 序列化，或在 `workflow_runs` 行上加 `SELECT ... FOR UPDATE` 序列化 `CancelRun` 与 `handlePushBack`。
- `ApproveStep` 将 CAS + `UpdateStepRunStateIfActive` + `UpsertStepAttempt` 放入同一个 `dal.WithTx`。`ConfirmChatStep` 在最终 `UpdateStepRunStateIfActive` 出现非 `ErrNoRows` 错误时调用 `revertToWaiting()`。
- `handlePushBack` 的自动追问改为在 `dal.WithTx` 中动态查 `GetMaxChatTurn` 后再插入（并校验 Run 未终态且步骤仍为 `waiting_input`、`revision == newRev`），或者在 `dispatch` 先把 Run 切回 `waiting_input` 后再异步生成追问；同时支持 `isCLIAgentChat(targetDef.ChatWith)` 派发 Worker 生成追问。

**回归测试**
- 扩展 Spec 002 / Spec 003 测试：用并发屏障测试 `CancelRun` 与 `dispatch`/`ApproveStep`/`handlePushBack` 并发，断言取消后无任何步骤停留在 `running`/`waiting_approval`/`waiting_input`；补充 CLI Agent chat 节点被评审打回后产生追问或安全保留 `review_feedback` 的测试。

---

### F07　Worker CLI 执行器进程控制、超时误判为取消与 Session Resume 失效　· P1 · 关联 R19 / R20（未完全修复）

**位置**
- [pkg/workerclient/runner.go](pkg/workerclient/runner.go#L196-L201)（`executeAndReport`）、[L648-L650](pkg/workerclient/runner.go#L648-L650)（`runCLIAgentTask`）、[L740-L794](pkg/workerclient/runner.go#L740-L794)（`invokeCLI`）
- [cmd/server/main.go](cmd/server/main.go#L84)、[L115-L124](cmd/server/main.go#L115-L124)、[L169](cmd/server/main.go#L169)（内置 Worker 关闭）

**问题**
1. **`invokeCLI` 混用 `exec.CommandContext` 与 `runCmdWithProcessGroup`**：`CommandContext` 在 `ctx` 超时/取消时会直接向主进程发 `SIGKILL`，绕过进程组优雅终止且可能让 `waitCh` 先返回而遗留孤儿孙进程（对比 `runCommandTask` 正确使用了 `exec.Command`）。
2. **CLI 超时被误判为取消**：`runCLIAgentTask` 丢弃了 `runCmdWithProcessGroup` 返回的 `timedOut` 标志，仅用 `if ctx.Err() != nil` 返回 `Status: "cancelled"`。当配置了 `timeout_sec` 触发超时时，Server 端 `agentExecutor`/`harnessExecutor` 误以为被取消，直接跳过重试并把 Run 标为 `cancelled`。
3. **CLI Session Resume 仍是死代码**：`invokeCLI` 第 793 行仍直接返回入参 `resumeSessionID`（首轮必为空字符串），从未从 CLI 输出解析新签发的 session ID（如 Claude JSON 输出的 `session_id` 或约定标记），导致多轮 `chat_turn` 永远无法触发原生 `--resume`。
4. **退出上报使用已取消的 `parentCtx`**：`executeAndReport` 第 196–201 行在 Worker 收到 SIGTERM 后，用已取消的 `parentCtx` 调 `uploadLogs` 和 `reportCompletion`（白白重试 3 次全失败）。
5. **Server 优雅关闭未等待内置本地 Worker**：`cmd/server/main.go` 启动的 `startBuiltinLocalHeartbeat` 与 `runner.RunPollLoop(ctx)` 未纳入 `wg`，Server 退出时直接结束进程，可能中断正在进行的子进程清理与 Skill Overlay 还原。

**修复方案**
- `invokeCLI` 全部改用 `exec.Command`（去掉 `CommandContext`），统一交由 `runCmdWithProcessGroup(ctx, cmd)` 控制进程组，并把 `timedOut, cancelled` 透传回 `runCLIAgentTask`：超时返回 `Status: "failed", ErrorMessage: "CLI execution timed out"`，仅外部取消返回 `Status: "cancelled"`。
- 为 `invokeCLI` 实现会话 ID 捕获：例如对 `claude` 的 `chat_turn` 增加 `--output-format json` 解析 `{ "session_id", "result" }`（或解析标准 JSON/标记回退纯文本），将真实 `session_id` 返回并持久化到 `workflow_step_runs.cli_session_id`。
- `executeAndReport` 在上报日志和完成状态时使用独立的短超时上下文（如 `context.WithTimeout(context.Background(), 5*time.Second)`）。
- `cmd/server/main.go` 将内置 Worker 协程纳入 `wg`；在收到关闭信号时先取消内置 Worker 上下文并等待其收尾（在关闭 HTTP Server 之前或留出收尾窗口），确保子进程与工作区清理完毕再退出。

**回归测试**
- 扩展 [pkg/workerclient/runner_test.go](pkg/workerclient/runner_test.go)：
  - CLI 子进程 `sleep` 且持有 stdout 触发超时，断言在 ~200ms 内终止进程组并返回 `Status == "failed"`（非 `"cancelled"`）；
  - 假 CLI 首轮返回 JSON 带 `session_id: "sess-123"`，验证 `TaskCompletion.SessionID == "sess-123"`，第二轮调用收到 `--resume sess-123`，`--resume` 失败时回退历史拼接且仅拼接一次。

---

### F08　远程 Worker 执行的文件视图、Harness 派发与重试日志仍存在割裂　· P1 · 关联 R15 / R17 / R18 / R20

**位置**
- [service/run/chat.go](service/run/chat.go#L108-L120)、[L414](service/run/chat.go#L414)、[L467](service/run/chat.go#L467)
- [service/run/agent.go](service/run/agent.go#L85)、[L203](service/run/agent.go#L203)、[L304](service/run/agent.go#L304)
- [service/run/harness.go](service/run/harness.go#L47-L148)
- [service/run/run.go](service/run/run.go#L646-L652)
- [service/run/worker_dispatch.go](service/run/worker_dispatch.go#L279-L307)
- [pkg/workerclient/runner.go](pkg/workerclient/runner.go#L219-L280)、[L689-L694](pkg/workerclient/runner.go#L689-L694)、[L902-L933](pkg/workerclient/runner.go#L902-L933)、[L971-L978](pkg/workerclient/runner.go#L971-L978)

**问题**
1. **Server 与 Worker 产物目录不互通**：
   - 远程 `isolated_copy` Run 中，`ConfirmChatStep`（`chat.go:467`）和 LLM `agentExecutor`（`agent.go:203,304`）仍读写 `WorkspaceDir`（源仓库）而非 `runArtifactRoot`。结果既污染源仓库，又导致 LLM `agent` 读不到上游 Worker 上传到 `runArtifactRoot` 的产物，也导致下游 Worker 读不到 Server 刚写入的 Spec。
   - `ReadArtifact`（`run.go:646-652`）在归档目录缺少文件时回退读 Server `WorkspaceDir`，可能返回源仓库的旧同名文件。
2. **Harness 派发缺口与 Fallback 丢失**：
   - `harness.go:47` 仅在配置了 `agent_ref` 时才派发给 Worker；若模板绑定了 `worker_id` 且 Harness 仅配 `provider: claude`，仍错误地在 Server 本机执行。
   - 派发给 Worker 的 `WorkerTaskPayload` 仍不含 `hw.Fallback` 候选列表。
   - `chatExecutor` 的 CLI 分支无重试循环、`ConfirmChatStep` 的 CLI 分支漏传 `TimeoutSec`。
3. **重试日志覆写与跨修订污染**：
   - `agent.go:85`、`harness.go:75` 在远程重试（`retryIdx > 0`）时未更新 `workflow_step_runs.attempt`，导致 `AppendWorkerTaskLogs` 读到旧 `sr.Attempt` 并覆写第一次尝试的日志。
   - `worker_tasks` 表仍未记录 `revision` 与 `attempt`，迟到的旧修订/旧尝试任务调用 `AppendWorkerTaskLogs` 仍会覆盖当前修订的 `step_attempts` 记录。
4. **Worker 工作区清理、旧文件残留与 `readonly` 绕过**：
   - `copyDirClean` 不会先清空已存在的 `dst` 目录，重启或复跑同目录会残留旧文件；`runDirs` map、副本目录与 `git worktree` 从未在终态回收，持续泄漏磁盘与内存。
   - `runCLIAgentTask`（第 689–694 行）在 `readonly` 和 `write_paths` 校验之后，如果配置了 `task.OutputFile` 且未产生文件，仍会把 stdout 写入 `workDir`（违反 `readonly` 约束）。
   - `matchesWritePaths`（第 973 行）遇到空串或 `"/"` 时 `p == ""` 恒返回 `true`，放行整个工作区写入，且未对 `prefix` 做 `filepath.Clean`。

**修复方案**
- **统一文件流转契约**：
  - Server 侧节点（`ConfirmChatStep`、LLM `agentExecutor`）在 `hasWorker && workspaceMode != "in_place"` 时，写产物到 `runArtifactRoot`，读 `input_files` 优先从 `runArtifactRoot` 读再回退 `WorkspaceDir`（若需要远程 Worker 读取 Server 刚生成的 `input_files`，随 `WorkerTaskPayload` 一并下发 `InlineInputFiles` 或同步写入）。
  - `ReadArtifact` 对非 `in_place` 的 Worker Run 仅读 `runArtifactRoot`，不再回退读 Server 源仓库（避免误读陈旧文件）。
- **Harness / Chat 派发补齐**：模板绑定 `worker_id` 时，所有 `harness` 节点（无论是否使用 `agent_ref`）均派发至目标 Worker，并在 `WorkerTaskPayload` 中携带 `Fallback` 列表供 Worker 依次降级；补齐 `chatExecutor` CLI 重试和 `ConfirmChatStep` 的 `TimeoutSec`。
- **任务绑定 `(revision, attempt)`**：新增迁移为 `worker_tasks` 增加 `revision INT NOT NULL DEFAULT 1`、`attempt INT NOT NULL DEFAULT 1` 列（修改 SQL 后运行 `make gen`）；远程重试时同步更新 `workflow_step_runs.attempt`；`AppendWorkerTaskLogs` 直接使用 `row.Revision` / `row.Attempt` 写 `step_attempts`，并拒绝与当前步骤 revision 不匹配的过期任务。
- **Worker 清理与校验加固**：`copyDirClean` 复制前先清理目标目录（或用原子临时目录替换）；`readonly` 模式严禁向 `workDir` 写 `OutputFile`（仅将 stdout 作为内存产物回传 `Artifacts`）；`matchesWritePaths` 忽略非法空前缀并复用规范化路径前缀匹配；增加终态/定期清理过期 `runDirs` 与 `git worktree remove --force`。

**回归测试**
- 扩展 Spec 002/003 黑盒测试与 `runner_test.go`：
  - 验证远程 `isolated_copy` 下 `chat` 定稿 -> Worker `harness` -> `ReadArtifact` 完整链路，源仓库零污染且不误读旧文件；
  - 验证远程 `agent`/`harness` 多次重试后每轮 `attempt` 日志完整不互相覆写；
  - 验证 `readonly` Agent 配置 `output_file` 时工作区无新增文件，`write_paths: ["/"]` 不会放行所有写入。

---

### F09　HTTP 全局超时会强行截断非流式小助手与工作流同步 Chat 请求　· P1 · 新问题

**位置**
- [cmd/server/main.go](cmd/server/main.go#L90-L95)（`WriteTimeout: cfg.Server.WriteTimeout()`，默认 30s）
- [middleware/middleware.go](middleware/middleware.go#L67-L84)（`RequestTimeout`，默认 20s）
- [handler/assistant/assistant.go](handler/assistant/assistant.go#L462-L485)
- [handler/run/run.go](handler/run/run.go#L61-L63)

**问题**
- `middleware.Timeout` 仅对 `POST /api/v1/assistants/.../messages` 和 `Accept: text/event-stream` 放宽了 context 超时到 5 分钟：
  1. `handler/assistant/assistant.go` 仅在 `wantStream == true` 分支调用了 `rc.SetWriteDeadline(time.Time{})`，**`stream: false` 分支未放开 `WriteTimeout`**，推理超过 30 秒连接仍被 `http.Server` 强杀。
  2. 工作流的 `POST /api/v1/runs/:id/steps/:step_key/messages` 和 `POST /api/v1/runs/:id/steps/:step_key/confirm` 同步调用外部 LLM 或 Worker CLI，既受 20 秒 `RequestTimeout` 截断，又受 30 秒 `WriteTimeout` 截断，真实模型调用极易中途失败。

**修复方案**
- 在 `middleware.Timeout` 中同步放宽工作流同步 AI 交互路由（`POST /api/v1/runs/*/steps/*/messages` 与 `/confirm`）的超时上限（如至少 5 分钟）。
- 在 `handler/assistant/assistant.go` 的 `SendMessage` 入口（含非流式）以及 `handler/run/run.go` 的 `SendChatMessage` / `ConfirmChatStep` 中调用 `http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{})`（由 `ctx` 精确控制超时）。

**回归测试**
- 补充 handler/conformance 测试：配置较短 `request_timeout_sec=1, write_timeout_sec=1` 并让 Mock LLM 延迟 2 秒返回，验证非流式小助手对话和工作流 chat `messages`/`confirm` 均能正常完成而不被全局短超时切断。

---

### F10　`cancelled` 步骤导致下游永久残留 `pending`　· P1 · 关联 R10（遗留边角）

**位置**
- [service/run/run.go](service/run/run.go#L956-L978)

**问题**
- `dispatch` 步骤 1 仅把 `StepStatusFailed` 的后代节点置为 `StepStatusSkipped`，未处理 `StepStatusCancelled`。
- 若某上游步骤因 Worker 自报 `cancelled` 终结，且存在并行分支或下游节点，其后代永远保持 `pending`（即使 Run 最终进入 `cancelled` 或并行分支进入等待态）。

**修复方案**
- 将 `service/run/run.go:956` 的条件扩展为 `stStatus == consts.StepStatusFailed || stStatus == consts.StepStatusCancelled`，将受阻下游 `pending` 节点标记为 `skipped`（使用 `UpdateStepRunStateIfActive`）。

**回归测试**
- 在 Spec 002 中补测“两节点串行 / 带并行分支拓扑中上游任务上报 `cancelled`”，断言下游节点状态为 `skipped` 而非 `pending`，且 Run 终态为 `cancelled`。

---

### F11　生产配置、探针与安全边界遗留　· P1 · 关联 R24 / R35 / R39 / R40

**位置与问题**
1. **生产环境主密钥仍默认复用 JWT Secret**（[config/config.go](config/config.go#L220-L223)、[service/assistant/assistant.go](service/assistant/assistant.go#L1089-L1099)）：`applyDefaults` 未区分 `c.Env == "prod"`，生产未配 `FORGEFLOW_MASTER_KEY` 时静默复用 `JWTSecret`（轮换 JWT Secret 会导致所有历史小助手密文无法解密）；且 `masterKeyFromConfig()` 保留了硬编码兜底 `"forgeflow-dev-master-key"`。
2. **工作流免密/无凭据行为不一致**（[pkg/llm/llm.go](pkg/llm/llm.go#L164-L173)）：仅小助手 `SendMessage` 拒绝空凭据，工作流调用 `assistant_ref` 若小助手既无加密密钥又无 `api_key_env`，`ResolveAPIKey("")` 仍返回 `"", nil` 发出匿名请求。
3. **`/readyz` 未校验启动恢复状态**（[service/health/health.go](service/health/health.go#L24-L35)、[cmd/server/main.go](cmd/server/main.go#L57-L61)）：启动时若 DB 暂不可用延迟了 `RecoverOnStartup`，随后 DB 恢复但尚未完成孤儿清理时 `/readyz` 已返回 200。
4. **E2E 脚本仍有 DB 隔离缺口**（[web/e2e/helpers/e2e-server.mjs](web/e2e/helpers/e2e-server.mjs#L17)、[L66-L74](web/e2e/helpers/e2e-server.mjs#L66-L74)）：仍使用宽松的 `dbName.toLowerCase().includes('test')`；且 `spawn(serverBin, ...)` 的 `env` 展开了 `...process.env` 而**未删除 `FORGEFLOW_DB_DSN`**，若开发机设置了 `FORGEFLOW_DB_DSN` 会导致重置测试库但 Server 连错库。
5. **CLI Agent 未拒绝已吊销 Worker 且编辑受心跳抖动阻塞**（[service/agent/agent.go](service/agent/agent.go#L494-L514)）：`ensureWorkerHasCLI` 不校验 `w.Revoked`，允许把 Agent 绑定到已吊销节点；同时 `Update` 无条件强校验实时心跳包含原 CLI，导致心跳短暂未探测到原 CLI 时连仅改名都会返回 400（与 R35 目标冲突）。

**修复方案**
- `config/config.go`：`c.Env == "prod"` 且 `c.Crypto.MasterKey == ""` 时启动报错退出（拒绝复用 `JWTSecret`）；移除 `masterKeyFromConfig()` 的硬编码字符串兜底，缺失时明确报错。
- 在 `resolveLLMRequestForStep`（针对 `assistant_ref`）同样校验必须存在有效加密密钥或非空环境变量，否则返回 503。
- `HealthService.CheckReady` 增加对 `RunService.EnsureRecovered(ctx)`（或 `IsRecovered()`）的检查，确保启动孤儿恢复完成后 `/readyz` 才就绪。
- `web/e2e/helpers/e2e-server.mjs` 统一改为严格库名校验（`test` / `test_*` / `*_test`），并在传给子进程的 `env` 中显式删除 `FORGEFLOW_DB_DSN` 和 `FORGEFLOW_DATABASE_DSN`。
- `service/agent/agent.go`：`ensureWorkerHasCLI` 拒绝 `w.Revoked == true`；`Update` 时若 `worker_id` 与 `cli_type` 与原记录完全一致，仅校验 Worker 未被吊销，不再因心跳短暂波动阻塞改名/改提示词。

**回归测试**
- 补充 `config` 单测验证 `env=prod` 缺 `FORGEFLOW_MASTER_KEY` 时 `load()` 报错；补充 `service/agent` 单测验证拒绝绑定已吊销 Worker 以及原 CLI 临时离线时允许仅改名。

---

### F12　跨协议代理同协议缓冲与 OpenAI->Anthropic 并行工具调用缺陷　· P1 · 关联 R21（遗留）

**位置**
- [pkg/proxy/proxy.go](pkg/proxy/proxy.go#L142-L151)（`forwardSameProtocol`）
- [pkg/proxy/proxy.go](pkg/proxy/proxy.go#L376-L389)（`bridgeOpenAIToAnthropic`）

**问题**
1. `forwardSameProtocol` 使用 `io.ReadAll(io.LimitReader(resp.Body, 8<<20))` 整包缓冲响应体，并受客户端 `120s` 总超时限制。Claude Code / Codex 等真实 CLI 默认使用 `stream: true`，缓冲会导致首 token 延迟剧增、超 8MB 被截断、长生成超过 120s 断开。
2. `bridgeOpenAIToAnthropic` 将每条 `role: "tool"` 消息单独转成一条 `role: "user"` 消息。当模型一次发出多个并行 `tool_calls` 时，连续多条 `tool` 消息会被转成多条连续 `user` 消息，违反 Anthropic Messages API 严格的角色交替规范，上游直接返回 400。

**修复方案**
- `forwardSameProtocol` 对 `Content-Type: text/event-stream` 的同协议响应改用流式转发（独立无总超时的 `http.Client`、逐块 `io.Copy`/按行脱敏 `SanitizeSecret` 并立即 `Flusher.Flush()`）。
- `bridgeOpenAIToAnthropic` 在遍历 `in.Messages` 时，将相邻的多条 `role: "tool"` 消息合并进同一条 `role: "user"` 消息的 `content: []map[string]any` 数组中。

**回归测试**
- 扩展 [pkg/proxy/proxy_test.go](pkg/proxy/proxy_test.go)：
  - 增加同协议 SSE 流式测试（上游发第一段后阻塞等待客户端收到第一段再发第二段），证明无整包缓冲且脱敏生效；
  - 增加 OpenAI -> Anthropic 含 2 个连续 `role: "tool"` 消息的测试，断言发往 Anthropic 上游的是单条 `role: "user"` 消息且包含 2 个 `tool_result` 块。

---

### F13　`AssistantPage` 切会话残影、多余重拉、弹窗漏禁远程节点与多助手入口缺失　· P1 · 关联 R25 / R26 / R27 / R28

**位置**
- [web/src/pages/AssistantPage.tsx](web/src/pages/AssistantPage.tsx#L194)、[L222-L246](web/src/pages/AssistantPage.tsx#L222-L246)、[L786](web/src/pages/AssistantPage.tsx#L786)、[L830-L852](web/src/pages/AssistantPage.tsx#L830-L852)、[L907-L920](web/src/pages/AssistantPage.tsx#L907-L920)

**问题**
1. **R27 切换会话仍受影响**：A 会话流式生成时切换到 B 会话，`isLiveStreaming` 虽然为 `false`，但第 830 行 `{sending && ...}` 仍为真，导致 B 会话底部出现“模型正在建立流式连接并开始思考...”、空状态被隐藏（第 786 行），且发送按钮被锁死。
2. **保存目录或发消息触发消息列表反复重拉**：第 222 行 `useEffect` 将 `sessions` 放入依赖数组，每次 `persistSessionWorkspace` 或 `handleSend` 调用 `setSessions` 都会触发重拉 `listAssistantMessages` 并覆写输入框状态。
3. **R25 前端覆盖小助手自定义 `spec_dir`**：第 233 行 `setSessionSpecDir(sess.spec_dir || 'docs/specs')` 漏掉了 `assistant?.spec_dir`，一旦编辑目录失焦保存，会把会话的 `spec_dir` 强制写成 `docs/specs` 覆盖小助手配置。
4. **R26 弹窗与工具栏不一致**：工具栏第 741 行已对非内置节点加 `disabled={!w.is_builtin}`，但“写入 Spec 到绑定代码仓库”弹窗第 907–920 行漏加该限制。
5. **R28 多助手入口缺失**：第 194 行仍固定取 `list[0]`，在存在多个小助手时新建助手会立刻切走当前入口且界面无法切换。

**修复方案**
- 将发送状态与气泡渲染严格限定为当前会话：`const isCurrentSessionSending = sending && streamingSessionId === activeSessionId`，仅当 `isCurrentSessionSending` 为真时展示加载/流式气泡和禁用当前会话发送（最好用 `Map<sessionId, StreamState>` 或阻止仅当前会话重复发送）。
- 拆分第 222 行的 `useEffect`：拉取消息仅依赖 `[selectedId, activeSessionId]`，不要依赖 `sessions` 引用；同步会话默认 `spec_dir` 时按 `sess.spec_dir || selectedAssistant?.spec_dir || 'docs/specs'` 继承。
- 写 Spec 弹窗的节点下拉同步禁用 `!w.is_builtin` 并显示提示。
- 在左侧顶部提供助手下拉选择器（当 `assistants.length > 1` 时可切换并保持当前选中 ID，不被 `loadAssistants` 重置为 `list[0]`）。

**回归测试**
- 扩展 [web/e2e/05-assistants-and-streaming.spec.ts](web/e2e/05-assistants-and-streaming.spec.ts)：验证 A 流式生成中途切至 B 时，B 既不显示 A 的正文也不显示“正在建立流式连接”；验证小助手配置自定义 `spec_dir` 后打开会话写 Spec 正确继承；验证写 Spec 弹窗禁用远程节点。

---

### F14　`RunDetailPage` 切换 Chat 步骤存在乱序覆盖竞态，画布表单缺选项与 `fail_on_reject` 开关　· P1 · 关联 R14 / R34

**位置**
- [web/src/pages/RunDetailPage.tsx](web/src/pages/RunDetailPage.tsx#L148-L174)
- [web/src/components/GlobalSettingsModal.tsx](web/src/components/GlobalSettingsModal.tsx#L204)
- [web/src/components/StepInspector.tsx](web/src/components/StepInspector.tsx#L418-L465)

**问题**
1. **R34 乱序竞态**：`RunDetailPage` 的 `loadStepDetails` 没有请求序号或 `cancelled` 标志；快速在两个并行 `chat` 步骤 A/B 间切换时，慢返回的 A 的 `listChatMessages` / `getStepLogs` 会覆盖 B 的对话历史与日志。
2. **表单缺项**：
   - `GlobalSettingsModal` 模型协议下拉缺少 `huggingface`（后端与类型均支持）；
   - `StepInspector` 中 `harness` 的 provider 与 fallback 仅支持 `claude`/`codex`/`opencode`，缺少 `gemini`（后端 [ir.go#L554](service/ir/ir.go#L554) 与 [discovery.go#L34](pkg/discovery/discovery.go#L34) 均支持）；
   - `StepInspector` 的 `agent` 配置区没有 `fail_on_reject`（R14 新增的独立评审门禁开关）的可视化控件，用户无法在画布上查看或开启该能力。

**修复方案**
- 在 `RunDetailPage.tsx` 为 `loadStepDetails` 引入 `reqSeqRef`（或 `useEffect` 内局部 `let stale = false` 清理），在 `setChatMsgs` / `setLogs` / `setDraftByKey` 前校验请求未过期且 `selectedStepKey` 未变更。
- 补齐 `GlobalSettingsModal` 的 `huggingface` 选项、`StepInspector` 的 `gemini` 选项以及 `agent` 节点的 `fail_on_reject` 复选框（当未配置 `on_reject` 且 `output_format === 'json'` 时可勾选）。

---

## 3. P2 问题（性能瓶颈、边界健壮性与测试/CI 卫生）

### F15　列表 N+1 查询与大表无分页风险　· P2 · 关联 R41（仅改了 Worker 轮询频率）

**位置**
- [service/agent/agent.go](service/agent/agent.go#L286-L293)（2N+1 查询：每个 Agent 分别查 `ListAgentSkills` 和 `GetWorkerByID`）
- [service/assistant/assistant.go](service/assistant/assistant.go#L425-L433)（N+1 查询：每个小助手查 `ListAssistantSkills`）
- [service/run/run.go](service/run/run.go#L484)（`ListRuns` 全量返回）
- [web/src/api/client.ts](web/src/api/client.ts#L116-L127)（`listAllWorkflows` 硬上限 50 页 × 100 条大 JSONB 静默截断）
- [dal/query/worker_task.sql](dal/query/worker_task.sql#L33-L41)（`stdout = stdout || $3` 每次拼接返回整段大文本）

**修复方案**
- 为 `agent.sql` 和 `assistant.sql` 增加批量查询 SQL（`WHERE agent_id = ANY($1::bigint[])` / `WHERE assistant_id = ANY($1::bigint[])` / `WHERE id = ANY($1::bigint[])`），在 `List` 中一次性组装，消除 N+1 并保持排序不变（记得运行 `make gen`）。
- 对 `listAllWorkflows` 若到达上限仍存在 `next_cursor`，明确记录告警或改为服务端分页；`AppendWorkerTaskLogs` 改为 `:exec` 或仅返回 `id, run_id, step_key, revision, attempt` 避免重复传输整段大文本（或按分片表存储）。
- `ListRuns` 若暂维持 Spec 002 B13 全量契约，建议预留可选 `limit`/`cursor` 参数做平滑过渡。

---

### F16　Workflow 更新缺少乐观锁版本冲突保护　· P2 · 关联 R38

**位置**
- [dal/query/workflow.sql](dal/query/workflow.sql#L27-L40)
- [service/workflow/workflow.go](service/workflow/workflow.go#L235-L275)
- [handler/workflow/workflow.go](handler/workflow/workflow.go#L30-L39)

**问题**
- `UpdateWorkflow` 无条件 `version = version + 1`，双标签页并发编辑同一模板时后保存会静默覆盖先保存的修改（目前前端仅在触发弹窗加了提示，未防止并发覆盖）。

**修复方案**
- 在 `UpdateWorkflowRequest` 和 `UpdateInput` 中增加可选字段 `ExpectedVersion *int32`（`json:"expected_version,omitempty"`，向后兼容不传的老调用方）；传入时在 SQL 条件校验 `AND version = $9`，若 `pgx.ErrNoRows` 且记录存在则返回 HTTP `409 Conflict`（`100409`）。前端保存时传入当前 `workflow.version`，遇 409 提示刷新合并。

---

### F17　中文名称字节长度误杀与多项输入校验边角　· P2 · 新问题 & R36 边角

**位置与问题**
1. **UTF-8 字节数代替字符数**：[service/assistant/assistant.go](service/assistant/assistant.go#L1058)、[service/agent/agent.go](service/agent/agent.go#L445)、[service/skill/skill.go](service/skill/skill.go#L244)、[service/worker/worker.go](service/worker/worker.go#L180) 使用 `len(n) > 128`（约 43 个汉字即被拒），应统一改为 `utf8.RuneCountInString(n) > 128`（与 `workflow.go` 一致）。
2. **Skill 路径树大小写冲突（R36 边角）**：[service/skill/skill.go](service/skill/skill.go#L258) 中 `seen["SKILL.md"]` 区分大小写，`skill.md/foo.txt` 可绕过检查并在 macOS/Windows 文件系统物化冲突；应将 `seen` 与前缀冲突判断统一按 `strings.ToLower` 比较。
3. **会话绑定不存在 `worker_id` 返回 500**：[service/assistant/assistant.go](service/assistant/assistant.go#L520)、[L565](service/assistant/assistant.go#L565) 未校验 `worker_id` 是否存在且未映射 PG 外键错误 `23503`，会返回 500 而非 400。
4. **Agent 请求体无大小上限 & 明文检查过窄**：[handler/agent/agent.go](handler/agent/agent.go#L93)、[L185](handler/agent/agent.go#L185)、[L240](handler/agent/agent.go#L240) 应对 `io.ReadAll` 加 `io.LimitReader`（如 2MB），并递归忽略大小写检查 `api_key`/`apikey`。
5. **Worker 删除引用检查微弱 TOCTOU**：[service/worker/worker.go](service/worker/worker.go#L525-L545) 可将 `CountWorkerReferences` 放入同一个 `dal.WithTx` 中执行。
6. **历史 Run 恢复兼容性（R30 边角）**：[service/run/run.go](service/run/run.go#L920)、[L730](service/run/run.go#L730)、[service/run/chat.go](service/run/chat.go#L577) 运行期读取 `DefinitionSnapshot` 复用发布期 `ValidateDefinition`；若存在旧版本产生的含 `.` 等字符的 step key，建议发布期严格校验、运行期解析快照时保留宽松兼容选项。

---

### F18　内置 `grill-me` Skill 前后端双份定义不一致与前端流式 401 处理遗漏　· P2 · 关联 R37

**位置**
- [web/src/pages/SkillListPage.tsx](web/src/pages/SkillListPage.tsx#L9-L24) vs [service/skill/builtin.go](service/skill/builtin.go#L18-L48)
- [web/src/api/client.ts](web/src/api/client.ts#L454-L465)

**问题**
1. `SkillListPage.tsx` 中的预置 `grill-me` 正文与服务端 `builtin.go` 不同，点击“导入预置 Skill”与“新建小助手自动初始化”的先后顺序会导致数据库中 `grill-me` 内容不同。建议后端暴露预置清单或统一前端 `grill-me` 正文与后端保持唯一真相。
2. `api.sendAssistantMessage` 在流式分支遇到 `resp.status === 401` 时，未像 `request()` 一样调用 `clearAuth()` 并跳转 `/login`。

---

### F19　E2E 用例隔离不彻底与条件跳过断言残留　· P2 · 关联 R42 / R43

**位置**
- [web/e2e/06-workflow-editor.spec.ts](web/e2e/06-workflow-editor.spec.ts#L53)、[L84](web/e2e/06-workflow-editor.spec.ts#L84)、[L125](web/e2e/06-workflow-editor.spec.ts#L125)
- [web/e2e/02-workers.spec.ts](web/e2e/02-workers.spec.ts)

**问题**
- `TC-WF-03`（期望画布已有 4 个节点）与 `TC-WF-04`（期望 JSON 中含 `自定义构建步骤`）仍强依赖 `TC-WF-02` 的副作用，单独运行仍会失败。
- `TC-WF-02` 第 53 行仍有 `if ((await cliAgentItem.count()) > 0)` 条件分支绕过关键断言。

**修复方案**
- 为每条测试通过 API fixture 独立准备所需工作流、节点和 Agent 数据（使用唯一名称避免串扰），移除条件跳过分支，确保任意单条 `npx playwright test -g "TC-WF-03"` 均可独立通过。

---

### F20　CI 配置缺失与 Spec 校验占位语句残留　· P2 · 关联 R44 / R45

**位置**
- `.github/` 目录（仅有 `pull_request_template.md`，无 `.github/workflows/`）
- [conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go](conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go#L296)、[L479](conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go#L479)、[L620](conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go#L620)、[L868](conformance/spec003_ai_dev_workflow/ai_dev_workflow_test.go#L868)
- [scripts/check_specs.sh](scripts/check_specs.sh#L71)

**问题**
- `AGENTS.md` 约定的两档 CI（push 强自动 + 标签/手动 conformance）尚未在仓库中提供 `.github/workflows/*.yml`。
- `ai_dev_workflow_test.go` 多处保留仅用于糊弄 `check_specs.sh` 正则的 `_ = []struct{ spec string }{...}` 空赋值，而非在真实执行的子测试/表驱动用例中标注编号。

**修复方案**
- 新增 `.github/workflows/ci.yml`（包含 `make check`、`make test`、`cd web && npx tsc --noEmit`，以及带 Postgres service container 的迁移 + `make conformance` job）。
- 将上述空赋值改为具名 `t.Run(...)` 或真正执行的表驱动测试行，并收紧 `scripts/check_specs.sh` 拒绝 `_ = ` 形式的占位匹配。

---

## 4. 上一轮 `REVIEW.md`（R01–R45）修复核验汇总

| 状态 | 编号 | 说明 |
|---|---|---|
| **已扎实修复** | R01, R02*, R04, R05*, R06, R11, R12, R13, R22, R29, R30*, R31, R32, R33, R35(前端), R40(JWT/探针限流), R45(Makefile) | 核心逻辑正确并可满足契约（带 `*` 者仅有轻微边角：R02 PG 旧表主键索引名保留、R05 删除引用校验在事务外、R30 运行期历史快照兼容）。 |
| **修复不完整 / 有漏洞** | R03(→F02), R07(→F06), R08(→F03), R09(→F06), R10(→F10), R14(→F14), R15(→F04/F08), R16(→F04), R17(→F08), R18(→F08), R19(→F07), R20(→F07/F08), R21(→F12), R24(→F11), R25(→F13), R26(→F13), R27(→F13), R28(→F13), R34(→F14), R35(后端→F11), R36(→F17), R37(→F18), R38(→F16), R39(→F11), R40(Env/Readiness→F01/F11), R41(→F15), R42–R44(→F19/F20) | 详见本文 F01–F20。 |
| **修复引入回归** | R23(→F05) | `assistant_ref` 系统提示词与全部 Skills 被拼接两次。 |

---

## 5. 给执行修复的 AI 的工作清单与验收门槛

请按以下三批顺序推进，**每修一项先写会失败的回归测试再修复**，且严禁手改 `dal/gen/`、`docs/specs/README.md`、`web/dist/` 等生成物：

1. **第一批（P0 + R23 回归）**：`F01`、`F02`、`F03`、`F04`、`F05`
   - 重点：统一敏感环境变量清洗、`EvalSymlinks` 全链路加固、`runController` 按 `(step_key, revision)` 管理在途取消防死锁、`CompleteWorkerTask` 先落盘合并日志再提终态并幂等、消除 `assistant_ref` 系统提示词双倍拼接。
2. **第二批（核心稳定性与前端 P1）**：`F06`、`F07`、`F08`、`F09`、`F10`、`F11`、`F12`、`F13`、`F14`
   - 重点：补齐状态机锁与事务护栏、修复 `invokeCLI` 进程组与超时语义及 Session ID 捕获、打通远程 Worker 文件流转与 `worker_tasks` 的 `revision`/`attempt` 绑定、修正长请求超时、修复 `proxy` 流式与并行工具调用、修复前端 `AssistantPage`/`RunDetailPage`/`StepInspector`/`GlobalSettingsModal`。
3. **第三批（规模化与工程卫生 P2）**：`F15`、`F16`、`F17`、`F18`、`F19`、`F20`
   - 重点：消除 `Agent`/`Assistant` N+1、补工作流可选 `expected_version` 乐观锁、统一 rune 长度与大小写路径树校验、同步内置 `grill-me`、隔离 E2E 并补齐 `.github/workflows/ci.yml`。

**每批提交前必须全部通过的校验命令**：
```sh
make gen          # 若改动了 dal/migrations/、dal/query/ 或 docs/specs/
make web          # 若改动了 web/src/（重新生成内嵌前端产物 web/dist/）
make fmt
make bin
make test         # 全部单元测试（含 -race）
make check        # go vet + golangci-lint + check_specs.sh + sqlc 新鲜度
cd web && npx tsc --noEmit
# 若环境已配置测试 PostgreSQL（TEST_DATABASE_URL）：
# make conformance
# make e2e
```
