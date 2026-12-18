package input

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/d1/assets"
	"github.com/xen0bit/dcide/internal/d1/prompt"
)

// hear is a fake transcriber: it says how long each sound is, and counts
// its calls.
type hear struct {
	calls int
	err   error
}

func (h *hear) transcribe(p audio.PCM) (string, error) {
	h.calls++
	if h.err != nil {
		return "", h.err
	}
	return fmt.Sprintf("%.1f seconds", p.Seconds()), nil
}

func TestLoadSoundFile(t *testing.T) {
	h := &hear{}
	for _, name := range []string{"tone.flac", "tone.m4a", "tone-opus.mka", "tone-s24-mono.wav"} {
		state, media, err := Load([]Source{{Name: name, Path: filepath.Join(audioTestdata, name)}}, Options{Transcribe: h.transcribe})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if state != "1.0 seconds" || len(media) != 0 {
			t.Errorf("%s: state %#v, %d media", name, state, len(media))
		}
	}
}

func TestLoadSoundBytes(t *testing.T) {
	h := &hear{}
	for _, name := range []string{"tone.ogg", "tone.m4a", "tone-vorbis.mka"} {
		data := read(t, filepath.Join(audioTestdata, name))
		state, media, err := Load([]Source{{Name: "stdin", Data: data}}, Options{Transcribe: h.transcribe})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if state != "1.0 seconds" || len(media) != 0 {
			t.Errorf("%s: state %#v, %d media", name, state, len(media))
		}
	}
}

func TestLoadSoundBesideText(t *testing.T) {
	h := &hear{}
	state, _, err := Load([]Source{
		{Name: "notes", Data: []byte("a refund\n")},
		{Name: "call.wav", Path: filepath.Join(audioTestdata, "tone-s16.wav")},
		{Name: "more.flac", Path: filepath.Join(audioTestdata, "tone.flac")},
	}, Options{Transcribe: h.transcribe, Start: 0.5})
	if err != nil {
		t.Fatal(err)
	}
	o, ok := state.(prompt.Object)
	if !ok || len(o) != 3 {
		t.Fatalf("state %#v, want an object of three", state)
	}
	want := []prompt.Member{{Key: "notes", Value: "a refund"}, {Key: "call.wav", Value: "0.5 seconds"}, {Key: "more.flac", Value: "0.5 seconds"}}
	for i, m := range want {
		if o[i] != m {
			t.Errorf("member %d: %#v, want %#v", i, o[i], m)
		}
	}
	// Two texts are still one too many.
	_, _, err = Load([]Source{
		{Name: "a", Data: []byte("one")},
		{Name: "call.wav", Path: filepath.Join(audioTestdata, "tone-s16.wav")},
		{Name: "b", Data: []byte("two")},
	}, Options{Transcribe: h.transcribe})
	if err == nil || !strings.Contains(err.Error(), "both text") {
		t.Errorf("two texts beside a sound: %v", err)
	}
}

func TestLoadVideoSoundTrack(t *testing.T) {
	h := &hear{}
	path := filepath.Join(audioTestdata, "h264+sound.mp4")
	state, media, err := Load([]Source{{Name: "clip.mp4", Path: path}}, Options{Transcribe: h.transcribe})
	if err != nil {
		t.Fatal(err)
	}
	if len(media) != 1 || len(media[0].Frames) == 0 {
		t.Fatalf("%d media", len(media))
	}
	if state != "3.0 seconds" {
		t.Errorf("state %#v, want the sound track's transcript", state)
	}
	// --no-audio, and no speech model: frames alone.
	for _, o := range []Options{{Transcribe: h.transcribe, NoAudio: true}, {}} {
		state, media, err = Load([]Source{{Name: "clip.mp4", Path: path}}, o)
		if err != nil || state != nil || len(media) != 1 {
			t.Errorf("%+v: state %#v, %d media, %v", o, state, len(media), err)
		}
	}
	// A webm from stdin, its sound track read too.
	data := read(t, filepath.Join(audioTestdata, "vp9+sound.webm"))
	state, media, err = Load([]Source{{Name: "stdin", Data: data}}, Options{Transcribe: h.transcribe, End: 1})
	if err != nil || state != "1.0 seconds" || len(media) != 1 {
		t.Errorf("webm on stdin: state %#v, %d media, %v", state, len(media), err)
	}
}

func TestLoadVideoSoundTrackWithoutSpeechModel(t *testing.T) {
	h := &hear{err: fmt.Errorf("the speech model is not in the cache: %w", assets.ErrNotFetched)}
	var warned []string
	warn := func(format string, args ...any) { warned = append(warned, fmt.Sprintf(format, args...)) }
	state, media, err := Load([]Source{{Name: "clip.mp4", Path: filepath.Join(audioTestdata, "h264+sound.mp4")}},
		Options{Transcribe: h.transcribe, Warn: warn})
	if err != nil || state != nil || len(media) != 1 {
		t.Fatalf("state %#v, %d media, %v", state, len(media), err)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "dcide fetch --audio") {
		t.Errorf("warnings %q", warned)
	}
	// A sound file is nothing without its transcript: that is an error.
	_, _, err = Load([]Source{{Name: "a.flac", Path: filepath.Join(audioTestdata, "tone.flac")}}, Options{Transcribe: h.transcribe})
	if !errors.Is(err, assets.ErrNotFetched) {
		t.Errorf("a sound file without a speech model: %v", err)
	}
}

func TestLoadSoundRefusals(t *testing.T) {
	// No speech model.
	if _, _, err := Load([]Source{{Name: "a.flac", Path: filepath.Join(audioTestdata, "tone.flac")}}, Options{}); err == nil {
		t.Error("a sound read without a speech model")
	}
	// Silence alone is nothing to ask about.
	silent := func(audio.PCM) (string, error) { return "", nil }
	_, _, err := Load([]Source{{Name: "a.flac", Path: filepath.Join(audioTestdata, "tone.flac")}}, Options{Transcribe: silent})
	if !errors.Is(err, ErrNothingSaid) {
		t.Errorf("silence: %v", err)
	}
	// Sound is decoded before the model is asked: a bad file costs no load.
	h := &hear{}
	_, _, err = Load([]Source{
		{Name: "a.flac", Path: filepath.Join(audioTestdata, "tone.flac")},
		{Name: "bad", Data: []byte("RIFF\x04\x00\x00\x00WAVE"), Kind: Audio},
	}, Options{Transcribe: h.transcribe})
	if err == nil || h.calls != 0 {
		t.Errorf("a bad sound: %v, %d transcriptions", err, h.calls)
	}
}

func TestLoadHearSound(t *testing.T) {
	h := &hear{}
	o := Options{Hear: true, Transcribe: h.transcribe}
	// A sound file and a video's sound track go to the model as they are,
	// a sound right after its video's frames, and nothing is written down.
	state, media, err := Load([]Source{
		{Name: "notes", Data: []byte("a refund")},
		{Name: "call.flac", Path: filepath.Join(audioTestdata, "tone.flac")},
		{Name: "clip.mp4", Path: filepath.Join(audioTestdata, "h264+sound.mp4")},
		{Name: "stdin", Data: read(t, filepath.Join(audioTestdata, "tone.ogg"))},
	}, o)
	if err != nil {
		t.Fatal(err)
	}
	if h.calls != 0 || state != "a refund" {
		t.Fatalf("state %#v, %d transcriptions", state, h.calls)
	}
	if len(media) != 4 || len(media[0].Sound) != audio.Rate || len(media[1].Frames) == 0 ||
		len(media[2].Sound)/(audio.Rate/10) != 30 || len(media[3].Sound) != audio.Rate {
		var got []string
		for _, m := range media {
			got = append(got, fmt.Sprintf("sound %d frames %d", len(m.Sound), len(m.Frames)))
		}
		t.Fatalf("media %q", got)
	}
	// --no-audio leaves the sound track out still.
	_, media, err = Load([]Source{{Name: "clip.mp4", Path: filepath.Join(audioTestdata, "h264+sound.mp4")}}, Options{Hear: true, NoAudio: true})
	if err != nil || len(media) != 1 || media[0].Sound != nil {
		t.Errorf("--no-audio: %d media, %v", len(media), err)
	}
}

func TestLoadBlind(t *testing.T) {
	h := &hear{}
	var warned []string
	warn := func(format string, args ...any) { warned = append(warned, fmt.Sprintf(format, args...)) }
	o := Options{Blind: true, Model: "gliner", Transcribe: h.transcribe, Warn: warn}
	png := filepath.Join(d1Testdata, "shapes.png")
	if _, _, err := Load([]Source{{Name: png, Path: png}}, o); err == nil || !strings.Contains(err.Error(), "gliner reads text only, not pictures") {
		t.Errorf("a picture: %v", err)
	}
	// A video with sound is its transcript, from a file and from stdin.
	clip := filepath.Join(audioTestdata, "h264+sound.mp4")
	for _, src := range []Source{{Name: "clip.mp4", Path: clip}, {Name: "stdin", Data: read(t, clip)}} {
		warned = nil
		state, media, err := Load([]Source{src}, o)
		if err != nil || state != "3.0 seconds" || len(media) != 0 {
			t.Errorf("%s: state %#v, %d media, %v", src.Name, state, len(media), err)
		}
		if len(warned) != 1 || !strings.Contains(warned[0], "read as its sound track") {
			t.Errorf("%s: warnings %q", src.Name, warned)
		}
	}
	// A video without sound, or with its sound turned off, is refused.
	mp4 := filepath.Join(videoTestdata, "h264.mp4")
	for _, oo := range []Options{o, {Blind: true, Transcribe: h.transcribe, NoAudio: true}} {
		if _, _, err := Load([]Source{{Name: mp4, Path: clip}, {Name: mp4, Path: mp4}}, oo); err == nil || !strings.Contains(err.Error(), "no sound track") {
			t.Errorf("a silent video: %v", err)
		}
	}
}
