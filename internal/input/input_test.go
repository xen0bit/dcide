package input

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/xen0bit/dcide/internal/d1/prompt"
)

const d1Testdata = "../d1/testdata"
const videoTestdata = "../d1/video/testdata"
const audioTestdata = "../audio/testdata"

func read(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSniff(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want Kind
	}{
		{"text", []byte("I was charged twice\n"), Text},
		{"json object", []byte(` {"a": 1} `), JSON},
		{"json array", []byte(`[1, 2]`), JSON},
		{"braces but not json", []byte(`{not json}`), Text},
		{"png", read(t, filepath.Join(d1Testdata, "tiny.png")), Image},
		{"mp4", read(t, filepath.Join(videoTestdata, "h264.mp4")), Video},
		{"mov", read(t, filepath.Join(videoTestdata, "hevc10.mov")), Video},
		{"webm", read(t, filepath.Join(videoTestdata, "vp9.webm")), Video},
		{"mkv", read(t, filepath.Join(videoTestdata, "h264.mkv")), Video},
		{"wav", read(t, filepath.Join(audioTestdata, "tone-s16.wav")), Audio},
		{"flac", read(t, filepath.Join(audioTestdata, "tone.flac")), Audio},
		{"mp3", read(t, filepath.Join(audioTestdata, "tone.mp3")), Audio},
		{"ogg", read(t, filepath.Join(audioTestdata, "tone.ogg")), Audio},
		{"opus", read(t, filepath.Join(audioTestdata, "tone.opus")), Audio},
		{"aac", read(t, filepath.Join(audioTestdata, "tone.aac")), Audio},
		{"aiff", read(t, filepath.Join(audioTestdata, "tone.aiff")), Audio},
	}
	for _, c := range cases {
		got, err := Sniff(c.data)
		if err != nil || got != c.want {
			t.Errorf("%s: Sniff = %q, %v; want %q", c.name, got, err, c.want)
		}
	}
}

func TestSniffRefuses(t *testing.T) {
	for name, data := range map[string][]byte{
		"empty":  []byte(" \n"),
		"binary": {0x00, 0x01, 0xfe, 0xff, 0x10, 0x80, 0x81},
		"avi":    read(t, filepath.Join(videoTestdata, "other.avi")),
	} {
		if k, err := Sniff(data); err == nil {
			t.Errorf("%s: Sniff = %q, want an error", name, k)
		}
	}
}

func TestLoadTextTrimsTrailingNewline(t *testing.T) {
	state, media, err := Load([]Source{{Name: "stdin", Data: []byte("hello\n\n")}}, Options{})
	if err != nil || state != "hello" || len(media) != 0 {
		t.Fatalf("Load = %#v, %d media, %v", state, len(media), err)
	}
}

func TestLoadJSONKeepsOrder(t *testing.T) {
	state, _, err := Load([]Source{{Name: "stdin", Data: []byte(`{"z": 1, "a": 2}`)}}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	o, ok := state.(prompt.Object)
	if !ok || len(o) != 2 || o[0].Key != "z" {
		t.Fatalf("state = %#v, want an ordered object starting with z", state)
	}
}

func TestLoadForcedText(t *testing.T) {
	state, _, err := Load([]Source{{Name: "stdin", Data: []byte(`{"a": 1}`), Kind: Text}}, Options{})
	if err != nil || state != `{"a": 1}` {
		t.Fatalf("state = %#v, %v; want the JSON kept as text", state, err)
	}
}

func TestLoadOneStateOnly(t *testing.T) {
	_, _, err := Load([]Source{{Name: "a", Data: []byte("one")}, {Name: "b", Data: []byte("two")}}, Options{})
	if err == nil {
		t.Fatal("two text inputs were accepted")
	}
}

func TestLoadMedia(t *testing.T) {
	png := filepath.Join(d1Testdata, "shapes.png")
	mp4 := filepath.Join(videoTestdata, "h264.mp4")
	state, media, err := Load([]Source{
		{Name: "text", Data: []byte("a caption")},
		{Name: png, Path: png},
		{Name: "stdin", Data: read(t, mp4)}, // spooled to a temporary file
		{Name: mp4, Path: mp4},
	}, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if state != "a caption" || len(media) != 3 {
		t.Fatalf("state %#v, %d media", state, len(media))
	}
	if media[0].Picture == nil {
		t.Error("the PNG is not a picture")
	}
	for i := 1; i < 3; i++ {
		if len(media[i].Frames) < 4 || len(media[i].Times) != len(media[i].Frames) {
			t.Errorf("video %d: %d frames, %d times", i, len(media[i].Frames), len(media[i].Times))
		}
	}
	if len(media[1].Frames) != len(media[2].Frames) {
		t.Errorf("the same video read from stdin and from its file gave %d and %d frames", len(media[1].Frames), len(media[2].Frames))
	}
}

func TestLoadVideoWindow(t *testing.T) {
	mp4 := filepath.Join(videoTestdata, "h264.mp4")
	_, media, err := Load([]Source{{Name: mp4, Path: mp4}}, Options{Start: 0, End: 0.5})
	if err != nil {
		t.Fatal(err)
	}
	for _, at := range media[0].Times {
		if at > 0.5 {
			t.Errorf("frame at %.2fs is past --end 0.5", at)
		}
	}
}

// TestSampleVideoIsWhatLoadReads checks the frames the GUI shows are the
// frames a question reads: the same pictures at the same times, from the
// start and from part way in.
func TestSampleVideoIsWhatLoadReads(t *testing.T) {
	mp4 := filepath.Join(videoTestdata, "h264.mp4")
	for _, o := range []Options{{}, {Start: 0.3, End: 1.4}} {
		_, media, err := Load([]Source{{Name: mp4, Path: mp4}}, o)
		if err != nil {
			t.Fatal(err)
		}
		frames, from, err := SampleVideo(mp4, o.Start, o.End)
		if err != nil {
			t.Fatal(err)
		}
		m := media[0]
		if len(frames) != len(m.Frames) {
			t.Fatalf("start %g: %d frames shown, %d read", o.Start, len(frames), len(m.Frames))
		}
		for i, f := range frames {
			if f.Time != m.Times[i] || !bytes.Equal(f.Picture.Pix, m.Frames[i].Pix) {
				t.Errorf("start %g: frame %d differs from the frame read", o.Start, i)
			}
		}
		if from < o.Start || from > o.Start+0.5 {
			t.Errorf("start %g: the first frame is at %gs", o.Start, from)
		}
	}
}

func TestParseKind(t *testing.T) {
	for _, s := range []string{"", "auto", "TEXT", "json", "image", "video", "audio"} {
		if _, err := ParseKind(s); err != nil {
			t.Errorf("ParseKind(%q): %v", s, err)
		}
	}
	if _, err := ParseKind("sound"); err == nil {
		t.Error("ParseKind(sound) succeeded")
	}
}

func TestLoadRefusesConvertersWhenAsked(t *testing.T) {
	_, _, err := Load([]Source{{Name: "report.pdf", Data: []byte("%PDF-1.4")}}, Options{NoConverters: "--allow"})
	if err == nil || !strings.Contains(err.Error(), "pdftotext") || !strings.Contains(err.Error(), "--allow") {
		t.Errorf("a PDF without converters: %v", err)
	}
	_, _, err = Load([]Source{{Name: "old.doc", Data: []byte("x")}}, Options{NoConverters: "--allow"})
	if err == nil || !strings.Contains(err.Error(), "LibreOffice") {
		t.Errorf("a .doc without converters: %v", err)
	}
	// Text typed in is text, whatever it is called.
	if _, _, err := Load([]Source{{Name: "notes.pdf", Data: []byte("hello"), Kind: Text}}, Options{NoConverters: "--allow"}); err != nil {
		t.Errorf("text named .pdf: %v", err)
	}
}
