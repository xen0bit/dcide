// Package input turns what dcide is given - stdin, files, a --state - into
// d1's state and media: text or a JSON value, pictures, videos sampled the
// way d1 reads them, and sound - a sound file, or a video's sound track -
// written down by a speech model and read as text.
package input

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/d1/video"
	"github.com/xen0bit/dcide/internal/d1/vision"
	"github.com/xen0bit/dcide/internal/input/docs"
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
	Audio Kind = "audio"
)

// ParseKind checks a --type value.
func ParseKind(s string) (Kind, error) {
	switch k := Kind(strings.ToLower(strings.TrimSpace(s))); k {
	case "", Auto:
		return Auto, nil
	case Text, JSON, Image, Video, Audio:
		return k, nil
	}
	return "", fmt.Errorf("--type is auto, text, json, image, video or audio, not %q", s)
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
	// Start and End bound the seconds of each video and sound read (End 0:
	// to its end).
	Start, End float64
	// NoAudio leaves videos' sound tracks unread.
	NoAudio bool
	// Transcribe writes down what a sound says. It is called only when an
	// input has sound, after every input has been read, so a bad input is
	// refused before a speech model loads. Nil refuses sound files and
	// leaves videos' sound tracks unread.
	Transcribe func(audio.PCM) (string, error)
	// Hear passes sound to the model as it is, for one that hears it
	// itself (an omni model), instead of writing it down with Transcribe:
	// a sound file becomes a sound in the media, and a video's sound track
	// one right after its frames.
	Hear bool
	// Blind is a model that reads no pictures: a picture is refused, and a
	// video is read as its sound track alone (refused if it has none).
	Blind bool
	// NoVideo is a model that reads pictures but not video (d1-3B): a video
	// is read as its sound track alone, as for Blind.
	NoVideo bool
	// Model names the model in Blind's messages.
	Model string
	// Video is how the model samples a video's frames and sizes them; the
	// zero value is d1's.
	Video vision.VideoRules
	// Segment is how a video is cut into passes: SegmentAuto (0, the
	// default), SegmentWhole, or seconds a pass. Only LoadAll reads in
	// segments, and only the first video.
	Segment float64
	// MinFrameSide is the short side, in pixels, SegmentAuto keeps frames
	// at; 0 is $DCIDE_MIN_FRAME_SIDE, else DefaultMinFrameSide.
	MinFrameSide int
	// NoConverters, when set, refuses a document only a program outside
	// dcide reads - a PDF (pdftotext), an old Office or OpenDocument file
	// (LibreOffice) - rather than run that program on it. It names what
	// allows them, for the error: a server's caller cannot have this
	// machine run one on a file of theirs unless its operator says so.
	NoConverters string
	// Warn reports what is read with less than was asked: a video whose
	// sound track cannot be read is still read for its frames.
	Warn func(format string, args ...any)
}

func (o Options) warn(format string, args ...any) {
	if o.Warn != nil {
		o.Warn(format, args...)
	}
}

// Sniff says what data is: a sound file (WAV, AIFF, FLAC, MP3, Ogg, AAC),
// a video this decoder reads (an MP4/QuickTime or Matroska/WebM header,
// which an audio-only .m4a or .mka also has: Load tells them apart by
// their tracks), a picture, a JSON object or array, or text. Bytes that
// are none of these are an error naming what they look like.
func Sniff(data []byte) (Kind, error) {
	k, err := SniffStart(data)
	if err == nil && k == Text && looksJSON(data) {
		if _, err := prompt.DecodeOrdered(data); err == nil {
			return JSON, nil
		}
	}
	return k, err
}

// SniffStart is Sniff of a file's start, which does not tell JSON from text.
func SniffStart(data []byte) (Kind, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		return "", errors.New("the input is empty")
	}
	if video.IsVideoHeader(data[:min(len(data), 12)]) {
		return Video, nil
	}
	if audio.Sniff(data[:min(len(data), 64)]) == audio.Stream {
		return Audio, nil
	}
	ct := http.DetectContentType(data)
	switch {
	case strings.HasPrefix(ct, "image/"):
		return Image, nil
	case strings.HasPrefix(ct, "video/"):
		return "", fmt.Errorf("%s video is not a container dcide decodes (it reads MP4, QuickTime, Matroska and WebM); convert it first, e.g. ffmpeg -i in -c:v libx264 out.mp4", strings.TrimPrefix(ct, "video/"))
	case strings.HasPrefix(ct, "audio/"):
		return "", fmt.Errorf("%s sound is not a format dcide decodes (it reads WAV, AIFF, FLAC, MP3, Ogg Vorbis, Opus and AAC); convert it first, e.g. ffmpeg -i in -ar 16000 -ac 1 out.wav", strings.TrimPrefix(ct, "audio/"))
	}
	if !utf8.Valid(data) {
		return "", fmt.Errorf("the input is binary (%s), not text, a picture, a video or a sound dcide reads", ct)
	}
	return Text, nil
}

func looksJSON(data []byte) bool {
	t := bytes.TrimSpace(data)
	return len(t) > 1 && (t[0] == '{' && t[len(t)-1] == '}' || t[0] == '[' && t[len(t)-1] == ']')
}

// Load reads every source into a state (at most one text or JSON input,
// and what each sound says) and media, in the order given.
//
// What a sound says joins the state: alone, the state is its transcript;
// beside a text or JSON input, or another sound, the state is an object of
// each input's name to its text, transcript or JSON value, in order. A
// sound in which nothing is said adds nothing.
func Load(sources []Source, o Options) (state any, media []d1.Media, err error) {
	o.Segment = SegmentWhole
	l, err := LoadAll(sources, o)
	return l.State, l.Media, err
}

// Loaded is what LoadAll read.
type Loaded struct {
	State any
	Media []d1.Media
	// Segments, when not nil, is a video read a segment at a time: Media
	// holds its first. Close it when done.
	Segments *Segments
}

// LoadAll is Load, reading the first video in segments when o.Segment
// says to.
func LoadAll(sources []Source, o Options) (l Loaded, err error) {
	var (
		parts []part
		state any
		media []d1.Media
		segs  *Segments
	)
	defer func() {
		if err != nil {
			segs.Close()
			l = Loaded{}
		}
	}()
	// video reads a video file's frames: in segments, the first that
	// o's plan cuts, else whole.
	readVideo := func(name, path string, cleanup func()) (d1.Media, bool, error) {
		if segs == nil && o.Segment >= 0 {
			s, err := openSegments(name, path, o)
			if err != nil {
				return d1.Media{}, false, err
			}
			if s != nil {
				s.at, s.cleanup, segs = len(media), cleanup, s
				return s.first, true, nil
			}
		}
		m, err := videoFile(path, o)
		return m, false, err
	}
	// addTrack adds a video's sound track after its frames, and keeps it
	// to cut by segment when the frames are read so.
	addTrack := func(p part, cut bool) {
		n := len(media)
		media, parts = o.addSound(media, parts, p)
		if cut && len(media) > n {
			segs.soundAt, segs.sound, segs.rate = n, p.sound.Samples, p.sound.Rate
			segs.soundFrom = o.Start
		}
	}
	for _, src := range sources {
		data := src.Data
		kind := src.Kind
		if kind == "" {
			kind = Auto
		}
		// A document is asked about as the text it holds.
		if docName := firstNonEmpty(src.Path, src.Name); kind == Auto && docs.Is(docName) {
			if tool := docs.Converter(docName); tool != "" && o.NoConverters != "" {
				return l, fmt.Errorf("%s: reading %s files needs %s, which this server does not run on a request's files (%s allows it)", src.Name, strings.ToLower(filepath.Ext(docName)), tool, o.NoConverters)
			}
			if data == nil {
				if data, err = os.ReadFile(src.Path); err != nil {
					return l, err
				}
			}
			text, err := docs.Text(context.Background(), docName, data)
			if err != nil {
				return l, fmt.Errorf("%s: %w", src.Name, err)
			}
			data, kind = []byte(text), Text
		}
		// A video file is decoded from its path; nothing else needs it read
		// whole first, and a video's first bytes are enough to sniff it. An
		// MP4 or Matroska file without a video track is sound (.m4a, .mka).
		if src.Path != "" && data == nil {
			if kind == Auto && video.IsVideo(src.Path) && !video.HasVideoTrack(src.Path) && audio.IsAudio(src.Path) {
				kind = Audio
			}
			if kind == Video || kind == Auto && video.IsVideo(src.Path) {
				if o.Blind {
					p, err := blindVideo(src.Name, src.Path, o)
					if err != nil {
						return l, err
					}
					media, parts = o.addSound(media, parts, p)
					continue
				}
				m, cut, err := readVideo(src.Name, src.Path, nil)
				if err != nil {
					return l, err
				}
				media = append(media, m)
				if p, ok := soundTrack(src.Name, src.Path, o); ok {
					addTrack(p, cut)
				}
				continue
			}
			if kind == Audio || kind == Auto && audio.IsAudio(src.Path) {
				pcm, err := audio.DecodeFile(src.Path, o.Start, o.End)
				if err != nil {
					return l, fmt.Errorf("%s: %w", src.Name, err)
				}
				media, parts = o.addSound(media, parts, part{name: src.Name, sound: &pcm})
				continue
			}
			if data, err = os.ReadFile(src.Path); err != nil {
				return l, err
			}
		}
		if kind == Auto {
			if kind, err = Sniff(data); err != nil {
				return l, fmt.Errorf("%s: %w", src.Name, err)
			}
			// Sound in an MP4 or Matroska file sniffs as video: its
			// tracks say which it is.
			if kind == Video && isSoundOnly(data) {
				kind = Audio
			}
		}
		switch kind {
		case Image:
			if o.Blind {
				return l, fmt.Errorf("%s: %s reads text only, not pictures; pick a model that sees (`dcide models` lists them)", src.Name, o.modelName())
			}
			p, err := vision.Decode(data)
			if err != nil {
				return l, fmt.Errorf("%s: %w", src.Name, err)
			}
			media = append(media, d1.Media{Picture: p})
		case Video:
			m, sound, cut, err := videoBytes(src.Name, data, o, readVideo)
			if err != nil {
				return l, err
			}
			if !o.Blind && !o.NoVideo {
				media = append(media, m)
			}
			if sound != nil {
				addTrack(*sound, cut)
			}
		case Audio:
			pcm, err := audio.DecodeBytes(data, o.Start, o.End)
			if err != nil {
				return l, fmt.Errorf("%s: %w", src.Name, err)
			}
			media, parts = o.addSound(media, parts, part{name: src.Name, sound: &pcm})
		case Text, JSON:
			for _, p := range parts {
				if p.sound == nil {
					return l, fmt.Errorf("%s and %s are both text; d1 reads one state a call, so join them first", p.name, src.Name)
				}
			}
			var v any
			if kind == JSON {
				if v, err = prompt.DecodeOrdered(data); err != nil {
					return l, fmt.Errorf("%s: not JSON: %w", src.Name, err)
				}
			} else {
				if !utf8.Valid(data) {
					return l, fmt.Errorf("%s: not UTF-8 text", src.Name)
				}
				// A shell's echo or a file's last line ends in a newline that
				// is not part of what is being asked about.
				v = strings.TrimRight(string(data), "\r\n")
			}
			parts = append(parts, part{name: src.Name, value: v})
		}
	}
	if state, err = transcribe(parts, o); err != nil {
		return l, err
	}
	if state == nil && len(media) == 0 {
		for _, p := range parts {
			if p.sound != nil {
				return l, fmt.Errorf("%s: %w", p.name, ErrNothingSaid)
			}
		}
	}
	return Loaded{State: state, Media: media, Segments: segs}, nil
}

// addSound puts a sound where the model reads it: in the media for one
// that hears it, else among the parts to be written down.
func (o Options) addSound(media []d1.Media, parts []part, p part) ([]d1.Media, []part) {
	if o.Hear {
		if len(p.sound.Samples) == 0 {
			return media, parts
		}
		return append(media, d1.Media{Sound: p.sound.Samples}), parts
	}
	return media, append(parts, p)
}

func (o Options) modelName() string {
	if o.Model != "" {
		return o.Model
	}
	return "the model"
}

// blindVideo is a video file read as its sound track alone, for a model
// that reads no pictures.
func blindVideo(name, path string, o Options) (part, error) {
	if !o.NoAudio && (o.Transcribe != nil || o.Hear) {
		pcm, err := audio.DecodeFile(path, o.Start, o.End)
		if err == nil {
			o.warn("%s: %s reads no video: the video is read as its sound track", name, o.modelName())
			return part{name: name, sound: &pcm, track: true}, nil
		}
		if !errors.Is(err, audio.ErrNoAudio) {
			return part{}, fmt.Errorf("%s: %w", name, err)
		}
	}
	return part{}, fmt.Errorf("%s: %s reads no video, and the video has no sound track to read; pick a model that watches video (`dcide models` lists them)", name, o.modelName())
}

// ErrNothingSaid is sound in which the speech model heard no words, with
// nothing else to ask about.
var ErrNothingSaid = errors.New("nothing is said in it, and there is nothing else to ask about")

// part is a piece of the state: a text or JSON input's value, or a sound
// to be written down.
type part struct {
	name  string
	value any
	sound *audio.PCM
	track bool // a video's sound track: a speech model not at hand is a warning
}

// transcribe writes down each sound and builds the state from the parts.
func transcribe(parts []part, o Options) (any, error) {
	var kept []part
	for _, p := range parts {
		if p.sound == nil {
			kept = append(kept, p)
			continue
		}
		if o.Transcribe == nil {
			if p.track {
				continue
			}
			return nil, fmt.Errorf("%s: sound is not read here: no speech model", p.name)
		}
		if len(p.sound.Samples) == 0 {
			continue
		}
		text, err := o.Transcribe(*p.sound)
		if err != nil {
			if p.track && (errors.Is(err, assets.ErrNotFetched) || errors.Is(err, assets.ErrOffline)) {
				o.warn("%s: the sound track is not read: %v (`dcide fetch --audio` gets the speech model)", p.name, err)
				continue
			}
			return nil, fmt.Errorf("%s: transcribing: %w", p.name, err)
		}
		if text = strings.TrimSpace(text); text == "" {
			continue
		}
		kept = append(kept, part{name: p.name, value: text})
	}
	switch len(kept) {
	case 0:
		return nil, nil
	case 1:
		return kept[0].value, nil
	}
	obj := make(prompt.Object, 0, len(kept))
	for _, p := range kept {
		obj = append(obj, prompt.Member{Key: p.name, Value: p.value})
	}
	return obj, nil
}

// soundTrack is a video file's sound track as a part of the state, when it
// has one that is to be read.
func soundTrack(name, path string, o Options) (part, bool) {
	if o.NoAudio || o.Transcribe == nil && !o.Hear {
		return part{}, false
	}
	pcm, err := audio.DecodeFile(path, o.Start, o.End)
	if errors.Is(err, audio.ErrNoAudio) {
		return part{}, false
	}
	if err != nil {
		o.warn("%s: the sound track is not read: %v", name, err)
		return part{}, false
	}
	return part{name: name, sound: &pcm, track: true}, true
}

// isSoundOnly reports whether an MP4 or Matroska file held in memory has
// a sound track and no video track.
func isSoundOnly(data []byte) bool {
	f, err := os.CreateTemp("", "dcide-*.probe")
	if err != nil {
		return false
	}
	defer func() { _ = os.Remove(f.Name()) }()
	_, err = f.Write(data)
	if cerr := f.Close(); err != nil || cerr != nil {
		return false
	}
	return !video.HasVideoTrack(f.Name()) && audio.IsAudio(f.Name())
}

// videoFile samples a video file as d1 reads video: two frames a second
// between Start and End, at least four and at most 768, decoded in Go.
func videoFile(path string, o Options) (d1.Media, error) {
	frames, _, err := SampleVideoBy(o.Video, path, o.Start, o.End)
	if err != nil {
		return d1.Media{}, err
	}
	m := d1.Media{Times: make([]float64, 0, len(frames))}
	for _, f := range frames {
		m.Frames = append(m.Frames, f.Picture)
		m.Times = append(m.Times, f.Time)
	}
	return m, nil
}

// SampleVideo reads the frames of a video file that a question about it
// reads, between start and end seconds (end 0 is the end): the same frames,
// at the same size, as Load hands the model, which is how the GUI shows
// them. Each frame's Time counts from the first, which is shown at from
// seconds into the clip.
func SampleVideo(path string, start, end float64) (frames []video.Frame, from float64, err error) {
	return SampleVideoBy(vision.D1Video, path, start, end)
}

// SampleVideoBy is SampleVideo by a model's rules (Options.Video).
func SampleVideoBy(rules vision.VideoRules, path string, start, end float64) (frames []video.Frame, from float64, err error) {
	c, err := video.Open(filepath.Clean(path))
	if err != nil {
		return nil, 0, err
	}
	defer func() { _ = c.Close() }()
	frames, err = c.SampleBy(rules, start, end)
	if err != nil {
		return nil, 0, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	return frames, c.FirstAt(start), nil
}

// videoBytes decodes a video that arrived as bytes (on stdin), and its
// sound track: the decoders seek, so it is spooled to a temporary file
// that is gone once read.
func videoBytes(name string, data []byte, o Options, readVideo func(name, path string, cleanup func()) (d1.Media, bool, error)) (m d1.Media, sound *part, cut bool, err error) {
	f, err := os.CreateTemp("", "dcide-*.video")
	if err != nil {
		return d1.Media{}, nil, false, err
	}
	remove := func() { _ = os.Remove(f.Name()) }
	defer func() {
		if !cut {
			remove()
		}
	}()
	_, err = f.Write(data)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return d1.Media{}, nil, false, fmt.Errorf("%s: spooling the video: %w", name, err)
	}
	if o.Blind || o.NoVideo {
		p, err := blindVideo(name, f.Name(), o)
		if err != nil {
			return d1.Media{}, nil, false, err
		}
		return d1.Media{}, &p, false, nil
	}
	// Read in segments, the file is read as each is asked about: it goes
	// when they are closed.
	m, cut, err = readVideo(name, f.Name(), remove)
	if err != nil {
		// The temporary file's name means nothing to the user: say which
		// input it was instead.
		if inner := errors.Unwrap(err); inner != nil {
			err = inner
		}
		return d1.Media{}, nil, false, fmt.Errorf("%s: %w", name, err)
	}
	if p, ok := soundTrack(name, f.Name(), o); ok {
		return m, &p, cut, nil
	}
	return m, nil, cut, nil
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

// IsDocument reports whether a file is a document read as its text: a
// Word, PowerPoint or Excel file, an email, a PDF.
func IsDocument(path string) bool { return docs.Is(path) }

// DocumentText is the text the document at path is asked about as.
func DocumentText(ctx context.Context, path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	text, err := docs.Text(ctx, path, b)
	return strings.TrimRight(text, "\r\n"), err
}
