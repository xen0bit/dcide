// Package audio decodes sound for transcription, in pure Go: a sound file
// (WAV, AIFF, FLAC, MP3, Ogg Vorbis, Opus, AAC, M4A, MKA) or the sound
// track of a video dcide reads (MP4, QuickTime, Matroska, WebM), to one
// channel of float samples at 16 kHz, the rate speech models take.
//
// The codecs are mewkiz/flac (public domain), hajimehoshi/go-mp3 (Apache-2.0),
// jfreymuth/oggvorbis and vorbis (MIT), kazzmir/opus-go (BSD-3, libopus
// transpiled to Go) and gen2brain/aac (MIT); WAV and AIFF are read here.
// No cgo and no ffmpeg. AC-3, AMR, ALAC, WMA and DTS are refused with a
// pointer to converting them first.
package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/video"
)

// Rate is the sample rate Decode gives: what speech models read.
const Rate = 16000

// PCM is decoded sound: one channel of samples in [-1, 1] at Rate.
type PCM struct {
	Samples []float32
	Rate    int
}

// Seconds is how long the sound is.
func (p PCM) Seconds() float64 {
	if p.Rate == 0 {
		return 0
	}
	return float64(len(p.Samples)) / float64(p.Rate)
}

// convert is the advice given with a format not read.
const convert = "convert it first, e.g. ffmpeg -i in -vn -ar 16000 -ac 1 out.wav"

// ErrNoAudio is a file with no sound to read: a video without a sound
// track.
var ErrNoAudio = video.ErrNoAudio

// raw is decoded sound before it is mixed down and resampled: interleaved
// samples, channels of them a frame.
type raw struct {
	samples  []float32
	rate     int
	channels int
}

// pcm mixes r down to one channel, resamples it to Rate and cuts it to
// the seconds from start to end (end 0: to its end). offset is the time r
// starts at.
func (r raw) pcm(offset, start, end float64) (PCM, error) {
	if r.rate <= 0 || r.channels <= 0 {
		return PCM{}, errors.New("the sound has no sample rate or channels")
	}
	mono := downmix(r.samples, r.channels)
	// Cut before resampling, so a minute out of an hour costs a minute.
	lo, hi := cut(len(mono), r.rate, offset, start, end)
	out := Resample(mono[lo:hi], r.rate, Rate)
	return PCM{Samples: out, Rate: Rate}, nil
}

// cut is the sample range of n samples at rate, starting at offset
// seconds, that falls between start and end.
func cut(n, rate int, offset, start, end float64) (int, int) {
	lo := int(math.Round((start - offset) * float64(rate)))
	hi := n
	if end > 0 {
		hi = int(math.Round((end - offset) * float64(rate)))
	}
	lo = max(0, min(lo, n))
	hi = max(lo, min(hi, n))
	return lo, hi
}

// downmix averages interleaved channels to one.
func downmix(s []float32, channels int) []float32 {
	if channels == 1 {
		return s
	}
	n := len(s) / channels
	out := make([]float32, n)
	inv := 1 / float32(channels)
	for i := range n {
		var sum float32
		for c := range channels {
			sum += s[i*channels+c]
		}
		out[i] = sum * inv
	}
	return out
}

// Kind is what a file's first bytes say it is, for this package.
type Kind int

// Kinds of sound file.
const (
	Unknown   Kind = iota
	Stream         // a sound file read from its bytes: WAV, AIFF, FLAC, MP3, Ogg, ADTS AAC
	Container      // an MP4/QuickTime or Matroska/WebM file, read by track
)

// Sniff says whether data (its first 64 bytes are enough) start a sound
// file: Stream for WAV, AIFF, FLAC, MP3, Ogg and ADTS AAC. MP4 and
// Matroska are Container: whether they are sound or video takes their
// track list, which HasVideo reads.
func Sniff(data []byte) Kind {
	switch {
	case len(data) >= 12 && (string(data[:4]) == "RIFF" || string(data[:4]) == "RF64") && string(data[8:12]) == "WAVE":
		return Stream
	case len(data) >= 12 && string(data[:4]) == "FORM" && (string(data[8:12]) == "AIFF" || string(data[8:12]) == "AIFC"):
		return Stream
	case len(data) >= 4 && string(data[:4]) == "fLaC":
		return Stream
	case len(data) >= 4 && string(data[:4]) == "OggS":
		return Stream
	case len(data) >= 3 && string(data[:3]) == "ID3":
		return Stream
	case isADTS(data):
		return Stream
	case isMPEGAudio(data):
		return Stream
	case video.IsVideoHeader(data[:min(len(data), 12)]):
		return Container
	}
	return Unknown
}

// isADTS reports an ADTS AAC frame header: 12 sync bits, layer 0.
func isADTS(b []byte) bool {
	return len(b) >= 7 && b[0] == 0xFF && b[1]&0xF6 == 0xF0
}

// isMPEGAudio reports an MPEG audio frame header (MP3 without ID3 tag):
// 11 sync bits, a layer, a bitrate and a sample rate that are not
// reserved. Two frames must follow each other to count, since 11 bits
// alone turn up by chance.
func isMPEGAudio(b []byte) bool {
	n := mpegFrameLen(b)
	if n <= 0 {
		return false
	}
	if len(b) < n+4 {
		return len(b) < 64 // too short to check a second frame: trust one
	}
	return mpegFrameLen(b[n:]) > 0
}

// mpegFrameLen is the length of the MPEG audio frame b starts with, or 0.
func mpegFrameLen(b []byte) int {
	if len(b) < 4 || b[0] != 0xFF || b[1]&0xE0 != 0xE0 {
		return 0
	}
	ver := (b[1] >> 3) & 3   // 0 MPEG-2.5, 2 MPEG-2, 3 MPEG-1
	layer := (b[1] >> 1) & 3 // 1 III, 2 II, 3 I
	bri := b[2] >> 4
	sri := (b[2] >> 2) & 3
	if ver == 1 || layer == 0 || bri == 0 || bri == 15 || sri == 3 {
		return 0
	}
	if layer != 1 && layer != 2 {
		return 0 // layer I is not MP3, and go-mp3 does not read it
	}
	rates := [4][3]int{{11025, 12000, 8000}, {}, {22050, 24000, 16000}, {44100, 48000, 32000}}
	rate := rates[ver][sri]
	var kbps int
	if ver == 3 {
		if layer == 1 { // III
			kbps = []int{0, 32, 40, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320}[bri]
		} else { // II
			kbps = []int{0, 32, 48, 56, 64, 80, 96, 112, 128, 160, 192, 224, 256, 320, 384}[bri]
		}
	} else {
		kbps = []int{0, 8, 16, 24, 32, 40, 48, 56, 64, 80, 96, 112, 128, 144, 160}[bri]
	}
	pad := int(b[2]>>1) & 1
	if ver == 3 || layer == 2 {
		return 144*kbps*1000/rate + pad
	}
	return 72*kbps*1000/rate + pad
}

// IsAudio reports whether a file is sound this package reads: a sound
// file by its first bytes, or an MP4 or Matroska file with a sound track
// and no video track (.m4a, .mka).
func IsAudio(path string) bool {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return false
	}
	head := make([]byte, 64)
	n, _ := f.ReadAt(head, 0)
	_ = f.Close()
	switch Sniff(head[:n]) {
	case Stream:
		return true
	case Container:
		return !video.HasVideoTrack(path)
	}
	return false
}

// DecodeFile decodes a sound file, or the sound track of a video file,
// between start and end seconds (end 0: to its end).
func DecodeFile(path string, start, end float64) (PCM, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return PCM{}, err
	}
	head := make([]byte, 64)
	n, _ := f.ReadAt(head, 0)
	_ = f.Close()
	if Sniff(head[:n]) == Container {
		return decodeTrack(path, start, end)
	}
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return PCM{}, err
	}
	return DecodeBytes(data, start, end)
}

// DecodeBytes decodes a sound file that arrived as bytes. An MP4 or
// Matroska file is spooled to a temporary file first, since its track is
// read by seeking.
func DecodeBytes(data []byte, start, end float64) (PCM, error) {
	switch Sniff(data) {
	case Container:
		f, err := os.CreateTemp("", "dcide-*.audio")
		if err != nil {
			return PCM{}, err
		}
		defer func() { _ = os.Remove(f.Name()) }()
		_, err = f.Write(data)
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return PCM{}, fmt.Errorf("spooling the sound: %w", err)
		}
		return decodeTrack(f.Name(), start, end)
	case Stream:
	default:
		return PCM{}, fmt.Errorf("not a sound file dcide reads (it reads WAV, AIFF, FLAC, MP3, Ogg Vorbis, Opus, AAC, M4A and the sound of MP4, MOV, MKV and WebM videos); %s", convert)
	}
	r, err := decodeStream(data)
	if err != nil {
		return PCM{}, err
	}
	return r.pcm(0, start, end)
}

// decodeStream decodes a sound file read whole.
func decodeStream(data []byte) (raw, error) {
	switch {
	case string(data[:4]) == "RIFF" || string(data[:4]) == "RF64":
		return decodeWAV(data)
	case string(data[:4]) == "FORM":
		return decodeAIFF(data)
	case string(data[:4]) == "fLaC":
		return decodeFLAC(bytes.NewReader(data))
	case string(data[:4]) == "OggS":
		return decodeOgg(data)
	case isADTS(data):
		return decodeADTS(data)
	}
	return decodeMP3(skipID3(data))
}

// skipID3 drops an ID3v2 tag before MP3 frames: go-mp3 skips one itself,
// but not an ADTS stream behind one, which this lets Sniff see.
func skipID3(data []byte) []byte {
	if len(data) < 10 || string(data[:3]) != "ID3" {
		return data
	}
	size := int(data[6]&0x7F)<<21 | int(data[7]&0x7F)<<14 | int(data[8]&0x7F)<<7 | int(data[9]&0x7F)
	size += 10
	if data[5]&0x10 != 0 {
		size += 10 // a footer
	}
	if size > len(data) {
		return data
	}
	return data[size:]
}

// pcmSamples converts interleaved integer or float PCM bytes to floats.
func pcmSamples(b []byte, bits int, bigEndian, float bool) ([]float32, error) {
	bytesPer := bits / 8
	if bytesPer == 0 || bits%8 != 0 {
		return nil, fmt.Errorf("%d-bit samples are not read; %s", bits, convert)
	}
	n := len(b) / bytesPer
	out := make([]float32, n)
	var order binary.ByteOrder = binary.LittleEndian
	if bigEndian {
		order = binary.BigEndian
	}
	switch {
	case float && bits == 32:
		for i := range n {
			out[i] = math.Float32frombits(order.Uint32(b[i*4:]))
		}
	case float && bits == 64:
		for i := range n {
			out[i] = float32(math.Float64frombits(order.Uint64(b[i*8:])))
		}
	case float:
		return nil, fmt.Errorf("%d-bit float samples are not read; %s", bits, convert)
	case bits == 8:
		// 8-bit WAV is unsigned; 8-bit AIFF and QuickTime "twos" signed:
		// the caller says which by bigEndian (the AIFF convention).
		for i := range n {
			if bigEndian {
				out[i] = float32(int8(b[i])) / 128
			} else {
				out[i] = (float32(b[i]) - 128) / 128
			}
		}
	case bits == 16:
		for i := range n {
			out[i] = float32(int16(order.Uint16(b[i*2:]))) / 32768
		}
	case bits == 24:
		for i := range n {
			p := b[i*3 : i*3+3]
			var v int32
			if bigEndian {
				v = int32(p[0])<<24 | int32(p[1])<<16 | int32(p[2])<<8
			} else {
				v = int32(p[2])<<24 | int32(p[1])<<16 | int32(p[0])<<8
			}
			out[i] = float32(v>>8) / (1 << 23)
		}
	case bits == 32:
		for i := range n {
			out[i] = float32(float64(int32(order.Uint32(b[i*4:]))) / (1 << 31))
		}
	default:
		return nil, fmt.Errorf("%d-bit samples are not read; %s", bits, convert)
	}
	return out, nil
}

// lower is a codec name for an error.
func lower(s string) string { return strings.ToLower(strings.TrimSpace(s)) }
