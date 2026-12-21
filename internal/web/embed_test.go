//go:build embed_web

package web

import (
	"io/fs"
	"regexp"
	"strings"
	"testing"
)

// TestEmbedded checks the page built into this dcide: index.html, and every
// file it loads.
func TestEmbedded(t *testing.T) {
	files := Files()
	index, err := fs.ReadFile(files, "index.html")
	if err != nil {
		t.Fatalf("the page is not built in: %v (make web.build first)", err)
	}
	refs := regexp.MustCompile(`(?:src|href)="\./([^"]+)"`).FindAllStringSubmatch(string(index), -1)
	var js, css bool
	for _, m := range refs {
		data, err := fs.ReadFile(files, m[1])
		if err != nil {
			t.Errorf("index.html loads %s, which is not there", m[1])
			continue
		}
		if len(data) == 0 {
			t.Errorf("%s is empty", m[1])
		}
		js = js || strings.HasSuffix(m[1], ".js")
		css = css || strings.HasSuffix(m[1], ".css")
	}
	if !js || !css {
		t.Errorf("index.html loads no script or no style sheet: %s", index)
	}
	// Nothing from elsewhere: the page's CSP lets it load only itself.
	if regexp.MustCompile(`(?:src|href)="(?:https?:)?//`).Match(index) {
		t.Errorf("index.html loads something from another site: %s", index)
	}
}
