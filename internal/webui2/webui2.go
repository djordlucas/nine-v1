// Package webui2 serves UI v2: the brutalist redesign built from web2/ into
// its own dist/, embedded here, and served when [webui] ui = "v2". The v1 app
// stays in internal/webui untouched, so the toggle never breaks it. Like v1,
// the app reaches Nine only through /api/v1 and /ws/v1.
package webui2

import (
	"embed"
	"io/fs"
	"net/http"

	"nine/internal/webui"
)

//go:embed all:dist
var dist embed.FS

// Handler serves the v2 build with the same security headers and caching
// policy as v1 (webui.HandlerFS).
func Handler() http.Handler {
	root, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // the embed pattern guarantees dist exists
	}
	return webui.HandlerFS(root)
}
