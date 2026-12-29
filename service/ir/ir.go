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

	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/utils"
)

// MaxWorkflowSteps 限制单条工作流定义允许的最大步骤数，防止超大 DAG 传递闭包放大 CPU/内存开销。
const MaxWorkflowSteps = 100

var (
	envNamePattern  = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	stepKeyPattern  = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$`)
	stepRefPattern  = regexp.MustCompile(`\$\{steps\.([A-Za-z0-9_-]+)\.outputs\.([A-Za-z0-9_-]+)\}`)
	paramRefPattern = regexp.MustCompile(`\$\{params\.([A-Za-z0-9_.-]+)\}`)
)

// Definition 表示 forgeflow 统一的工作流 IR 定义。
type Definition struct {
	SchemaVersion string                           `json:"schema_version,omitempty"`
	Workspace     string                           `json:"workspace,omitempty"`
	Params        map[string]any                   `json:"params,omitempty"`
	Models        map[string]ModelConfig           `json:"models,omitempty"`
	Assistants    map[string]ResolvedAssistantMeta `json:"assistants,omitempty"`
	Steps         []StepDef                        `json:"steps"`
	Outputs       map[string]string                `json:"outputs,omitempty"`

	// 以下为静态解析后的派生索引（不序列化）。
	StepMap     map[string]*StepDef        `json:"-"`
	Ancestors   map[string]map[string]bool `json:"-"`
	Descendants map[string]map[string]bool `json:"-"`
}

// ModelConfig 定义顶层模型连接配置（LLM / Hugging Face）。
type ModelConfig struct {
	Provider    string   `json:"provider"`
	Model       string   `json:"model"`
	BaseURL     string   `json:"base_url,omitempty"`
	APIKeyEnv   string   `json:"api_key_env,omitempty"`
	Temperature *float64 `json:"temperature,omitempty"`
	MaxTokens   *int     `json:"max_tokens,omitempty"`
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

// StepDef 定义工作流单个步骤的公共字段与私有 with 配置。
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
	ChatWith     *ChatWith     `json:"-"`
	AgentWith    *AgentWith    `json:"-"`
	HarnessWith  *HarnessWith  `json:"-"`
}

// CommandWith 定义 command 节点专属配置。
type CommandWith struct {
	Cmd string            `json:"cmd"`
	Env map[string]string `json:"env,omitempty"`
}

// ApprovalWith 定义 approval 节点专属配置。
type ApprovalWith struct {
	Message string `json:"message,omitempty"`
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

// MaterializedAgentProfile 表示物化进 Run 快照并下发给 Worker 的独立 CLI Agent 配置（无明文密钥）。
type MaterializedAgentProfile struct {
	Key            string              `json:"key"`
	Name           string              `json:"name"`
	BindingMode    string              `json:"binding_mode"`
	WorkerID       *int64              `json:"worker_id,omitempty"`
	CLIType        string              `json:"cli_type"`
	NodeLabels     []string            `json:"node_labels,omitempty"`
	AgentsMD       string              `json:"agents_md,omitempty"`
	SystemPrompt   string              `json:"system_prompt,omitempty"`
	PermissionMode string              `json:"permission_mode"`
	ExtraArgs      []string            `json:"extra_args,omitempty"`
	Skills         []MaterializedSkill `json:"skills,omitempty"`
}

// BoundWorkerMeta 表示 Workflow 绑定的目标 Worker 元信息，用于静态兼容性校验（Spec 003 B11）。
type BoundWorkerMeta struct {
	ID        int64
	Name      string
	IsBuiltin bool
	Labels    []string
	Runtimes  []string // 已发现且可用的 cli_type 列表
}

// ResolvedAssistantMeta 表示物化锁定进 Run 快照的 AI 小助手非敏感配置（R23/R56，严禁包含明文 api_key）。
type ResolvedAssistantMeta struct {
	AssistantID  int64    `json:"assistant_id,omitempty"`
	Key          string   `json:"key"`
	Name         string   `json:"name"`
	Provider     string   `json:"provider,omitempty"`
	Model        string   `json:"model,omitempty"`
	BaseURL      string   `json:"base_url,omitempty"`
	APIKeyEnv    string   `json:"api_key_env,omitempty"`
	Temperature  *float64 `json:"temperature,omitempty"`
	MaxTokens    *int     `json:"max_tokens,omitempty"`
	SystemPrompt string   `json:"system_prompt,omitempty"`
}

// ChatWith 定义 chat 节点专属配置（Spec 003 B3-B6 / B11-B12）。
type ChatWith struct {
	AgentRef          string                    `json:"agent_ref,omitempty"`
	AssistantRef      string                    `json:"assistant_ref,omitempty"`
	ModelRef          string                    `json:"model_ref,omitempty"`
	SystemPrompt      string                    `json:"system_prompt,omitempty"`
	InitialPrompt     string                    `json:"initial_prompt,omitempty"`
	OutputFile        string                    `json:"output_file"`
	MaterializedAgent *MaterializedAgentProfile `json:"materialized_agent,omitempty"`
}

// OnRejectConfig 定义 agent 节点评审不通过打回续聊配置。
type OnRejectConfig struct {
	TargetStepKey string `json:"target_step_key"`
	MaxRevisions  int    `json:"max_revisions,omitempty"`
}

// AgentWith 定义 agent 节点专属配置（Spec 003 B7-B8 / B11-B12）。
type AgentWith struct {
	AgentRef          string                    `json:"agent_ref,omitempty"`
	AssistantRef      string                    `json:"assistant_ref,omitempty"`
	ModelRef          string                    `json:"model_ref,omitempty"`
	SystemPrompt      string                    `json:"system_prompt,omitempty"`
	Prompt            string                    `json:"prompt,omitempty"`
	InputFiles        []string                  `json:"input_files,omitempty"`
	OutputFile        string                    `json:"output_file,omitempty"`
	OutputFormat      string                    `json:"output_format,omitempty"`
	WritePaths        []string                  `json:"write_paths,omitempty"`
	OnReject          *OnRejectConfig           `json:"on_reject,omitempty"`
	FailOnReject      bool                      `json:"fail_on_reject,omitempty"`
	MaterializedAgent *MaterializedAgentProfile `json:"materialized_agent,omitempty"`
}

// HarnessFallback 定义 harness 降级执行器条目。
type HarnessFallback struct {
	Provider string `json:"provider"`
	ModelRef string `json:"model_ref,omitempty"`
}

// HarnessWith 定义 harness 节点专属配置（Spec 003 B9-B12）。
type HarnessWith struct {
	AgentRef          string                    `json:"agent_ref,omitempty"`
	Provider          string                    `json:"provider,omitempty"`
	Fallback          []HarnessFallback         `json:"fallback,omitempty"`
	ModelRef          string                    `json:"model_ref,omitempty"`
	InputFiles        []string                  `json:"input_files,omitempty"`
	WritePaths        []string                  `json:"write_paths,omitempty"`
	Prompt            string                    `json:"prompt"`
	MaterializedAgent *MaterializedAgentProfile `json:"materialized_agent,omitempty"`
}

// ValidateDefinition 对新创建或发布的 workflows.definition 执行完整严格静态定义、DAG、模型、路径与引用预检。
func ValidateDefinition(raw json.RawMessage) (*Definition, error) {
	return validateDefinitionInternal(raw, true)
}

// ParseDefinitionSnapshot 用于运行期解析已落库的 definition_snapshot（R47/F17）：兼容历史版本已创建的下划线/旧式 step/output key。
func ParseDefinitionSnapshot(raw json.RawMessage) (*Definition, error) {
	return validateDefinitionInternal(raw, false)
}

func isValidKey(k string, strict bool) bool {
	if strict {
		return stepKeyPattern.MatchString(k)
	}
	return k != "" && !strings.ContainsAny(k, "/\\ \t\r\n")
}

func validateDefinitionInternal(raw json.RawMessage, strictKeys bool) (*Definition, error) {
	if len(raw) == 0 {
		return nil, errors.New("definition: must be a non-empty JSON object")
	}

	var rawMap map[string]any
	if err := json.Unmarshal(raw, &rawMap); err != nil || rawMap == nil {
		return nil, errors.New("definition: must be a valid JSON object")
	}

	// Spec 003 B1/B2/E1: 禁止在 definition 任意层级写入明文 api_key 字段。
	if fieldPath, found := findPlaintextAPIKey(rawMap, "definition"); found {
		return nil, fmt.Errorf("%s: plaintext api_key is forbidden, use api_key_env instead", fieldPath)
	}

	var def Definition
	if err := json.Unmarshal(raw, &def); err != nil {
		return nil, fmt.Errorf("definition: invalid schema: %w", err)
	}
	if def.SchemaVersion == "" {
		def.SchemaVersion = "v1"
	}

	if err := validateModels(def.Models); err != nil {
		return nil, err
	}

	if len(def.Steps) == 0 {
		return nil, errors.New("definition.steps: must be a non-empty array")
	}
	if strictKeys && len(def.Steps) > MaxWorkflowSteps {
		return nil, fmt.Errorf("definition.steps: exceeds maximum allowed steps (%d)", MaxWorkflowSteps)
	}

	def.StepMap = make(map[string]*StepDef, len(def.Steps))
	for i := range def.Steps {
		s := &def.Steps[i]
		prefix := fmt.Sprintf("definition.steps[%d]", i)
		if strings.TrimSpace(s.Key) == "" {
			return nil, fmt.Errorf("%s.key: is required", prefix)
		}
		// R30/R47: 发布期执行严格 key 语法，运行期解析历史快照兼容旧式非空无路径分隔键。
		if !isValidKey(s.Key, strictKeys) {
			return nil, fmt.Errorf("%s.key: invalid step key %q (must match ^[A-Za-z0-9][A-Za-z0-9_-]{0,63}$)", prefix, s.Key)
		}
		if _, dup := def.StepMap[s.Key]; dup {
			return nil, fmt.Errorf("%s.key: duplicate step key %q", prefix, s.Key)
		}
		if strings.TrimSpace(s.Name) == "" {
			return nil, fmt.Errorf("%s.name: is required", prefix)
		}
		if !isValidStepType(s.Type) {
			return nil, fmt.Errorf("%s.type: unsupported step type %q", prefix, s.Type)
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
		if err := parseAndValidateStepWith(prefix, s, def.Models); err != nil {
			return nil, err
		}
		def.StepMap[s.Key] = s
	}

	if err := buildAndValidateDAG(&def); err != nil {
		return nil, err
	}

	// 校验 agent.on_reject.target_step_key 必须指向已存在的上游 chat 节点。
	for i := range def.Steps {
		s := &def.Steps[i]
		if s.Type == consts.StepTypeAgent && s.AgentWith != nil && s.AgentWith.OnReject != nil {
			target := s.AgentWith.OnReject.TargetStepKey
			prefix := fmt.Sprintf("definition.steps[%d].with.on_reject", i)
			targetStep, exists := def.StepMap[target]
			if !exists {
				return nil, fmt.Errorf("%s.target_step_key: target step %q does not exist", prefix, target)
			}
			if targetStep.Type != consts.StepTypeChat {
				return nil, fmt.Errorf("%s.target_step_key: target step %q must be of type chat", prefix, target)
			}
			if !def.Ancestors[s.Key][target] {
				return nil, fmt.Errorf("%s.target_step_key: target step %q must be an upstream step of %q", prefix, target, s.Key)
			}
		}
	}

	// 校验并行 harness 节点 write_paths 不得重叠（任一方未声明视为全工作区可写，判定重叠）。
	if err := validateParallelHarnessWritePaths(&def); err != nil {
		return nil, err
	}

	// 校验步骤 with 内与顶层 outputs 中的 ${steps.<step_key>.outputs.<k>} 引用。
	if err := validateStepReferences(&def, strictKeys); err != nil {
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

func validateModels(models map[string]ModelConfig) error {
	allowPrivate := true
	var allowedEnvs []string
	if cfg := config.Get(); cfg != nil {
		allowPrivate = cfg.LLM.IsPrivateEndpointsAllowed(cfg.Env)
		allowedEnvs = cfg.LLM.AllowedAPIKeyEnvs
	}
	for alias, cfg := range models {
		prefix := fmt.Sprintf("definition.models.%s", alias)
		if strings.TrimSpace(alias) == "" {
			return fmt.Errorf("%s: model alias must not be empty", prefix)
		}
		switch cfg.Provider {
		case "openai_compatible", "anthropic", "huggingface":
		default:
			return fmt.Errorf("%s.provider: unsupported provider %q", prefix, cfg.Provider)
		}
		if strings.TrimSpace(cfg.Model) == "" {
			return fmt.Errorf("%s.model: is required", prefix)
		}
		if err := utils.ValidateLLMBaseURL(cfg.BaseURL, allowPrivate); err != nil {
			return fmt.Errorf("%s.base_url: %w", prefix, err)
		}
		if cfg.APIKeyEnv != "" {
			if !envNamePattern.MatchString(cfg.APIKeyEnv) {
				return fmt.Errorf("%s.api_key_env: invalid environment variable name %q", prefix, cfg.APIKeyEnv)
			}
			if err := utils.ValidateAllowedAPIKeyEnv(cfg.APIKeyEnv, allowedEnvs); err != nil {
				return fmt.Errorf("%s.api_key_env: %w", prefix, err)
			}
		}
		if cfg.MaxTokens != nil && *cfg.MaxTokens <= 0 {
			return fmt.Errorf("%s.max_tokens: must be positive", prefix)
		}
	}
	return nil
}

func isValidStepType(t string) bool {
	switch t {
	case consts.StepTypeCommand, consts.StepTypeApproval, consts.StepTypeChat, consts.StepTypeAgent, consts.StepTypeHarness:
		return true
	default:
		return false
	}
}

func validateStepOutputs(prefix string, s *StepDef) error {
	for key, spec := range s.Outputs {
		op := fmt.Sprintf("%s.outputs.%s", prefix, key)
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
	case consts.StepTypeHarness:
		return field == "changed_files" || field == "exit_code"
	default:
		return false
	}
}

func parseAndValidateStepWith(prefix string, s *StepDef, models map[string]ModelConfig) error {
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
		s.ApprovalWith = &aw

	case consts.StepTypeChat:
		var cw ChatWith
		if err := json.Unmarshal(raw, &cw); err != nil {
			return fmt.Errorf("%s.with: invalid chat config: %w", prefix, err)
		}
		hasAgent := strings.TrimSpace(cw.AgentRef) != ""
		hasAssistant := strings.TrimSpace(cw.AssistantRef) != ""
		if hasAgent && hasAssistant {
			return fmt.Errorf("%s.with: agent_ref and assistant_ref are mutually exclusive", prefix)
		}
		if !hasAgent && !hasAssistant {
			if strings.TrimSpace(cw.ModelRef) == "" {
				return fmt.Errorf("%s.with.model_ref: is required for chat step when neither agent_ref nor assistant_ref is set", prefix)
			}
			if strings.TrimSpace(cw.SystemPrompt) == "" {
				return fmt.Errorf("%s.with.system_prompt: is required for chat step when neither agent_ref nor assistant_ref is set", prefix)
			}
		}
		if strings.TrimSpace(cw.ModelRef) != "" {
			if _, ok := models[cw.ModelRef]; !ok {
				return fmt.Errorf("%s.with.model_ref: model %q is not declared in definition.models", prefix, cw.ModelRef)
			}
		}
		if strings.TrimSpace(cw.OutputFile) == "" {
			return fmt.Errorf("%s.with.output_file: is required for chat step", prefix)
		}
		if !containsTemplateVar(cw.OutputFile) {
			if _, err := ValidateSafeRelPath(cw.OutputFile); err != nil {
				return fmt.Errorf("%s.with.output_file: %w", prefix, err)
			}
		}
		s.ChatWith = &cw

	case consts.StepTypeAgent:
		var aw AgentWith
		if err := json.Unmarshal(raw, &aw); err != nil {
			return fmt.Errorf("%s.with: invalid agent config: %w", prefix, err)
		}
		hasAgent := strings.TrimSpace(aw.AgentRef) != ""
		hasAssistant := strings.TrimSpace(aw.AssistantRef) != ""
		if hasAgent && hasAssistant {
			return fmt.Errorf("%s.with: agent_ref and assistant_ref are mutually exclusive", prefix)
		}
		if !hasAgent && !hasAssistant {
			if strings.TrimSpace(aw.ModelRef) == "" {
				return fmt.Errorf("%s.with.model_ref: is required for agent step when neither agent_ref nor assistant_ref is set", prefix)
			}
			if strings.TrimSpace(aw.SystemPrompt) == "" && strings.TrimSpace(aw.Prompt) == "" {
				return fmt.Errorf("%s.with: either system_prompt or prompt is required for agent step when neither agent_ref nor assistant_ref is set", prefix)
			}
		}
		if strings.TrimSpace(aw.ModelRef) != "" {
			if _, ok := models[aw.ModelRef]; !ok {
				return fmt.Errorf("%s.with.model_ref: model %q is not declared in definition.models", prefix, aw.ModelRef)
			}
		}
		if aw.OutputFormat != "" && aw.OutputFormat != "text" && aw.OutputFormat != "json" {
			return fmt.Errorf("%s.with.output_format: must be 'text' or 'json'", prefix)
		}
		for idx, f := range aw.InputFiles {
			if !containsTemplateVar(f) {
				if _, err := ValidateSafeRelPath(f); err != nil {
					return fmt.Errorf("%s.with.input_files[%d]: %w", prefix, idx, err)
				}
			}
		}
		for idx, wp := range aw.WritePaths {
			if _, err := ValidateSafeRelPath(wp); err != nil {
				return fmt.Errorf("%s.with.write_paths[%d]: %w", prefix, idx, err)
			}
		}
		if aw.OutputFile != "" && !containsTemplateVar(aw.OutputFile) {
			if _, err := ValidateSafeRelPath(aw.OutputFile); err != nil {
				return fmt.Errorf("%s.with.output_file: %w", prefix, err)
			}
		}
		if aw.OnReject != nil {
			if strings.TrimSpace(aw.OnReject.TargetStepKey) == "" {
				return fmt.Errorf("%s.with.on_reject.target_step_key: is required", prefix)
			}
			if aw.OnReject.MaxRevisions < 0 {
				return fmt.Errorf("%s.with.on_reject.max_revisions: must be positive", prefix)
			}
			if aw.OnReject.MaxRevisions == 0 {
				aw.OnReject.MaxRevisions = 3
			}
		}
		s.AgentWith = &aw

	case consts.StepTypeHarness:
		var hw HarnessWith
		if err := json.Unmarshal(raw, &hw); err != nil {
			return fmt.Errorf("%s.with: invalid harness config: %w", prefix, err)
		}
		if strings.TrimSpace(hw.AgentRef) == "" && !isValidHarnessProvider(hw.Provider) {
			return fmt.Errorf("%s.with.provider: unsupported harness provider %q", prefix, hw.Provider)
		}
		if strings.TrimSpace(hw.Prompt) == "" {
			return fmt.Errorf("%s.with.prompt: is required for harness step", prefix)
		}
		if hw.ModelRef != "" {
			if _, ok := models[hw.ModelRef]; !ok {
				return fmt.Errorf("%s.with.model_ref: model %q is not declared in definition.models", prefix, hw.ModelRef)
			}
		}
		for idx, fb := range hw.Fallback {
			if !isValidHarnessProvider(fb.Provider) {
				return fmt.Errorf("%s.with.fallback[%d].provider: unsupported harness provider %q", prefix, idx, fb.Provider)
			}
			if fb.ModelRef != "" {
				if _, ok := models[fb.ModelRef]; !ok {
					return fmt.Errorf("%s.with.fallback[%d].model_ref: model %q is not declared in definition.models", prefix, idx, fb.ModelRef)
				}
			}
		}
		for idx, f := range hw.InputFiles {
			if !containsTemplateVar(f) {
				if _, err := ValidateSafeRelPath(f); err != nil {
					return fmt.Errorf("%s.with.input_files[%d]: %w", prefix, idx, err)
				}
			}
		}
		for idx, wp := range hw.WritePaths {
			if _, err := ValidateSafeRelPath(wp); err != nil {
				return fmt.Errorf("%s.with.write_paths[%d]: %w", prefix, idx, err)
			}
		}
		s.HarnessWith = &hw
	}
	return nil
}

func isValidHarnessProvider(p string) bool {
	switch p {
	case "claude", "codex", "opencode", "gemini":
		return true
	default:
		return false
	}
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

	// 三色 DFS 检测环。
	const (
		unvisited = 0
		visiting  = 1
		visited   = 2
	)
	state := make(map[string]int, len(def.Steps))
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
		return nil
	}
	for i := range def.Steps {
		if state[def.Steps[i].Key] == unvisited {
			if err := dfs(def.Steps[i].Key); err != nil {
				return err
			}
		}
	}

	// 计算传递上游（Ancestors）与传递下游（Descendants）。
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

func validateParallelHarnessWritePaths(def *Definition) error {
	var harnesses []*StepDef
	for i := range def.Steps {
		if def.Steps[i].Type == consts.StepTypeHarness {
			harnesses = append(harnesses, &def.Steps[i])
		}
	}
	for i := 0; i < len(harnesses); i++ {
		for j := i + 1; j < len(harnesses); j++ {
			a, b := harnesses[i], harnesses[j]
			if def.Ancestors[a.Key][b.Key] || def.Ancestors[b.Key][a.Key] {
				continue
			}
			// 可并行运行的两个 harness 节点必须各自声明互不重叠的 write_paths。
			if len(a.HarnessWith.WritePaths) == 0 || len(b.HarnessWith.WritePaths) == 0 {
				return fmt.Errorf("definition.steps: parallel harness steps %q and %q must both declare non-overlapping write_paths", a.Key, b.Key)
			}
			for _, pa := range a.HarnessWith.WritePaths {
				for _, pb := range b.HarnessWith.WritePaths {
					if pathsOverlap(pa, pb) {
						return fmt.Errorf("definition.steps: parallel harness steps %q and %q have overlapping write_paths (%q vs %q)", a.Key, b.Key, pa, pb)
					}
				}
			}
		}
	}
	return nil
}

func pathsOverlap(a, b string) bool {
	na, err1 := ValidateSafeRelPath(a)
	nb, err2 := ValidateSafeRelPath(b)
	if err1 != nil || err2 != nil {
		return true
	}
	if na == nb || na == "." || nb == "." {
		return true
	}
	return strings.HasPrefix(na+"/", nb+"/") || strings.HasPrefix(nb+"/", na+"/")
}

func validateStepReferences(def *Definition, strictKeys bool) error {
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
		// R31/R47: 检查步骤 outputs 路径中的模板引用，发布期严格校验 output key。
		for outKey, outSpec := range s.Outputs {
			if !isValidKey(outKey, strictKeys) {
				return fmt.Errorf("definition.steps[%d].outputs.%s: invalid output key", i, outKey)
			}
			if outSpec.Path != "" {
				refs = append(refs, outSpec.Path)
			}
		}
		for _, text := range refs {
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

	// 顶层 outputs 校验。
	for outKey, expr := range def.Outputs {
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

// ResolveWorkspacePath 将相对路径安全解析至工作区根目录内，并逐级校验符号链接不逃逸出工作区（F02）。
func ResolveWorkspacePath(workspaceDir, relPath string) (string, string, error) {
	return resolveWorkspacePathInternal(workspaceDir, relPath, false)
}

// ResolveWorkspaceWritePath 将相对写入路径安全解析至工作区根目录内：除防符号链接逃逸外，同时禁止目标本身为符号链接（F02）。
func ResolveWorkspaceWritePath(workspaceDir, relPath string) (string, string, error) {
	return resolveWorkspacePathInternal(workspaceDir, relPath, true)
}

// RenderTemplate 渲染模板中的 ${params.<k>} 与 ${steps.<step_key>.outputs.<k>} 占位符。
func RenderTemplate(tmpl string, params map[string]any, stepOutputs map[string]map[string]any) (string, error) {
	var renderErr error
	res := paramRefPattern.ReplaceAllStringFunc(tmpl, func(match string) string {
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

// PathMatchesWriteWhitelist 判断工作区内规范相对文件路径是否命中 write_paths 白名单前缀列表。
func PathMatchesWriteWhitelist(relFile string, writePaths []string) bool {
	if len(writePaths) == 0 {
		return true
	}
	cleanFile, err := ValidateSafeRelPath(relFile)
	if err != nil {
		return false
	}
	for _, wp := range writePaths {
		cleanPrefix, err := ValidateSafeRelPath(wp)
		if err != nil {
			continue
		}
		if cleanFile == cleanPrefix || strings.HasPrefix(cleanFile, cleanPrefix+"/") {
			return true
		}
	}
	return false
}

// ResolveWorkflowBindings 校验工作流中的 with.agent_ref（独立 CLI Agent）与 with.assistant_ref（AI 小助手），
// 检查目标 Worker 兼容性，并将非敏感配置物化锁定进 Run 定义快照（Spec 003 B11）。
func ResolveWorkflowBindings(
	raw json.RawMessage,
	boundWorker *BoundWorkerMeta,
	lookupAgent func(key string) (*MaterializedAgentProfile, error),
	lookupAssistant func(key string) (*ResolvedAssistantMeta, error),
) (json.RawMessage, *Definition, error) {
	return resolveWorkflowBindings(raw, boundWorker, lookupAgent, lookupAssistant, true)
}

// ResolveWorkflowBindingsStrict 在新发布或更新模板时严格解析引用（R02：禁止不存在的 CLI agent_ref 静默回退到同名助手）。
func ResolveWorkflowBindingsStrict(
	raw json.RawMessage,
	boundWorker *BoundWorkerMeta,
	lookupAgent func(key string) (*MaterializedAgentProfile, error),
	lookupAssistant func(key string) (*ResolvedAssistantMeta, error),
) (json.RawMessage, *Definition, error) {
	return resolveWorkflowBindings(raw, boundWorker, lookupAgent, lookupAssistant, false)
}

func resolveWorkflowBindings(
	raw json.RawMessage,
	boundWorker *BoundWorkerMeta,
	lookupAgent func(key string) (*MaterializedAgentProfile, error),
	lookupAssistant func(key string) (*ResolvedAssistantMeta, error),
	allowLegacyFallback bool,
) (json.RawMessage, *Definition, error) {
	def, err := ValidateDefinition(raw)
	if err != nil {
		return nil, nil, err
	}

	hasBinding := false
	for i := range def.Steps {
		s := &def.Steps[i]
		if stepAgentRef(s) != "" || stepAssistantRef(s) != "" {
			hasBinding = true
			break
		}
	}
	if !hasBinding {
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
	assistantCache := make(map[string]*ResolvedAssistantMeta)

	for i := range def.Steps {
		s := &def.Steps[i]
		stepObj, _ := rawSteps[i].(map[string]any)
		withMap, _ := stepObj["with"].(map[string]any)
		if withMap == nil {
			withMap = make(map[string]any)
			stepObj["with"] = withMap
		}

		if agentRef := stepAgentRef(s); agentRef != "" {
			prof, hit := agentCache[agentRef]
			if !hit {
				if lookupAgent == nil {
					return nil, nil, fmt.Errorf("definition.steps[%d].with.agent_ref: agent resolver not configured", i)
				}
				var lErr error
				prof, lErr = lookupAgent(agentRef)
				if lErr != nil {
					// R02 兼容升级：仅对历史已激活模板触发期保留 agent_ref -> assistant_ref 兼容回退，新发布模板严格校验。
					if allowLegacyFallback && boundWorker == nil && (s.Type == consts.StepTypeChat || s.Type == consts.StepTypeAgent) && lookupAssistant != nil {
						if meta, aErr := lookupAssistant(agentRef); aErr == nil && meta != nil {
							assistantCache[agentRef] = meta
							delete(withMap, "agent_ref")
							withMap["assistant_ref"] = agentRef
							continue
						}
					}
					return nil, nil, fmt.Errorf("definition.steps[%d].with.agent_ref: %w", i, lErr)
				}
				agentCache[agentRef] = prof
			}

			if err := validateAgentWorkerCompatibility(boundWorker, prof); err != nil {
				return nil, nil, fmt.Errorf("definition.steps[%d].with.agent_ref: %w", i, err)
			}

			withMap["materialized_agent"] = prof
			if s.Type == consts.StepTypeHarness {
				if curProv, _ := withMap["provider"].(string); strings.TrimSpace(curProv) == "" {
					withMap["provider"] = prof.CLIType
				}
			}
		}

		if assistantRef := stepAssistantRef(s); assistantRef != "" {
			if _, hit := assistantCache[assistantRef]; !hit {
				if lookupAssistant == nil {
					return nil, nil, fmt.Errorf("definition.steps[%d].with.assistant_ref: assistant resolver not configured", i)
				}
				meta, lErr := lookupAssistant(assistantRef)
				if lErr != nil {
					return nil, nil, fmt.Errorf("definition.steps[%d].with.assistant_ref: %w", i, lErr)
				}
				assistantCache[assistantRef] = meta
			}
			// F05: 小助手系统提示词（含 Skills）已统一冻结在 doc["assistants"][ref]，不再重复拷贝进 with.system_prompt。
		}
	}

	// R23: 将所有引用的 AI 小助手非敏感配置（含已拼接 Skills 的系统提示词）冻结进 Run 快照，严禁存明文 api_key。
	if len(assistantCache) > 0 {
		frozenAssistants := make(map[string]ResolvedAssistantMeta, len(assistantCache))
		for k, v := range assistantCache {
			if v != nil {
				frozenAssistants[k] = *v
			}
		}
		doc["assistants"] = frozenAssistants
	}

	resolvedRaw, err := json.Marshal(doc)
	if err != nil {
		return nil, nil, fmt.Errorf("marshal resolved definition snapshot: %w", err)
	}
	resolvedDef, err := ValidateDefinition(resolvedRaw)
	if err != nil {
		return nil, nil, err
	}
	return resolvedRaw, resolvedDef, nil
}

func stepAgentRef(s *StepDef) string {
	switch s.Type {
	case consts.StepTypeChat:
		if s.ChatWith != nil {
			return strings.TrimSpace(s.ChatWith.AgentRef)
		}
	case consts.StepTypeAgent:
		if s.AgentWith != nil {
			return strings.TrimSpace(s.AgentWith.AgentRef)
		}
	case consts.StepTypeHarness:
		if s.HarnessWith != nil {
			return strings.TrimSpace(s.HarnessWith.AgentRef)
		}
	}
	return ""
}

func stepAssistantRef(s *StepDef) string {
	switch s.Type {
	case consts.StepTypeChat:
		if s.ChatWith != nil {
			return strings.TrimSpace(s.ChatWith.AssistantRef)
		}
	case consts.StepTypeAgent:
		if s.AgentWith != nil {
			return strings.TrimSpace(s.AgentWith.AssistantRef)
		}
	}
	return ""
}

func validateAgentWorkerCompatibility(w *BoundWorkerMeta, prof *MaterializedAgentProfile) error {
	if w == nil || w.ID <= 0 {
		return fmt.Errorf("workflow must bind a worker_id to use CLI agent %q", prof.Key)
	}
	if prof.BindingMode == "pinned" {
		if prof.WorkerID == nil || *prof.WorkerID != w.ID {
			return fmt.Errorf("CLI agent %q is pinned to a different worker than workflow worker_id=%d", prof.Key, w.ID)
		}
	}
	if prof.BindingMode == "dynamic" && len(prof.NodeLabels) > 0 {
		labelSet := make(map[string]bool, len(w.Labels))
		for _, l := range w.Labels {
			labelSet[l] = true
		}
		for _, req := range prof.NodeLabels {
			if !labelSet[req] {
				return fmt.Errorf("workflow worker %q (id=%d) is missing required label %q for agent %q", w.Name, w.ID, req, prof.Key)
			}
		}
	}
	hasRT := false
	for _, rt := range w.Runtimes {
		if rt == prof.CLIType {
			hasRT = true
			break
		}
	}
	if !hasRT {
		return fmt.Errorf("workflow worker %q (id=%d) does not have available CLI runtime %q required by agent %q", w.Name, w.ID, prof.CLIType, prof.Key)
	}
	return nil
}
