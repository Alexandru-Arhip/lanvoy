//go:build webui

// Package web holds Lanvoy's interface: the React app in src, which Vite
// builds into dist and the webui build tag builds into the binary.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Files returns the built interface.
func Files() fs.FS {
	files, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // dist is embedded, so it exists.
	}
	return files
}
