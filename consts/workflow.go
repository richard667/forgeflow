package consts

import "fmt"

// WorkflowStatus 定义 Workflow 模板状态枚举。
type WorkflowStatus int16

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

// RunStatus 定义 Workflow 执行实例状态机枚举（用于 Spec 002）。
type RunStatus int16

const (
	RunStatusPending RunStatus = iota + 1
	RunStatusRunning
	RunStatusWaitingApproval
	RunStatusSucceeded
	RunStatusFailed
	RunStatusCancelled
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

// TriggerType 定义 Workflow 触发方式枚举。
type TriggerType int16

const (
	TriggerTypeManual TriggerType = iota + 1
	TriggerTypeWebhook
	TriggerTypeSchedule
)
