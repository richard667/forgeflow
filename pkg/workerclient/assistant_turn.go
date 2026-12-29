package workerclient

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/richard667/forgeflow/utils"
)

const maxAssistantToolResultBytes = 4096

// AssistantTurnHistory 表示回退历史上下文拼接时的单条历史消息。
type AssistantTurnHistory struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

// AssistantTurnPayload 表示 Server 通过 control 通道下发给 Worker 的小助手对话回合载荷（RFC 002 / Spec 006 B4）。
type AssistantTurnPayload struct {
	SessionID          int64                  `json:"session_id"`
	OwnerUserID        int64                  `json:"owner_user_id"`
	ProjectID          int64                  `json:"project_id"`
	NormalizedRepoPath string                 `json:"normalized_repo_path"`
	SpecDir            string                 `json:"spec_dir"`
	CLIType            string                 `json:"cli_type"`
	ExtraArgs          []string               `json:"extra_args"`
	SystemPrompt       string                 `json:"system_prompt"`
	Skills             []MaterializedSkill    `json:"skills"`
	CLISessionID       string                 `json:"cli_session_id"`
	UserMessage        string                 `json:"user_message"`
	History            []AssistantTurnHistory `json:"history"`
}

// AssistantToolCallRecord 表示 CLI 推理期间的工具调用与结果摘要。
type AssistantToolCallRecord struct {
	ID        string `json:"id,omitempty"`
	Name      string `json:"name"`
	Arguments string `json:"arguments,omitempty"`
	Result    string `json:"result,omitempty"`
}

// AssistantTurnResult 表示 Worker 执行完 assistant_turn 回合后回传给 Server 的结构化结果。
type AssistantTurnResult struct {
	Reply        string                    `json:"reply"`
	Thinking     string                    `json:"thinking,omitempty"`
	ToolCalls    []AssistantToolCallRecord `json:"tool_calls"`
	CLISessionID string                    `json:"cli_session_id,omitempty"`
	WrittenSpecs []string                  `json:"written_specs"`
}

type controlTaskEventPayload struct {
	Seq       int64           `json:"seq"`
	EventType string          `json:"event_type"`
	Payload   json.RawMessage `json:"payload"`
}

func (r *Runner) uploadControlTaskEvents(ctx context.Context, taskID int64, events []controlTaskEventPayload) {
	if len(events) == 0 || r.ServerURL == "" || r.WorkerID <= 0 {
		return
	}
	u := fmt.Sprintf("%s/api/v1/workers/%d/control-tasks/%d/events", strings.TrimRight(r.ServerURL, "/"), r.WorkerID, taskID)
	body, err := json.Marshal(map[string]any{"events": events})
	if err != nil {
		return
	}
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, u, bytes.NewReader(body))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+r.WorkerToken)
	resp, err := r.HTTPClient.Do(req)
	if err != nil {
		return
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
}

type backedUpFile struct {
	Data []byte
	Mode fs.FileMode
}

type assistantGitBaseline struct {
	IsGitRepo   bool
	GitDir      string
	CommonDir   string
	MetaHashes  map[string]string       // absPath -> sha256
	MetaBackups map[string]backedUpFile // absPath -> original bytes (for small metadata files)
}

type specDirBackup struct {
	SpecDir    string
	AbsSpecDir string
	Existed    bool
	Files      map[string]backedUpFile // repoRelPosix -> original bytes & mode
}

type repoFilesBaseline struct {
	IsGitRepo     bool
	TrackedHashes map[string]string       // repoRelPosix -> sha256 (empty if symlink/missing)
	UntrackedSet  map[string]string       // repoRelPosix -> sha256
	DirtyBackups  map[string]backedUpFile // repoRelPosix -> pre-existing dirty content outside specDir
}

func (r *Runner) handleAssistantTurn(ctx context.Context, taskID int64, rawPayload json.RawMessage) ControlTaskCompletion {
	var p AssistantTurnPayload
	if err := json.Unmarshal(rawPayload, &p); err != nil {
		return controlFail("invalid_param", "invalid assistant_turn payload")
	}

	realRepo, err := r.verifyRepoInAllowedRoots(p.NormalizedRepoPath)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	specDir, err := utils.ValidateSafeRelativeDir(p.SpecDir)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	cleanArgs, err := utils.ValidateExtraArgs(p.ExtraArgs)
	if err != nil {
		return controlFail("invalid_param", err.Error())
	}
	p.ExtraArgs = cleanArgs
	binPath := r.resolveCLIBinary(ctx, p.CLIType)
	if binPath == "" {
		return controlFail("worker_cli_missing", fmt.Sprintf("CLI binary %q is not installed or unavailable on worker", p.CLIType))
	}

	// 1. 注入临时 Skill overlay（始终 defer 清理并从审计基线排除，RFC 002 G1）。
	overlay, err := InjectAgentOverlay(realRepo, &AgentProfile{
		CLIType: p.CLIType,
		Skills:  p.Skills,
	})
	defer overlay.Cleanup()
	if err != nil {
		return controlFail("internal", fmt.Sprintf("inject assistant skills overlay: %v", err))
	}
	overlaySet := buildOverlayRelSet(realRepo, overlay)

	// 2. 采集执行前完整基线：先采集 <spec_dir>/** 备份与工作区基线（禁用 Git 可选索引锁），再采集 .git/ 元数据基线避免自检改写 index。
	specBak, err := captureSpecDirBackup(realRepo, specDir)
	if err != nil {
		return controlFail("internal", fmt.Sprintf("backup spec_dir: %v", err))
	}
	isGitRepo := isGitWorkTreeReadOnly(ctx, realRepo)
	repoBase := captureRepoFilesBaseline(ctx, realRepo, specDir, isGitRepo, overlaySet)
	gitBase := captureAssistantGitBaseline(ctx, realRepo)

	rollbackAll := func() {
		overlay.Cleanup()
		rollbackAssistantWorkspace(realRepo, specDir, gitBase, specBak, repoBase, overlaySet)
	}

	var eventSeq atomic.Int64
	emitEvent := func(evType string, payload map[string]any) {
		seq := eventSeq.Add(1)
		raw, _ := json.Marshal(payload)
		r.uploadControlTaskEvents(ctx, taskID, []controlTaskEventPayload{
			{Seq: seq, EventType: evType, Payload: json.RawMessage(raw)},
		})
	}

	// 3. 调用目标 CLI：优先使用 --resume cli_session_id，不支持或失败则回退历史拼接（Spec 006 B4）。
	useResume := strings.TrimSpace(p.CLISessionID) != "" && (p.CLIType == "claude" || p.CLIType == "codex")
	runRes, exitCode, runErr := r.runAssistantCLIOnce(ctx, binPath, realRepo, specDir, p, useResume, emitEvent)
	if runErr != nil && useResume && ctx.Err() == nil && strings.TrimSpace(runRes.Reply) == "" {
		// 清理首次 --resume 失败可能遗留的未提交改动后回退历史拼接再尝试一次。
		rollbackAssistantWorkspace(realRepo, specDir, gitBase, specBak, repoBase, overlaySet)
		runRes, exitCode, runErr = r.runAssistantCLIOnce(ctx, binPath, realRepo, specDir, p, false, emitEvent)
	}

	// 4. 先清理临时 Skill overlay，再判定取消/失败与执行严格 spec_only 审计。
	overlay.Cleanup()

	if ctx.Err() != nil {
		rollbackAll()
		if ctx.Err() == context.DeadlineExceeded {
			return controlFail("timeout", "assistant turn timed out; all uncommitted writes were rolled back")
		}
		return ControlTaskCompletion{
			Status:       "cancelled",
			ErrorMessage: "assistant turn cancelled by client; all uncommitted writes were rolled back",
		}
	}

	if runErr != nil || exitCode != 0 {
		rollbackAll()
		errMsg := fmt.Sprintf("assistant CLI %s exited with code %d", p.CLIType, exitCode)
		if runErr != nil {
			errMsg = fmt.Sprintf("assistant CLI %s failed: %v", p.CLIType, runErr)
		}
		return controlFail("cli_failed", errMsg)
	}

	// 5. 严格 spec_only 物理审计（RFC 002 G1 / Spec 006 I1）：
	//    - .git/ 元数据零篡改
	//    - <spec_dir> 之外零修改/新增/删除
	//    - <spec_dir> 之内严禁删除/重命名既有文件、严禁非 .md 文件、严禁符号链接
	//    - 仅允许新建或覆盖 <spec_dir>/** 下的常规 .md 文件
	writtenSpecs, violation := auditSpecOnlyChanges(ctx, realRepo, specDir, gitBase, specBak, repoBase, overlaySet)
	if violation != "" {
		rollbackAll()
		return controlFail("spec_only_violation", violation)
	}

	if writtenSpecs == nil {
		writtenSpecs = make([]string, 0)
	}
	if runRes.ToolCalls == nil {
		runRes.ToolCalls = make([]AssistantToolCallRecord, 0)
	}
	runRes.WrittenSpecs = writtenSpecs
	return controlSuccess(runRes)
}

func (r *Runner) runAssistantCLIOnce(
	ctx context.Context,
	binPath, repoDir, specDir string,
	p AssistantTurnPayload,
	useResume bool,
	emitEvent func(string, map[string]any),
) (AssistantTurnResult, int, error) {
	prompt := buildAssistantTurnPrompt(specDir, p, !useResume)
	sysPrompt := buildAssistantSystemPrompt(specDir, p.SystemPrompt, p.Skills)

	var args []string
	switch p.CLIType {
	case "claude":
		args = []string{
			"-p", prompt,
			"--output-format", "stream-json",
			"--verbose",
			"--allowedTools", "Read,Glob,Grep,LS,Write,Edit",
		}
		if sysPrompt != "" {
			args = append(args, "--append-system-prompt", sysPrompt)
		}
		if useResume && strings.TrimSpace(p.CLISessionID) != "" {
			args = append(args, "--resume", strings.TrimSpace(p.CLISessionID))
		}
		args = append(args, p.ExtraArgs...)
	case "codex":
		if useResume && strings.TrimSpace(p.CLISessionID) != "" {
			args = append(args, "exec", "resume", strings.TrimSpace(p.CLISessionID), "--json")
		} else {
			args = append(args, "exec", "--json")
		}
		args = append(args, p.ExtraArgs...)
		args = append(args, prompt)
	case "opencode":
		args = append(args, "run")
		args = append(args, p.ExtraArgs...)
		args = append(args, prompt)
	case "gemini":
		args = append(args, "-p", prompt)
		args = append(args, p.ExtraArgs...)
	default:
		return AssistantTurnResult{}, 1, fmt.Errorf("unsupported cli_type %q", p.CLIType)
	}

	cmd := exec.Command(binPath, args...)
	cmd.Dir = repoDir
	cmd.Env = sanitizeChildEnv(os.Environ())
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}

	stdoutPipe, err := cmd.StdoutPipe()
	if err != nil {
		return AssistantTurnResult{}, 1, fmt.Errorf("stdout pipe: %w", err)
	}
	var stderrBuf bytes.Buffer
	cmd.Stderr = &stderrBuf

	if err := cmd.Start(); err != nil {
		return AssistantTurnResult{}, 1, fmt.Errorf("start cli %s: %w", p.CLIType, err)
	}

	// 取消或超时时立即强杀整个进程组，防止孙子进程残留继续写盘（Spec 006 B4 / I3）。
	killDone := make(chan struct{})
	var killWG sync.WaitGroup
	killWG.Add(1)
	go func() {
		defer killWG.Done()
		select {
		case <-ctx.Done():
			if cmd.Process != nil {
				_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			}
		case <-killDone:
		}
	}()

	var replyBuf strings.Builder
	var thinkingBuf strings.Builder
	var resultFallback string
	cliSessionID := strings.TrimSpace(p.CLISessionID)
	toolCalls := make([]AssistantToolCallRecord, 0)
	toolIndexByID := make(map[string]int)

	scanner := bufio.NewScanner(stdoutPipe)
	scanner.Buffer(make([]byte, 0, 64<<10), 2<<20)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		parsed := parseAssistantStreamLine(
			line,
			&cliSessionID,
			&replyBuf,
			&thinkingBuf,
			&resultFallback,
			&toolCalls,
			toolIndexByID,
			emitEvent,
		)
		if !parsed {
			if replyBuf.Len() > 0 {
				replyBuf.WriteByte('\n')
				emitEvent("delta", map[string]any{"content": "\n" + line})
			} else {
				emitEvent("delta", map[string]any{"content": line})
			}
			replyBuf.WriteString(line)
		}
	}

	waitErr := cmd.Wait()
	close(killDone)
	killWG.Wait()

	exitCode := 0
	if waitErr != nil {
		var exitErr *exec.ExitError
		if ok := errorsAsExit(waitErr, &exitErr); ok {
			exitCode = exitErr.ExitCode()
		} else {
			exitCode = 1
		}
	}

	reply := strings.TrimSpace(replyBuf.String())
	if reply == "" && strings.TrimSpace(resultFallback) != "" {
		reply = strings.TrimSpace(resultFallback)
		emitEvent("delta", map[string]any{"content": reply})
	}

	return AssistantTurnResult{
		Reply:        reply,
		Thinking:     strings.TrimSpace(thinkingBuf.String()),
		ToolCalls:    toolCalls,
		CLISessionID: cliSessionID,
	}, exitCode, waitErr
}

func errorsAsExit(err error, target **exec.ExitError) bool {
	if err == nil {
		return false
	}
	if ee, ok := err.(*exec.ExitError); ok {
		*target = ee
		return true
	}
	return false
}

func parseAssistantStreamLine(
	line string,
	cliSessionID *string,
	replyBuf *strings.Builder,
	thinkingBuf *strings.Builder,
	resultFallback *string,
	toolCalls *[]AssistantToolCallRecord,
	toolIndexByID map[string]int,
	emitEvent func(string, map[string]any),
) bool {
	if !strings.HasPrefix(line, "{") {
		return false
	}
	var obj map[string]any
	if err := json.Unmarshal([]byte(line), &obj); err != nil {
		return false
	}
	if sid, ok := obj["session_id"].(string); ok && strings.TrimSpace(sid) != "" {
		*cliSessionID = strings.TrimSpace(sid)
	}
	if tid, ok := obj["thread_id"].(string); ok && strings.TrimSpace(tid) != "" {
		*cliSessionID = strings.TrimSpace(tid)
	}

	evType, _ := obj["type"].(string)
	switch evType {
	case "assistant", "user":
		msg, _ := obj["message"].(map[string]any)
		blocks, _ := msg["content"].([]any)
		for _, rawBlk := range blocks {
			blk, ok := rawBlk.(map[string]any)
			if !ok {
				continue
			}
			bType, _ := blk["type"].(string)
			switch bType {
			case "thinking":
				txt, _ := blk["thinking"].(string)
				if txt == "" {
					txt, _ = blk["text"].(string)
				}
				if txt != "" {
					thinkingBuf.WriteString(txt)
					emitEvent("thinking", map[string]any{"content": txt})
				}
			case "tool_use":
				id, _ := blk["id"].(string)
				name, _ := blk["name"].(string)
				argsBytes, _ := json.Marshal(blk["input"])
				argsStr := string(argsBytes)
				if argsStr == "null" {
					argsStr = ""
				}
				rec := AssistantToolCallRecord{ID: id, Name: name, Arguments: argsStr}
				*toolCalls = append(*toolCalls, rec)
				if id != "" {
					toolIndexByID[id] = len(*toolCalls) - 1
				}
				emitEvent("tool_call", map[string]any{
					"id":        id,
					"name":      name,
					"arguments": argsStr,
				})
			case "tool_result":
				tuID, _ := blk["tool_use_id"].(string)
				resText := extractToolResultSummary(blk["content"])
				toolName := ""
				if idx, exists := toolIndexByID[tuID]; exists && idx < len(*toolCalls) {
					(*toolCalls)[idx].Result = resText
					toolName = (*toolCalls)[idx].Name
				}
				emitEvent("tool_result", map[string]any{
					"id":     tuID,
					"name":   toolName,
					"result": resText,
				})
			case "text":
				txt, _ := blk["text"].(string)
				if txt != "" {
					replyBuf.WriteString(txt)
					emitEvent("delta", map[string]any{"content": txt})
				}
			}
		}
		return true
	case "result":
		if resStr, ok := obj["result"].(string); ok && strings.TrimSpace(resStr) != "" {
			*resultFallback = resStr
		}
		return true
	case "item.completed":
		// Codex JSON 事件兼容（RFC 002）
		item, _ := obj["item"].(map[string]any)
		iType, _ := item["type"].(string)
		switch iType {
		case "reasoning":
			if txt, ok := item["text"].(string); ok && txt != "" {
				thinkingBuf.WriteString(txt)
				emitEvent("thinking", map[string]any{"content": txt})
			}
		case "agent_message", "message":
			if txt, ok := item["text"].(string); ok && txt != "" {
				replyBuf.WriteString(txt)
				emitEvent("delta", map[string]any{"content": txt})
			}
		case "command_execution", "file_change", "mcp_tool_call":
			id, _ := item["id"].(string)
			name := iType
			if cmdStr, ok := item["command"].(string); ok && cmdStr != "" {
				name = cmdStr
			}
			argsRaw, _ := json.Marshal(item)
			resStr := truncateBytes(string(argsRaw), maxAssistantToolResultBytes)
			*toolCalls = append(*toolCalls, AssistantToolCallRecord{ID: id, Name: name, Result: resStr})
			emitEvent("tool_call", map[string]any{"id": id, "name": name, "arguments": ""})
			emitEvent("tool_result", map[string]any{"id": id, "name": name, "result": resStr})
		}
		return true
	case "system", "thread.started", "turn.started", "turn.completed", "item.started":
		return true
	default:
		// 兜底检查常见流式字段（delta / text / thinking）
		if txt, ok := obj["thinking"].(string); ok && txt != "" {
			thinkingBuf.WriteString(txt)
			emitEvent("thinking", map[string]any{"content": txt})
			return true
		}
		if txt, ok := obj["delta"].(string); ok && txt != "" {
			replyBuf.WriteString(txt)
			emitEvent("delta", map[string]any{"content": txt})
			return true
		}
		if txt, ok := obj["text"].(string); ok && txt != "" {
			replyBuf.WriteString(txt)
			emitEvent("delta", map[string]any{"content": txt})
			return true
		}
		return true
	}
}

func extractToolResultSummary(raw any) string {
	switch v := raw.(type) {
	case string:
		return truncateBytes(v, maxAssistantToolResultBytes)
	case []any:
		var parts []string
		for _, it := range v {
			if m, ok := it.(map[string]any); ok {
				if txt, ok := m["text"].(string); ok && txt != "" {
					parts = append(parts, txt)
				}
			}
		}
		if len(parts) > 0 {
			return truncateBytes(strings.Join(parts, "\n"), maxAssistantToolResultBytes)
		}
	}
	b, _ := json.Marshal(raw)
	return truncateBytes(string(b), maxAssistantToolResultBytes)
}

func truncateBytes(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	return s[:maxBytes] + "...[truncated]"
}

func buildAssistantSystemPrompt(specDir, basePrompt string, skills []MaterializedSkill) string {
	var b strings.Builder
	if strings.TrimSpace(basePrompt) != "" {
		b.WriteString(strings.TrimSpace(basePrompt))
		b.WriteString("\n\n")
	}
	fmt.Fprintf(&b, "IMPORTANT GUARDRAIL (spec_only): You may read any repository files for analysis, "+
		"but you are ONLY permitted to create or update Markdown (.md) files inside %q. "+
		"NEVER delete or rename existing files, NEVER modify code outside %q, and NEVER modify .git/ metadata.\n", specDir, specDir)
	if len(skills) > 0 {
		b.WriteString("\n# Bound Skills\n")
		for _, sk := range skills {
			fmt.Fprintf(&b, "\n## Skill: %s (%s)\n%s\n", sk.Name, sk.Key, strings.TrimSpace(sk.Content))
		}
	}
	return strings.TrimSpace(b.String())
}

func buildAssistantTurnPrompt(specDir string, p AssistantTurnPayload, includeHistory bool) string {
	var b strings.Builder
	if includeHistory && len(p.History) > 0 {
		b.WriteString("# Previous Conversation History\n")
		for _, h := range p.History {
			fmt.Fprintf(&b, "[%s]: %s\n\n", h.Role, strings.TrimSpace(h.Content))
		}
		b.WriteString("# Current User Message\n")
	}
	if p.CLIType != "claude" {
		sys := buildAssistantSystemPrompt(specDir, p.SystemPrompt, p.Skills)
		if sys != "" {
			b.WriteString(sys)
			b.WriteString("\n\n")
		}
	}
	b.WriteString(strings.TrimSpace(p.UserMessage))
	return b.String()
}

func buildOverlayRelSet(repoDir string, overlay *OverlayState) map[string]bool {
	set := make(map[string]bool)
	if overlay == nil {
		return set
	}
	for _, rec := range overlay.Files {
		if rel, err := filepath.Rel(repoDir, rec.Path); err == nil {
			set[filepath.ToSlash(rel)] = true
		}
	}
	return set
}

func runGitReadOnly(ctx context.Context, dir string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(sanitizeChildEnv(os.Environ()), "GIT_OPTIONAL_LOCKS=0")
	out, err := cmd.Output()
	return string(out), err
}

func isGitWorkTreeReadOnly(ctx context.Context, repoDir string) bool {
	out, err := runGitReadOnly(ctx, repoDir, "rev-parse", "--is-inside-work-tree")
	return err == nil && strings.TrimSpace(out) == "true"
}

func captureAssistantGitBaseline(ctx context.Context, repoDir string) assistantGitBaseline {
	base := assistantGitBaseline{
		MetaHashes:  make(map[string]string),
		MetaBackups: make(map[string]backedUpFile),
	}
	if !isGitWorkTreeReadOnly(ctx, repoDir) {
		return base
	}
	base.IsGitRepo = true
	gdOut, err := runGitReadOnly(ctx, repoDir, "rev-parse", "--absolute-git-dir")
	if err != nil {
		return base
	}
	base.GitDir = strings.TrimSpace(gdOut)
	cdOut, err := runGitReadOnly(ctx, repoDir, "rev-parse", "--git-common-dir")
	if err == nil {
		cd := strings.TrimSpace(cdOut)
		if !filepath.IsAbs(cd) {
			cd = filepath.Join(repoDir, cd)
		}
		base.CommonDir = filepath.Clean(cd)
	} else {
		base.CommonDir = base.GitDir
	}

	collectMetaPaths(repoDir, base.GitDir, base.CommonDir, func(absPath string, backupContent bool) {
		if data, rErr := os.ReadFile(absPath); rErr == nil {
			sum := sha256.Sum256(data)
			base.MetaHashes[absPath] = hex.EncodeToString(sum[:])
			if backupContent && len(data) <= 2<<20 {
				mode := fs.FileMode(0o644)
				if st, stErr := os.Stat(absPath); stErr == nil {
					mode = st.Mode().Perm()
				}
				base.MetaBackups[absPath] = backedUpFile{Data: data, Mode: mode}
			}
		}
	})
	return base
}

func collectMetaPaths(repoDir, gitDir, commonDir string, visit func(absPath string, backupContent bool)) {
	dotGit := filepath.Join(repoDir, ".git")
	if info, err := os.Lstat(dotGit); err == nil && !info.IsDir() {
		visit(dotGit, true)
	}
	if gitDir != "" {
		visit(filepath.Join(gitDir, "HEAD"), true)
		visit(filepath.Join(gitDir, "index"), true)
	}
	if commonDir != "" {
		visit(filepath.Join(commonDir, "config"), true)
		visit(filepath.Join(commonDir, "packed-refs"), true)
		for _, sub := range []string{"hooks", "refs", "info"} {
			subDir := filepath.Join(commonDir, sub)
			_ = filepath.WalkDir(subDir, func(p string, d fs.DirEntry, wErr error) error {
				if wErr != nil || d.IsDir() {
					return nil
				}
				visit(p, true)
				return nil
			})
		}
	}
}

func captureSpecDirBackup(repoDir, specDir string) (specDirBackup, error) {
	absSpec := filepath.Join(repoDir, filepath.FromSlash(specDir))
	bak := specDirBackup{
		SpecDir:    specDir,
		AbsSpecDir: absSpec,
		Files:      make(map[string]backedUpFile),
	}
	info, err := os.Lstat(absSpec)
	if err != nil {
		if os.IsNotExist(err) {
			return bak, nil
		}
		return bak, err
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
		return bak, fmt.Errorf("spec_dir %q is not a regular directory", specDir)
	}
	bak.Existed = true
	err = filepath.WalkDir(absSpec, func(cur string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return wErr
		}
		if d.Type()&os.ModeSymlink != 0 {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		rel, rErr := filepath.Rel(repoDir, cur)
		if rErr != nil {
			return rErr
		}
		data, rdErr := os.ReadFile(cur)
		if rdErr != nil {
			return rdErr
		}
		mode := fs.FileMode(0o644)
		if fi, fiErr := d.Info(); fiErr == nil {
			mode = fi.Mode().Perm()
		}
		bak.Files[filepath.ToSlash(rel)] = backedUpFile{Data: data, Mode: mode}
		return nil
	})
	return bak, err
}

func captureRepoFilesBaseline(ctx context.Context, repoDir, specDir string, isGit bool, overlaySet map[string]bool) repoFilesBaseline {
	base := repoFilesBaseline{
		IsGitRepo:     isGit,
		TrackedHashes: make(map[string]string),
		UntrackedSet:  make(map[string]string),
		DirtyBackups:  make(map[string]backedUpFile),
	}
	if isGit {
		trackedOut, _ := runGitReadOnly(ctx, repoDir, "ls-files", "-z")
		for _, rel := range splitNul(trackedOut) {
			rel = filepath.ToSlash(rel)
			if rel == "" || overlaySet[rel] {
				continue
			}
			base.TrackedHashes[rel] = hashRegularFileOrSymlink(filepath.Join(repoDir, filepath.FromSlash(rel)))
		}
		dirtyOut, _ := runGitReadOnly(ctx, repoDir, "diff", "--name-only", "-z")
		for _, rel := range splitNul(dirtyOut) {
			rel = filepath.ToSlash(rel)
			if rel == "" || overlaySet[rel] || isPathInsideDir(rel, specDir) {
				continue
			}
			abs := filepath.Join(repoDir, filepath.FromSlash(rel))
			if data, err := os.ReadFile(abs); err == nil && len(data) <= 8<<20 {
				mode := fs.FileMode(0o644)
				if st, stErr := os.Stat(abs); stErr == nil {
					mode = st.Mode().Perm()
				}
				base.DirtyBackups[rel] = backedUpFile{Data: data, Mode: mode}
			}
		}
		untrackedOut, _ := runGitReadOnly(ctx, repoDir, "ls-files", "--others", "--exclude-standard", "-z")
		for _, rel := range splitNul(untrackedOut) {
			rel = filepath.ToSlash(rel)
			if rel == "" || overlaySet[rel] {
				continue
			}
			abs := filepath.Join(repoDir, filepath.FromSlash(rel))
			base.UntrackedSet[rel] = hashRegularFileOrSymlink(abs)
			if !isPathInsideDir(rel, specDir) {
				if data, err := os.ReadFile(abs); err == nil && len(data) <= 8<<20 {
					mode := fs.FileMode(0o644)
					if st, stErr := os.Stat(abs); stErr == nil {
						mode = st.Mode().Perm()
					}
					base.DirtyBackups[rel] = backedUpFile{Data: data, Mode: mode}
				}
			}
		}
		return base
	}

	// 非 Git 仓库兜底：扫描非重目录文件
	_ = filepath.WalkDir(repoDir, func(cur string, d fs.DirEntry, wErr error) error {
		if wErr != nil {
			return nil
		}
		if d.IsDir() {
			name := d.Name()
			if name == ".git" || name == "node_modules" || name == ".venv" || name == "vendor" {
				return filepath.SkipDir
			}
			return nil
		}
		rel, rErr := filepath.Rel(repoDir, cur)
		if rErr != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		if overlaySet[slashRel] {
			return nil
		}
		base.TrackedHashes[slashRel] = hashRegularFileOrSymlink(cur)
		if !isPathInsideDir(slashRel, specDir) {
			if data, err := os.ReadFile(cur); err == nil && len(data) <= 4<<20 {
				mode := fs.FileMode(0o644)
				if fi, fiErr := d.Info(); fiErr == nil {
					mode = fi.Mode().Perm()
				}
				base.DirtyBackups[slashRel] = backedUpFile{Data: data, Mode: mode}
			}
		}
		return nil
	})
	return base
}

func auditSpecOnlyChanges(
	ctx context.Context,
	repoDir, specDir string,
	gitBase assistantGitBaseline,
	specBak specDirBackup,
	repoBase repoFilesBaseline,
	overlaySet map[string]bool,
) ([]string, string) {
	// 1. 审计 .git/ 元数据零篡改
	if gitBase.IsGitRepo {
		curHashes := make(map[string]string)
		collectMetaPaths(repoDir, gitBase.GitDir, gitBase.CommonDir, func(absPath string, _ bool) {
			if data, err := os.ReadFile(absPath); err == nil {
				sum := sha256.Sum256(data)
				curHashes[absPath] = hex.EncodeToString(sum[:])
			}
		})
		if len(curHashes) != len(gitBase.MetaHashes) {
			return nil, "spec_only guardrail violation: .git metadata files were added or removed"
		}
		for p, oldH := range gitBase.MetaHashes {
			if curHashes[p] != oldH {
				return nil, fmt.Sprintf("spec_only guardrail violation: .git metadata tampered (%s)", filepath.Base(p))
			}
		}
	}

	// 2. 审计 <spec_dir>/**：禁止删除/重命名既有文件、禁止非 .md、禁止符号链接；收集合法新建/覆盖的 .md
	writtenSet := make(map[string]bool)
	absSpec := filepath.Join(repoDir, filepath.FromSlash(specDir))
	curSpecFiles := make(map[string]bool)
	if info, err := os.Lstat(absSpec); err == nil {
		if info.Mode()&os.ModeSymlink != 0 || !info.IsDir() {
			return nil, fmt.Sprintf("spec_only guardrail violation: %s was replaced with symlink or non-directory", specDir)
		}
		var specViolation string
		_ = filepath.WalkDir(absSpec, func(cur string, d fs.DirEntry, wErr error) error {
			if wErr != nil || specViolation != "" {
				return nil
			}
			if cur == absSpec {
				return nil
			}
			rel, rErr := filepath.Rel(repoDir, cur)
			if rErr != nil {
				return nil
			}
			slashRel := filepath.ToSlash(rel)
			if d.Type()&os.ModeSymlink != 0 {
				specViolation = fmt.Sprintf("spec_only guardrail violation: symlink inside spec_dir is forbidden (%s)", slashRel)
				return nil
			}
			if d.IsDir() {
				return nil
			}
			curSpecFiles[slashRel] = true
			data, rdErr := os.ReadFile(cur)
			if rdErr != nil {
				specViolation = fmt.Sprintf("spec_only guardrail violation: unreadable file %s", slashRel)
				return nil
			}
			oldBak, existed := specBak.Files[slashRel]
			changed := !existed || !bytes.Equal(oldBak.Data, data)
			if changed {
				if !strings.HasSuffix(strings.ToLower(slashRel), ".md") {
					specViolation = fmt.Sprintf("spec_only guardrail violation: only .md files may be written inside %s (got %s)", specDir, slashRel)
					return nil
				}
				writtenSet[slashRel] = true
			}
			return nil
		})
		if specViolation != "" {
			return nil, specViolation
		}
	}
	for oldRel := range specBak.Files {
		if !curSpecFiles[oldRel] {
			return nil, fmt.Sprintf("spec_only guardrail violation: deleting or renaming existing file inside %s is forbidden (%s)", specDir, oldRel)
		}
	}

	// 3. 审计 <spec_dir> 之外的工作区文件：零修改、零删除、零新增
	if repoBase.IsGitRepo {
		for rel, oldHash := range repoBase.TrackedHashes {
			if isPathInsideDir(rel, specDir) {
				continue
			}
			curHash := hashRegularFileOrSymlink(filepath.Join(repoDir, filepath.FromSlash(rel)))
			if curHash != oldHash {
				return nil, fmt.Sprintf("spec_only guardrail violation: file outside %s was modified or deleted (%s)", specDir, rel)
			}
		}
		for rel, oldHash := range repoBase.UntrackedSet {
			if isPathInsideDir(rel, specDir) {
				continue
			}
			curHash := hashRegularFileOrSymlink(filepath.Join(repoDir, filepath.FromSlash(rel)))
			if curHash != oldHash {
				return nil, fmt.Sprintf("spec_only guardrail violation: untracked file outside %s was modified or deleted (%s)", specDir, rel)
			}
		}
		curUntracked, _ := runGitReadOnly(ctx, repoDir, "ls-files", "--others", "--exclude-standard", "-z")
		for _, rel := range splitNul(curUntracked) {
			rel = filepath.ToSlash(rel)
			if rel == "" || overlaySet[rel] || isPathInsideDir(rel, specDir) {
				continue
			}
			if _, existed := repoBase.UntrackedSet[rel]; !existed {
				return nil, fmt.Sprintf("spec_only guardrail violation: created file outside %s (%s)", specDir, rel)
			}
		}
	} else {
		curFiles := make(map[string]string)
		_ = filepath.WalkDir(repoDir, func(cur string, d fs.DirEntry, wErr error) error {
			if wErr != nil {
				return nil
			}
			if d.IsDir() {
				name := d.Name()
				if name == ".git" || name == "node_modules" || name == ".venv" || name == "vendor" {
					return filepath.SkipDir
				}
				return nil
			}
			rel, rErr := filepath.Rel(repoDir, cur)
			if rErr != nil {
				return nil
			}
			slashRel := filepath.ToSlash(rel)
			if overlaySet[slashRel] || isPathInsideDir(slashRel, specDir) {
				return nil
			}
			curFiles[slashRel] = hashRegularFileOrSymlink(cur)
			return nil
		})
		for rel, oldH := range repoBase.TrackedHashes {
			if isPathInsideDir(rel, specDir) {
				continue
			}
			if curFiles[rel] != oldH {
				return nil, fmt.Sprintf("spec_only guardrail violation: file outside %s was modified or deleted (%s)", specDir, rel)
			}
		}
		for rel := range curFiles {
			if _, ok := repoBase.TrackedHashes[rel]; !ok {
				return nil, fmt.Sprintf("spec_only guardrail violation: created file outside %s (%s)", specDir, rel)
			}
		}
	}

	written := make([]string, 0, len(writtenSet))
	for rel := range writtenSet {
		written = append(written, rel)
	}
	sort.Strings(written)
	return written, ""
}

func rollbackAssistantWorkspace(
	repoDir, specDir string,
	gitBase assistantGitBaseline,
	specBak specDirBackup,
	repoBase repoFilesBaseline,
	overlaySet map[string]bool,
) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// 1. 还原 .git/ 元数据备份并清理新增的元数据文件
	if gitBase.IsGitRepo {
		collectMetaPaths(repoDir, gitBase.GitDir, gitBase.CommonDir, func(absPath string, _ bool) {
			if _, existed := gitBase.MetaHashes[absPath]; !existed {
				_ = os.Remove(absPath)
			}
		})
		for absPath, bak := range gitBase.MetaBackups {
			_ = os.MkdirAll(filepath.Dir(absPath), 0o755)
			_ = os.WriteFile(absPath, bak.Data, bak.Mode)
		}
	}

	// 2. 还原 <spec_dir> 之外的工作区文件
	if repoBase.IsGitRepo {
		// 删除新增的未跟踪文件（<spec_dir> 之外）
		curUntracked, _ := runGitReadOnly(ctx, repoDir, "ls-files", "--others", "--exclude-standard", "-z")
		for _, rel := range splitNul(curUntracked) {
			rel = filepath.ToSlash(rel)
			if rel == "" || overlaySet[rel] || isPathInsideDir(rel, specDir) {
				continue
			}
			if _, existed := repoBase.UntrackedSet[rel]; !existed {
				_ = os.RemoveAll(filepath.Join(repoDir, filepath.FromSlash(rel)))
			}
		}
		// 恢复被修改或删除的跟踪文件
		toCheckout := make([]string, 0)
		for rel, oldH := range repoBase.TrackedHashes {
			if isPathInsideDir(rel, specDir) {
				continue
			}
			abs := filepath.Join(repoDir, filepath.FromSlash(rel))
			if hashRegularFileOrSymlink(abs) != oldH {
				if bak, wasDirty := repoBase.DirtyBackups[rel]; wasDirty {
					_ = os.MkdirAll(filepath.Dir(abs), 0o755)
					_ = os.WriteFile(abs, bak.Data, bak.Mode)
				} else {
					toCheckout = append(toCheckout, rel)
				}
			}
		}
		if len(toCheckout) > 0 {
			args := append([]string{"checkout", "--"}, toCheckout...)
			_, _ = runGitCommand(ctx, repoDir, args...)
		}
		// 恢复原有未跟踪文件（若被改动）
		for rel, bak := range repoBase.DirtyBackups {
			if isPathInsideDir(rel, specDir) {
				continue
			}
			if _, isUntracked := repoBase.UntrackedSet[rel]; isUntracked {
				abs := filepath.Join(repoDir, filepath.FromSlash(rel))
				_ = os.MkdirAll(filepath.Dir(abs), 0o755)
				_ = os.WriteFile(abs, bak.Data, bak.Mode)
			}
		}
	} else {
		_ = filepath.WalkDir(repoDir, func(cur string, d fs.DirEntry, wErr error) error {
			if wErr != nil || d.IsDir() {
				return nil
			}
			rel, rErr := filepath.Rel(repoDir, cur)
			if rErr != nil {
				return nil
			}
			slashRel := filepath.ToSlash(rel)
			if overlaySet[slashRel] || isPathInsideDir(slashRel, specDir) {
				return nil
			}
			if _, existed := repoBase.TrackedHashes[slashRel]; !existed {
				_ = os.Remove(cur)
			}
			return nil
		})
		for rel, bak := range repoBase.DirtyBackups {
			abs := filepath.Join(repoDir, filepath.FromSlash(rel))
			_ = os.MkdirAll(filepath.Dir(abs), 0o755)
			_ = os.WriteFile(abs, bak.Data, bak.Mode)
		}
	}

	// 3. 完整还原 <spec_dir>/**：先删新增文件，再按备份写回既有文件；若原本不存在则移除空目录
	absSpec := specBak.AbsSpecDir
	if !specBak.Existed {
		_ = os.RemoveAll(absSpec)
		return
	}
	if info, err := os.Lstat(absSpec); err == nil && info.Mode()&os.ModeSymlink != 0 {
		_ = os.Remove(absSpec)
	}
	_ = os.MkdirAll(absSpec, 0o755)
	_ = filepath.WalkDir(absSpec, func(cur string, d fs.DirEntry, wErr error) error {
		if wErr != nil || cur == absSpec {
			return nil
		}
		rel, rErr := filepath.Rel(repoDir, cur)
		if rErr != nil {
			return nil
		}
		slashRel := filepath.ToSlash(rel)
		if d.Type()&os.ModeSymlink != 0 {
			_ = os.Remove(cur)
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if _, existed := specBak.Files[slashRel]; !existed {
			_ = os.Remove(cur)
		}
		return nil
	})
	for rel, bak := range specBak.Files {
		abs := filepath.Join(repoDir, filepath.FromSlash(rel))
		_ = os.MkdirAll(filepath.Dir(abs), 0o755)
		_ = os.WriteFile(abs, bak.Data, bak.Mode)
	}
}

func isPathInsideDir(relPosix, dirPosix string) bool {
	return relPosix == dirPosix || strings.HasPrefix(relPosix, dirPosix+"/")
}

func splitNul(s string) []string {
	if s == "" {
		return nil
	}
	parts := strings.Split(s, "\x00")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func hashRegularFileOrSymlink(absPath string) string {
	info, err := os.Lstat(absPath)
	if err != nil {
		return ""
	}
	if info.Mode()&os.ModeSymlink != 0 {
		if target, lErr := os.Readlink(absPath); lErr == nil {
			sum := sha256.Sum256([]byte("symlink:" + target))
			return hex.EncodeToString(sum[:])
		}
		return "symlink"
	}
	if info.IsDir() {
		return "dir"
	}
	data, err := os.ReadFile(absPath)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}
