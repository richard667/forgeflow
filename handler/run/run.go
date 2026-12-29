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

// CreateRunRequest 定义触发工作流执行实例请求体（Spec 002 B4 / R38）。
type CreateRunRequest struct {
	TriggerType     string         `json:"trigger_type"`
	Params          map[string]any `json:"params"`
	ExpectedVersion *int32         `json:"expected_version,omitempty"`
}

// ApproveStepRequest 定义人工审批请求体（Spec 002 B11，approved 为必填 bool）。
type ApproveStepRequest struct {
	Approved *bool  `json:"approved"`
	Comment  string `json:"comment"`
}

// SendChatMessageRequest 定义 chat 节点发送消息请求体（Spec 003 B4）。
type SendChatMessageRequest struct {
	Content string `json:"content"`
}

// ConfirmChatStepRequest 定义 chat 节点定稿请求体（Spec 003 B5）。
type ConfirmChatStepRequest struct {
	SpecContent string `json:"spec_content"`
}

// ListChatMessagesResponse 定义 chat 节点历史消息列表响应体（Spec 003 B6）。
type ListChatMessagesResponse struct {
	Items []runsvc.ChatMessageDetail `json:"items"`
}

// RegisterRoutes 注册工作流执行实例相关 HTTP 路由（全部受 Bearer JWT 保护）。
func RegisterRoutes(r gin.IRouter) {
	wfGroup := r.Group("/api/v1/workflows", middleware.Authn())
	wfGroup.POST("/:id/runs", CreateRun)

	runGroup := r.Group("/api/v1/runs", middleware.Authn())
	runGroup.GET("", ListRuns)
	runGroup.GET("/:id", GetRun)
	runGroup.GET("/:id/steps/:step_key/logs", GetStepLogs)
	runGroup.GET("/:id/artifacts/*path", GetArtifact)
	runGroup.POST("/:id/steps/:step_key/approve", ApproveStep)
	runGroup.POST("/:id/cancel", CancelRun)

	// Spec 003 chat 节点交互路由。
	runGroup.POST("/:id/steps/:step_key/messages", SendChatMessage)
	runGroup.GET("/:id/steps/:step_key/messages", ListChatMessages)
	runGroup.POST("/:id/steps/:step_key/confirm", ConfirmChatStep)
}

// CreateRun 对 active Workflow 模板创建执行实例。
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

// ListRuns 按创建时间倒序执行统一服务端页码分页查询运行历史记录（Spec 002 B13 / RFC 004）。
func ListRuns(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	if strings.TrimSpace(c.Query("limit")) != "" {
		writeError(c, errcode.InvalidParam("limit is no longer supported; use page and page_size"))
		return
	}

	filter := runsvc.RunListFilter{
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

// GetRun 查询执行实例与所有步骤详情。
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

// GetStepLogs 查询步骤 stdout/stderr 日志与产物清单，支持按 revision/attempt 查询。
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

	var revPtr, attPtr *int32
	if rawRev := c.Query("revision"); rawRev != "" {
		v, pErr := strconv.ParseInt(rawRev, 10, 32)
		if pErr != nil || v <= 0 {
			writeError(c, errcode.InvalidParam("invalid revision"))
			return
		}
		rv := int32(v)
		revPtr = &rv
	}
	if rawAtt := c.Query("attempt"); rawAtt != "" {
		v, pErr := strconv.ParseInt(rawAtt, 10, 32)
		if pErr != nil || v <= 0 {
			writeError(c, errcode.InvalidParam("invalid attempt"))
			return
		}
		av := int32(v)
		attPtr = &av
	}

	detail, err := service.Get().Run.GetStepLogs(ctx, runID, stepKey, revPtr, attPtr)
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusOK, common.OK(reqID, detail))
}

// GetArtifact 读取执行实例工作区中的产物文件内容（拦截路径穿越）。
func GetArtifact(c *gin.Context) {
	ctx := c.Request.Context()

	runID, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || runID <= 0 {
		writeError(c, errcode.InvalidParam("invalid run id"))
		return
	}

	// 检查原始未清洗路径与参数，防止 URL 编码 %2e%2e 或 .. 绕过。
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

// ApproveStep 对处于 waiting_approval 的步骤执行审批同意或拒绝。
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
	if req.Approved == nil {
		writeError(c, errcode.InvalidParam("approved is required"))
		return
	}

	detail, err := service.Get().Run.ApproveStep(ctx, runsvc.ApproveStepInput{
		RunID:            runID,
		StepKey:          stepKey,
		Approved:         *req.Approved,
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

// CancelRun 取消处于非终态的执行实例。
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

// SendChatMessage 向处于 waiting_input 的 chat 步骤发送一条用户消息。
func SendChatMessage(c *gin.Context) {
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

	var req SendChatMessageRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}
	if strings.TrimSpace(req.Content) == "" {
		writeError(c, errcode.InvalidParam("content is required"))
		return
	}

	// F09: 同步调用外部模型或 Worker CLI 时放开 http.Server WriteTimeout，交由上下文精确控制超时。
	rc := http.NewResponseController(c.Writer)
	_ = rc.SetWriteDeadline(time.Time{})

	detail, err := service.Get().Run.SendChatMessage(ctx, runID, stepKey, req.Content)
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusOK, common.OK(reqID, detail))
}

// ListChatMessages 按时间正序查询 chat 步骤全部历史消息。
func ListChatMessages(c *gin.Context) {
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

	items, err := service.Get().Run.ListChatMessages(ctx, runID, stepKey)
	if err != nil {
		writeError(c, err)
		return
	}
	if items == nil {
		items = []runsvc.ChatMessageDetail{}
	}

	c.JSON(http.StatusOK, common.OK(reqID, ListChatMessagesResponse{Items: items}))
}

// ConfirmChatStep 确认定稿 chat 步骤并触发下游节点。
func ConfirmChatStep(c *gin.Context) {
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

	var req ConfirmChatStepRequest
	if err := c.ShouldBindJSON(&req); err != nil && !errors.Is(err, io.EOF) {
		writeError(c, errcode.InvalidParam("invalid request body: "+err.Error()))
		return
	}

	// F09: 同步定稿总结可能调用外部 LLM/Worker CLI，放开全局 WriteTimeout。
	rc := http.NewResponseController(c.Writer)
	_ = rc.SetWriteDeadline(time.Time{})

	detail, err := service.Get().Run.ConfirmChatStep(ctx, runID, stepKey, req.SpecContent)
	if err != nil {
		writeError(c, err)
		return
	}

	c.JSON(http.StatusOK, common.OK(reqID, detail))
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
	c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
}
