// Package inspect serves the embedded, dependency-free board inspector UI.
package inspect

import (
	"embed"
	"net/http"
)

//go:embed assets/index.html assets/app.js assets/style.css
var embedded embed.FS

// Handler serves the inspector's static assets from the Go binary.
func Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		var name, contentType string
		switch r.URL.Path {
		case "/", "/index.html":
			name, contentType = "index.html", "text/html; charset=utf-8"
		case "/app.js":
			name, contentType = "app.js", "text/javascript; charset=utf-8"
		case "/style.css":
			name, contentType = "style.css", "text/css; charset=utf-8"
		default:
			http.NotFound(w, r)
			return
		}

		data, err := embedded.ReadFile("assets/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; img-src https: data: blob:; base-uri 'none'; frame-ancestors 'none'")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	})
}
