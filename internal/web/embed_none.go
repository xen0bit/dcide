//go:build !embed_web

package web

import (
	"io/fs"
	"os"
)

// Files is the page in $DCIDE_WEB_DIR, which is how it is worked on
// without rebuilding dcide (DCIDE_WEB_DIR=internal/web/dist); nil without
// it: this dcide was built without the page, and serves a note saying so.
func Files() fs.FS {
	if d := os.Getenv("DCIDE_WEB_DIR"); d != "" {
		return os.DirFS(d)
	}
	return nil
}
