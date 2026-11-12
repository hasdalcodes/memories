// Package web embeds the static, build-free frontend.
package web

import (
	"embed"
	"io/fs"
)

//go:embed index.html css js vendor
var files embed.FS

// FS returns the frontend file tree.
func FS() fs.FS { return files }
