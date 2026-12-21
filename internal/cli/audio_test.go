package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/daemon"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/fakemodel"
)

var audioTestdata = filepath.Join("..", "audio", "testdata")

// speechRun is a run with a fake d1 and a fake speech model, and the order
// they were opened in.
type speechRun struct {
	code           int
	stdout, stderr string
	opened         []string
	speech         *fakemodel.Speech
	asrOptions     asr.Options
}

func runSpeech(t *testing.T, stdin io.Reader, model *fakemodel.Model, args ...string) speechRun {
	t.Helper()
	var out, errb syncBuffer
	var mu sync.Mutex
	r := speechRun{speech: &fakemodel.Speech{}}
	env := Env{
		Stdin: stdin, Stdout: &out, Stderr: &errb, Version: "test", StdinTTY: stdin == nil,
		Open: func(context.Context, d1.Options) (Model, error) {
			mu.Lock()
			r.opened = append(r.opened, "d1")
			mu.Unlock()
			if model == nil {
				return nil, errors.New("this test loads no model of its own")
			}
			return model, nil
		},
		OpenASR: func(_ context.Context, o asr.Options) (engine.Transcriber, error) {
			mu.Lock()
			r.opened = append(r.opened, "asr")
			r.asrOptions = o
			mu.Unlock()
			return r.speech, nil
		},
	}
	if stdin == nil {
		env.Stdin = strings.NewReader("")
	}
	r.code = Main(args, env)
	r.stdout, r.stderr = out.String(), errb.String()
	return r
}

func TestAskAboutASoundFile(t *testing.T) {
	isolate(t)
	m := &fakemodel.Model{}
	r := runSpeech(t, nil, m, "--no-daemon", "-a", "-f", filepath.Join(audioTestdata, "tone.flac"), "Is it yes?")
	if r.code != ExitOK || r.stdout != "0.9\n" {
		t.Fatalf("exit %d, %q, %s", r.code, r.stdout, r.stderr)
	}
	if got := m.Stats().LastState; got != "yes, 1.0 seconds of sound" {
		t.Errorf("state %#v", got)
	}
	// d1-2B first, so the speech model runs on its ONNX Runtime.
	if strings.Join(r.opened, ",") != "d1,asr" {
		t.Errorf("opened %v", r.opened)
	}
}

func TestTextNeverLoadsTheSpeechModel(t *testing.T) {
	isolate(t)
	r := runSpeech(t, strings.NewReader("no"), &fakemodel.Model{}, "--no-daemon", "-a", "Q?")
	if r.code != ExitOK || strings.Join(r.opened, ",") != "d1" {
		t.Errorf("exit %d, opened %v, %s", r.code, r.opened, r.stderr)
	}
	// Nor does a video without sound.
	r = runSpeech(t, nil, &fakemodel.Model{}, "--no-daemon", "-a", "-f", filepath.Join("..", "d1", "video", "testdata", "h264.mp4"), "Q?")
	if r.code != ExitOK || strings.Join(r.opened, ",") != "d1" {
		t.Errorf("silent video: exit %d, opened %v, %s", r.code, r.opened, r.stderr)
	}
}

func TestPipedSoundAndVideoSoundTracks(t *testing.T) {
	isolate(t)
	m := &fakemodel.Model{}
	for _, name := range []string{"tone.m4a", "tone.ogg", "tone-s16.wav"} {
		data, err := os.ReadFile(filepath.Join(audioTestdata, name))
		if err != nil {
			t.Fatal(err)
		}
		r := runSpeech(t, bytes.NewReader(data), m, "--no-daemon", "-a", "Q?")
		if r.code != ExitOK || m.Stats().LastState != "yes, 1.0 seconds of sound" {
			t.Errorf("%s: exit %d, state %#v, %s", name, r.code, m.Stats().LastState, r.stderr)
		}
	}
	video := filepath.Join(audioTestdata, "h264+sound.mp4")
	r := runSpeech(t, nil, m, "--no-daemon", "-a", "-f", video, "--end", "2", "Q?")
	if r.code != ExitOK || m.Stats().LastState != "yes, 2.0 seconds of sound" {
		t.Errorf("video: exit %d, state %#v, %s", r.code, m.Stats().LastState, r.stderr)
	}
	r = runSpeech(t, nil, m, "--no-daemon", "-a", "--no-audio", "-f", video, "Q?")
	if r.code != ExitOK || m.Stats().LastState != nil || strings.Contains(strings.Join(r.opened, ","), "asr") {
		t.Errorf("--no-audio: exit %d, state %#v, opened %v", r.code, m.Stats().LastState, r.opened)
	}
	// A sound beside --state: both, by name.
	r = runSpeech(t, nil, m, "--no-daemon", "-a", "-f", filepath.Join(audioTestdata, "tone.flac"), "--state", "notes", "Q?")
	o, ok := m.Stats().LastState.(prompt.Object)
	if r.code != ExitOK || !ok || len(o) != 2 || o[1].Key != "--state" {
		t.Errorf("sound and --state: exit %d, state %#v, %s", r.code, m.Stats().LastState, r.stderr)
	}
}

func TestForcedAudioType(t *testing.T) {
	isolate(t)
	data, err := os.ReadFile(filepath.Join(audioTestdata, "tone.mp3"))
	if err != nil {
		t.Fatal(err)
	}
	r := runSpeech(t, bytes.NewReader(data), &fakemodel.Model{}, "--no-daemon", "-t", "audio", "-a", "Q?")
	if r.code != ExitOK || r.stdout != "0.9\n" {
		t.Errorf("exit %d, %q, %s", r.code, r.stdout, r.stderr)
	}
	r = runSpeech(t, strings.NewReader("plain text"), &fakemodel.Model{}, "--no-daemon", "-t", "audio", "-a", "Q?")
	if r.code != ExitError || len(r.opened) != 0 {
		t.Errorf("text as audio: exit %d, opened %v", r.code, r.opened)
	}
}

func TestBatchOfSounds(t *testing.T) {
	isolate(t)
	list := filepath.Join(audioTestdata, "tone.flac") + "\n" + filepath.Join(audioTestdata, "tone.opus") + "\n"
	r := runSpeech(t, strings.NewReader(list), &fakemodel.Model{}, "--no-daemon", "--each", "paths", "-e", "Is it yes?")
	if r.code != ExitOK || strings.Count(r.stdout, "\n") != 2 {
		t.Errorf("exit %d, %q, %s", r.code, r.stdout, r.stderr)
	}
	if strings.Join(r.opened, ",") != "d1,asr" || r.speech.Heard() != 2 {
		t.Errorf("opened %v, heard %d", r.opened, r.speech.Heard())
	}
}

// serveSpeech runs a daemon on a fake model and a fake speech model.
func serveSpeech(t *testing.T, fake *fakemodel.Model, speech *fakemodel.Speech) daemon.Paths {
	t.Helper()
	paths, err := daemon.Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	listening := make(chan struct{})
	go func() {
		done <- daemon.Serve(ctx, daemon.Config{
			Paths: paths, Version: "test",
			Open:      func(context.Context, d1.Options) (engine.Model, error) { return fake, nil },
			OpenASR:   func(context.Context) (engine.Transcriber, error) { return speech, nil },
			Listening: func() { close(listening) },
		})
	}()
	select {
	case <-listening:
	case err := <-done:
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); <-done })
	return paths
}

func TestSoundThroughTheDaemon(t *testing.T) {
	isolate(t)
	fake, speech := &fakemodel.Model{}, &fakemodel.Speech{}
	paths := serveSpeech(t, fake, speech)
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	t.Setenv("TMP", tmp)
	t.Setenv("TEMP", tmp)

	r := runSpeech(t, nil, nil, "-a", "-f", filepath.Join(audioTestdata, "tone.flac"), "Q?")
	if r.code != ExitOK || r.stdout != "0.9\n" || fake.Stats().LastState != "yes, 1.0 seconds of sound" {
		t.Fatalf("exit %d, %q, state %#v, %s", r.code, r.stdout, fake.Stats().LastState, r.stderr)
	}
	// A piped .m4a is spooled and sniffed by the daemon from its tracks.
	m4a, err := os.ReadFile(filepath.Join(audioTestdata, "tone.m4a"))
	if err != nil {
		t.Fatal(err)
	}
	r = runSpeech(t, bytes.NewReader(m4a), nil, "-a", "Q?")
	if r.code != ExitOK || fake.Stats().LastState != "yes, 1.0 seconds of sound" {
		t.Errorf("piped m4a: exit %d, state %#v, %s", r.code, fake.Stats().LastState, r.stderr)
	}
	// --segment reaches the daemon: a video cut in three is three passes,
	// from a path or piped (spooled until its last segment is read).
	clip := filepath.Join(audioTestdata, "h264+sound.mp4")
	before := fake.Stats().Asks
	r = runSpeech(t, nil, nil, "--no-audio", "--segment", "1", "-f", clip, "Q?")
	if r.code != ExitOK || fake.Stats().Asks-before != 3 || !strings.Contains(r.stdout, `"segments"`) {
		t.Errorf("--segment 1: exit %d, %d asks, %s %s", r.code, fake.Stats().Asks-before, r.stdout, r.stderr)
	}
	data, err := os.ReadFile(clip)
	if err != nil {
		t.Fatal(err)
	}
	before = fake.Stats().Asks
	r = runSpeech(t, bytes.NewReader(data), nil, "-a", "--no-audio", "--segment", "1", "Q?")
	if r.code != ExitOK || fake.Stats().Asks-before != 3 {
		t.Errorf("piped, --segment 1: exit %d, %d asks, %s", r.code, fake.Stats().Asks-before, r.stderr)
	}
	before = fake.Stats().Asks
	r = runSpeech(t, nil, nil, "-a", "--no-audio", "--segment", "whole", "-f", clip, "Q?")
	if r.code != ExitOK || fake.Stats().Asks-before != 1 {
		t.Errorf("--segment whole: exit %d, %d asks, %s", r.code, fake.Stats().Asks-before, r.stderr)
	}
	if r = runSpeech(t, nil, nil, "-a", "--segment", "soon", "-f", clip, "Q?"); r.code == ExitOK || !strings.Contains(r.stderr, "--segment") {
		t.Errorf("--segment soon: exit %d, %s", r.code, r.stderr)
	}
	if left, _ := filepath.Glob(filepath.Join(tmp, "dcide-*")); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	// --no-audio reaches the daemon.
	r = runSpeech(t, nil, nil, "-a", "--no-audio", "-f", filepath.Join(audioTestdata, "h264+sound.mp4"), "Q?")
	if r.code != ExitOK || fake.Stats().LastState != nil {
		t.Errorf("--no-audio: exit %d, state %#v, %s", r.code, fake.Stats().LastState, r.stderr)
	}
	// The daemon reports its speech model once loaded.
	c := daemon.NewClient(paths)
	defer c.Close()
	st, err := c.Status(context.Background())
	if err != nil || st.ASR == nil || st.ASR.Source != "fake" {
		t.Errorf("status: %+v, %v", st, err)
	}
}

func TestTranscribe(t *testing.T) {
	isolate(t)
	flac, opus := filepath.Join(audioTestdata, "tone.flac"), filepath.Join(audioTestdata, "tone.opus")
	r := runSpeech(t, nil, nil, "transcribe", flac)
	if r.code != ExitOK || r.stdout != "yes, 1.0 seconds of sound\n" {
		t.Fatalf("exit %d, %q, %s", r.code, r.stdout, r.stderr)
	}
	if strings.Join(r.opened, ",") != "asr" {
		t.Errorf("transcribe opened %v", r.opened)
	}
	if !r.asrOptions.Offline {
		t.Error("DCIDE_OFFLINE did not reach the speech model")
	}
	r = runSpeech(t, nil, nil, "transcribe", "-f", flac, opus)
	if want := tsvEscape(flac) + "\tyes, 1.0 seconds of sound\n" + tsvEscape(opus) + "\tyes, 1.0 seconds of sound\n"; r.code != ExitOK || r.stdout != want {
		t.Errorf("two files: exit %d, %q", r.code, r.stdout)
	}
	data, err := os.ReadFile(filepath.Join(audioTestdata, "vp9+sound.webm"))
	if err != nil {
		t.Fatal(err)
	}
	r = runSpeech(t, bytes.NewReader(data), nil, "transcribe", "--json")
	var line transcribed
	if err := json.Unmarshal([]byte(r.stdout), &line); r.code != ExitOK || err != nil || line.Input != "stdin" || line.Text != "yes, 2.0 seconds of sound" {
		t.Errorf("--json: exit %d, %q, %v", r.code, r.stdout, err)
	}
	// A bad input is refused before the model loads.
	r = runSpeech(t, strings.NewReader("not a sound"), nil, "transcribe")
	if r.code != ExitError || len(r.opened) != 0 {
		t.Errorf("text: exit %d, opened %v, %s", r.code, r.opened, r.stderr)
	}
	r = runSpeech(t, nil, nil, "transcribe", filepath.Join("..", "d1", "video", "testdata", "h264.mp4"))
	if r.code != ExitError || !strings.Contains(r.stderr, "no sound track") {
		t.Errorf("silent video: exit %d, %s", r.code, r.stderr)
	}
}
