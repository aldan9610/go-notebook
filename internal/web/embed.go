// Package web embeds the built frontend assets into the binary.
package web

import (
	"embed"
	"io/fs"
)

// assets holds the compiled frontend (html, js, css). The build copies
// web/assets-src into internal/web/static before compiling.
//
//go:embed static
var assets embed.FS

// FS returns the embedded assets filesystem rooted at static/.
func FS() (fs.FS, error) {
	return fs.Sub(assets, "static")
}
