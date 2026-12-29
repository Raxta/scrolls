package httpapi

import (
	"io/fs"
	"net/http"
	"path"
	"strings"

	"scrolls/internal/domain"
)

func newSPAHandler(staticFS fs.FS) http.Handler {
	fileServer := http.FileServer(http.FS(staticFS))

	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isReservedNonSPAPrefix(r.URL.Path) {
			writeJSON(w, http.StatusNotFound, errorResponse{
				Code:    string(domain.ErrCodeNotFound),
				Message: "endpoint not found",
			})
			return
		}

		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			writeJSON(w, http.StatusMethodNotAllowed, errorResponse{
				Code:    "METHOD_NOT_ALLOWED",
				Message: "method not allowed",
			})
			return
		}

		cleanPath := strings.TrimPrefix(path.Clean(r.URL.Path), "/")
		if cleanPath == "" || cleanPath == "." {
			serveIndexHTML(w, r, staticFS)
			return
		}

		if info, err := fs.Stat(staticFS, cleanPath); err == nil && !info.IsDir() {
			fileServer.ServeHTTP(w, r)
			return
		}

		// Fall back to index.html for Vue 3 client-side routes (e.g. /projects/scrolls/tickets/SCROLLS-001).
		serveIndexHTML(w, r, staticFS)
	})
}

func serveIndexHTML(w http.ResponseWriter, r *http.Request, staticFS fs.FS) {
	indexBytes, err := fs.ReadFile(staticFS, "index.html")
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	if r.Method != http.MethodHead {
		_, _ = w.Write(indexBytes)
	}
}

func isReservedNonSPAPrefix(p string) bool {
	return p == "/api" || strings.HasPrefix(p, "/api/") ||
		p == "/mcp" || strings.HasPrefix(p, "/mcp/") ||
		p == "/admin" || strings.HasPrefix(p, "/admin/")
}
