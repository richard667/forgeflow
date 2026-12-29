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
	"github.com/richard667/forgeflow/service/ir"
)

// NormalizeWorkspaceMode 校验并规范化工作目录并发策略（默认 git_worktree，Spec 002 B15）。
func NormalizeWorkspaceMode(mode string) (string, error) {
	m := strings.TrimSpace(mode)
	if m == "" {
		return "git_worktree", nil
	}
	switch m {
	case "in_place", "isolated_copy", "git_worktree":
		return m, nil
	default:
		return "", fmt.Errorf("workspace_mode must be 'git_worktree', 'isolated_copy', or 'in_place', got %q", m)
	}
}

// LookupBoundWorkerMeta 根据 worker_id 查询目标 Worker 的元信息（用于触发 Run 时的兼容校验，Spec 003 B2）。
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
	var allowedRoots []string
	_ = json.Unmarshal(w.AllowedRoots, &allowedRoots)
	var rts []discovery.RuntimeInfo
	_ = json.Unmarshal(w.Runtimes, &rts)
	avail := make([]string, 0, len(rts))
	for _, rt := range rts {
		if rt.Available {
			avail = append(avail, rt.CLIType)
		}
	}
	return &ir.BoundWorkerMeta{
		ID:           w.ID,
		Name:         w.Name,
		IsBuiltin:    w.IsBuiltin,
		AllowedRoots: allowedRoots,
		Runtimes:     avail,
	}, nil
}

// ResolveBindingsFromDAL 严格解析并校验工作流中引用的所有 CLI Agent（含绑定 Skills）；
// 当 workerID != nil（触发 Run 时）额外校验目标 Project Worker 兼容性并物化完整快照（Spec 003 B2）。
func ResolveBindingsFromDAL(ctx context.Context, workerID *int64, raw json.RawMessage) (json.RawMessage, *ir.Definition, error) {
	workerMeta, err := LookupBoundWorkerMeta(ctx, workerID)
	if err != nil {
		return nil, nil, err
	}

	resolvedRaw, def, err := ir.ResolveWorkflowBindings(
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
				PinnedWorkerID: a.PinnedWorkerID,
				CLIType:        a.CliType,
				AgentsMD:       a.AgentsMd,
				SystemPrompt:   a.SystemPrompt,
				PermissionMode: a.PermissionMode,
				ExtraArgs:      extraArgs,
				Skills:         skills,
			}, nil
		},
	)
	if err != nil {
		return nil, nil, errcode.InvalidParam(err.Error())
	}
	return resolvedRaw, def, nil
}
