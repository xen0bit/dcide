package session

import (
	"fmt"
	"mime"
	"path/filepath"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/input"
)

// "Copy as command" and "Copy as curl" write what the window or the web
// page would ask as a dcide command line, or as a request to the System One
// API (POST /v1/systemone): the questions, the text or JSON as "state", and
// each picture, video or sound in "files" as a data URL. The shell
// base64-encodes a file when the command runs, so what is copied names the
// file rather than holding its bytes.

// ShellQuote is s quoted for a POSIX shell, unless it needs no quotes.
func ShellQuote(s string) string {
	if s != "" && strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-_./=:,@+") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// CurlFile is a file a request sends in "files".
type CurlFile struct {
	Path string
	Kind input.Kind
}

// MediaType is a file's media type, which tells the server what it is.
func (f CurlFile) MediaType() string {
	ext := strings.ToLower(filepath.Ext(f.Path))
	major := map[input.Kind]string{input.Image: "image", input.Video: "video", input.Audio: "audio"}[f.Kind]
	if mt, _, _ := strings.Cut(mime.TypeByExtension(ext), ";"); strings.HasPrefix(mt, major+"/") {
		return mt
	}
	return major + "/" + strings.TrimPrefix(ext, ".")
}

// CurlCommand is a shell command that posts body, with files appended to
// its "files" as data URLs, to url. With auth it sends $DCIDE_API_KEY.
func CurlCommand(url string, auth bool, body prompt.Object, files []CurlFile) (string, error) {
	// Each file is a placeholder string until the JSON is written, then
	// the shell expression that encodes it.
	marks := make([]any, len(files))
	for i := range files {
		marks[i] = fmt.Sprintf("@@dcide-file-%d@@", i)
	}
	if len(files) > 0 {
		body = append(body, prompt.Member{Key: "files", Value: marks})
	}
	js, err := prompt.PythonJSON(body, -1)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "curl -sS %s \\\n  -H 'Content-Type: application/json' \\\n", ShellQuote(url))
	if auth {
		b.WriteString("  -H \"Authorization: Bearer $DCIDE_API_KEY\" \\\n")
	}
	if len(files) == 0 {
		// A quoted here-document: the JSON is taken as it is.
		fmt.Fprintf(&b, "  --data-binary @- <<'EOF'\n%s\nEOF", js)
		return b.String(), nil
	}
	// An unquoted one, so the shell runs base64: \, $ and ` in the JSON
	// are escaped to stay as they are.
	js = strings.NewReplacer(`\`, `\\`, `$`, `\$`, "`", "\\`").Replace(js)
	for i, f := range files {
		data := fmt.Sprintf(`"data:%s;base64,$(base64 < %s | tr -d '\n')"`, f.MediaType(), ShellQuote(f.Path))
		js = strings.Replace(js, `"`+marks[i].(string)+`"`, data, 1)
	}
	fmt.Fprintf(&b, "  --data-binary @- <<EOF\n%s\nEOF", js)
	return b.String(), nil
}
