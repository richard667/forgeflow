package run

import (
	"errors"
	"io"
	"mime"
	"net/http"
	"net/url"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/consts"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/middleware"
	"github.com/richard667/forgeflow/service"
	runsvc "github.com/richard667/forgeflow/service/run"
	"go.uber.org/zap"
)

// CreateRunRequest 定义触发工作流执行实例请求体（Spec 002 B4）。
type CreateRunRequest struct {
	ProjectID       *int64         `json:"project_id,omitempty"`
	SpecPath        string         `json:"spec_path,omitempty"`
	BaseBranch      string         `json:"base_branch,omitempty"`
	WorkspaceMode   string         `json:"workspace_mode,omitempty"`
	TriggerType     string         `json:"trigger_type,omitempty"`
	Params          map[string]any `json:"params,omitempty"`
	ExpectedVersion *int32         `json:"expected_version,omitempty"`
}

// ApproveStepRequest 定义人工审批请求体（Spec 002 B11，decision 为必填：approve / reject / retry）。
type ApproveStepRequest struct {
	Decision string `json:"decision"`
	Comment  string `json:"comment"`
}

// PushRunBranchRequest 定义推送 Run 分支请求体（Spec 002 B15）。
type PushRunBranchRequest struct {
	Remote string `json:"remote,omitempty"`
	Force  bool   `json:"force,omitempty"`
}

// MergeRunBranchRequest 定义合并 Run 分支请求体（Spec 002 B15）。
type MergeRunBranchRequest struct {
	TargetBranch              string `json:"target_branch,omitempty"`
	Strategy                  string `json:"strategy,omitempty"`
	ReplaceIdenticalUntracked bool   `json:"replace_identical_untracked,omitempty"`
}

// RegisterRoutes 注册工作流执行实例、观测查询与 Git 交付闭环路由（全部受 Bearer JWT 保护）。
func RegisterRoutes(r gin.IRouter) {
	wfGroup := r.Group("/api/v1/workflows", middleware.Authn())
	wfGroup.POST("/:id/runs", CreateRun)

	runGroup := r.Group("/api/v1/runs", middleware.Authn())
	runGroup.GET("", ListRuns)
	runGroup.GET("/:id", GetRun)
	runGroup.GET("/:id/steps/:step_key/logs", GetStepLogs)
	runGroup.GET("/:id/steps/:step_key/events", GetStepEvents)
	runGroup.GET("/:id/artifacts/*path", GetArtifact)
	runGroup.POST("/:id/steps/:step_key/approve", ApproveStep)
	runGroup.POST("/:id/cancel", CancelRun)

	// Spec 002 B15 Git Worktree 分支交付闭环路由。
	runGroup.GET("/:id/diff", GetRunDiff)
	runGroup.POST("/:id/git/push", PushRunBranch)
	runGroup.POST("/:id/git/merge", MergeRunBranch)
	runGroup.POST("/:id/git/discard", DiscardRunBranch)
}

// CreateRun 对 active 纯流程 Workflow 模板绑定目标 Project 与可选 Spec 创建执行实例（Spec 002 B4）。
func CreateRun(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	wfID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || wfID <= 0 {
		writeError(c, errcode.InvalidParam("invalid workflow id"))
		return
	}

	var req CreateRunRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}

	triggerType, err := consts.ParseTriggerType(strings.TrimSpace(req.TriggerType))
	if err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}

	detail, err := service.Get().Run.CreateRun(ctx, runsvc.CreateRunInput{
		WorkflowID:        wfID,
		ProjectID:         req.ProjectID,
		SpecPath:          req.SpecPath,
		BaseBranch:        req.BaseBranch,
		WorkspaceMode:     req.WorkspaceMode,
		TriggerType:       triggerType,
		TriggeredBy:       middleware.UserIDFromContext(ctx),
		TriggeredByUserID: middleware.AuthUserIDFromContext(ctx),
		Params:            req.Params,
		ExpectedVersion:   req.ExpectedVersion,
	})
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusCreated, common.OK(reqID, detail))
}

// ListRuns 按创建时间倒序执行统一服务端页码分页查询运行历史记录（Spec 002 B13）。
func ListRuns(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	if strings.TrimSpace(c.Query("limit")) != "" {
		writeError(c, errcode.InvalidParam("limit is no longer supported; use page and page_size"))
		return
	}

	filter := runsvc.RunListFilter{
		SpecPath:    strings.TrimSpace(c.Query("spec_path")),
		TriggeredBy: strings.TrimSpace(c.Query("triggered_by")),
		Keyword:     strings.TrimSpace(c.Query("keyword")),
		Page:        1,
		PageSize:    20,
	}
	if rawWFID := strings.TrimSpace(c.Query("workflow_id")); rawWFID != "" {
		wfID, err := strconv.ParseInt(rawWFID, 10, 64)
		if err != nil || wfID <= 0 {
			writeError(c, errcode.InvalidParam("invalid workflow_id"))
			return
		}
		filter.WorkflowID = &wfID
	}
	if rawProjID := strings.TrimSpace(c.Query("project_id")); rawProjID != "" {
		projID, err := strconv.ParseInt(rawProjID, 10, 64)
		if err != nil || projID <= 0 {
			writeError(c, errcode.InvalidParam("invalid project_id"))
			return
		}
		filter.ProjectID = &projID
	}
	if rawStatus := strings.TrimSpace(c.Query("status")); rawStatus != "" {
		st, err := consts.ParseRunStatus(rawStatus)
		if err != nil {
			writeError(c, errcode.InvalidParam(err.Error()))
			return
		}
		filter.Status = &st
	}
	if rawPage := strings.TrimSpace(c.Query("page")); rawPage != "" {
		p, err := strconv.Atoi(rawPage)
		if err != nil || p <= 0 {
			writeError(c, errcode.InvalidParam("page must be a positive integer"))
			return
		}
		filter.Page = p
	}
	if rawPageSize := strings.TrimSpace(c.Query("page_size")); rawPageSize != "" {
		ps, err := strconv.Atoi(rawPageSize)
		if err != nil || ps < 1 || ps > 100 {
			writeError(c, errcode.InvalidParam("page_size must be between 1 and 100"))
			return
		}
		filter.PageSize = ps
	}

	res, err := service.Get().Run.ListRuns(ctx, filter)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, res))
}

// GetRun 查询执行实例与所有步骤详情（Spec 002 B7）。
func GetRun(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		writeError(c, errcode.InvalidParam("invalid run id"))
		return
	}

	detail, err := service.Get().Run.GetRun(ctx, runID)
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusOK, common.OK(reqID, detail))
}

// GetStepLogs 查询步骤 stdout/stderr 日志与产物清单，支持按 revision/attempt 查询（Spec 002 B8）。
func GetStepLogs(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		writeError(c, errcode.InvalidParam("invalid run id"))
		return
	}
	stepKey := strings.TrimSpace(c.Param("step_key"))
	if stepKey == "" {
		writeError(c, errcode.InvalidParam("invalid step key"))
		return
	}

	revPtr, attPtr, err := parseRevisionAttemptQuery(c)
	if err != nil {
		writeError(c, err)
		return
	}

	detail, err := service.Get().Run.GetStepLogs(ctx, runID, stepKey, revPtr, attPtr)
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusOK, common.OK(reqID, detail))
}

// GetStepEvents 按 seq 正序增量查询步骤结构化事件（Spec 002 B8）。
func GetStepEvents(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		writeError(c, errcode.InvalidParam("invalid run id"))
		return
	}
	stepKey := strings.TrimSpace(c.Param("step_key"))
	if stepKey == "" {
		writeError(c, errcode.InvalidParam("invalid step key"))
		return
	}

	revPtr, attPtr, err := parseRevisionAttemptQuery(c)
	if err != nil {
		writeError(c, err)
		return
	}

	var afterSeq int64
	if rawAfter := strings.TrimSpace(c.Query("after_seq")); rawAfter != "" {
		v, pErr := strconv.ParseInt(rawAfter, 10, 64)
		if pErr != nil || v < 0 {
			writeError(c, errcode.InvalidParam("invalid after_seq"))
			return
		}
		afterSeq = v
	}

	res, err := service.Get().Run.GetStepEvents(ctx, runID, stepKey, revPtr, attPtr, afterSeq)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, res))
}

// GetArtifact 读取执行实例工作区中的产物文件内容（拦截路径穿越并附防御性安全头，Spec 002 B9）。
func GetArtifact(c *gin.Context) {
	ctx := c.Request.Context()

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		writeError(c, errcode.InvalidParam("invalid run id"))
		return
	}

	rawEscaped := c.Request.URL.EscapedPath()
	if strings.Contains(strings.ToLower(rawEscaped), "%2e%2e") || strings.Contains(rawEscaped, "..") {
		writeError(c, errcode.InvalidParam("invalid artifact path: path traversal is forbidden"))
		return
	}

	relPath := strings.TrimPrefix(c.Param("path"), "/")
	if decoded, decErr := url.PathUnescape(relPath); decErr == nil {
		relPath = decoded
	}

	artifact, err := service.Get().Run.ReadArtifact(ctx, runID, relPath)
	if err != nil {
		writeError(c, err)
		return
	}

	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
	filename := filepath.Base(relPath)
	if filename == "." || filename == "/" || filename == "" {
		filename = "artifact"
	}
	if disp := mime.FormatMediaType("attachment", map[string]string{"filename": filename}); disp != "" {
		c.Header("Content-Disposition", disp)
	}
	c.Data(http.StatusOK, artifact.ContentType, artifact.Data)
}

// ApproveStep 对处于 waiting_approval 的步骤执行 approve / reject / retry（Spec 002 B11）。
func ApproveStep(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		writeError(c, errcode.InvalidParam("invalid run id"))
		return
	}
	stepKey := strings.TrimSpace(c.Param("step_key"))
	if stepKey == "" {
		writeError(c, errcode.InvalidParam("invalid step key"))
		return
	}

	var req ApproveStepRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}
	if strings.TrimSpace(req.Decision) == "" {
		writeError(c, errcode.InvalidParam("decision is required (approve, reject, or retry)"))
		return
	}

	// decision="retry" 可能触发 120s worktree_reset 控制任务，放开全局 WriteTimeout。
	if strings.TrimSpace(req.Decision) == consts.ApprovalDecisionRetry {
		clearWriteDeadline(c)
	}

	detail, err := service.Get().Run.ApproveStep(ctx, runsvc.ApproveStepInput{
		RunID:            runID,
		StepKey:          stepKey,
		Decision:         strings.TrimSpace(req.Decision),
		Comment:          req.Comment,
		ApprovedByUserID: middleware.AuthUserIDFromContext(ctx),
		ApprovedBy:       middleware.UserIDFromContext(ctx),
	})
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusOK, common.OK(reqID, detail))
}

// CancelRun 取消处于非终态的执行实例（Spec 002 B12）。
func CancelRun(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		writeError(c, errcode.InvalidParam("invalid run id"))
		return
	}

	detail, err := service.Get().Run.CancelRun(ctx, runID)
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusOK, common.OK(reqID, detail))
}

// GetRunDiff 读取 git_worktree Run 分支相对 base_commit 的实时 Git Diff（Spec 002 B15）。
func GetRunDiff(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		writeError(c, errcode.InvalidParam("invalid run id"))
		return
	}
	clearWriteDeadline(c)

	res, err := service.Get().Run.GetRunDiff(ctx, runID)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, res))
}

// PushRunBranch 推送终态 git_worktree Run 的命名分支至远端仓库（Spec 002 B15）。
func PushRunBranch(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		writeError(c, errcode.InvalidParam("invalid run id"))
		return
	}
	var req PushRunBranchRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}
	clearWriteDeadline(c)

	res, err := service.Get().Run.PushRunBranch(ctx, runID, runsvc.PushRunInput{
		Remote: req.Remote,
		Force:  req.Force,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, res))
}

// MergeRunBranch 经 detached 临时集成 Worktree 将 succeeded Run 分支安全合并至目标分支（Spec 002 B15）。
func MergeRunBranch(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		writeError(c, errcode.InvalidParam("invalid run id"))
		return
	}
	var req MergeRunBranchRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}
	clearWriteDeadline(c)

	res, err := service.Get().Run.MergeRunBranch(ctx, runID, runsvc.MergeRunInput{
		TargetBranch:              req.TargetBranch,
		Strategy:                  req.Strategy,
		ReplaceIdenticalUntracked: req.ReplaceIdenticalUntracked,
		MergedBy:                  middleware.UserIDFromContext(ctx),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, res))
}

// DiscardRunBranch 清理终态 git_worktree Run 的临时 Worktree 与本地分支（Spec 002 B15）。
func DiscardRunBranch(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		writeError(c, errcode.InvalidParam("invalid run id"))
		return
	}
	clearWriteDeadline(c)

	res, err := service.Get().Run.DiscardRunBranch(ctx, runID)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, res))
}

func parseRevisionAttemptQuery(c *gin.Context) (*int32, *int32, error) {
	var revPtr, attPtr *int32
	if rawRev := c.Query("revision"); rawRev != "" {
		v, pErr := strconv.ParseInt(rawRev, 10, 32)
		if pErr != nil || v <= 0 {
			return nil, nil, errcode.InvalidParam("invalid revision")
		}
		rv := int32(v)
		revPtr = &rv
	}
	if rawAtt := c.Query("attempt"); rawAtt != "" {
		v, pErr := strconv.ParseInt(rawAtt, 10, 32)
		if pErr != nil || v <= 0 {
			return nil, nil, errcode.InvalidParam("invalid attempt")
		}
		av := int32(v)
		attPtr = &av
	}
	return revPtr, attPtr, nil
}

func clearWriteDeadline(c *gin.Context) {
	rc := http.NewResponseController(c.Writer)
	_ = rc.SetWriteDeadline(time.Time{})
}

func writeError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	bizErr := errcode.FromError(err)

	logger.Error(ctx, "run handler error",
		zap.Int("code", bizErr.Code),
		zap.Int("http_status", bizErr.HTTPStatus),
		zap.Error(err),
	)
	if bizErr.Data != nil {
		c.JSON(bizErr.HTTPStatus, common.FailWithData(reqID, bizErr.Code, bizErr.Message, bizErr.Data))
		return
	}
	c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
}
