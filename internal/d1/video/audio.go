package video

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/Eyevinn/mp4ff/mp4"
)

// Sound tracks. This package decodes pictures only; for the audio package
// it finds a file's first sound track and where each of its packets is,
// in the same MP4/QuickTime and Matroska/WebM files it reads video from,
// and in audio-only ones (.m4a, .mka, audio-only WebM).

// ErrNoAudio is a file with no sound track.
var ErrNoAudio = errors.New("the file has no sound track")

// Audio codecs, as AudioTrack.Codec names them.
const (
	AAC    = "aac"
	MP3    = "mp3"
	Opus   = "opus"
	Vorbis = "vorbis"
	FLAC   = "flac"
	PCM    = "pcm"
)

// otherAudio is what is said of a sound codec dcide does not decode.
const otherAudio = "dcide decodes AAC, MP3, Opus, Vorbis, FLAC and PCM sound itself; convert anything else first, e.g. ffmpeg -i in -vn -ar 16000 -ac 1 out.wav"

// AudioTrack is a file's first sound track: its codec, what its decoder
// needs before the first packet, and where each packet is. Read a packet
// with Packet; Close the file when done.
type AudioTrack struct {
	Codec    string
	Rate     int // samples a second, as the container says (0: unknown)
	Channels int // as the container says (0: unknown)
	// Config is the decoder's setup: AAC's AudioSpecificConfig, the Opus
	// identification header ("OpusHead..."), FLAC's "fLaC" and metadata
	// blocks. Vorbis's three header packets are in Headers instead.
	Config  []byte
	Headers [][]byte
	// PCM samples: Bits each, little- or big-endian, integer or float.
	Bits      int
	BigEndian bool
	Float     bool
	// Timescale is the packets' time units a second.
	Timescale float64

	f       *os.File
	packets []sample
	first   int64 // the first packet's time
}

// Packets is the number of packets.
func (a *AudioTrack) Packets() int { return len(a.packets) }

// Time is when packet i starts, in seconds from the first packet.
func (a *AudioTrack) Time(i int) float64 {
	return float64(a.packets[i].pts-a.first) / a.Timescale
}

// Packet reads packet i's bytes.
func (a *AudioTrack) Packet(i int) ([]byte, error) {
	p := a.packets[i]
	b := make([]byte, p.size)
	if _, err := a.f.ReadAt(b, int64(p.offset)); err != nil {
		return nil, fmt.Errorf("reading sound packet %d: %w", i, err)
	}
	return b, nil
}

// Range is the packets to decode for the seconds from start to end (end
// 0: to the last), with a little before start for the decoder to settle:
// [lo, hi) and the time packet lo starts.
func (a *AudioTrack) Range(start, end float64) (lo, hi int, at float64) {
	n := len(a.packets)
	lo = sort.Search(n, func(i int) bool { return a.Time(i) > start-0.5 })
	if lo > 0 {
		lo--
	}
	hi = n
	if end > 0 {
		hi = sort.Search(n, func(i int) bool { return a.Time(i) > end+0.1 })
	}
	if lo >= hi || lo >= n {
		return 0, 0, 0
	}
	return lo, hi, a.Time(lo)
}

// Close closes the file.
func (a *AudioTrack) Close() error { return a.f.Close() }

// OpenAudio finds the first sound track of an MP4/QuickTime or a
// Matroska/WebM file. ErrNoAudio says the file has none.
func OpenAudio(path string) (*AudioTrack, error) {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return nil, err
	}
	a, err := readAudio(f)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	if len(a.packets) == 0 {
		_ = f.Close()
		return nil, ErrNoAudio
	}
	a.f = f
	sort.SliceStable(a.packets, func(i, j int) bool { return a.packets[i].pts < a.packets[j].pts })
	a.first = a.packets[0].pts
	if a.Timescale <= 0 {
		a.Timescale = 1
	}
	return a, nil
}

func readAudio(f *os.File) (*AudioTrack, error) {
	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	var head [4]byte
	if _, err := f.ReadAt(head[:], 0); err != nil {
		return nil, fmt.Errorf("not an MP4 or Matroska file: %w", err)
	}
	if isMatroska(head[:]) {
		m, err := scanMatroska(f, st.Size(), false, true)
		if err != nil {
			return nil, err
		}
		if m.a == nil {
			return nil, ErrNoAudio
		}
		return m.a, nil
	}
	return readMP4Audio(f)
}

// HasVideoTrack reports whether an MP4/QuickTime or Matroska/WebM file
// holds a video track. An audio-only .m4a or .mka does not, and is read
// as audio instead.
func HasVideoTrack(path string) bool {
	f, err := os.Open(filepath.Clean(path))
	if err != nil {
		return false
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return false
	}
	var head [4]byte
	if _, err := f.ReadAt(head[:], 0); err != nil {
		return false
	}
	if isMatroska(head[:]) {
		e := &ebmlReader{r: f, size: st.Size()}
		return mkvHasVideo(e)
	}
	m, err := mp4.DecodeFile(f, mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil || m.Moov == nil {
		return false
	}
	for _, trak := range m.Moov.Traks {
		if trak.Mdia != nil && trak.Mdia.Hdlr != nil && trak.Mdia.Hdlr.HandlerType == "vide" {
			return true
		}
	}
	return false
}

// mkvHasVideo reads a Matroska file's track list, which comes before its
// clusters, for a video track.
func mkvHasVideo(e *ebmlReader) bool {
	hdr, err := e.element(0, e.size)
	if err != nil || hdr.id != idEBML {
		return false
	}
	off := hdr.end
	var seg element
	for {
		el, err := e.element(off, e.size)
		if err != nil {
			return false
		}
		if el.id == idSegment {
			seg = el
			break
		}
		off = el.end
	}
	video := false
	for off := seg.start; off < seg.end; {
		el, err := e.element(off, seg.end)
		if err != nil || el.id == idCluster || el.unknown {
			return video
		}
		if el.id == idTracks {
			_ = e.children(el, func(c element) error {
				if c.id != idTrackEntry {
					return nil
				}
				return e.children(c, func(f element) error {
					if f.id == idTrackType {
						if v, err := e.uint(f); err == nil && v == 1 {
							video = true
						}
					}
					return nil
				})
			})
			return video
		}
		off = el.end
	}
	return video
}

// readMP4Audio reads an MP4 or QuickTime file's first sound track.
func readMP4Audio(r io.ReadSeeker) (*AudioTrack, error) {
	f, err := mp4.DecodeFile(r, mp4.WithDecodeMode(mp4.DecModeLazyMdat))
	if err != nil {
		return nil, fmt.Errorf("not an MP4 or QuickTime file: %w", err)
	}
	if f.Moov == nil {
		return nil, errors.New("not an MP4 or QuickTime file: no moov box")
	}
	if len(f.Segments) > 0 {
		return nil, errFragmented
	}
	for _, trak := range f.Moov.Traks {
		if trak.Mdia == nil || trak.Mdia.Hdlr == nil || trak.Mdia.Hdlr.HandlerType != "soun" {
			continue
		}
		return readSoundTrak(trak)
	}
	return nil, ErrNoAudio
}

func readSoundTrak(trak *mp4.TrakBox) (*AudioTrack, error) {
	if trak.Mdia.Minf == nil || trak.Mdia.Minf.Stbl == nil || trak.Mdia.Mdhd == nil || trak.Mdia.Minf.Stbl.Stsd == nil {
		return nil, errors.New("the sound track has no sample table")
	}
	stbl := trak.Mdia.Minf.Stbl
	a := &AudioTrack{Timescale: float64(trak.Mdia.Mdhd.Timescale)}
	sd := stbl.Stsd
	var entry *mp4.AudioSampleEntryBox
	switch {
	case sd.Mp4a != nil:
		entry = sd.Mp4a
		if entry.Esds == nil || entry.Esds.DecConfigDescriptor == nil {
			return nil, errors.New("the AAC sound track has no decoder configuration")
		}
		dc := entry.Esds.DecConfigDescriptor
		switch dc.ObjectType {
		case 0x40, 0x66, 0x67, 0x68: // MPEG-4 AAC, MPEG-2 AAC Main/LC/SSR
			a.Codec = AAC
			if dc.DecSpecificInfo != nil {
				a.Config = dc.DecSpecificInfo.DecConfig
			}
			if len(a.Config) == 0 {
				return nil, errors.New("the AAC sound track has no AudioSpecificConfig")
			}
		case 0x69, 0x6B: // MPEG-2/MPEG-1 audio (MP3)
			a.Codec = MP3
		default:
			return nil, fmt.Errorf("the sound is MPEG-4 object type 0x%02x; %s", dc.ObjectType, otherAudio)
		}
	case sd.Mp3 != nil:
		entry, a.Codec = sd.Mp3, MP3
	case sd.Opus != nil:
		entry, a.Codec = sd.Opus, Opus
		d := entry.Dops
		if d == nil {
			return nil, errors.New("the Opus sound track has no dOps box")
		}
		a.Config = opusHead(int(d.OutputChannelCount), d.PreSkip, d.InputSampleRate, d.ChannelMappingFamily, d.StreamCount, d.CoupledCount, d.ChannelMapping)
	case sd.QtPcm != nil:
		entry, a.Codec = sd.QtPcm, PCM
		if err := qtPCM(a, entry); err != nil {
			return nil, err
		}
	default:
		name := "unknown"
		if len(sd.Children) > 0 {
			name = sd.Children[0].Type()
		}
		return nil, fmt.Errorf("the sound is %s; %s", name, otherAudio)
	}
	a.Channels, a.Rate = int(entry.ChannelCount), int(entry.SampleRate)
	if entry.QuickTimeV2 != nil {
		a.Channels, a.Rate = int(entry.QuickTimeV2.NumAudioChannels), int(entry.QuickTimeV2.AudioSampleRate)
	}
	if a.Rate == 0 {
		a.Rate = int(trak.Mdia.Mdhd.Timescale)
	}
	samples, err := sampleTable(stbl, "sound track", "packets")
	if err != nil {
		return nil, err
	}
	if a.Codec == PCM {
		samples = joinRuns(samples)
	}
	a.packets = samples
	return a, nil
}

// qtPCM reads how a QuickTime PCM entry's samples are laid out.
func qtPCM(a *AudioTrack, e *mp4.AudioSampleEntryBox) error {
	switch e.Type() {
	case "sowt":
		a.Bits = 16
	case "twos":
		a.Bits, a.BigEndian = 16, true
	case "in24":
		a.Bits, a.BigEndian = 24, true
	case "in32":
		a.Bits, a.BigEndian = 32, true
	case "fl32":
		a.Bits, a.BigEndian, a.Float = 32, true, true
	case "fl64":
		a.Bits, a.BigEndian, a.Float = 64, true, true
	case "lpcm":
		v2 := e.QuickTimeV2
		if v2 == nil {
			return errors.New("the PCM sound track has no format description")
		}
		const isFloat, isBigEndian = 1, 2
		a.Bits = int(v2.ConstBitsPerChannel)
		a.Float = v2.FormatSpecificFlags&isFloat != 0
		a.BigEndian = v2.FormatSpecificFlags&isBigEndian != 0
	default:
		return fmt.Errorf("the sound is %s; %s", e.Type(), otherAudio)
	}
	// "twos" and "sowt" may hold 8-bit samples: the entry's sample size says.
	if (e.Type() == "twos" || e.Type() == "sowt") && e.SampleSize == 8 {
		a.Bits = 8
	}
	if a.Bits != 8 && a.Bits != 16 && a.Bits != 24 && a.Bits != 32 && a.Bits != 64 || a.Bits == 64 && !a.Float {
		return fmt.Errorf("%d-bit PCM sound is not read; %s", a.Bits, otherAudio)
	}
	return nil
}

// joinRuns merges PCM samples that sit back to back in the file - a
// QuickTime PCM track lists every sample frame on its own - into one
// packet each run, at most a megabyte apiece.
func joinRuns(s []sample) []sample {
	const most = 1 << 20
	out := s[:0:0]
	for _, x := range s {
		if k := len(out) - 1; k >= 0 && out[k].offset+uint64(out[k].size) == x.offset && out[k].size+x.size <= most {
			out[k].size += x.size
			continue
		}
		out = append(out, x)
	}
	return out
}

// opusHead builds the Ogg Opus identification header (RFC 7845 5.1) that
// an MP4 dOps box describes.
func opusHead(channels int, preSkip uint16, rate uint32, family, streams, coupled byte, mapping []byte) []byte {
	b := make([]byte, 19, 21+len(mapping))
	copy(b, "OpusHead")
	b[8] = 1
	b[9] = byte(channels)
	binary.LittleEndian.PutUint16(b[10:], preSkip)
	binary.LittleEndian.PutUint32(b[12:], rate)
	b[18] = family
	if family != 0 {
		b = append(b, streams, coupled)
		b = append(b, mapping...)
	}
	return b
}

// Matroska audio elements.
const (
	idAudio    = 0xE1
	idSampFreq = 0xB5
	idChannels = 0x9F
	idBitDepth = 0x6264
)

// mkvAudio reads a Matroska audio track entry.
func mkvAudio(entry element, e *ebmlReader, codec string, private []byte, encoded bool) (*AudioTrack, error) {
	if encoded {
		return nil, errors.New("the sound track's packets are compressed in the container (ContentEncoding), which is not read; remux it with `ffmpeg -i in.mkv -c copy out.mkv`")
	}
	a := &AudioTrack{}
	var rate float64
	if err := e.children(entry, func(f element) error {
		if f.id != idAudio {
			return nil
		}
		return e.children(f, func(k element) error {
			switch k.id {
			case idSampFreq:
				v, err := e.float(k)
				rate = v
				return err
			case idChannels:
				v, err := e.uint(k)
				a.Channels = int(v)
				return err
			case idBitDepth:
				v, err := e.uint(k)
				a.Bits = int(v)
				return err
			}
			return nil
		})
	}); err != nil {
		return nil, err
	}
	a.Rate = int(rate)
	if a.Rate == 0 {
		a.Rate = 8000 // the Matroska default
	}
	if a.Channels == 0 {
		a.Channels = 1
	}
	switch {
	case codec == "A_AAC" || strings.HasPrefix(codec, "A_AAC/"):
		a.Codec, a.Config = AAC, private
		if len(a.Config) == 0 {
			a.Config = aacConfig(codec, a.Rate, a.Channels)
		}
		if a.Config == nil {
			return nil, fmt.Errorf("the AAC sound track (%s) has no AudioSpecificConfig", codec)
		}
	case codec == "A_MPEG/L3" || codec == "A_MPEG/L2":
		a.Codec = MP3
	case codec == "A_OPUS":
		a.Codec, a.Config = Opus, private
		if len(a.Config) < 19 {
			a.Config = opusHead(a.Channels, 0, uint32(a.Rate), 0, 0, 0, nil)
		}
	case codec == "A_VORBIS":
		hs, err := xiphLaced(private)
		if err != nil || len(hs) != 3 {
			return nil, errors.New("the Vorbis sound track's headers are malformed")
		}
		a.Codec, a.Headers = Vorbis, hs
	case codec == "A_FLAC":
		if len(private) < 4 || string(private[:4]) != "fLaC" {
			return nil, errors.New("the FLAC sound track has no stream header")
		}
		a.Codec, a.Config = FLAC, private
	case codec == "A_PCM/INT/LIT":
		a.Codec = PCM
	case codec == "A_PCM/INT/BIG":
		a.Codec, a.BigEndian = PCM, true
	case codec == "A_PCM/FLOAT/IEEE":
		a.Codec, a.Float = PCM, true
	default:
		return nil, fmt.Errorf("the sound is %s; %s", codec, otherAudio)
	}
	if a.Codec == PCM {
		if a.Bits == 0 {
			a.Bits = 16
		}
		if a.Float && a.Bits != 32 && a.Bits != 64 || !a.Float && a.Bits != 8 && a.Bits != 16 && a.Bits != 24 && a.Bits != 32 {
			return nil, fmt.Errorf("%d-bit PCM sound is not read; %s", a.Bits, otherAudio)
		}
	}
	return a, nil
}

// aacConfig is the AudioSpecificConfig of an old-style Matroska AAC codec
// id (A_AAC/MPEG4/LC and the like), which carries no CodecPrivate.
func aacConfig(codec string, rate, channels int) []byte {
	object := 2 // LC
	switch {
	case strings.HasSuffix(codec, "/MAIN"):
		object = 1
	case strings.HasSuffix(codec, "/SSR"):
		object = 3
	case strings.HasSuffix(codec, "/LTP"):
		object = 4
	}
	rates := []int{96000, 88200, 64000, 48000, 44100, 32000, 24000, 22050, 16000, 12000, 11025, 8000, 7350}
	idx := -1
	for i, r := range rates {
		if r == rate {
			idx = i
		}
	}
	if idx < 0 || channels < 1 || channels > 7 {
		return nil
	}
	v := uint16(object)<<11 | uint16(idx)<<7 | uint16(channels)<<3
	return []byte{byte(v >> 8), byte(v)}
}

// xiphLaced splits Xiph-laced packets: a count less one, the sizes of all
// but the last as runs of 255s, then the packets.
func xiphLaced(b []byte) ([][]byte, error) {
	if len(b) == 0 {
		return nil, io.ErrUnexpectedEOF
	}
	n := int(b[0]) + 1
	b = b[1:]
	sizes := make([]int, n-1)
	for i := range sizes {
		for {
			if len(b) == 0 {
				return nil, io.ErrUnexpectedEOF
			}
			v := int(b[0])
			b = b[1:]
			sizes[i] += v
			if v < 255 {
				break
			}
		}
	}
	out := make([][]byte, 0, n)
	for _, s := range sizes {
		if s > len(b) {
			return nil, io.ErrUnexpectedEOF
		}
		out = append(out, b[:s])
		b = b[s:]
	}
	return append(out, b), nil
}

// audioBlock adds a block of the audio track as one packet, or as one
// packet a frame when it is laced (as mkvmerge writes MP3 and AAC). n is
// the length of the block's track number.
func (m *mkvReader) audioBlock(el element, n int, tc int64) error {
	h, err := m.e.bytes(el.start+int64(n), 3)
	if err != nil {
		return err
	}
	pts := tc + int64(int16(binary.BigEndian.Uint16(h)))
	off := el.start + int64(n) + 3
	if el.end <= off {
		return nil
	}
	lacing := (h[2] >> 1) & 3
	if lacing == 0 {
		m.a.packets = append(m.a.packets, sample{offset: uint64(off), size: uint32(el.end - off), pts: pts})
		return nil
	}
	// The lace header is small; read up to its most plausible size.
	hb, err := m.e.bytes(off, int(min(el.end-off, 8192)))
	if err != nil {
		return err
	}
	sizes, used, err := laceSizes(lacing, hb, el.end-off)
	if err != nil {
		return fmt.Errorf("the sound track's laced block: %w", err)
	}
	at := uint64(off) + uint64(used)
	for _, s := range sizes {
		m.a.packets = append(m.a.packets, sample{offset: at, size: uint32(s), pts: pts})
		at += uint64(s)
	}
	return nil
}

// laceSizes reads a laced block's frame sizes: lacing 1 Xiph, 2 fixed,
// 3 EBML. b starts at the frame count; total is the bytes after the block
// header. It returns the sizes and the bytes the lace header took.
func laceSizes(lacing byte, b []byte, total int64) ([]int64, int, error) {
	if len(b) == 0 {
		return nil, 0, io.ErrUnexpectedEOF
	}
	count := int(b[0]) + 1
	pos := 1
	sizes := make([]int64, count)
	switch lacing {
	case 1: // Xiph
		for i := 0; i < count-1; i++ {
			for {
				if pos >= len(b) {
					return nil, 0, io.ErrUnexpectedEOF
				}
				v := b[pos]
				pos++
				sizes[i] += int64(v)
				if v < 255 {
					break
				}
			}
		}
	case 2: // fixed
		rest := total - 1
		if rest%int64(count) != 0 {
			return nil, 0, errors.New("fixed-size frames do not divide the block")
		}
		for i := range sizes {
			sizes[i] = rest / int64(count)
		}
		return sizes, pos, nil
	case 3: // EBML
		first, k, err := vintAt(b[pos:])
		if err != nil {
			return nil, 0, err
		}
		pos += k
		sizes[0] = first
		for i := 1; i < count-1; i++ {
			v, k, err := vintAt(b[pos:])
			if err != nil {
				return nil, 0, err
			}
			pos += k
			// a signed difference: the raw value less half its range
			v -= int64(1)<<(7*k-1) - 1
			sizes[i] = sizes[i-1] + v
		}
	}
	var sum int64
	for _, s := range sizes[:count-1] {
		if s < 0 {
			return nil, 0, errors.New("a negative frame size")
		}
		sum += s
	}
	sizes[count-1] = total - int64(pos) - sum
	if sizes[count-1] < 0 {
		return nil, 0, errors.New("the frames overrun the block")
	}
	return sizes, pos, nil
}

// vintAt reads an EBML variable-length unsigned integer, its marker bit
// removed, and its length.
func vintAt(b []byte) (int64, int, error) {
	if len(b) == 0 || b[0] == 0 {
		return 0, 0, errors.New("a malformed EBML number")
	}
	k := 1
	for mask := byte(0x80); b[0]&mask == 0; mask >>= 1 {
		k++
	}
	if len(b) < k {
		return 0, 0, io.ErrUnexpectedEOF
	}
	v := int64(b[0] & (0xFF >> k))
	for i := 1; i < k; i++ {
		v = v<<8 | int64(b[i])
	}
	return v, k, nil
}
