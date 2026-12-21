package gui

import (
	"context"
	"fmt"
	"mime"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// "Copy as curl" writes the form as a request to dcide's HTTP API, the
// System One API (POST /v1/systemone) that `dcide load --http` serves: the
// questions, the text or JSON as "state", and each picture, video or sound
// in "files" as a data URL. The shell base64-encodes a file when the command
// runs, so what is copied names the file rather than holding its bytes.

// curlFile is a file a request sends in "files".
type curlFile struct {
	path string
	kind input.Kind
}

// mediaType is a file's media type, which tells the server what it is.
func (f curlFile) mediaType() string {
	ext := strings.ToLower(filepath.Ext(f.path))
	major := map[input.Kind]string{input.Image: "image", input.Video: "video", input.Audio: "audio"}[f.kind]
	if mt, _, _ := strings.Cut(mime.TypeByExtension(ext), ";"); strings.HasPrefix(mt, major+"/") {
		return mt
	}
	return major + "/" + strings.TrimPrefix(ext, ".")
}

// curlCommand is a shell command that posts body, with files appended to
// its "files" as data URLs, to url. With auth it sends $DCIDE_API_KEY.
func curlCommand(url string, auth bool, body prompt.Object, files []curlFile) (string, error) {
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
	fmt.Fprintf(&b, "curl -sS %s \\\n  -H 'Content-Type: application/json' \\\n", shellQuote(url))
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
		data := fmt.Sprintf(`"data:%s;base64,$(base64 < %s | tr -d '\n')"`, f.mediaType(), shellQuote(f.path))
		js = strings.Replace(js, `"`+marks[i].(string)+`"`, data, 1)
	}
	fmt.Fprintf(&b, "  --data-binary @- <<EOF\n%s\nEOF", js)
	return b.String(), nil
}

// curl is the form as curl commands to the HTTP API: one, or one a file
// when each file is asked about on its own. notes says what the API cannot
// be told.
func (a *askView) curl(served string) (cmds, notes []string, err error) {
	_, questions, err := a.q.questions()
	if err != nil {
		return nil, nil, err
	}
	head := prompt.Object{{Key: "model", Value: a.w.modelName()}}
	tail := prompt.Object{{Key: "score_readout", Value: a.readout.Textvariable()}}
	if s := strings.TrimSpace(a.abstain.Textvariable()); s != "" {
		v, err := atof(s)
		if err != nil {
			return nil, nil, fmt.Errorf("abstain below is a share, not %q", s)
		}
		tail = append(tail, prompt.Member{Key: "abstain_below", Value: v})
	}
	if s := strings.TrimSpace(a.setSize.Textvariable()); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil {
			return nil, nil, fmt.Errorf("the set size is a whole number, not %q", s)
		}
		tail = append(tail, prompt.Member{Key: "set_size", Value: n})
	}
	if s, e := strings.TrimSpace(a.in.start.Textvariable()), strings.TrimSpace(a.in.end.Textvariable()); s != "" || e != "" {
		notes = append(notes, "the HTTP API reads whole videos and sounds: the start and end are left out")
	}
	if checked(a.in.noAudio.Variable()) {
		notes = append(notes, `the HTTP API reads videos' sound tracks: "frames only" is left out`)
	}
	if seg, err := a.in.segment(); err == nil && seg != input.SegmentAuto {
		notes = append(notes, "the HTTP API reads long videos in auto segments: how this one is read is left out")
	}
	if a.w.prefs.MinFrameSide > 0 {
		notes = append(notes, "the HTTP API keeps frames at the daemon's smallest size ($DCIDE_MIN_FRAME_SIDE, else 360): the setting is left out")
	}
	if checked(a.uncal.Variable()) {
		notes = append(notes, "the HTTP API answers calibrated: uncalibrated is left out")
	}
	url, auth, note := a.w.models.httpURL(served)
	if note != "" {
		notes = append(notes, note)
	}

	sets := [][]input.Source{a.in.sources()}
	if a.in.eachMode() {
		sets = a.in.eachSources()
	}
	for _, srcs := range sets {
		var texts []input.Source
		var files []curlFile
		for _, src := range srcs {
			kind := src.Kind
			if src.Path != "" {
				for _, f := range a.in.files {
					if f.path == src.Path {
						kind = f.kind
					}
				}
			}
			switch kind {
			case input.Image, input.Video, input.Audio:
				files = append(files, curlFile{src.Path, kind})
			default:
				texts = append(texts, src)
			}
		}
		body := append(prompt.Object{}, head...)
		if len(texts) > 0 {
			// The text or JSON as a question about it reads it.
			state, _, err := input.Load(texts, input.Options{})
			if err != nil {
				return nil, nil, err
			}
			body = append(body, prompt.Member{Key: "state", Value: state})
		}
		body = append(body, prompt.Member{Key: "questions", Value: questions})
		body = append(body, tail...)
		cmd, err := curlCommand(url, auth, body, files)
		if err != nil {
			return nil, nil, err
		}
		cmds = append(cmds, cmd)
	}
	return cmds, notes, nil
}

// copyCurl copies the curl commands, addressed to the loaded model's HTTP
// API as the daemon says it is now.
func (a *askView) copyCurl() {
	socket := a.w.prefs.Socket
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		served := ""
		if st, err := session.DaemonStatus(ctx, socket); err == nil && st != nil {
			served = st.HTTP
		}
		post(func() {
			cmds, notes, err := a.curl(served)
			if err != nil {
				a.w.errorf("copy as curl: %v", err)
				return
			}
			cmd := strings.Join(cmds, "\n\n")
			tk.ClipboardClear()
			tk.ClipboardAppend(cmd)
			a.w.statusRunf("Copied the curl command")
			a.w.infof("copied:\n%s", cmd)
			for _, n := range notes {
				a.w.warnf("copy as curl: %s", n)
			}
		})
	}()
}

// httpURL is where the System One API is served: served, the loaded
// model's address, else the one the Models tab would serve it on, else a
// stand-in, with a note saying so. auth says whether to send
// $DCIDE_API_KEY, which a model loaded from here would require.
func (m *modelsView) httpURL(served string) (url string, auth bool, note string) {
	addr := served
	if addr == "" {
		addr = strings.TrimSpace(m.httpAddr.Textvariable())
		note = "the loaded model is not served over HTTP: load it with \"Serve HTTP on\" set on the Models tab"
		if addr == "" {
			addr = "127.0.0.1:8080"
		}
	}
	return "http://" + addr + "/v1/systemone", os.Getenv("DCIDE_API_KEY") != "", note
}
