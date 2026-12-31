// Package webui embeds the built Vite SPA in web/dist so the Go binary can
// serve the UI without any files on disk.
package webui

import (
	"embed"
	"io/fs"
)

// distFS embeds the whole dist directory (including dotfiles). Build the UI
// with `cd web && npm run build` before `go build`.
//
//go:embed all:dist
var distFS embed.FS

// FS returns the embedded web/dist filesystem, or nil if it is unavailable.
func FS() fs.FS {
	sub, err := fs.Sub(distFS, "dist")
	if err != nil {
		return nil
	}
	return sub
}

// Available reports whether fsys contains a root index.html, meaning a UI
// build is present.
func Available(fsys fs.FS) bool {
	if fsys == nil {
		return false
	}
	st, err := fs.Stat(fsys, "index.html")
	return err == nil && !st.IsDir()
}
