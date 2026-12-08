package audio

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"github.com/gen2brain/aac"
	mp3 "github.com/hajimehoshi/go-mp3"
	"github.com/jfreymuth/oggvorbis"
	"github.com/jfreymuth/vorbis"
	"github.com/kazzmir/opus-go/ogg"
	"github.com/kazzmir/opus-go/opus"
	"github.com/mewkiz/flac"

	"github.com/xen0bit/dcide/internal/d1/video"
)

// decodeFLAC reads a native FLAC stream.
func decodeFLAC(r io.Reader) (raw, error) {
	st, err := flac.New(r)
	if err != nil {
		return raw{}, fmt.Errorf("not a FLAC stream: %w", err)
	}
	defer func() { _ = st.Close() }()
	ch := int(st.Info.NChannels)
	scale := float32(int64(1) << (st.Info.BitsPerSample - 1))
	out := raw{rate: int(st.Info.SampleRate), channels: ch}
	if st.Info.NSamples > 0 && st.Info.NSamples < 1<<31 {
		out.samples = make([]float32, 0, int(st.Info.NSamples)*ch)
	}
	for {
		f, err := st.ParseNext()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if len(out.samples) > 0 && errors.Is(err, io.ErrUnexpectedEOF) {
				break // a file cut short: keep what decoded
			}
			return raw{}, fmt.Errorf("decoding FLAC: %w", err)
		}
		if len(f.Subframes) != ch {
			return raw{}, errors.New("a FLAC frame's channels differ from the stream's")
		}
		n := int(f.BlockSize)
		for i := range n {
			for c := range ch {
				out.samples = append(out.samples, float32(f.Subframes[c].Samples[i])/scale)
			}
		}
	}
	return out, nil
}

// decodeMP3 reads MPEG audio layer III (and II): go-mp3 gives 16-bit
// stereo at the stream's rate.
func decodeMP3(data []byte) (raw, error) {
	d, err := mp3.NewDecoder(bytes.NewReader(data))
	if err != nil {
		return raw{}, fmt.Errorf("not an MP3 stream: %w", err)
	}
	pcm, err := io.ReadAll(d)
	if err != nil && len(pcm) == 0 {
		return raw{}, fmt.Errorf("decoding MP3: %w", err)
	}
	s, err := pcmSamples(pcm[:len(pcm)/4*4], 16, false, false)
	if err != nil {
		return raw{}, err
	}
	return raw{samples: s, rate: d.SampleRate(), channels: 2}, nil
}

// decodeOgg reads an Ogg file holding Vorbis or Opus, told apart by the
// first packet.
func decodeOgg(data []byte) (raw, error) {
	first := firstOggPacket(data)
	switch {
	case bytes.HasPrefix(first, []byte("\x01vorbis")):
		s, f, err := oggvorbis.ReadAll(bytes.NewReader(data))
		if err != nil && len(s) == 0 {
			return raw{}, fmt.Errorf("decoding Ogg Vorbis: %w", err)
		}
		return raw{samples: s, rate: f.SampleRate, channels: f.Channels}, nil
	case bytes.HasPrefix(first, []byte("OpusHead")):
		return decodeOggOpus(data)
	case bytes.HasPrefix(first, []byte("\x7fFLAC")):
		return raw{}, fmt.Errorf("the Ogg file holds FLAC, which is not read; %s", convert)
	case bytes.HasPrefix(first, []byte("Speex")):
		return raw{}, fmt.Errorf("the Ogg file holds Speex, which is not read; %s", convert)
	}
	return raw{}, fmt.Errorf("the Ogg file holds neither Vorbis nor Opus; %s", convert)
}

// firstOggPacket is the start of the first Ogg page's first packet.
func firstOggPacket(data []byte) []byte {
	if len(data) < 27 {
		return nil
	}
	nseg := int(data[26])
	body := 27 + nseg
	if body > len(data) {
		return nil
	}
	return data[body:min(len(data), body+16)]
}

// decodeOggOpus reads an Ogg Opus stream at 48 kHz, dropping the encoder's
// pre-skip.
func decodeOggOpus(data []byte) (raw, error) {
	r, err := ogg.NewOpusReader(bytes.NewReader(data))
	if err != nil {
		return raw{}, fmt.Errorf("not an Ogg Opus stream: %w", err)
	}
	d, err := opus.NewDecoderFromHead(r.Head)
	if err != nil {
		return raw{}, fmt.Errorf("the Opus stream: %w", err)
	}
	defer func() { _ = d.Close() }()
	ch := d.Channels()
	var out []float32
	buf := make([]float32, 5760*ch)
	for {
		p, err := r.ReadAudioPacket()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if len(out) > 0 {
				break
			}
			return raw{}, fmt.Errorf("reading Ogg Opus: %w", err)
		}
		pcm, _, err := d.DecodePacketF32(p, buf)
		if err != nil {
			return raw{}, fmt.Errorf("decoding Opus: %w", err)
		}
		out = append(out, pcm...)
	}
	skip := min(int(r.Head.PreSkip)*ch, len(out))
	return raw{samples: out[skip:], rate: 48000, channels: ch}, nil
}

// decodeADTS reads an ADTS AAC stream (.aac).
func decodeADTS(data []byte) (raw, error) {
	r, err := aac.NewReader(bytes.NewReader(data))
	if err != nil {
		return raw{}, fmt.Errorf("not an AAC stream: %w", err)
	}
	var out []float32
	buf := make([]float32, 8192)
	for {
		n, err := r.Read(buf)
		out = append(out, buf[:n]...)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			if len(out) > 0 {
				break
			}
			return raw{}, fmt.Errorf("decoding AAC: %w", err)
		}
	}
	rate, ch := aacOutput(r.Config())
	return raw{samples: out, rate: rate, channels: ch}, nil
}

// aacOutput is the rate and channels an AAC decoder gives: with SBR
// (HE-AAC), twice the core rate.
func aacOutput(c aac.Config) (int, int) {
	rate := c.SampleRate
	if c.SBR {
		rate = c.ExtSampleRate
		if rate == 0 {
			rate = 2 * c.SampleRate
		}
	}
	return rate, max(c.Channels, 1)
}

// decodeTrack decodes the sound track of an MP4/QuickTime or Matroska/WebM
// file between start and end seconds.
func decodeTrack(path string, start, end float64) (PCM, error) {
	t, err := video.OpenAudio(path)
	if err != nil {
		return PCM{}, err
	}
	defer func() { _ = t.Close() }()
	lo, hi, at := t.Range(start, end)
	if lo >= hi {
		return PCM{Rate: Rate}, nil
	}
	r, err := decodePackets(t, lo, hi)
	if err != nil {
		return PCM{}, err
	}
	return r.pcm(at, start, end)
}

// decodePackets decodes packets lo to hi of a track.
func decodePackets(t *video.AudioTrack, lo, hi int) (raw, error) {
	read := func(yield func([]byte) error) error {
		for i := lo; i < hi; i++ {
			p, err := t.Packet(i)
			if err != nil {
				return err
			}
			if err := yield(p); err != nil {
				return err
			}
		}
		return nil
	}
	switch t.Codec {
	case video.PCM:
		var out raw
		out.rate, out.channels = t.Rate, max(t.Channels, 1)
		// 8-bit little-endian PCM is unsigned (Matroska, as WAV), big-endian
		// signed (QuickTime "twos"): pcmSamples reads it so.
		err := read(func(p []byte) error {
			s, err := pcmSamples(p[:len(p)/(t.Bits/8)*(t.Bits/8)], t.Bits, t.BigEndian, t.Float)
			out.samples = append(out.samples, s...)
			return err
		})
		return out, err

	case video.AAC:
		cfg, err := aac.ParseConfig(t.Config)
		if err != nil {
			return raw{}, fmt.Errorf("the AAC configuration: %w", err)
		}
		d, err := aac.NewDecoder(cfg)
		if err != nil {
			return raw{}, fmt.Errorf("the AAC configuration: %w", err)
		}
		var out []float32
		err = read(func(p []byte) error {
			var err error
			out, err = d.Decode(out, p)
			return err
		})
		if err != nil && len(out) == 0 {
			return raw{}, fmt.Errorf("decoding AAC: %w", err)
		}
		rate, ch := aacOutput(d.Config())
		return raw{samples: out, rate: rate, channels: ch}, nil

	case video.MP3:
		// MPEG audio frames back to back are an MP3 stream.
		var b bytes.Buffer
		if err := read(func(p []byte) error { b.Write(p); return nil }); err != nil {
			return raw{}, err
		}
		return decodeMP3(b.Bytes())

	case video.FLAC:
		// The stream header, then the frames, are a native FLAC stream.
		var b bytes.Buffer
		b.Write(t.Config)
		if err := read(func(p []byte) error { b.Write(p); return nil }); err != nil {
			return raw{}, err
		}
		return decodeFLAC(&b)

	case video.Vorbis:
		var d vorbis.Decoder
		for _, h := range t.Headers {
			if err := d.ReadHeader(h); err != nil {
				return raw{}, fmt.Errorf("the Vorbis headers: %w", err)
			}
		}
		var out []float32
		err := read(func(p []byte) error {
			s, err := d.Decode(p)
			if err != nil {
				return nil // a packet that does not decode is skipped, as players do
			}
			out = append(out, s...)
			return nil
		})
		return raw{samples: out, rate: d.SampleRate(), channels: d.Channels()}, err

	case video.Opus:
		head, err := parseOpusHead(t.Config)
		if err != nil {
			return raw{}, err
		}
		d, err := opus.NewDecoderFromHead(head)
		if err != nil {
			return raw{}, fmt.Errorf("the Opus configuration: %w", err)
		}
		defer func() { _ = d.Close() }()
		ch := d.Channels()
		buf := make([]float32, 5760*ch)
		var out []float32
		err = read(func(p []byte) error {
			n, err := d.DecodeF32(p, buf, 5760, false)
			if err != nil {
				return fmt.Errorf("decoding Opus: %w", err)
			}
			out = append(out, buf[:n*ch]...)
			return nil
		})
		if lo == 0 {
			skip := min(int(head.PreSkip)*ch, len(out))
			out = out[skip:]
		}
		return raw{samples: out, rate: 48000, channels: ch}, err
	}
	return raw{}, fmt.Errorf("the sound is %s; %s", t.Codec, convert)
}

// parseOpusHead reads an Opus identification header (RFC 7845 5.1).
func parseOpusHead(b []byte) (ogg.OpusHead, error) {
	if len(b) < 19 || string(b[:8]) != "OpusHead" {
		return ogg.OpusHead{}, errors.New("the Opus track's header is malformed")
	}
	h := ogg.OpusHead{
		Version:              b[8],
		Channels:             b[9],
		PreSkip:              binary.LittleEndian.Uint16(b[10:]),
		InputSampleRate:      binary.LittleEndian.Uint32(b[12:]),
		OutputGainQ8:         int16(binary.LittleEndian.Uint16(b[16:])),
		ChannelMappingFamily: b[18],
	}
	if h.ChannelMappingFamily != 0 {
		if len(b) < 21+int(h.Channels) {
			return ogg.OpusHead{}, errors.New("the Opus track's channel mapping is truncated")
		}
		h.StreamCount, h.CoupledStreamCount = b[19], b[20]
		h.ChannelMapping = append([]byte(nil), b[21:21+int(h.Channels)]...)
	}
	if h.Channels == 0 {
		h.Channels = 1
	}
	return h, nil
}
