package audio

import (
	"errors"
	"math"
	"os"
	"path/filepath"
	"testing"
)

// measure is a decoded clip's length in seconds, RMS level, and pitch
// from its zero crossings, over its middle (codecs ramp in and out).
func measure(p PCM) (secs, rms, hz float64) {
	secs = p.Seconds()
	s := p.Samples
	lo, hi := len(s)/5, len(s)*4/5
	if hi-lo < 2 {
		return secs, 0, 0
	}
	var sum float64
	cross := 0
	for i := lo; i < hi; i++ {
		v := float64(s[i])
		sum += v * v
		if i > lo && (s[i-1] < 0) != (s[i] < 0) {
			cross++
		}
	}
	n := float64(hi - lo)
	return secs, math.Sqrt(sum / n), float64(cross) / 2 / (n / float64(p.Rate))
}

func TestDecodeTones(t *testing.T) {
	// One second of 440 Hz at half scale: RMS 0.354.
	for _, name := range []string{
		"tone-s16.wav", "tone-s24-mono.wav", "tone-f32.wav", "tone-alaw.wav", "tone-ulaw.wav",
		"tone.aiff", "tone.flac", "tone.mp3", "tone.ogg", "tone.opus", "tone.aac", "tone.m4a",
		"tone-opus.mka", "tone-vorbis.mka", "tone-flac.mka", "tone-mp3.mka", "tone-pcm.mka", "tone-twos.mov",
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("testdata", name)
			if !IsAudio(path) {
				t.Errorf("IsAudio(%s) = false", name)
			}
			p, err := DecodeFile(path, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			if p.Rate != Rate {
				t.Fatalf("rate %d", p.Rate)
			}
			secs, rms, hz := measure(p)
			if math.Abs(secs-1) > 0.08 {
				t.Errorf("%.3f s, want 1", secs)
			}
			if math.Abs(rms-0.3536) > 0.04 {
				t.Errorf("RMS %.3f, want 0.354", rms)
			}
			if math.Abs(hz-440) > 8 {
				t.Errorf("%.1f Hz, want 440", hz)
			}
		})
	}
}

func TestDecodeBytesMatchesFile(t *testing.T) {
	for _, name := range []string{"tone.flac", "tone.m4a", "tone-opus.mka"} {
		data, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			t.Fatal(err)
		}
		a, err := DecodeBytes(data, 0, 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		b, err := DecodeFile(filepath.Join("testdata", name), 0, 0)
		if err != nil {
			t.Fatal(err)
		}
		if len(a.Samples) != len(b.Samples) {
			t.Errorf("%s: %d samples from bytes, %d from the file", name, len(a.Samples), len(b.Samples))
		}
	}
}

func TestVideoSoundTracks(t *testing.T) {
	for name, secs := range map[string]float64{"h264+sound.mp4": 3, "vp9+sound.webm": 2, "h264+sound.mkv": 3} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join("testdata", name)
			if IsAudio(path) {
				t.Error("a video with sound counts as audio")
			}
			p, err := DecodeFile(path, 0, 0)
			if err != nil {
				t.Fatal(err)
			}
			got, rms, hz := measure(p)
			if math.Abs(got-secs) > 0.1 {
				t.Errorf("%.3f s, want %v", got, secs)
			}
			if math.Abs(rms-0.3536) > 0.05 || math.Abs(hz-440) > 8 {
				t.Errorf("RMS %.3f at %.1f Hz", rms, hz)
			}
			// A window out of the middle.
			w, err := DecodeFile(path, 0.5, 1.5)
			if err != nil {
				t.Fatal(err)
			}
			if math.Abs(w.Seconds()-1) > 0.05 {
				t.Errorf("0.5-1.5 s gave %.3f s", w.Seconds())
			}
		})
	}
}

func TestVideoWithoutSound(t *testing.T) {
	_, err := DecodeFile("../d1/video/testdata/h264.mp4", 0, 0)
	if !errors.Is(err, ErrNoAudio) {
		t.Errorf("got %v, want ErrNoAudio", err)
	}
	_, err = DecodeFile("../d1/video/testdata/vp9.webm", 0, 0)
	if !errors.Is(err, ErrNoAudio) {
		t.Errorf("webm: got %v, want ErrNoAudio", err)
	}
}

func TestCut(t *testing.T) {
	p, err := DecodeFile("testdata/tone-s16.wav", 0.25, 0.75)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Samples) != 8000 {
		t.Errorf("%d samples, want 8000", len(p.Samples))
	}
}

func TestSniff(t *testing.T) {
	cases := map[string]Kind{
		"RIFF\x24\x00\x00\x00WAVEfmt ":         Stream,
		"FORM\x00\x00\x00\x00AIFF":             Stream,
		"fLaC\x00\x00\x00\x22":                 Stream,
		"OggS\x00\x02":                         Stream,
		"ID3\x04\x00\x00\x00\x00\x00\x00":      Stream,
		"\xff\xf1\x50\x80\x02\x1f\xfc":         Stream, // ADTS
		"\x00\x00\x00\x18ftypM4A \x00\x00\x00": Container,
		"\x1a\x45\xdf\xa3\x01\x00":             Container,
		"hello world":                          Unknown,
		"\x89PNG\r\n\x1a\n":                    Unknown,
	}
	for in, want := range cases {
		if got := Sniff([]byte(in)); got != want {
			t.Errorf("Sniff(%q) = %v, want %v", in, got, want)
		}
	}
	data, err := os.ReadFile("testdata/tone.mp3")
	if err != nil {
		t.Fatal(err)
	}
	if Sniff(data) != Stream {
		t.Error("an MP3 file does not sniff as sound")
	}
}

func TestResampleSine(t *testing.T) {
	for _, from := range []int{8000, 22050, 44100, 48000} {
		in := make([]float32, from)
		for i := range in {
			in[i] = float32(0.5 * math.Sin(2*math.Pi*1000*float64(i)/float64(from)))
		}
		p := PCM{Samples: Resample(in, from, Rate), Rate: Rate}
		secs, rms, hz := measure(p)
		if math.Abs(secs-1) > 1e-3 || math.Abs(rms-0.3536) > 0.005 || math.Abs(hz-1000) > 2 {
			t.Errorf("from %d: %.4f s, RMS %.4f, %.1f Hz", from, secs, rms, hz)
		}
	}
}

func TestG711(t *testing.T) {
	// The extremes and zero of each law.
	if v := ulaw(0x00); v != -32124 {
		t.Errorf("ulaw(0x00) = %d", v)
	}
	if v := ulaw(0xFF); v != 0 {
		t.Errorf("ulaw(0xFF) = %d", v)
	}
	if v := alaw(0xD5); v != 8 {
		t.Errorf("alaw(0xD5) = %d", v)
	}
	if v := alaw(0x2A); v != -32256 {
		t.Errorf("alaw(0x2A) = %d", v)
	}
}

func TestNotSound(t *testing.T) {
	if _, err := DecodeBytes([]byte("just some text"), 0, 0); err == nil {
		t.Error("text decoded as sound")
	}
	if _, err := DecodeBytes([]byte("RIFF\x04\x00\x00\x00WAVE"), 0, 0); err == nil {
		t.Error("an empty WAV decoded")
	}
}
