package consts

import "fmt"

// WorkflowStatus 定义 Workflow 模板状态枚举。
type WorkflowStatus int16

// WorkflowStatus 枚举值定义。
const (
	WorkflowStatusDraft WorkflowStatus = iota + 1
	WorkflowStatusActive
	WorkflowStatusArchived
)

// String 返回 WorkflowStatus 对应的对外文本表示。
func (s WorkflowStatus) String() string {
	switch s {
	case WorkflowStatusDraft:
		return "draft"
	case WorkflowStatusActive:
		return "active"
	case WorkflowStatusArchived:
		return "archived"
	default:
		return "unknown"
	}
}

// ParseWorkflowStatus 将对外状态字符串解析为 WorkflowStatus 枚举。
func ParseWorkflowStatus(raw string) (WorkflowStatus, error) {
	switch raw {
	case "draft":
		return WorkflowStatusDraft, nil
	case "active":
		return WorkflowStatusActive, nil
	case "archived":
		return WorkflowStatusArchived, nil
	default:
		return 0, fmt.Errorf("invalid workflow status: %q", raw)
	}
}

// RunStatus 定义 Workflow 执行实例状态机枚举（用于 Spec 002/003）。
type RunStatus int16

// RunStatus 枚举值定义（向后兼容 0001_init.sql 数值编码）。
const (
	RunStatusPending RunStatus = iota + 1
	RunStatusRunning
	RunStatusWaitingApproval
	RunStatusSucceeded
	RunStatusFailed
	RunStatusCancelled
	RunStatusWaitingInput
)

// String 返回 RunStatus 对应的对外文本表示。
func (s RunStatus) String() string {
	switch s {
	case RunStatusPending:
		return "pending"
	case RunStatusRunning:
		return "running"
	case RunStatusWaitingApproval:
		return "waiting_approval"
	case RunStatusWaitingInput:
		return "waiting_input"
	case RunStatusSucceeded:
		return "succeeded"
	case RunStatusFailed:
		return "failed"
	case RunStatusCancelled:
		return "cancelled"
	default:
		return "unknown"
	}
}

// IsTerminal 返回当前 Run 状态是否为不可逆转的终态。
func (s RunStatus) IsTerminal() bool {
	return s == RunStatusSucceeded || s == RunStatusFailed || s == RunStatusCancelled
}

// ParseRunStatus 将对外 Run 状态字符串解析为 RunStatus 枚举。
func ParseRunStatus(raw string) (RunStatus, error) {
	switch raw {
	case "pending":
		return RunStatusPending, nil
	case "running":
		return RunStatusRunning, nil
	case "waiting_approval":
		return RunStatusWaitingApproval, nil
	case "waiting_input":
		return RunStatusWaitingInput, nil
	case "succeeded":
		return RunStatusSucceeded, nil
	case "failed":
		return RunStatusFailed, nil
	case "cancelled":
		return RunStatusCancelled, nil
	default:
		return 0, fmt.Errorf("invalid run status: %q", raw)
	}
}

// StepStatus 定义 Workflow 步骤实例状态机枚举。
type StepStatus int16

// StepStatus 枚举值定义。
const (
	StepStatusPending StepStatus = iota + 1
	StepStatusRunning
	StepStatusWaitingApproval
	StepStatusSucceeded
	StepStatusFailed
	StepStatusCancelled
	StepStatusWaitingInput
	StepStatusSkipped
)

// String 返回 StepStatus 对应的对外文本表示。
func (s StepStatus) String() string {
	switch s {
	case StepStatusPending:
		return "pending"
	case StepStatusRunning:
		return "running"
	case StepStatusWaitingApproval:
		return "waiting_approval"
	case StepStatusWaitingInput:
		return "waiting_input"
	case StepStatusSucceeded:
		return "succeeded"
	case StepStatusFailed:
		return "failed"
	case StepStatusSkipped:
		return "skipped"
	case StepStatusCancelled:
		return "cancelled"
	default:
		return "unknown"
	}
}

// IsTerminal 返回步骤是否已处于终态。
func (s StepStatus) IsTerminal() bool {
	return s == StepStatusSucceeded || s == StepStatusFailed || s == StepStatusSkipped || s == StepStatusCancelled
}

// StepType 定义工作流节点类型常量。
const (
	StepTypeCommand  = "command"
	StepTypeApproval = "approval"
	StepTypeChat     = "chat"
	StepTypeAgent    = "agent"
	StepTypeHarness  = "harness"
)

// TriggerType 定义 Workflow 触发方式枚举。
type TriggerType int16

// TriggerType 枚举值定义。
const (
	TriggerTypeManual TriggerType = iota + 1
	TriggerTypeWebhook
	TriggerTypeSchedule
)

// String 返回 TriggerType 的对外文本表示。
func (t TriggerType) String() string {
	switch t {
	case TriggerTypeManual:
		return "manual"
	case TriggerTypeWebhook:
		return "webhook"
	case TriggerTypeSchedule:
		return "schedule"
	default:
		return "unknown"
	}
}

// ParseTriggerType 解析外部传入的触发类型（空串默认 manual）。
func ParseTriggerType(raw string) (TriggerType, error) {
	switch raw {
	case "", "manual":
		return TriggerTypeManual, nil
	case "webhook":
		return TriggerTypeWebhook, nil
	case "schedule":
		return TriggerTypeSchedule, nil
	default:
		return 0, fmt.Errorf("invalid trigger_type: %q", raw)
	}
}

// UserRole 定义团队成员角色常量（RFC 004 / Spec 001）。
const (
	UserRoleAdmin  = "admin"
	UserRoleMember = "member"
)

// ParseUserRole 解析并校验成员角色（空串默认 member）。
func ParseUserRole(raw string) (string, error) {
	switch raw {
	case "", UserRoleMember:
		return UserRoleMember, nil
	case UserRoleAdmin:
		return UserRoleAdmin, nil
	default:
		return "", fmt.Errorf("invalid user role: %q", raw)
	}
}
