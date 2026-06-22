// Package web bundles UpDog's HTML templates and static assets into the binary
// via go:embed, so the deployed artifact is a single self-contained file with
// no runtime file-path dependencies.
package web

import (
	"embed"
	"io/fs"
)

//go:embed templates
var templatesFS embed.FS

//go:embed static
var staticFS embed.FS

// Templates returns the template files rooted at the templates/ directory.
func Templates() fs.FS {
	return mustSub(templatesFS, "templates")
}

// Static returns the static asset files rooted at the static/ directory.
func Static() fs.FS {
	return mustSub(staticFS, "static")
}

func mustSub(fsys fs.FS, dir string) fs.FS {
	sub, err := fs.Sub(fsys, dir)
	if err != nil {
		// Unreachable: the go:embed directive guarantees the directory exists.
		panic(err)
	}
	return sub
}
