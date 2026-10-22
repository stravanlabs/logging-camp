// Package web holds the dashboard, embedded into the binary.
package web

import (
	"embed"
	"io/fs"
)

//go:embed index.html app.js style.css favicon.svg
var files embed.FS

func FS() fs.FS { return files }
