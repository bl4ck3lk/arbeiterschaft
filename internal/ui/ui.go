// Package ui embeds the static Next.js export.
package ui

import (
	"embed"
	"io/fs"
)

// The Dockerfile copies web/out into dist before the Go build.
//
//go:embed all:dist
var dist embed.FS

// FS returns the embedded UI rooted at the export directory.
func FS() fs.FS {
	sub, _ := fs.Sub(dist, "dist")
	return sub
}
