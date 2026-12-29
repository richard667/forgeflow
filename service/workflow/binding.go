package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/dal"
	"github.com/richard667/forgeflow/pkg/discovery"
	assistantsvc "github.com/richard667/forgeflow/service/assistant"
	"github.com/richard667/forgeflow/service/ir"
)

// NormalizeWorkspaceMode 校验并规范化工作流工作目录策略（Spec 001 B9 / Spec 002 B15）。
func NormalizeWorkspaceMode(mode string) (string, error) {
	m := strings.TrimSpace(mode)
	if m == "" {
		return "isolated_copy", nil
	}
	switch m {
	case "in_place", "isolated_copy", "git_worktree":
		return m, nil
	default:
		return "", fmt.Errorf("workspace_mode must be 'in_place', 'isolated_copy', or 'git_worktree', got %q", m)
	}
}

// LookupBoundWorkerMeta 根据 worker_id 查询目标 Worker 的元信息用于静态预检。
func LookupBoundWorkerMeta(ctx context.Context, workerID *int64) (*ir.BoundWorkerMeta, error) {
	if workerID == nil {
		return nil, nil
	}
	if *workerID <= 0 {
		return nil, errcode.InvalidParam("invalid worker_id")
	}
	w, err := dal.Get().GetWorkerByID(ctx, *workerID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, errcode.InvalidParam(fmt.Sprintf("worker_id %d not found", *workerID))
		}
		return nil, fmt.Errorf("lookup worker %d: %w", *workerID, err)
	}
	if w.Revoked {
		return nil, errcode.InvalidParam(fmt.Sprintf("worker %q (id=%d) is revoked", w.Name, w.ID))
	}
	var labels []string
	_ = json.Unmarshal(w.Labels, &labels)
	var rts []discovery.RuntimeInfo
	_ = json.Unmarshal(w.Runtimes, &rts)
	avail := make([]string, 0, len(rts))
	for _, rt := range rts {
		if rt.Available {
			avail = append(avail, rt.CLIType)
		}
	}
	return &ir.BoundWorkerMeta{
		ID:        w.ID,
		Name:      w.Name,
		IsBuiltin: w.IsBuiltin,
		Labels:    labels,
		Runtimes:  avail,
	}, nil
}

// ResolveBindingsFromDAL 解析并校验工作流中引用的所有 CLI Agent（含绑定 Skills）与 AI 小助手，并物化到 Run 快照。
func ResolveBindingsFromDAL(ctx context.Context, workerID *int64, raw json.RawMessage) (json.RawMessage, *ir.Definition, error) {
	return resolveBindingsFromDAL(ctx, workerID, raw, false)
}

// ResolveBindingsStrictFromDAL 在模板发布上线时严格解析绑定（R02：禁止不存在的 agent_ref 回退到同名小助手）。
func ResolveBindingsStrictFromDAL(ctx context.Context, workerID *int64, raw json.RawMessage) (json.RawMessage, *ir.Definition, error) {
	return resolveBindingsFromDAL(ctx, workerID, raw, true)
}

func resolveBindingsFromDAL(ctx context.Context, workerID *int64, raw json.RawMessage, strict bool) (json.RawMessage, *ir.Definition, error) {
	workerMeta, err := LookupBoundWorkerMeta(ctx, workerID)
	if err != nil {
		return nil, nil, err
	}

	resolveFn := ir.ResolveWorkflowBindings
	if strict {
		resolveFn = ir.ResolveWorkflowBindingsStrict
	}

	resolvedRaw, def, err := resolveFn(
		raw,
		workerMeta,
		func(key string) (*ir.MaterializedAgentProfile, error) {
			a, gErr := dal.Get().GetAgentByKey(ctx, key)
			if gErr != nil {
				if errors.Is(gErr, pgx.ErrNoRows) {
					return nil, fmt.Errorf("CLI agent %q not found", key)
				}
				return nil, gErr
			}
			var nodeLabels []string
			_ = json.Unmarshal(a.NodeLabels, &nodeLabels)
			var extraArgs []string
			_ = json.Unmarshal(a.ExtraArgs, &extraArgs)

			skRows, sErr := dal.Get().ListAgentSkills(ctx, a.ID)
			if sErr != nil {
				return nil, fmt.Errorf("load skills for agent %q: %w", key, sErr)
			}
			skills := make([]ir.MaterializedSkill, 0, len(skRows))
			for _, sr := range skRows {
				var files []ir.MaterializedSkillFile
				_ = json.Unmarshal(sr.Files, &files)
				skills = append(skills, ir.MaterializedSkill{
					Key:         sr.Key,
					Name:        sr.Name,
					Description: sr.Description,
					Content:     sr.Content,
					Files:       files,
				})
			}

			return &ir.MaterializedAgentProfile{
				Key:            a.Key,
				Name:           a.Name,
				BindingMode:    a.BindingMode,
				WorkerID:       a.WorkerID,
				CLIType:        a.CliType,
				NodeLabels:     nodeLabels,
				AgentsMD:       a.AgentsMd,
				SystemPrompt:   a.SystemPrompt,
				PermissionMode: a.PermissionMode,
				ExtraArgs:      extraArgs,
				Skills:         skills,
			}, nil
		},
		func(key string) (*ir.ResolvedAssistantMeta, error) {
			asst, aErr := dal.Get().GetAssistantByKey(ctx, key)
			if aErr != nil {
				if errors.Is(aErr, pgx.ErrNoRows) {
					return nil, fmt.Errorf("AI assistant %q not found", key)
				}
				return nil, aErr
			}
			skRows, sErr := dal.Get().ListAssistantSkills(ctx, asst.ID)
			if sErr != nil {
				return nil, fmt.Errorf("load skills for assistant %q: %w", key, sErr)
			}
			skills := make([]assistantsvc.SkillSummary, 0, len(skRows))
			for _, sr := range skRows {
				skills = append(skills, assistantsvc.SkillSummary{
					ID:          sr.ID,
					Key:         sr.Key,
					Name:        sr.Name,
					Description: sr.Description,
					Content:     sr.Content,
				})
			}
			var maxTok *int
			if asst.MaxTokens != nil {
				v := int(*asst.MaxTokens)
				maxTok = &v
			}
			// R23/R56: 冻结非敏感配置、不可复用 AssistantID 及完整 Skills 提示词到快照（绝不含明文 api_key）。
			return &ir.ResolvedAssistantMeta{
				AssistantID:  asst.ID,
				Key:          asst.Key,
				Name:         asst.Name,
				Provider:     asst.Provider,
				Model:        asst.Model,
				BaseURL:      asst.BaseUrl,
				APIKeyEnv:    asst.ApiKeyEnv,
				Temperature:  asst.Temperature,
				MaxTokens:    maxTok,
				SystemPrompt: assistantsvc.ComposeSystemPrompt(asst.SystemPrompt, skills),
			}, nil
		},
	)
	if err != nil {
		return nil, nil, errcode.InvalidParam(err.Error())
	}
	return resolvedRaw, def, nil
}
