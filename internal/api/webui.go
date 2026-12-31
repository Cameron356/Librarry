package api

import (
	"bytes"
	"io/fs"
	"net/http"
	"path"
	"strings"
	"time"

	webui "github.com/Cameron356/librarry/web"
)

// webHandler builds the handler that serves the embedded SPA (web/dist).
// Requests outside the API mount reach it via the root wildcard route.
// When the embedded assets are absent or empty the server degrades to
// API-only mode (root returns the JSON banner, everything else 404 JSON).
func (s *Server) webHandler(base string) http.Handler {
	fsys := s.WebFS
	if !webui.Available(fsys) {
		if s.Log != nil {
			s.Log.Warn("web UI assets not embedded or empty; serving API only")
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil)
				return
			}
			rel := webRelPath(r.URL.Path, base)
			if isAPIPath(rel) {
				writeError(w, r, http.StatusNotFound, "not_found", "route not found", nil)
				return
			}
			if rel == "/" {
				writeJSON(w, http.StatusOK, map[string]any{"service": "librarry", "version": s.Version})
				return
			}
			writeError(w, r, http.StatusNotFound, "not_found", "route not found", nil)
		})
	}
	indexHTML, err := fs.ReadFile(fsys, "index.html")
	if err != nil {
		if s.Log != nil {
			s.Log.Warn("web UI index.html unreadable; serving API only", "err", err)
		}
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rel := webRelPath(r.URL.Path, base)
			if isAPIPath(rel) {
				writeError(w, r, http.StatusNotFound, "not_found", "route not found", nil)
				return
			}
			if (r.Method == http.MethodGet || r.Method == http.MethodHead) && rel == "/" {
				writeJSON(w, http.StatusOK, map[string]any{"service": "librarry", "version": s.Version})
				return
			}
			writeError(w, r, http.StatusNotFound, "not_found", "route not found", nil)
		})
	}

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeError(w, r, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed", nil)
			return
		}
		rel := webRelPath(r.URL.Path, base)
		if isAPIPath(rel) {
			writeError(w, r, http.StatusNotFound, "not_found", "route not found", nil)
			return
		}
		name := strings.TrimPrefix(path.Clean(rel), "/")
		if name == "." || name == "" {
			serveWebFile(w, r, "index.html", indexHTML)
			return
		}
		if fs.ValidPath(name) {
			if f, ferr := fsys.Open(name); ferr == nil {
				st, serr := f.Stat()
				if serr == nil && !st.IsDir() {
					data, rerr := fs.ReadFile(fsys, name)
					_ = f.Close()
					if rerr == nil {
						serveWebFile(w, r, name, data)
						return
					}
				} else {
					_ = f.Close()
				}
			}
		}
		// Missing assets must not be answered with HTML.
		if name == "assets" || strings.HasPrefix(name, "assets/") {
			writeError(w, r, http.StatusNotFound, "not_found", "asset not found", nil)
			return
		}
		// SPA fallback: any other non-/api/v1 GET returns index.html (no-cache).
		serveWebFile(w, r, "index.html", indexHTML)
	})
}

func webRelPath(p, base string) string {
	if base == "" {
		if p == "" {
			return "/"
		}
		return p
	}
	rel := strings.TrimPrefix(p, base)
	if rel == "" {
		return "/"
	}
	if !strings.HasPrefix(rel, "/") {
		rel = "/" + rel
	}
	return rel
}

func isAPIPath(rel string) bool {
	return rel == "/api" || strings.HasPrefix(rel, "/api/")
}

func serveWebFile(w http.ResponseWriter, r *http.Request, name string, data []byte) {
	w.Header().Set("Content-Type", webContentType(name))
	w.Header().Set("X-Content-Type-Options", "nosniff")
	switch {
	case strings.HasPrefix(name, "assets/"):
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	default:
		// index.html (and any other unhashed file) must be revalidated.
		w.Header().Set("Cache-Control", "no-cache")
	}
	http.ServeContent(w, r, path.Base(name), time.Time{}, bytes.NewReader(data))
}

func webContentType(name string) string {
	switch strings.ToLower(path.Ext(name)) {
	case ".html", ".htm":
		return "text/html; charset=utf-8"
	case ".js", ".mjs":
		return "text/javascript; charset=utf-8"
	case ".css":
		return "text/css; charset=utf-8"
	case ".json":
		return "application/json; charset=utf-8"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	case ".gif":
		return "image/gif"
	case ".webp":
		return "image/webp"
	case ".ico":
		return "image/x-icon"
	case ".woff":
		return "font/woff"
	case ".woff2":
		return "font/woff2"
	case ".ttf":
		return "font/ttf"
	case ".map":
		return "application/json; charset=utf-8"
	case ".txt":
		return "text/plain; charset=utf-8"
	case ".webmanifest":
		return "application/manifest+json"
	default:
		return "application/octet-stream"
	}
}
