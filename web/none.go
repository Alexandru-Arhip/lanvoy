//go:build !webui

// Package web holds Lanvoy's interface: the React app in src, which Vite
// builds into dist and the webui build tag builds into the binary.
package web

import "io/fs"

// Files returns nothing: this binary was built without the interface.
func Files() fs.FS {
	return nil
}
