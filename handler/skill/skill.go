package skill

import (
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/middleware"
	"github.com/richard667/forgeflow/service"
	skillsvc "github.com/richard667/forgeflow/service/skill"
	"go.uber.org/zap"
)

// RegisterRoutes 注册 Skill 管理 HTTP 路由（Spec 005）。
func RegisterRoutes(r gin.IRouter) {
	v1 := r.Group("/api/v1/skills", middleware.Authn())
	v1.POST("", Create)
	v1.GET("", List)
	v1.GET("/:id", GetByID)
	v1.PUT("/:id", Update)
	v1.DELETE("/:id", Delete)
}

type skillFileReq struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

type createSkillReq struct {
	Key         string         `json:"key"`
	Name        string         `json:"name" binding:"required"`
	Description string         `json:"description"`
	Content     string         `json:"content" binding:"required"`
	Files       []skillFileReq `json:"files"`
}

type updateSkillReq struct {
	Name        string         `json:"name" binding:"required"`
	Description string         `json:"description"`
	Content     string         `json:"content" binding:"required"`
	Files       []skillFileReq `json:"files"`
}

type skillResp struct {
	ID          int64                `json:"id"`
	Key         string               `json:"key"`
	Name        string               `json:"name"`
	Description string               `json:"description"`
	Content     string               `json:"content"`
	Files       []skillsvc.SkillFile `json:"files"`
	CreatedBy   string               `json:"created_by"`
	CreatedAt   time.Time            `json:"created_at"`
	UpdatedAt   time.Time            `json:"updated_at"`
}

type listSkillsResp struct {
	Items []skillResp `json:"items"`
	Total int         `json:"total"`
}

type deleteSkillResp struct {
	Deleted bool  `json:"deleted"`
	ID      int64 `json:"id"`
}

// Create 创建 Skill（Spec 005 B1）。
func Create(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	var req createSkillReq
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	files := make([]skillsvc.SkillFile, 0, len(req.Files))
	for _, f := range req.Files {
		files = append(files, skillsvc.SkillFile{Path: f.Path, Content: f.Content})
	}
	sk, err := service.Get().Skill.Create(ctx, skillsvc.CreateInput{
		Key:         req.Key,
		Name:        req.Name,
		Description: req.Description,
		Content:     req.Content,
		Files:       files,
		CreatedBy:   middleware.UserIDFromContext(ctx),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusCreated, common.OK(reqID, toResp(sk)))
}

// List 查询全部 Skill（Spec 005 B2）。
func List(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	res, err := service.Get().Skill.List(ctx, skillsvc.ListFilter{
		Keyword: c.Query("keyword"),
	})
	if err != nil {
		writeError(c, err)
		return
	}
	items := make([]skillResp, 0, len(res.Items))
	for _, item := range res.Items {
		items = append(items, toResp(item))
	}
	c.JSON(http.StatusOK, common.OK(reqID, listSkillsResp{Items: items, Total: res.Total}))
}

// GetByID 按 ID 查询 Skill（Spec 005 B3）。
func GetByID(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid skill id"))
		return
	}
	sk, err := service.Get().Skill.GetByID(ctx, id)
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toResp(sk)))
}

// Update 更新 Skill（Spec 005 B3）。
func Update(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid skill id"))
		return
	}
	var req updateSkillReq
	if err := c.ShouldBindJSON(&req); err != nil {
		writeError(c, errcode.InvalidParam(err.Error()))
		return
	}
	files := make([]skillsvc.SkillFile, 0, len(req.Files))
	for _, f := range req.Files {
		files = append(files, skillsvc.SkillFile{Path: f.Path, Content: f.Content})
	}
	sk, err := service.Get().Skill.Update(ctx, skillsvc.UpdateInput{
		ID:          id,
		Name:        req.Name,
		Description: req.Description,
		Content:     req.Content,
		Files:       files,
	})
	if err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, toResp(sk)))
}

// Delete 删除 Skill（Spec 005 B4）。
func Delete(c *gin.Context) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)

	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		writeError(c, errcode.InvalidParam("invalid skill id"))
		return
	}
	if err := service.Get().Skill.Delete(ctx, id); err != nil {
		writeError(c, err)
		return
	}
	c.JSON(http.StatusOK, common.OK(reqID, deleteSkillResp{Deleted: true, ID: id}))
}

func toResp(sk skillsvc.Skill) skillResp {
	files := sk.Files
	if files == nil {
		files = make([]skillsvc.SkillFile, 0)
	}
	return skillResp{
		ID:          sk.ID,
		Key:         sk.Key,
		Name:        sk.Name,
		Description: sk.Description,
		Content:     sk.Content,
		Files:       files,
		CreatedBy:   sk.CreatedBy,
		CreatedAt:   sk.CreatedAt,
		UpdatedAt:   sk.UpdatedAt,
	}
}

func writeError(c *gin.Context, err error) {
	ctx := c.Request.Context()
	reqID := logger.RequestIDFromContext(ctx)
	bizErr := errcode.FromError(err)
	logger.Error(ctx, "skill handler error",
		zap.Int("code", bizErr.Code),
		zap.Int("http_status", bizErr.HTTPStatus),
		zap.Error(err),
	)
	c.JSON(bizErr.HTTPStatus, common.Fail(reqID, bizErr.Code, bizErr.Message))
}
