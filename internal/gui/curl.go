package gui

import (
	"context"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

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
		var files []session.CurlFile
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
				files = append(files, session.CurlFile{Path: src.Path, Kind: kind})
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
		cmd, err := session.CurlCommand(url, auth, body, files)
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
