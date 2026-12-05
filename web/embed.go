// Package web 嵌入看板静态资源。
package web

import (
	"embed"
	"io/fs"
)

//go:embed index.html app.js style.css
var files embed.FS

func Read(name string) ([]byte, error) { return fs.ReadFile(files, name) }
