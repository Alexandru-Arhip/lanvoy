// Package webui serves Lanvoy's interface: the files Vite builds, and the
// interface's page at every address it routes itself.
package webui

import (
	"errors"
	"io/fs"
	"net/http"
	"path"
	"strings"
)

// notBuilt answers in a binary built without the interface.
const notBuilt = `<!doctype html>
<html lang="en-US"><head><meta charset="UTF-8"><title>Lanvoy</title></head>
<body><h1>Lanvoy</h1>
<p>This binary was built without the interface. Build it with <code>make build</code>,
or run <code>make serve</code>; the API answers under <code>/api/v1</code> either way.</p>
</body></html>
`

// Handler serves the interface in files, which may be nil.
func Handler(files fs.FS) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", "default-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'self'")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Strict-Transport-Security", "max-age=31536000")
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "the interface is only read", http.StatusMethodNotAllowed)
			return
		}
		if files == nil {
			h.Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(notBuilt))
			return
		}

		name := strings.TrimPrefix(path.Clean("/"+r.URL.Path), "/")
		if name == "" {
			name = "."
		}
		// An fs.FS refuses names that climb out of it; this says so first.
		if !fs.ValidPath(name) {
			http.NotFound(w, r)
			return
		}
		info, err := fs.Stat(files, name)
		switch {
		case err == nil && !info.IsDir():
			if strings.HasPrefix(name, "assets/") {
				// Vite names each asset after its content.
				h.Set("Cache-Control", "public, max-age=31536000, immutable")
			} else {
				h.Set("Cache-Control", "no-cache")
			}
			http.ServeFileFS(w, r, files, name) //nolint:gosec // name is a valid fs.FS path, inside files.
		case path.Ext(name) != "" && errors.Is(err, fs.ErrNotExist):
			http.NotFound(w, r)
		default:
			// Every other address is one the interface routes itself.
			h.Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, files, "index.html")
		}
	})
}
