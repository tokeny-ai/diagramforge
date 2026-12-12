package main

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var embeddedWebFS embed.FS

func staticWebFS() fs.FS {
	sub, err := fs.Sub(embeddedWebFS, "dist")
	if err != nil {
		return nil
	}
	return sub
}
