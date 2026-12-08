package ui

import (
	"embed"
	"io/fs"
)

//go:embed static/*
var embeddedFiles embed.FS

// StaticFS returns the embedded frontend filesystem rooted at static/.
func StaticFS() fs.FS {
	sub, err := fs.Sub(embeddedFiles, "static")
	if err != nil {
		return embeddedFiles
	}
	return sub
}
