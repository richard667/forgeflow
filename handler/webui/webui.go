package webui

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/richard667/forgeflow/consts/common"
	"github.com/richard667/forgeflow/consts/errcode"
	"github.com/richard667/forgeflow/logger"
	"github.com/richard667/forgeflow/web"
)

// RegisterRoutes 注册内嵌前端 SPA 静态资源托管路由（不劫持 /api/* 的 404 JSON 响应）。
func RegisterRoutes(r *gin.Engine) {
	dist, err := web.DistFS()
	if err != nil {
		panic(err)
	}
	indexHTML, err := fs.ReadFile(dist, "index.html")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServer(http.FS(dist))

	r.NoRoute(func(c *gin.Context) {
		reqPath := c.Request.URL.Path
		// API 未命中路由保持返回标准 JSON 404，不回退到 SPA index.html。
		if strings.HasPrefix(reqPath, "/api/") || reqPath == "/api" {
			reqID := logger.RequestIDFromContext(c.Request.Context())
			c.JSON(http.StatusNotFound, common.Fail(reqID, errcode.CodeNotFound, "not found"))
			return
		}
		if c.Request.Method != http.MethodGet && c.Request.Method != http.MethodHead {
			c.Status(http.StatusMethodNotAllowed)
			return
		}

		cleanPath := strings.TrimPrefix(path.Clean(reqPath), "/")
		if cleanPath != "" && cleanPath != "." {
			if info, statErr := fs.Stat(dist, cleanPath); statErr == nil && !info.IsDir() {
				fileServer.ServeHTTP(c.Writer, c.Request)
				return
			}
		}

		c.Data(http.StatusOK, "text/html; charset=utf-8", indexHTML)
	})
}
