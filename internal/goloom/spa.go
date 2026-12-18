package goloom

import (
	"net/http"
	"path/filepath"
	"strings"
)

func spaHandler(dir string) http.Handler {
	assets := http.FileServer(http.Dir(dir))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := r.URL.Path
		switch {
		case p == "/" || p == "/settings" || p == "/admin" || strings.HasPrefix(p, "/chat/") && idValid(strings.TrimPrefix(p, "/chat/")):
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFile(w, r, filepath.Join(dir, "index.html"))
		case strings.HasPrefix(p, "/assets/") && p != "/assets/":
			// Use the Vite asset namespace only; never fall back to HTML for missing assets.
			// ServeFile does not list directories.
			if strings.Contains(strings.TrimPrefix(p, "/assets/"), "/") {
				http.NotFound(w, r)
				return
			}
			assets.ServeHTTP(w, r)
		default:
			http.NotFound(w, r)
		}
	})
}
