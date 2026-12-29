package ir

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/utils"
)

// MaxWorkflowSteps 限制单条工作流定义允许的最大步骤数，防止超大 DAG 传递闭包放大 CPU/内存开销。
const MaxWorkflowSteps = 100

var (
	stepKeyPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	stepRefPattern  = regexp.MustCompile(`\$\{steps\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_-]+)\}`)
	paramRefPattern = regexp.MustCompile(`\$\{params\.([A-Za-z0-9_.-]+)\}`)
	anyVarPattern   = regexp.MustCompile(`\$\{([^}]*)\}`)
)

// RunVars 封装运行期注入的 ${run.spec_path} 与 ${run.branch} 模板变量。
type RunVars struct {
	SpecPath string
	Branch   string
}

// Definition 表示 forgeflow 收敛后的三节点工作流 IR 定义（RFC 003 / Spec 002 B1 / Spec 003 B1）。
type Definition struct {
	SchemaVersion string            `json:"schema_version,omitempty"`
	Params        map[string]any    `json:"params,omitempty"`
	Steps         []StepDef         `json:"steps"`
	Outputs       map[string]string `json:"outputs,omitempty"`
	UILayout      json.RawMessage   `json:"ui_layout,omitempty"`

	// 以下为静态解析后的派生索引（不序列化）。
	StepMap     map[string]*StepDef        `json:"-"`
	Ancestors   map[string]map[string]bool `json:"-"`
	Descendants map[string]map[string]bool `json:"-"`
	TopoOrder   []string                   `json:"-"`
}

// RetryPolicy 定义步骤重试策略。
type RetryPolicy struct {
	Limit       int `json:"limit"`
	IntervalSec int `json:"interval_sec"`
}

// OutputSpec 定义统一的节点输出提取规则（Spec 002 B3）。
type OutputSpec struct {
	From string `json:"from"`
	Path string `json:"path"`
}

// StepDef 定义工作流单个步骤的公共字段与私有 with 配置（仅支持 agent / command / approval）。
type StepDef struct {
	Key        string                `json:"key"`
	Name       string                `json:"name"`
	Type       string                `json:"type"`
	DependsOn  []string              `json:"depends_on,omitempty"`
	TimeoutSec *int                  `json:"timeout_sec,omitempty"`
	Retry      *RetryPolicy          `json:"retry,omitempty"`
	Outputs    map[string]OutputSpec `json:"outputs,omitempty"`
	With       json.RawMessage       `json:"with,omitempty"`

	// 解析后的类型化 with 配置（仅对应 Type 非 nil）。
	CommandWith  *CommandWith  `json:"-"`
	ApprovalWith *ApprovalWith `json:"-"`
	AgentWith    *AgentWith    `json:"-"`
}

// CommandWith 定义 command 节点专属配置（Spec 002 B10）。
type CommandWith struct {
	Cmd string            `json:"cmd"`
	Env map[string]string `json:"env,omitempty"`
}

// OnRejectRetryConfig 定义 approval 节点人工审批打回重试配置（Spec 002 B2 / B11）。
type OnRejectRetryConfig struct {
	TargetStepKey string `json:"target_step_key"`
	MaxRetries    int    `json:"max_retries,omitempty"`
}

// ApprovalWith 定义 approval 节点专属配置（Spec 002 B11）。
type ApprovalWith struct {
	Message       string               `json:"message,omitempty"`
	ReviewFiles   []string             `json:"review_files,omitempty"`
	ShowGitDiff   *bool                `json:"show_git_diff,omitempty"`
	OnRejectRetry *OnRejectRetryConfig `json:"on_reject_retry,omitempty"`
}

// EffectiveShowGitDiff 返回 approval 节点是否展示 Git Diff（默认 true）。
func (a *ApprovalWith) EffectiveShowGitDiff() bool {
	if a == nil || a.ShowGitDiff == nil {
		return true
	}
	return *a.ShowGitDiff
}

// MaterializedSkillFile 表示物化进 Run 快照的 Skill 附属文件。
type MaterializedSkillFile struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// MaterializedSkill 表示物化进 Run 快照的完整 Skill 资产。
type MaterializedSkill struct {
	Key         string                  `json:"key"`
	Name        string                  `json:"name"`
	Description string                  `json:"description,omitempty"`
	Content     string                  `json:"content"`
	Files       []MaterializedSkillFile `json:"files,omitempty"`
}

// MaterializedAgentProfile 表示物化进 Run 快照并下发给 Worker 的逻辑 CLI Agent 角色档案（无明文密钥）。
type MaterializedAgentProfile struct {
	Key            string              `json:"key"`
	Name           string              `json:"name"`
	PinnedWorkerID *int64              `json:"pinned_worker_id,omitempty"`
	CLIType        string              `json:"cli_type"`
	AgentsMD       string              `json:"agents_md,omitempty"`
	SystemPrompt   string              `json:"system_prompt,omitempty"`
	PermissionMode string              `json:"permission_mode"`
	ExtraArgs      []string            `json:"extra_args,omitempty"`
	Skills         []MaterializedSkill `json:"skills,omitempty"`
}

// BoundWorkerMeta 表示触发 Run 时目标 Project 所属 Worker 的元信息，用于兼容校验（Spec 003 B2）。
type BoundWorkerMeta struct {
	ID           int64
	Name         string
	IsBuiltin    bool
	AllowedRoots []string
	Runtimes     []string // 已发现且可用的 cli_type 列表
}

// AgentWith 定义统一 CLI agent 节点专属配置（Spec 003 B1）。
type AgentWith struct {
	AgentRef          string                    `json:"agent_ref"`
	Prompt            string                    `json:"prompt"`
	InputFiles        []string                  `json:"input_files,omitempty"`
	PermissionMode    string                    `json:"permission_mode,omitempty"`
	WritePaths        []string                  `json:"write_paths,omitempty"`
	OutputFormat      string                    `json:"output_format,omitempty"`
	OutputFile        string                    `json:"output_file,omitempty"`
	FailOnReject      bool                      `json:"fail_on_reject,omitempty"`
	FallbackCLITypes  []string                  `json:"fallback_cli_types,omitempty"`
	MaterializedAgent *MaterializedAgentProfile `json:"materialized_agent,omitempty"`
}

// EffectivePermissionMode 返回 agent 节点的有效权限模式（优先步骤收紧覆盖，否则继承物化 Agent 默认值）。
func (s *StepDef) EffectivePermissionMode() string {
	if s == nil || s.Type != consts.StepTypeAgent || s.AgentWith == nil {
		return ""
	}
	if m := strings.TrimSpace(s.AgentWith.PermissionMode); m != "" {
		return m
	}
	if s.AgentWith.MaterializedAgent != nil {
		return strings.TrimSpace(s.AgentWith.MaterializedAgent.PermissionMode)
	}
	return ""
}

// IsWritable 判断步骤是否属于可写步骤（任意 command 或有效 permission_mode != "readonly" 的 agent，RFC 003 / Spec 002 B2）。
func (s *StepDef) IsWritable() bool {
	if s == nil {
		return false
	}
	switch s.Type {
	case consts.StepTypeCommand:
		return true
	case consts.StepTypeAgent:
		mode := s.EffectivePermissionMode()
		// 尚未解析默认权限时按保守可写处理（经 ResolveWorkflowBindings 解析后必为明确值）
		return mode != "readonly"
	default:
		return false
	}
}

// ValidateDefinition 对 workflows.definition 执行完整静态定义、三节点类型、DAG、路径、变量引用与线性约束预检。
func ValidateDefinition(raw json.RawMessage) (*Definition, error) {
	if len(raw) == 0 {
		return nil, errors.New("definition: must be a non-empty JSON object")
	}

	var rawMap map[string]any
	if err := json.Unmarshal(raw, &rawMap); err != nil || rawMap == nil {
		return nil, errors.New("definition: must be a valid JSON object")
	}

	// Spec 002 B2 / Spec 003 B2: 禁止顶层已移除的 models / workspace / assistants 与任意层级明文 api_key。
	if _, has := rawMap["models"]; has {
		return nil, errors.New("definition.models: models configuration is no longer supported; use CLI agents via agent_ref")
	}
	if _, has := rawMap["workspace"]; has {
		return nil, errors.New("definition.workspace: template-level workspace is no longer supported; bind a Project when triggering a Run")
	}
	if _, has := rawMap["assistants"]; has {
		return nil, errors.New("definition.assistants: workflow-level assistants are no longer supported")
	}
	if fieldPath, found := findPlaintextAPIKey(rawMap, "definition"); found {
		return nil, fmt.Errorf("%s: plaintext api_key is forbidden", fieldPath)
	}

	var def Definition
	if err := json.Unmarshal(raw, &def); err != nil {
		return nil, fmt.Errorf("definition: invalid schema: %w", err)
	}
	if def.SchemaVersion == "" {
		def.SchemaVersion = "v1"
	}

	if len(def.Steps) == 0 {
		return nil, errors.New("definition.steps: must be a non-empty array")
	}
	if len(def.Steps) > MaxWorkflowSteps {
		return nil, fmt.Errorf("definition.steps: exceeds maximum allowed steps (%d)", MaxWorkflowSteps)
	}

	def.StepMap = make(map[string]*StepDef, len(def.Steps))
	for i := range def.Steps {
		s := &def.Steps[i]
		prefix := fmt.Sprintf("definition.steps[%d]", i)
		if strings.TrimSpace(s.Key) == "" {
			return nil, fmt.Errorf("%s.key: is required", prefix)
		}
		if !stepKeyPattern.MatchString(s.Key) {
			return nil, fmt.Errorf("%s.key: invalid step key %q (must match ^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$)", prefix, s.Key)
		}
		if _, dup := def.StepMap[s.Key]; dup {
			return nil, fmt.Errorf("%s.key: duplicate step key %q", prefix, s.Key)
		}
		if strings.TrimSpace(s.Name) == "" {
			return nil, fmt.Errorf("%s.name: is required", prefix)
		}
		if !isValidStepType(s.Type) {
			return nil, fmt.Errorf("%s.type: unsupported step type %q (allowed: agent, command, approval)", prefix, s.Type)
		}
		if s.TimeoutSec != nil && *s.TimeoutSec <= 0 {
			return nil, fmt.Errorf("%s.timeout_sec: must be a positive integer", prefix)
		}
		if s.Retry != nil {
			if s.Retry.Limit < 0 {
				return nil, fmt.Errorf("%s.retry.limit: must be >= 0", prefix)
			}
			if s.Retry.IntervalSec < 0 {
				return nil, fmt.Errorf("%s.retry.interval_sec: must be >= 0", prefix)
			}
		}
		if err := validateStepOutputs(prefix, s); err != nil {
			return nil, err
		}
		if err := parseAndValidateStepWith(prefix, s); err != nil {
			return nil, err
		}
		def.StepMap[s.Key] = s
	}

	if err := buildAndValidateDAG(&def); err != nil {
		return nil, err
	}

	// Spec 002 B2: 校验 approval.with.on_reject_retry.target_step_key 必须指向该审批节点的上游祖先 agent 节点。
	for i := range def.Steps {
		s := &def.Steps[i]
		if s.Type == consts.StepTypeApproval && s.ApprovalWith != nil && s.ApprovalWith.OnRejectRetry != nil {
			target := strings.TrimSpace(s.ApprovalWith.OnRejectRetry.TargetStepKey)
			prefix := fmt.Sprintf("definition.steps[%d].with.on_reject_retry", i)
			targetStep, exists := def.StepMap[target]
			if !exists {
				return nil, fmt.Errorf("%s.target_step_key: target step %q does not exist", prefix, target)
			}
			if targetStep.Type != consts.StepTypeAgent {
				return nil, fmt.Errorf("%s.target_step_key: target step %q must be of type agent", prefix, target)
			}
			if !def.Ancestors[s.Key][target] {
				return nil, fmt.Errorf("%s.target_step_key: target step %q must be an upstream ancestor of %q", prefix, target, s.Key)
			}
		}
	}

	// Spec 002 B2 & Spec 003 B2: 单 Run 可写线性约束与并行 readonly 节点 output_file 去重。
	// 若 agent 节点尚未解析默认权限（未调用 ResolveWorkflowBindings），先对已知为可写（command 或显式非 readonly agent）的步骤校验线性。
	if err := validateConcurrencyAndPermissions(&def, false); err != nil {
		return nil, err
	}

	// Spec 002 B2: 校验所有变量表达式与上游步骤输出引用。
	if err := validateStepReferences(&def); err != nil {
		return nil, err
	}

	return &def, nil
}

func findPlaintextAPIKey(v any, curPath string) (string, bool) {
	switch val := v.(type) {
	case map[string]any:
		for k, child := range val {
			lower := strings.ToLower(k)
			nextPath := curPath + "." + k
			if lower == "api_key" || lower == "apikey" {
				return nextPath, true
			}
			if foundPath, ok := findPlaintextAPIKey(child, nextPath); ok {
				return foundPath, true
			}
		}
	case []any:
		for idx, item := range val {
			nextPath := fmt.Sprintf("%s[%d]", curPath, idx)
			if foundPath, ok := findPlaintextAPIKey(item, nextPath); ok {
				return foundPath, true
			}
		}
	}
	return "", false
}

func isValidStepType(t string) bool {
	switch t {
	case consts.StepTypeAgent, consts.StepTypeCommand, consts.StepTypeApproval:
		return true
	default:
		return false
	}
}

func validateStepOutputs(prefix string, s *StepDef) error {
	for key, spec := range s.Outputs {
		op := fmt.Sprintf("%s.outputs.%s", prefix, key)
		if !stepKeyPattern.MatchString(key) {
			return fmt.Errorf("%s: invalid output key", op)
		}
		if strings.TrimSpace(spec.Path) == "" {
			return fmt.Errorf("%s.path: is required", op)
		}
		switch spec.From {
		case "file":
			if !containsTemplateVar(spec.Path) {
				if _, err := ValidateSafeRelPath(spec.Path); err != nil {
					return fmt.Errorf("%s.path: %w", op, err)
				}
			}
		case "json":
			if !strings.HasPrefix(spec.Path, "$.") || len(spec.Path) <= 2 {
				return fmt.Errorf("%s.path: json output path must start with '$.'", op)
			}
		case "builtin":
			if !isValidBuiltinOutput(s.Type, spec.Path) {
				return fmt.Errorf("%s.path: unsupported builtin field %q for step type %q", op, spec.Path, s.Type)
			}
		default:
			return fmt.Errorf("%s.from: must be one of file, json, builtin", op)
		}
	}
	return nil
}

func isValidBuiltinOutput(stepType, field string) bool {
	switch stepType {
	case consts.StepTypeCommand:
		return field == "exit_code"
	case consts.StepTypeAgent:
		return field == "changed_files" || field == "exit_code" || field == "commit_sha"
	case consts.StepTypeApproval:
		return field == "decision" || field == "approved" || field == "comment"
	default:
		return false
	}
}

func parseAndValidateStepWith(prefix string, s *StepDef) error {
	raw := s.With
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	var obj map[string]any
	if err := json.Unmarshal(raw, &obj); err != nil || obj == nil {
		return fmt.Errorf("%s.with: must be a JSON object", prefix)
	}

	switch s.Type {
	case consts.StepTypeCommand:
		var cw CommandWith
		if err := json.Unmarshal(raw, &cw); err != nil {
			return fmt.Errorf("%s.with: invalid command config: %w", prefix, err)
		}
		if strings.TrimSpace(cw.Cmd) == "" {
			return fmt.Errorf("%s.with.cmd: is required for command step", prefix)
		}
		s.CommandWith = &cw

	case consts.StepTypeApproval:
		var aw ApprovalWith
		if err := json.Unmarshal(raw, &aw); err != nil {
			return fmt.Errorf("%s.with: invalid approval config: %w", prefix, err)
		}
		for idx, rf := range aw.ReviewFiles {
			if !containsTemplateVar(rf) {
				if _, err := ValidateSafeRelPath(rf); err != nil {
					return fmt.Errorf("%s.with.review_files[%d]: %w", prefix, idx, err)
				}
			}
		}
		if aw.OnRejectRetry != nil {
			if strings.TrimSpace(aw.OnRejectRetry.TargetStepKey) == "" {
				return fmt.Errorf("%s.with.on_reject_retry.target_step_key: is required", prefix)
			}
			if aw.OnRejectRetry.MaxRetries < 0 || aw.OnRejectRetry.MaxRetries > 10 {
				return fmt.Errorf("%s.with.on_reject_retry.max_retries: must be between 1 and 10", prefix)
			}
			if aw.OnRejectRetry.MaxRetries == 0 {
				aw.OnRejectRetry.MaxRetries = 3
			}
		}
		s.ApprovalWith = &aw

	case consts.StepTypeAgent:
		for _, deprecated := range []string{"model_ref", "assistant_ref", "on_reject"} {
			if _, has := obj[deprecated]; has {
				return fmt.Errorf("%s.with.%s: field is no longer supported in 3-node workflow", prefix, deprecated)
			}
		}
		var aw AgentWith
		if err := json.Unmarshal(raw, &aw); err != nil {
			return fmt.Errorf("%s.with: invalid agent config: %w", prefix, err)
		}
		if strings.TrimSpace(aw.AgentRef) == "" {
			return fmt.Errorf("%s.with.agent_ref: is required for agent step", prefix)
		}
		if strings.TrimSpace(aw.Prompt) == "" {
			return fmt.Errorf("%s.with.prompt: is required for agent step", prefix)
		}
		if m := strings.TrimSpace(aw.PermissionMode); m != "" {
			if utils.PermissionModeRank(m) == 0 {
				return fmt.Errorf("%s.with.permission_mode: must be 'readonly', 'write_paths', or 'full_auto'", prefix)
			}
			aw.PermissionMode = m
		}
		if aw.OutputFormat == "" {
			aw.OutputFormat = "text"
		}
		if aw.OutputFormat != "text" && aw.OutputFormat != "json" {
			return fmt.Errorf("%s.with.output_format: must be 'text' or 'json'", prefix)
		}
		if aw.FailOnReject && aw.OutputFormat != "json" {
			return fmt.Errorf("%s.with.fail_on_reject: requires output_format='json'", prefix)
		}
		for idx, f := range aw.InputFiles {
			if !containsTemplateVar(f) {
				if _, err := ValidateSafeRelPath(f); err != nil {
					return fmt.Errorf("%s.with.input_files[%d]: %w", prefix, idx, err)
				}
			}
		}
		for idx, wp := range aw.WritePaths {
			if _, _, err := utils.ValidateWritePathPattern(wp); err != nil {
				return fmt.Errorf("%s.with.write_paths[%d]: %w", prefix, idx, err)
			}
		}
		if aw.OutputFile != "" && !containsTemplateVar(aw.OutputFile) {
			if _, err := ValidateSafeRelPath(aw.OutputFile); err != nil {
				return fmt.Errorf("%s.with.output_file: %w", prefix, err)
			}
		}
		for idx, fb := range aw.FallbackCLITypes {
			if !utils.IsSupportedCLIType(fb) {
				return fmt.Errorf("%s.with.fallback_cli_types[%d]: unsupported cli_type %q", prefix, idx, fb)
			}
		}
		s.AgentWith = &aw
	}
	return nil
}

func buildAndValidateDAG(def *Definition) error {
	for i := range def.Steps {
		s := &def.Steps[i]
		for _, dep := range s.DependsOn {
			if dep == s.Key {
				return fmt.Errorf("definition.steps[%d].depends_on: step %q cannot depend on itself", i, s.Key)
			}
			if _, ok := def.StepMap[dep]; !ok {
				return fmt.Errorf("definition.steps[%d].depends_on: step %q depends on unknown step %q", i, s.Key, dep)
			}
		}
	}

	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(def.Steps))
	topo := make([]string, 0, len(def.Steps))
	var dfs func(key string) error
	dfs = func(key string) error {
		state[key] = visiting
		for _, dep := range def.StepMap[key].DependsOn {
			switch state[dep] {
			case visiting:
				return fmt.Errorf("definition.steps: cycle detected involving %q and %q", key, dep)
			case unvisited:
				if err := dfs(dep); err != nil {
					return err
				}
			}
		}
		state[key] = visited
		topo = append(topo, key)
		return nil
	}
	for i := range def.Steps {
		if state[def.Steps[i].Key] == unvisited {
			if err := dfs(def.Steps[i].Key); err != nil {
				return err
			}
		}
	}
	def.TopoOrder = topo

	def.Ancestors = make(map[string]map[string]bool, len(def.Steps))
	def.Descendants = make(map[string]map[string]bool, len(def.Steps))
	for i := range def.Steps {
		k := def.Steps[i].Key
		def.Ancestors[k] = make(map[string]bool)
		def.Descendants[k] = make(map[string]bool)
	}

	var collectAncestors func(key string) map[string]bool
	collectAncestors = func(key string) map[string]bool {
		if len(def.Ancestors[key]) > 0 {
			return def.Ancestors[key]
		}
		anc := def.Ancestors[key]
		for _, dep := range def.StepMap[key].DependsOn {
			anc[dep] = true
			for grand := range collectAncestors(dep) {
				anc[grand] = true
			}
		}
		return anc
	}
	for i := range def.Steps {
		k := def.Steps[i].Key
		for anc := range collectAncestors(k) {
			def.Descendants[anc][k] = true
		}
	}
	return nil
}

// validateConcurrencyAndPermissions 校验单调权限收紧、write_paths 合法性、output_file 命中约束，
// 以及 RFC 003 / Spec 002 B2 单 Run 严格隔离约束（任何可写步骤不得与任何其他步骤并发；并行 readonly 节点 output_file 不可重名）。
func validateConcurrencyAndPermissions(def *Definition, agentsResolved bool) error {
	for i := range def.Steps {
		s := &def.Steps[i]
		if s.Type != consts.StepTypeAgent || s.AgentWith == nil {
			continue
		}
		aw := s.AgentWith
		prefix := fmt.Sprintf("definition.steps[%d].with", i)

		if aw.MaterializedAgent != nil {
			agentRank := utils.PermissionModeRank(aw.MaterializedAgent.PermissionMode)
			if agentRank == 0 {
				return fmt.Errorf("%s.agent_ref: agent %q has invalid permission_mode %q", prefix, aw.AgentRef, aw.MaterializedAgent.PermissionMode)
			}
			if aw.PermissionMode != "" {
				stepRank := utils.PermissionModeRank(aw.PermissionMode)
				if stepRank > agentRank {
					return fmt.Errorf("%s.permission_mode: cannot widen agent %q permission from %q to %q",
						prefix, aw.AgentRef, aw.MaterializedAgent.PermissionMode, aw.PermissionMode)
				}
			}
		}

		effMode := s.EffectivePermissionMode()
		if effMode == "" && !agentsResolved {
			// 未解析 Agent 默认权限前跳过有效 write_paths 强校验，待 ResolveWorkflowBindings 校验。
			continue
		}
		if effMode == "write_paths" {
			if err := utils.ValidateWritePaths(aw.WritePaths); err != nil {
				return fmt.Errorf("%s: %w", prefix, err)
			}
			if aw.OutputFile != "" && !containsTemplateVar(aw.OutputFile) {
				cleanOut, err := ValidateSafeRelPath(aw.OutputFile)
				if err != nil {
					return fmt.Errorf("%s.output_file: %w", prefix, err)
				}
				if !utils.MatchWritePaths(cleanOut, aw.WritePaths, utils.IsCaseInsensitiveFS()) {
					return fmt.Errorf("%s.output_file: %q must match step write_paths rules", prefix, cleanOut)
				}
			}
		}
	}

	// 单 Run 并发约束：任何可写步骤不得与任何其他步骤并发；并行 readonly 节点的 output_file 不可重名。
	for i := 0; i < len(def.Steps); i++ {
		for j := i + 1; j < len(def.Steps); j++ {
			a, b := &def.Steps[i], &def.Steps[j]
			if def.Ancestors[a.Key][b.Key] || def.Ancestors[b.Key][a.Key] {
				continue
			}
			// 存在明确先后顺序时已跳过；此处 a 与 b 在 DAG 中可并发执行。
			aWritable := isKnownWritable(a, agentsResolved)
			bWritable := isKnownWritable(b, agentsResolved)
			if aWritable || bWritable {
				return fmt.Errorf("definition.steps: writable step %q and step %q cannot run concurrently; add depends_on to serialize writable steps", a.Key, b.Key)
			}
			if a.Type == consts.StepTypeAgent && b.Type == consts.StepTypeAgent &&
				a.AgentWith != nil && b.AgentWith != nil &&
				strings.TrimSpace(a.AgentWith.OutputFile) != "" && strings.TrimSpace(b.AgentWith.OutputFile) != "" &&
				!containsTemplateVar(a.AgentWith.OutputFile) && !containsTemplateVar(b.AgentWith.OutputFile) {
				ca, err1 := ValidateSafeRelPath(a.AgentWith.OutputFile)
				cb, err2 := ValidateSafeRelPath(b.AgentWith.OutputFile)
				if err1 == nil && err2 == nil && strings.EqualFold(ca, cb) {
					return fmt.Errorf("definition.steps: parallel readonly steps %q and %q must not share output_file %q", a.Key, b.Key, ca)
				}
			}
		}
	}
	return nil
}

func isKnownWritable(s *StepDef, agentsResolved bool) bool {
	if s.Type == consts.StepTypeCommand {
		return true
	}
	if s.Type == consts.StepTypeAgent {
		mode := s.EffectivePermissionMode()
		if mode == "" {
			// 未解析 Agent 前，仅在明确知道为非 readonly 时才判可写；解析后必有明确值。
			return agentsResolved
		}
		return mode != "readonly"
	}
	return false
}

func validateStepReferences(def *Definition) error {
	for i := range def.Steps {
		s := &def.Steps[i]
		var withVal any
		if len(s.With) > 0 {
			if err := json.Unmarshal(s.With, &withVal); err != nil {
				return fmt.Errorf("definition.steps[%d].with: invalid json: %w", i, err)
			}
		}
		var refs []string
		collectStrings(withVal, &refs)
		for _, outSpec := range s.Outputs {
			if outSpec.Path != "" {
				refs = append(refs, outSpec.Path)
			}
		}
		for _, text := range refs {
			if err := validateAllowedVarExpressions(text, fmt.Sprintf("definition.steps[%d]", i)); err != nil {
				return err
			}
			matches := stepRefPattern.FindAllStringSubmatch(text, -1)
			for _, m := range matches {
				refStep, refOut := m[1], m[2]
				if !def.Ancestors[s.Key][refStep] {
					return fmt.Errorf("definition.steps[%d].with: step %q references non-upstream step %q", i, s.Key, refStep)
				}
				targetStep := def.StepMap[refStep]
				if _, ok := targetStep.Outputs[refOut]; !ok {
					return fmt.Errorf("definition.steps[%d].with: step %q references undeclared output %q of step %q", i, s.Key, refOut, refStep)
				}
			}
		}
	}

	for outKey, expr := range def.Outputs {
		if err := validateAllowedVarExpressions(expr, fmt.Sprintf("definition.outputs.%s", outKey)); err != nil {
			return err
		}
		matches := stepRefPattern.FindAllStringSubmatch(expr, -1)
		for _, m := range matches {
			refStep, refOut := m[1], m[2]
			targetStep, exists := def.StepMap[refStep]
			if !exists {
				return fmt.Errorf("definition.outputs.%s: references unknown step %q", outKey, refStep)
			}
			if _, ok := targetStep.Outputs[refOut]; !ok {
				return fmt.Errorf("definition.outputs.%s: references undeclared output %q of step %q", outKey, refOut, refStep)
			}
		}
	}
	return nil
}

// validateAllowedVarExpressions 检查字符串中所有 ${...} 模板变量，仅允许 ${run.spec_path}、${run.branch}、${params.<k>}、${steps.<k>.outputs.<k>}；
// 对 command.with.cmd 中的 shell 变量（如 ${VAR:-default}）不误判，但拒绝明确的未知 run./steps./params. 引用。
func validateAllowedVarExpressions(text, loc string) error {
	for _, m := range anyVarPattern.FindAllStringSubmatch(text, -1) {
		inner := m[1]
		switch {
		case inner == "run.spec_path" || inner == "run.branch":
			continue
		case strings.HasPrefix(inner, "run."):
			return fmt.Errorf("%s: unsupported run variable ${%s} (only ${run.spec_path} and ${run.branch} are allowed)", loc, inner)
		case strings.HasPrefix(inner, "params."):
			if !paramRefPattern.MatchString("${" + inner + "}") {
				return fmt.Errorf("%s: invalid param variable ${%s}", loc, inner)
			}
		case strings.HasPrefix(inner, "steps."):
			if !stepRefPattern.MatchString("${" + inner + "}") {
				return fmt.Errorf("%s: invalid step output reference ${%s}", loc, inner)
			}
		}
	}
	return nil
}

// ReferencesRunSpecPath 判断工作流定义中是否引用了 ${run.spec_path}（若引用则触发 Run 时 spec_path 必填，Spec 002 B4）。
func ReferencesRunSpecPath(def *Definition) bool {
	if def == nil {
		return false
	}
	var texts []string
	for i := range def.Steps {
		s := &def.Steps[i]
		if len(s.With) > 0 {
			var v any
			if err := json.Unmarshal(s.With, &v); err == nil {
				collectStrings(v, &texts)
			}
		}
		for _, spec := range s.Outputs {
			texts = append(texts, spec.Path)
		}
	}
	for _, expr := range def.Outputs {
		texts = append(texts, expr)
	}
	for _, t := range texts {
		if strings.Contains(t, "${run.spec_path}") {
			return true
		}
	}
	return false
}

// ValidateAndMergeParams 合并默认 params 与触发请求 params，并校验所有引用的 ${params.<k>} 均已提供。
func ValidateAndMergeParams(def *Definition, reqParams map[string]any) (map[string]any, error) {
	merged := make(map[string]any, len(def.Params)+len(reqParams))
	for k, v := range def.Params {
		merged[k] = v
	}
	for k, v := range reqParams {
		merged[k] = v
	}

	required := collectRequiredParamKeys(def)
	for _, k := range required {
		if _, ok := merged[k]; !ok {
			return nil, fmt.Errorf("params.%s: required parameter is missing", k)
		}
	}
	return merged, nil
}

func collectRequiredParamKeys(def *Definition) []string {
	seen := make(map[string]bool)
	var keys []string
	var texts []string

	for i := range def.Steps {
		s := &def.Steps[i]
		if len(s.With) > 0 {
			var v any
			if err := json.Unmarshal(s.With, &v); err == nil {
				collectStrings(v, &texts)
			}
		}
		for _, spec := range s.Outputs {
			texts = append(texts, spec.Path)
		}
	}
	for _, expr := range def.Outputs {
		texts = append(texts, expr)
	}

	for _, text := range texts {
		for _, m := range paramRefPattern.FindAllStringSubmatch(text, -1) {
			k := m[1]
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	return keys
}

func collectStrings(v any, out *[]string) {
	switch val := v.(type) {
	case string:
		*out = append(*out, val)
	case map[string]any:
		for _, child := range val {
			collectStrings(child, out)
		}
	case []any:
		for _, item := range val {
			collectStrings(item, out)
		}
	}
}

func containsTemplateVar(s string) bool {
	return strings.Contains(s, "${")
}

// ValidateSafeRelPath 校验并规范化工作区内相对路径，禁止绝对路径、反斜杠与 `..` 路径穿越。
func ValidateSafeRelPath(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", errors.New("path must not be empty")
	}
	if strings.ContainsRune(trimmed, '\\') {
		return "", fmt.Errorf("invalid path %q: backslashes are not allowed", raw)
	}
	if strings.HasPrefix(trimmed, "/") || filepath.IsAbs(trimmed) {
		return "", fmt.Errorf("invalid path %q: absolute path is forbidden", raw)
	}
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == ".." {
			return "", fmt.Errorf("invalid path %q: path traversal '..' is forbidden", raw)
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", fmt.Errorf("invalid path %q: escapes workspace", raw)
	}
	return cleaned, nil
}

// ResolveRealPath 尽最大可能解析绝对路径的真实物理路径（若尾部子目录尚未存在，解析最深已存在祖先后再拼回）。
func ResolveRealPath(rawPath string) (string, error) {
	absPath, err := filepath.Abs(rawPath)
	if err != nil {
		return "", err
	}
	cur := filepath.Clean(absPath)
	var tail []string
	for {
		real, evalErr := filepath.EvalSymlinks(cur)
		if evalErr == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return filepath.Clean(real), nil
		}
		if !os.IsNotExist(evalErr) {
			return "", evalErr
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return filepath.Clean(absPath), nil
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

func isPathWithinRoot(realRoot, candidate string) bool {
	rel, err := filepath.Rel(realRoot, candidate)
	if err != nil {
		return false
	}
	return rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func resolveWorkspacePathInternal(workspaceDir, relPath string, forWrite bool) (string, string, error) {
	cleaned, err := ValidateSafeRelPath(relPath)
	if err != nil {
		return "", "", err
	}
	realRoot, err := ResolveRealPath(workspaceDir)
	if err != nil {
		return "", "", fmt.Errorf("resolve workspace root: %w", err)
	}

	segs := strings.Split(cleaned, "/")
	cur := realRoot
	for i, seg := range segs {
		next := filepath.Join(cur, seg)
		info, lErr := os.Lstat(next)
		if lErr != nil {
			if os.IsNotExist(lErr) {
				finalPath := next
				if i+1 < len(segs) {
					finalPath = filepath.Join(append([]string{next}, segs[i+1:]...)...)
				}
				if !isPathWithinRoot(realRoot, finalPath) {
					return "", "", fmt.Errorf("path %q escapes workspace", relPath)
				}
				return finalPath, cleaned, nil
			}
			return "", "", fmt.Errorf("stat workspace path %q: %w", relPath, lErr)
		}

		if info.Mode()&os.ModeSymlink != 0 {
			if forWrite && i == len(segs)-1 {
				return "", "", fmt.Errorf("path %q is a symlink and cannot be written", relPath)
			}
			resolved, sErr := filepath.EvalSymlinks(next)
			if sErr != nil {
				return "", "", fmt.Errorf("path %q contains unresolvable symlink: %w", relPath, sErr)
			}
			if !isPathWithinRoot(realRoot, resolved) {
				return "", "", fmt.Errorf("path %q escapes workspace via symlink", relPath)
			}
			cur = resolved
			continue
		}
		cur = next
	}

	if !isPathWithinRoot(realRoot, cur) {
		return "", "", fmt.Errorf("path %q escapes workspace", relPath)
	}
	return cur, cleaned, nil
}

// ResolveWorkspacePath 将相对路径安全解析至工作区根目录内，并逐级校验符号链接不逃逸出工作区。
func ResolveWorkspacePath(workspaceDir, relPath string) (string, string, error) {
	return resolveWorkspacePathInternal(workspaceDir, relPath, false)
}

// ResolveWorkspaceWritePath 将相对写入路径安全解析至工作区根目录内：除防符号链接逃逸外，同时禁止目标本身为符号链接。
func ResolveWorkspaceWritePath(workspaceDir, relPath string) (string, string, error) {
	return resolveWorkspacePathInternal(workspaceDir, relPath, true)
}

// RenderTemplate 渲染模板中的 ${run.spec_path}、${run.branch}、${params.<k>} 与 ${steps.<step_key>.outputs.<k>} 占位符。
func RenderTemplate(tmpl string, runVars RunVars, params map[string]any, stepOutputs map[string]map[string]any) (string, error) {
	res := strings.ReplaceAll(tmpl, "${run.spec_path}", runVars.SpecPath)
	res = strings.ReplaceAll(res, "${run.branch}", runVars.Branch)

	var renderErr error
	res = paramRefPattern.ReplaceAllStringFunc(res, func(match string) string {
		m := paramRefPattern.FindStringSubmatch(match)
		if len(m) != 2 {
			return match
		}
		val, ok := params[m[1]]
		if !ok {
			renderErr = fmt.Errorf("missing param %q", m[1])
			return ""
		}
		return formatTemplateValue(val)
	})
	if renderErr != nil {
		return "", renderErr
	}

	res = stepRefPattern.ReplaceAllStringFunc(res, func(match string) string {
		m := stepRefPattern.FindStringSubmatch(match)
		if len(m) != 3 {
			return match
		}
		outs, ok := stepOutputs[m[1]]
		if !ok {
			renderErr = fmt.Errorf("missing outputs for step %q", m[1])
			return ""
		}
		val, ok := outs[m[2]]
		if !ok {
			renderErr = fmt.Errorf("missing output %q on step %q", m[2], m[1])
			return ""
		}
		return formatTemplateValue(val)
	})
	if renderErr != nil {
		return "", renderErr
	}
	return res, nil
}

func formatTemplateValue(v any) string {
	switch val := v.(type) {
	case string:
		return val
	default:
		b, err := json.Marshal(val)
		if err != nil {
			return fmt.Sprintf("%v", val)
		}
		return string(b)
	}
}

// ExtractJSONPath 从已反序列化的 JSON 对象按 $.a.b 路径提取值。
func ExtractJSONPath(data any, expr string) (any, bool) {
	if !strings.HasPrefix(expr, "$.") {
		return nil, false
	}
	parts := strings.Split(strings.TrimPrefix(expr, "$."), ".")
	cur := data
	for _, part := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		next, exists := m[part]
		if !exists {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

// ResolveWorkflowBindings 解析并校验工作流中引用的所有 CLI Agent，检查单调权限收紧、write_paths、线性可写约束；
// 当 boundWorker != nil（触发 Run 时）额外校验目标 Worker 的 cli_type 与 pinned_worker_id 兼容性并物化完整快照（Spec 003 B2）。
func ResolveWorkflowBindings(
	raw json.RawMessage,
	boundWorker *BoundWorkerMeta,
	lookupAgent func(key string) (*MaterializedAgentProfile, error),
) (json.RawMessage, *Definition, error) {
	def, err := ValidateDefinition(raw)
	if err != nil {
		return nil, nil, err
	}

	hasAgentStep := false
	for i := range def.Steps {
		if def.Steps[i].Type == consts.StepTypeAgent {
			hasAgentStep = true
			break
		}
	}
	if !hasAgentStep {
		return raw, def, nil
	}

	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, nil, fmt.Errorf("definition: unmarshal raw document: %w", err)
	}
	rawSteps, ok := doc["steps"].([]any)
	if !ok {
		return nil, nil, errors.New("definition.steps: must be an array")
	}

	agentCache := make(map[string]*MaterializedAgentProfile)
	for i := range def.Steps {
		s := &def.Steps[i]
		if s.Type != consts.StepTypeAgent || s.AgentWith == nil {
			continue
		}
		agentRef := strings.TrimSpace(s.AgentWith.AgentRef)
		prof, hit := agentCache[agentRef]
		if !hit {
			if lookupAgent == nil {
				return nil, nil, fmt.Errorf("definition.steps[%d].with.agent_ref: agent resolver not configured", i)
			}
			var lErr error
			prof, lErr = lookupAgent(agentRef)
			if lErr != nil {
				return nil, nil, fmt.Errorf("definition.steps[%d].with.agent_ref: %w", i, lErr)
			}
			agentCache[agentRef] = prof
		}

		// 触发 Run 阶段（boundWorker != nil）校验目标 Project Worker 满足 cli_type 与可选 pinned_worker_id。
		if boundWorker != nil {
			if err := validateAgentWorkerCompatibility(boundWorker, prof); err != nil {
				return nil, nil, fmt.Errorf("definition.steps[%d].with.agent_ref: %w", i, err)
			}
		}

		s.AgentWith.MaterializedAgent = prof
		stepObj, _ := rawSteps[i].(map[string]any)
		withMap, _ := stepObj["with"].(map[string]any)
		if withMap == nil {
			withMap = make(map[string]any)
			stepObj["with"] = withMap
		}
		withMap["materialized_agent"] = prof
	}

	// 物化 Agent 档案后执行完整的权限单调收紧、write_paths 非空与单 Run 线性可写约束校验。
	if err := validateConcurrencyAndPermissions(def, true); err != nil {
		return nil, nil, err
	}

	resolvedRaw, err := json.Marshal(doc)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal resolved definition snapshot: %w", err)
	}
	resolvedDef, err := ValidateDefinition(resolvedRaw)
	if err != nil {
		return nil, nil, err
	}
	if err := validateConcurrencyAndPermissions(resolvedDef, true); err != nil {
		return nil, nil, err
	}
	return resolvedRaw, resolvedDef, nil
}

func validateAgentWorkerCompatibility(w *BoundWorkerMeta, prof *MaterializedAgentProfile) error {
	if w == nil || w.ID <= 0 {
		return fmt.Errorf("target project worker is required to run CLI agent %q", prof.Key)
	}
	if prof.PinnedWorkerID != nil && *prof.PinnedWorkerID != w.ID {
		return fmt.Errorf("CLI agent %q is pinned to worker_id=%d, incompatible with project worker_id=%d", prof.Key, *prof.PinnedWorkerID, w.ID)
	}
	for _, rt := range w.Runtimes {
		if rt == prof.CLIType {
			return nil
		}
	}
	return fmt.Errorf("project worker %q (id=%d) does not have available CLI runtime %q required by agent %q", w.Name, w.ID, prof.CLIType, prof.Key)
}
