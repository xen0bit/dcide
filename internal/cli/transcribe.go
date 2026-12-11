package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/engine"
)

const transcribeUsage = `Usage: dcide transcribe [flags] [FILE...]

Writes down what is said in sound files (WAV, AIFF, FLAC, MP3, Ogg Vorbis,
Opus, AAC, M4A, MKA) or in videos' sound tracks (MP4, MOV, MKV, WebM), with
Cohere Transcribe 2, on this machine. It reads 14 languages (ar de el en
es fr it ja ko nl pl pt vi zh), detecting which unless --language says; on
clips under 4 s, saying is more reliable. It runs on the GPU when d1 does,
or with --asr-device gpu. stdin is read when piped and no file is given.
The speech model (about 2.3 GB) is downloaded on first use; 'dcide fetch
--audio' gets it ahead of time.

One input prints its transcript; several print FILE<TAB>transcript a line.
--json prints a JSON line an input: {"input", "text", "words", "seconds"}.
Words are not timed yet: "words" is always [].

`

// transcribed is one input's transcript, as --json prints it.
type transcribed struct {
	Input   string  `json:"input"`
	Text    string  `json:"text"`
	Words   any     `json:"words"`
	Seconds float64 `json:"seconds"`
}

// runTranscribe is `dcide transcribe`: sound in, what is said out.
func runTranscribe(ctx context.Context, args []string, env Env) error {
	fs, m := subFlags("transcribe")
	var files []string
	fs.StringArrayVarP(&files, "file", "f", nil, "a sound or video file (repeat; - is stdin)")
	asJSON := fs.Bool("json", false, "print a JSON line an input, with each word's times")
	start := fs.Float64("start", 0, "read from this many seconds in")
	end := fs.Float64("end", 0, "read up to this many seconds in (0: the end)")
	help := fs.BoolP("help", "h", false, "show this help")
	if err := fs.Parse(args); err != nil {
		return usageError{Err: err}
	}
	if *help {
		_, _ = fmt.Fprint(env.Stdout, transcribeUsage+fs.FlagUsages())
		return nil
	}
	if env.OpenASR == nil {
		return errors.New("this dcide has no speech model")
	}
	files = append(files, fs.Args()...)
	type source struct {
		name string
		path string
		data []byte
	}
	var sources []source
	readStdin := func() ([]byte, error) { return io.ReadAll(env.Stdin) }
	stdinUsed := false
	for _, f := range files {
		if f == "-" {
			if stdinUsed {
				return usagef("stdin can be read once")
			}
			stdinUsed = true
			data, err := readStdin()
			if err != nil {
				return err
			}
			sources = append(sources, source{name: "stdin", data: data})
			continue
		}
		sources = append(sources, source{name: f, path: f})
	}
	if len(sources) == 0 {
		if env.StdinTTY {
			return usagef("nothing to transcribe: pipe a sound into dcide transcribe, or name a file")
		}
		data, err := readStdin()
		if err != nil {
			return err
		}
		sources = append(sources, source{name: "stdin", data: data})
	}

	// Every input is decoded before the model loads, so a bad one is
	// refused before a download.
	pcms := make([]audio.PCM, len(sources))
	for i, s := range sources {
		var err error
		if s.path != "" {
			pcms[i], err = audio.DecodeFile(s.path, *start, *end)
		} else {
			pcms[i], err = audio.DecodeBytes(s.data, *start, *end)
		}
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
	}

	o := m.apply(fs, d1.OptionsFromEnv())
	so := m.speech(fs, o, env)
	if err := so.Check(); err != nil {
		return usageError{Err: err}
	}
	speech := &engine.Speech{Open: func(ctx context.Context) (engine.Transcriber, error) {
		return env.OpenASR(ctx, so)
	}}
	defer speech.Close()
	t, err := speech.Get(ctx)
	if err != nil {
		return fmt.Errorf("loading the speech model: %w", err)
	}
	if m.verbose {
		info := t.Info()
		_, _ = fmt.Fprintf(env.Stderr, "dcide: speech model (%s) on %s, loaded in %.1fs%s\n", info.Source, info.Device, info.LoadSeconds, info.FallbackNote())
	}
	for i, s := range sources {
		began := time.Now()
		tr, err := t.Transcribe(ctx, pcms[i])
		if err != nil {
			return fmt.Errorf("%s: %w", s.name, err)
		}
		switch {
		case *asJSON:
			line, err := json.Marshal(transcribed{Input: s.name, Text: tr.Text, Words: tr.Words, Seconds: round3(time.Since(began).Seconds())})
			if err != nil {
				return err
			}
			_, _ = fmt.Fprintf(env.Stdout, "%s\n", line)
		case len(sources) > 1:
			_, _ = fmt.Fprintf(env.Stdout, "%s\t%s\n", tsvEscape(s.name), tsvEscape(tr.Text))
		default:
			_, _ = fmt.Fprintln(env.Stdout, tr.Text)
		}
	}
	return nil
}

func round3(v float64) float64 { return float64(int64(v*1000+0.5)) / 1000 }
