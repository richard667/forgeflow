package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// DistFS 返回前端构建产物（web/dist）的只读文件系统。
func DistFS() (fs.FS, error) {
	return fs.Sub(distFS, "dist")
}
