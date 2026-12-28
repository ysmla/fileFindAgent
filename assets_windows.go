package filefindagent

import (
	"embed"
	"io/fs"
)

// The build script generates frontend/dist before compiling the desktop binary.
//
//go:embed all:frontend/dist
var assets embed.FS

func Assets() fs.FS {
	root, err := fs.Sub(assets, "frontend/dist")
	if err != nil {
		panic(err)
	}
	return root
}
