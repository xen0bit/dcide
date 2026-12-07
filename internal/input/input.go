// Package input turns what dcide is given - stdin, files, a --state - into
// d1's state and media: text or a JSON value, pictures, and videos sampled
// the way d1 reads them.
package input

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/video"
	"github.com/xen0bit/dcide/internal/d1/vision"
)

// Kind is what an input is.
type Kind string

// Kinds of input. Auto is "decide from the bytes".
const (
	Auto  Kind = "auto"
	Text  Kind = "text"
	JSON  Kind = "json"
	Image Kind = "image"
	Video Kind = "video"
)

// ParseKind checks a --type value.
func ParseKind(s string) (Kind, error) {
	switch k := Kind(strings.ToLower(strings.TrimSpace(s))); k {
	case "", Auto:
		return Auto, nil
	case Text, JSON, Image, Video:
		return k, nil
	}
	return "", fmt.Errorf("--type is auto, text, json, image or video, not %q", s)
}

// Source is one input: a file (Path) or bytes read already (Data, from
// stdin or --state). Name is how errors refer to it.
type Source struct {
	Name string
	Path string
	Data []byte
	Kind Kind // Auto: sniffed
}

// Options shape how inputs are read.
type Options struct {
	// Start and End bound the seconds of each video read (End 0: to its end).
	Start, End float64
}

// Sniff says what data is: a video this decoder reads (an MP4/QuickTime or
// Matroska/WebM header), a picture, a JSON object or array, or text. Bytes
// that are none of these are an error naming what they look like.
func Sniff(data []byte) (Kind, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return "", errors.New("the input is empty")
	}
	if video.IsVideoHeader(data[:min(len(data), 12)]) {
		return Video, nil
	}
	ct := http.DetectContentType(data)
	switch {
	case strings.HasPrefix(ct, "image/"):
		return Image, nil
	case strings.HasPrefix(ct, "video/"):
		return "", fmt.Errorf("%s video is not a container dcide decodes (it reads MP4, QuickTime, Matroska and WebM); convert it first, e.g. ffmpeg -i in -c:v libx264 out.mp4", strings.TrimPrefix(ct, "video/"))
	case strings.HasPrefix(ct, "audio/"):
		return "", fmt.Errorf("%s audio is not something d1-2B reads; it takes text, pictures and video", strings.TrimPrefix(ct, "audio/"))
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("the input is binary (%s), not text, a picture or a video dcide reads", ct)
	}
	if looksJSON(data) {
		if _, err := prompt.DecodeOrdered(data); err == nil {
			return JSON, nil
		}
	}
	return Text, nil
}

func looksJSON(data []byte) bool {
	t := bytes.TrimSpace(data)
	return len(t) > 1 && (t[0] == '{' && t[len(t)-1] == '}' || t[0] == '[' && t[len(t)-1] == ']')
}

// Load reads every source into a state (at most one text or JSON input) and
// media, in the order given.
func Load(sources []Source, o Options) (state any, media []d1.Media, err error) {
	stateFrom := ""
	for _, src := range sources {
		data := src.Data
		kind := src.Kind
		if kind == "" {
			kind = Auto
		}
		// A video file is decoded from its path; nothing else needs it read
		// whole first, and a video's first bytes are enough to sniff it.
		if src.Path != "" && data == nil {
			if kind == Video || kind == Auto && video.IsVideo(src.Path) {
				m, err := videoFile(src.Path, o)
				if err != nil {
					return nil, nil, err
				}
				media = append(media, m)
				continue
			}
			if data, err = os.ReadFile(src.Path); err != nil {
				return nil, nil, err
			}
		}
		if kind == Auto {
			if kind, err = Sniff(data); err != nil {
				return nil, nil, fmt.Errorf("%s: %w", src.Name, err)
			}
		}
		switch kind {
		case Image:
			p, err := vision.Decode(data)
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", src.Name, err)
			}
			media = append(media, d1.Media{Picture: p})
		case Video:
			m, err := videoBytes(src.Name, data, o)
			if err != nil {
				return nil, nil, err
			}
			media = append(media, m)
		case Text, JSON:
			if stateFrom != "" {
				return nil, nil, fmt.Errorf("%s and %s are both text; d1 reads one state a call, so join them first", stateFrom, src.Name)
			}
			stateFrom = src.Name
			if kind == JSON {
				v, err := prompt.DecodeOrdered(data)
				if err != nil {
					return nil, nil, fmt.Errorf("%s: not JSON: %w", src.Name, err)
				}
				state = v
			} else {
				if !utf8.Valid(data) {
					return nil, nil, fmt.Errorf("%s: not UTF-8 text", src.Name)
				}
				// A shell's echo or a file's last line ends in a newline that
				// is not part of what is being asked about.
				state = strings.TrimRight(string(data), "\r\n")
			}
		}
	}
	return state, media, nil
}

// videoFile samples a video file as d1 reads video: two frames a second
// between Start and End, at least four and at most 768, decoded in Go.
func videoFile(path string, o Options) (d1.Media, error) {
	c, err := video.Open(filepath.Clean(path))
	if err != nil {
		return d1.Media{}, err
	}
	defer func() { _ = c.Close() }()
	frames, err := c.Sample(o.Start, o.End)
	if err != nil {
		return d1.Media{}, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	m := d1.Media{Times: make([]float64, 0, len(frames))}
	for _, f := range frames {
		m.Frames = append(m.Frames, f.Picture)
		m.Times = append(m.Times, f.Time)
	}
	return m, nil
}

// videoBytes decodes a video that arrived as bytes (on stdin): the decoder
// seeks, so it is spooled to a temporary file that is gone once sampled.
func videoBytes(name string, data []byte, o Options) (d1.Media, error) {
	f, err := os.CreateTemp("", "dcide-*.video")
	if err != nil {
		return d1.Media{}, err
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return d1.Media{}, fmt.Errorf("%s: spooling the video: %w", name, err)
	}
	m, err := videoFile(f.Name(), o)
	if err != nil {
		// The temporary file's name means nothing to the user: say which
		// input it was instead.
		if inner := errors.Unwrap(err); inner != nil {
			err = inner
		}
		return d1.Media{}, fmt.Errorf("%s: %w", name, err)
	}
	return m, nil
}
