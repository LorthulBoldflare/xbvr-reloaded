package web

import (
	"embed"
	"io/fs"
	"log/slog"
	"net/http"
	"path"
	"strings"
)

//go:embed dist
var Assets embed.FS

// GetHandler serves the new SPA (built by Vite into web/dist). Unlike the old
// UI (hash routing), this app uses history-mode routing, so any GET that does
// not resolve to an existing file falls back to index.html.
func GetHandler(useOS bool) http.Handler {
	var fsys http.FileSystem
	if useOS {
		fsys = http.Dir("web/dist")
	} else {
		sub, err := fs.Sub(Assets, "dist")
		if err != nil {
			slog.Error("Failed to open embedded web assets", "error", err)
			panic(err)
		}
		fsys = http.FS(sub)
	}
	fileServer := http.FileServer(fsys)

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			fileServer.ServeHTTP(w, r)
			return
		}
		// If the request path maps to a real file (asset), serve it; otherwise
		// hand the route to the SPA.
		p := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if p == "" || p == "index.html" {
			setCacheControl(w, false)
			r.URL.Path = "/"
			fileServer.ServeHTTP(w, r)
			return
		}
		if f, err := fsys.Open(p); err == nil {
			_ = f.Close()
			setCacheControl(w, strings.HasPrefix(p, "assets/"))
			fileServer.ServeHTTP(w, r)
			return
		}
		setCacheControl(w, false)
		r.URL.Path = "/"
		fileServer.ServeHTTP(w, r)
	})
}

// setCacheControl implements the cache-busting contract for the whole React
// frontend. Vite content-hashes everything under assets/, so those files are
// immutable and safe to cache for a week. index.html, history-mode SPA
// fallbacks, and files copied verbatim from public/ have stable URLs; forcing
// revalidation there ensures every deployment loads the latest hashed asset
// graph (including the lazy WebXR/A-Frame chunk).
func setCacheControl(w http.ResponseWriter, immutable bool) {
	if immutable {
		w.Header().Set("Cache-Control", "public, max-age=604800, immutable")
		return
	}
	w.Header().Set("Cache-Control", "no-cache")
}
