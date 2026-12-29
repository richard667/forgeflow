package project

import (
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/middleware"
	"github.com/richard667/forgeflow/service"
	projectsvc "github.com/richard667/forgeflow/service/project"
	"go.uber.org/zap"
)

// RegisterRoutes 注册 Project 仓库资产管理与 Worker 代理 Spec/Git 路由（Spec 007 B1-B7）。
func RegisterRoutes(r gin.IRouter) {
	v1 := r.Group("/api/v1/projects", middleware.Authn())
	v1.POST("", Create)
	v1.GET("", List)
	v1.GET("/:id", GetByID)
	v1.PUT("/:id", Update)
	v1.DELETE("/:id", Delete)
	v1.GET("/:id/specs", ListSpecs)
	v1.GET("/:id/specs/*path", ReadSpec)
	v1.POST("/:id/specs", WriteSpec)
	v1.GET("/:id/git-info", GitInfo)
}

type createProjectReq struct {
	Key           string `json:"key"`
	Name          string `json:"name"`
	Description   string `json:"description"`
	WorkerID      int64  `json:"worker_id"`
	RepoPath      string `json:"repo_path"`
	DefaultBranch string `json:"default_branch"`
	SpecDir       string `json:"spec_dir"`
	WorkspaceMode string `json:"workspace_mode"`
}

type updateProjectReq struct {
	Name          string `json:"name"`
	Description   string `json:"description"`
	WorkerID      int64  `json:"worker_id"`
	RepoPath      string `json:"repo_path"`
	DefaultBranch string `json:"default_branch"`
	SpecDir       string `json:"spec_dir"`
	WorkspaceMode string `json:"workspace_mode"`
}

type projectResp struct {
	ID                 int64     `json:"id"`
	Key                string    `json:"key"`
	Name               string    `json:"name"`
	Description        string    `json:"description"`
	WorkerID           int64     `json:"worker_id"`
	WorkerName         string    `json:"worker_name"`
	WorkerStatus       string    `json:"worker_status"`
	RepoPath           string    `json:"repo_path"`
	NormalizedRepoPath string    `json:"normalized_repo_path"`
	DefaultBranch      string    `json:"default_branch"`
	SpecDir            string    `json:"spec_dir"`
	WorkspaceMode      string    `json:"workspace_mode"`
	InBounds           bool      `json:"in_bounds"`
	CreatedBy          string    `json:"created_by"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type listProjectsResp struct {
	Items []projectResp `json:"items"`
	Total int           `json:"total"`
}

type deleteProjectResp struct {
	Deleted bool  `json:"deleted"`
	ID      int64 `json:"id"`
}

type writeSpecReq struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	SpecDir string `json:"spec_dir"`
}

// Create 创建 Project 代码仓库资产（Spec 007 B1）。
func Create(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	var req createProjectReq
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	p, err := service.Get().Project.Create(ctx, projectsvc.CreateInput{
		Key:           req.Key,
		Name:          req.Name,
		Description:   req.Description,
		WorkerID:      req.WorkerID,
		RepoPath:      req.RepoPath,
		DefaultBranch: req.DefaultBranch,
		SpecDir:       req.SpecDir,
		WorkspaceMode: req.WorkspaceMode,
		CreatedBy:     middleware.UserIDFromContext(ctx),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, common.OK(reqID, toResp(p)))
}

// List 查询全部匹配 Project 列表（Spec 007 B2）。
func List(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	var workerID *int64
	if rawWID := strings.TrimSpace(c.Query("worker_id")); rawWID != "" {
		parsed, err := strconv.ParseInt(rawWID, 10, 64)
		if err != nil || parsed <= 0 {
			writeError(c, errcode.InvalidParam("invalid worker_id filter"))
			return
		}
		workerID = &parsed
	}
	res, err := service.Get().Project.List(ctx, projectsvc.ListFilter{
		WorkerID: workerID,
		Keyword:  c.Query("keyword"),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]projectResp, 0, len(res.Items))
	for _, p := range res.Items {
		items = append(items, toResp(p))
	}
	c.JSON(http.StatusOK, common.OK(reqID, listProjectsResp{Items: items, Total: res.Total}))
}

// GetByID 按 ID 查询单个 Project（Spec 007 B2）。
func GetByID(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid project id"))
		return
	}
	p, err := service.Get().Project.GetByID(ctx, id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toResp(p)))
}

// Update 更新 Project 配置（Spec 007 B3）。
func Update(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid project id"))
		return
	}
	var req updateProjectReq
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	p, err := service.Get().Project.Update(ctx, projectsvc.UpdateInput{
		ID:            id,
		Name:          req.Name,
		Description:   req.Description,
		WorkerID:      req.WorkerID,
		RepoPath:      req.RepoPath,
		DefaultBranch: req.DefaultBranch,
		SpecDir:       req.SpecDir,
		WorkspaceMode: req.WorkspaceMode,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toResp(p)))
}

// Delete 删除 Project（Spec 007 B3）。
func Delete(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid project id"))
		return
	}
	if err := service.Get().Project.Delete(ctx, id); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, deleteProjectResp{Deleted: true, ID: id}))
}

// ListSpecs 经目标 Worker 列出 Project 仓库内的 Markdown Spec 文件（Spec 007 B4）。
func ListSpecs(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid project id"))
		return
	}
	res, err := service.Get().Project.ListSpecs(ctx, id, c.Query("spec_dir"))
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, res))
}

// ReadSpec 经目标 Worker 安全读取单个 Spec 文件并返回 text/markdown 及安全响应头（Spec 007 B5）。
func ReadSpec(c *gin.Context) {
	ctx := c.Request.Context()

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid project id"))
		return
	}
	relPath := strings.TrimPrefix(c.Param("path"), "/")
	content, err := service.Get().Project.ReadSpec(ctx, id, relPath, c.Query("spec_dir"))
	if err != nil {
		writeError(c, err)
		return
	}
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Content-Security-Policy", "default-src 'none'; sandbox")
	c.Data(http.StatusOK, "text/markdown; charset=utf-8", []byte(content.Content))
}

// WriteSpec 经目标 Worker 原子覆盖写入 Spec 文档（Spec 007 B6）。
func WriteSpec(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid project id"))
		return
	}
	var req writeSpecReq
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	res, err := service.Get().Project.WriteSpec(ctx, id, projectsvc.WriteSpecInput{
		Path:    req.Path,
		Content: req.Content,
		SpecDir: req.SpecDir,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, res))
}

// GitInfo 经目标 Worker 查询 Project 仓库 Git 分支与清洁度信息（Spec 007 B7）。
func GitInfo(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid project id"))
		return
	}
	res, err := service.Get().Project.GitInfo(ctx, id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, res))
}

func toResp(p projectsvc.Project) projectResp {
	return projectResp{
		ID:                 p.ID,
		Key:                p.Key,
		Name:               p.Name,
		Description:        p.Description,
		WorkerID:           p.WorkerID,
		WorkerName:         p.WorkerName,
		WorkerStatus:       p.WorkerStatus,
		RepoPath:           p.RepoPath,
		NormalizedRepoPath: p.NormalizedRepoPath,
		DefaultBranch:      p.DefaultBranch,
		SpecDir:            p.SpecDir,
		WorkspaceMode:      p.WorkspaceMode,
		InBounds:           p.InBounds,
		CreatedBy:          p.CreatedBy,
		CreatedAt:          p.CreatedAt,
		UpdatedAt:          p.UpdatedAt,
	}
}

func writeError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	bizErr := errcode.FromError(err)
	logger.Error(ctx, "project handler error",
		zap.Int("code", bizErr.Code),
		zap.Int("http_status", bizErr.HTTPStatus),
		zap.Error(err),
	)
	c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
}
