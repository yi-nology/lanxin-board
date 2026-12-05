// Package web 嵌入看板前端静态资源（Task 11 填充完整 UI）。
package web

import "embed"

//go:embed index.html
var files embed.FS

// Read 返回嵌入的静态文件内容；未嵌入的文件返回 fs.ErrNotExist。
func Read(name string) ([]byte, error) {
	return files.ReadFile(name)
}
