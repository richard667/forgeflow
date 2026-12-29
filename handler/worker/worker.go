package worker

import (
	"fmt"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/config"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/middleware"
	"github.com/richard667/forgeflow/pkg/discovery"
	"github.com/richard667/forgeflow/service"
	runsvc "github.com/richard667/forgeflow/service/run"
	workersvc "github.com/richard667/forgeflow/service/worker"
	"go.uber.org/zap"
)

// RegisterRoutes 注册 Worker 节点接入、心跳、双通道轮询与控制任务回报路由（Spec 004 / Spec 002 B14）。
func RegisterRoutes(r gin.IRouter) {
	// 公开接入端点（一次性 enroll_token）与 Worker 凭证鉴权端点
	r.POST("/api/v1/workers/enroll", Enroll)
	r.POST("/api/v1/workers/:id/heartbeat", Heartbeat)
	r.POST("/api/v1/workers/:id/poll", PollTask)
	r.POST("/api/v1/workers/:id/tasks/:task_id/logs", AppendTaskLogs)
	r.POST("/api/v1/workers/:id/tasks/:task_id/events", AppendTaskEvents)
	r.GET("/api/v1/workers/:id/tasks/:task_id/status", GetTaskStatus)
	r.POST("/api/v1/workers/:id/tasks/:task_id/complete", CompleteTask)

	// 独立控制通道任务回报端点（RFC 001 / Spec 002 B14）
	r.GET("/api/v1/workers/:id/control-tasks/:task_id/status", GetControlTaskStatus)
	r.POST("/api/v1/workers/:id/control-tasks/:task_id/events", AppendControlTaskEvents)
	r.POST("/api/v1/workers/:id/control-tasks/:task_id/complete", CompleteControlTask)

	// 管理端端点（读接口任意成员可访问，运维写接口仅 admin 可访问 — Spec 004 B1/B4/E4）
	authed := r.Group("/api/v1/workers", middleware.Authn())
	authed.GET("", List)
	authed.GET("/:id", GetByID)
	admin := authed.Group("", middleware.RequireAdmin())
	admin.POST("/enroll-tokens", CreateEnrollToken)
	admin.POST("/:id/revoke", Revoke)
	admin.DELETE("/:id", Delete)
}

type createEnrollTokenReq struct {
	Note   string   `json:"note"`
	Labels []string `json:"labels"`
}

type enrollTokenResp struct {
	ID             int64     `json:"id"`
	Token          string    `json:"token"`
	Note           string    `json:"note"`
	Labels         []string  `json:"labels"`
	ExpiresAt      time.Time `json:"expires_at"`
	InstallCommand string    `json:"install_command"`
}

type enrollReq struct {
	EnrollToken    string                  `json:"enroll_token" binding:"required"`
	Name           string                  `json:"name" binding:"required"`
	Labels         []string                `json:"labels"`
	HostInfo       map[string]any          `json:"host_info"`
	WorkRoot       string                  `json:"work_root"`
	AllowedRoots   []string                `json:"allowed_roots"`
	MaxConcurrency int                     `json:"max_concurrency"`
	Runtimes       []discovery.RuntimeInfo `json:"runtimes"`
}

type heartbeatReq struct {
	Labels         *[]string               `json:"labels"`
	HostInfo       map[string]any          `json:"host_info"`
	WorkRoot       string                  `json:"work_root"`
	AllowedRoots   *[]string               `json:"allowed_roots"`
	MaxConcurrency *int                    `json:"max_concurrency"`
	Runtimes       []discovery.RuntimeInfo `json:"runtimes"`
}

type workerResp struct {
	ID              int64                   `json:"id"`
	Name            string                  `json:"name"`
	Status          string                  `json:"status"`
	IsBuiltin       bool                    `json:"is_builtin"`
	Revoked         bool                    `json:"revoked"`
	Labels          []string                `json:"labels"`
	HostInfo        map[string]any          `json:"host_info"`
	WorkRoot        string                  `json:"work_root"`
	AllowedRoots    []string                `json:"allowed_roots"`
	MaxConcurrency  int                     `json:"max_concurrency"`
	ActiveTasks     int                     `json:"active_tasks"`
	Runtimes        []discovery.RuntimeInfo `json:"runtimes"`
	LastHeartbeatAt time.Time               `json:"last_heartbeat_at"`
	CreatedBy       string                  `json:"created_by"`
	CreatedAt       time.Time               `json:"created_at"`
	UpdatedAt       time.Time               `json:"updated_at"`
}

type enrollResp struct {
	WorkerID    int64      `json:"worker_id"`
	WorkerToken string     `json:"worker_token"`
	Worker      workerResp `json:"worker"`
}

type listWorkersResp struct {
	Items []workerResp `json:"items"`
	Total int          `json:"total"`
}

// CreateEnrollToken 生成一次性节点接入 Token 与启动命令（Spec 004 B1）。
func CreateEnrollToken(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	var req createEnrollTokenReq
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			writeError(c, errcode.InvalidParam(err.Error()))
			return
		}
	}

	serverURL := ""
	cfg := config.Get()
	if cfg != nil && strings.TrimSpace(cfg.Worker.PublicURL) != "" {
		serverURL = strings.TrimSpace(cfg.Worker.PublicURL)
	} else if cfg == nil || cfg.Env != "prod" {
		if safeHost := sanitizeRequestHost(c.Request.Host); safeHost != "" {
			scheme := "http"
			if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
				scheme = "https"
			}
			serverURL = fmt.Sprintf("%s://%s", scheme, safeHost)
		}
	}

	res, err := service.Get().Worker.CreateEnrollToken(ctx, workersvc.CreateEnrollTokenInput{
		Note:      req.Note,
		Labels:    req.Labels,
		ServerURL: serverURL,
		CreatedBy: middleware.UserIDFromContext(ctx),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, common.OK(reqID, enrollTokenResp{
		ID:             res.ID,
		Token:          res.Token,
		Note:           res.Note,
		Labels:         res.Labels,
		ExpiresAt:      res.ExpiresAt,
		InstallCommand: res.InstallCommand,
	}))
}

// Enroll 远程 Worker 凭一次性 Token 注册并上报目录边界、并发能力与标准 CLI（Spec 004 B2）。
func Enroll(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	var req enrollReq
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	res, err := service.Get().Worker.Enroll(ctx, workersvc.EnrollInput{
		EnrollToken:    req.EnrollToken,
		Name:           req.Name,
		Labels:         req.Labels,
		HostInfo:       req.HostInfo,
		WorkRoot:       req.WorkRoot,
		AllowedRoots:   req.AllowedRoots,
		MaxConcurrency: req.MaxConcurrency,
		Runtimes:       req.Runtimes,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, common.OK(reqID, enrollResp{
		WorkerID:    res.WorkerID,
		WorkerToken: res.WorkerToken,
		Worker:      toResp(res.Worker),
	}))
}

// Heartbeat 接收 Worker 心跳与最新目录边界及 CLI 发现结果（Spec 004 B3）。
func Heartbeat(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	tok := extractBearerToken(c)
	if _, err := service.Get().Worker.Authenticate(ctx, id, tok); err != nil {
		writeError(c, err)
		return
	}

	var req heartbeatReq
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			writeError(c, errcode.InvalidParam(err.Error()))
			return
		}
	}
	w, err := service.Get().Worker.Heartbeat(ctx, workersvc.HeartbeatInput{
		WorkerID:       id,
		Labels:         req.Labels,
		HostInfo:       req.HostInfo,
		WorkRoot:       req.WorkRoot,
		AllowedRoots:   req.AllowedRoots,
		MaxConcurrency: req.MaxConcurrency,
		Runtimes:       req.Runtimes,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toResp(w)))
}

// List 查询所有 Worker 节点（Spec 004 B4）。
func List(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	res, err := service.Get().Worker.List(ctx, workersvc.ListFilter{
		Status:  c.Query("status"),
		Keyword: c.Query("keyword"),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]workerResp, 0, len(res.Items))
	for _, w := range res.Items {
		items = append(items, toResp(w))
	}
	c.JSON(http.StatusOK, common.OK(reqID, listWorkersResp{Items: items, Total: res.Total}))
}

// GetByID 查询单个 Worker 详情（Spec 004 B4）。
func GetByID(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	w, err := service.Get().Worker.GetByID(ctx, id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toResp(w)))
}

// Revoke 吊销指定 Worker 凭证（Spec 004 B4）。
func Revoke(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	w, err := service.Get().Worker.Revoke(ctx, id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toResp(w)))
}

// Delete 删除指定 Worker 节点（Spec 004 B4）。
func Delete(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	if err := service.Get().Worker.Delete(ctx, id); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, deleteWorkerResp{Deleted: true, ID: id}))
}

type pollTaskReq struct {
	Channel    string `json:"channel"`
	TimeoutSec int    `json:"timeout_sec"`
}

type appendTaskLogsReq struct {
	Stdout string `json:"stdout"`
	Stderr string `json:"stderr"`
}

type appendTaskEventsReq struct {
	Events []runsvc.WorkerStepEventInput `json:"events"`
}

type appendControlEventsReq struct {
	Events []workersvc.ControlTaskEvent `json:"events"`
}

type deleteWorkerResp struct {
	Deleted bool  `json:"deleted"`
	ID      int64 `json:"id"`
}

type pollStepResp struct {
	Task *runsvc.WorkerTaskDTO `json:"task"`
}

type pollControlResp struct {
	ControlTask *workersvc.ControlTaskDTO `json:"control_task"`
}

type appendTaskLogsResp struct {
	Appended bool `json:"appended"`
}

type taskStatusResp struct {
	Status    string `json:"status"`
	Cancelled bool   `json:"cancelled"`
}

type completeTaskResp struct {
	Completed bool `json:"completed"`
}

// PollTask 供 Worker 通过双通道长轮询领取步骤任务（channel="step"）或高优先级控制任务（channel="control"）（Spec 002 B14）。
func PollTask(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	if _, err := service.Get().Worker.Authenticate(ctx, id, extractBearerToken(c)); err != nil {
		writeError(c, err)
		return
	}

	var req pollTaskReq
	if c.Request.ContentLength > 0 {
		if err := c.ShouldBindJSON(&req); err != nil {
			writeError(c, errcode.InvalidParam(err.Error()))
			return
		}
	}

	channel := strings.TrimSpace(req.Channel)
	if channel == "" {
		channel = "step"
	}
	switch channel {
	case "step":
		task, pErr := service.Get().Run.PollWorkerTask(ctx, id, req.TimeoutSec)
		if pErr != nil {
			writeError(c, pErr)
			return
		}
		c.JSON(http.StatusOK, common.OK(reqID, pollStepResp{Task: task}))
	case "control":
		ctrlTask, pErr := service.Get().Worker.PollControlTask(ctx, id, req.TimeoutSec)
		if pErr != nil {
			writeError(c, pErr)
			return
		}
		c.JSON(http.StatusOK, common.OK(reqID, pollControlResp{ControlTask: ctrlTask}))
	default:
		writeError(c, errcode.InvalidParam(fmt.Sprintf("invalid poll channel: %q (must be 'step' or 'control')", channel)))
	}
}

// AppendTaskLogs 接收 Worker 流式/分批上传的任务日志（Spec 002 B14）。
func AppendTaskLogs(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	taskID, err := strconv.ParseInt(c.Param("task_id"), 10, 64)
	if err != nil || taskID <= 0 {
		writeError(c, errcode.InvalidParam("invalid task id"))
		return
	}
	if _, err := service.Get().Worker.Authenticate(ctx, id, extractBearerToken(c)); err != nil {
		writeError(c, err)
		return
	}
	// Spec 002 B14: 日志单批上限 512 KiB（含 JSON 封装留 64 KiB 余量）。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, (512+64)<<10)
	var req appendTaskLogsReq
	if err := c.ShouldBindJSON(&req); err != nil {
		if strings.Contains(err.Error(), "request body too large") {
			writeError(c, errcode.PayloadTooLarge("log batch exceeds 512 KiB limit"))
			return
		}
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	if len(req.Stdout)+len(req.Stderr) > 512<<10 {
		writeError(c, errcode.PayloadTooLarge("log batch exceeds 512 KiB limit"))
		return
	}
	if err := service.Get().Run.AppendWorkerTaskLogs(ctx, id, taskID, req.Stdout, req.Stderr); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, appendTaskLogsResp{Appended: true}))
}

// AppendTaskEvents 接收 Worker 实时上报的步骤结构化过程事件（单次上限 1 MiB，Spec 002 B14）。
func AppendTaskEvents(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	taskID, err := strconv.ParseInt(c.Param("task_id"), 10, 64)
	if err != nil || taskID <= 0 {
		writeError(c, errcode.InvalidParam("invalid task id"))
		return
	}
	if _, err := service.Get().Worker.Authenticate(ctx, id, extractBearerToken(c)); err != nil {
		writeError(c, err)
		return
	}
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	var req appendTaskEventsReq
	if err := c.ShouldBindJSON(&req); err != nil {
		if strings.Contains(err.Error(), "request body too large") {
			writeError(c, errcode.PayloadTooLarge("step events batch exceeds 1 MiB limit"))
			return
		}
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	if err := service.Get().Run.AppendWorkerTaskEvents(ctx, id, taskID, req.Events); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, appendTaskLogsResp{Appended: true}))
}

// GetTaskStatus 供 Worker 检查步骤任务取消信号并刷新租约（Spec 002 B14）。
func GetTaskStatus(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	taskID, err := strconv.ParseInt(c.Param("task_id"), 10, 64)
	if err != nil || taskID <= 0 {
		writeError(c, errcode.InvalidParam("invalid task id"))
		return
	}
	if _, err := service.Get().Worker.Authenticate(ctx, id, extractBearerToken(c)); err != nil {
		writeError(c, err)
		return
	}
	st, err := service.Get().Run.GetWorkerTaskStatus(ctx, id, taskID, c.Query("lease_id"))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, taskStatusResp{Status: st, Cancelled: st == "cancelled"}))
}

// CompleteTask 接收 Worker 上报的步骤任务终态结果与产物（Spec 002 B14）。
func CompleteTask(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	taskID, err := strconv.ParseInt(c.Param("task_id"), 10, 64)
	if err != nil || taskID <= 0 {
		writeError(c, errcode.InvalidParam("invalid task id"))
		return
	}
	if _, err := service.Get().Worker.Authenticate(ctx, id, extractBearerToken(c)); err != nil {
		writeError(c, err)
		return
	}
	var req runsvc.WorkerTaskCompletion
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	if err := service.Get().Run.CompleteWorkerTask(ctx, id, taskID, req); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, completeTaskResp{Completed: true}))
}

// GetControlTaskStatus 供 Worker 检查控制任务取消状态并续租（Spec 002 B14）。
func GetControlTaskStatus(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	taskID, err := strconv.ParseInt(c.Param("task_id"), 10, 64)
	if err != nil || taskID <= 0 {
		writeError(c, errcode.InvalidParam("invalid control task id"))
		return
	}
	if _, err := service.Get().Worker.Authenticate(ctx, id, extractBearerToken(c)); err != nil {
		writeError(c, err)
		return
	}
	res, err := service.Get().Worker.GetControlTaskStatus(ctx, id, taskID, c.Query("lease_id"))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, taskStatusResp{Status: res.Status, Cancelled: res.Cancelled}))
}

// AppendControlTaskEvents 接收控制任务流式事件（Spec 002 B14）。
func AppendControlTaskEvents(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	taskID, err := strconv.ParseInt(c.Param("task_id"), 10, 64)
	if err != nil || taskID <= 0 {
		writeError(c, errcode.InvalidParam("invalid control task id"))
		return
	}
	if _, err := service.Get().Worker.Authenticate(ctx, id, extractBearerToken(c)); err != nil {
		writeError(c, err)
		return
	}
	// RFC 002 / Spec 002 B14: 单次控制任务事件批量上报上限 1 MiB。
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 1<<20)
	var req appendControlEventsReq
	if err := c.ShouldBindJSON(&req); err != nil {
		if strings.Contains(err.Error(), "request body too large") {
			writeError(c, errcode.PayloadTooLarge("control task events batch exceeds 1 MiB limit"))
			return
		}
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	if err := service.Get().Worker.AppendControlTaskEvents(ctx, id, taskID, req.Events); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, appendTaskLogsResp{Appended: true}))
}

// CompleteControlTask 接收 Worker 上报的控制任务终态结果（Spec 002 B14）。
func CompleteControlTask(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid worker id"))
		return
	}
	taskID, err := strconv.ParseInt(c.Param("task_id"), 10, 64)
	if err != nil || taskID <= 0 {
		writeError(c, errcode.InvalidParam("invalid control task id"))
		return
	}
	if _, err := service.Get().Worker.Authenticate(ctx, id, extractBearerToken(c)); err != nil {
		writeError(c, err)
		return
	}
	var req workersvc.ControlTaskCompletion
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	if err := service.Get().Worker.CompleteControlTask(ctx, id, taskID, req); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, completeTaskResp{Completed: true}))
}

func sanitizeRequestHost(raw string) string {
	h := strings.TrimSpace(raw)
	if h == "" || strings.ContainsAny(h, " \t\r\n/\\@'\"`$;|&<>") {
		return ""
	}
	host := h
	if parsedHost, _, err := net.SplitHostPort(h); err == nil {
		host = parsedHost
	}
	if strings.TrimSpace(host) == "" {
		return ""
	}
	return h
}

// ExtractBearerToken 从 Authorization 头提取 Bearer Token（供 Worker 调度路由复用）。
func ExtractBearerToken(c *gin.Context) string {
	return extractBearerToken(c)
}

func extractBearerToken(c *gin.Context) string {
	auth := strings.TrimSpace(c.GetHeader("Authorization"))
	if len(auth) < 7 || !strings.EqualFold(auth[:7], "Bearer ") {
		return ""
	}
	return strings.TrimSpace(auth[7:])
}

func toResp(w workersvc.Worker) workerResp {
	labels := w.Labels
	if labels == nil {
		labels = make([]string, 0)
	}
	hostInfo := w.HostInfo
	if hostInfo == nil {
		hostInfo = make(map[string]any)
	}
	runtimes := w.Runtimes
	if runtimes == nil {
		runtimes = make([]discovery.RuntimeInfo, 0)
	}
	allowedRoots := w.AllowedRoots
	if allowedRoots == nil {
		allowedRoots = make([]string, 0)
	}
	return workerResp{
		ID:              w.ID,
		Name:            w.Name,
		Status:          w.Status,
		IsBuiltin:       w.IsBuiltin,
		Revoked:         w.Revoked,
		Labels:          labels,
		HostInfo:        hostInfo,
		WorkRoot:        w.WorkRoot,
		AllowedRoots:    allowedRoots,
		MaxConcurrency:  w.MaxConcurrency,
		ActiveTasks:     w.ActiveTasks,
		Runtimes:        runtimes,
		LastHeartbeatAt: w.LastHeartbeatAt,
		CreatedBy:       w.CreatedBy,
		CreatedAt:       w.CreatedAt,
		UpdatedAt:       w.UpdatedAt,
	}
}

func writeError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	bizErr := errcode.FromError(err)
	logger.Error(ctx, "worker handler error",
		zap.Int("code", bizErr.Code),
		zap.Int("http_status", bizErr.HTTPStatus),
		zap.Error(err),
	)
	c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
}
