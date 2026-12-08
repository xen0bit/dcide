package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// WAV format tags.
const (
	wavPCM        = 1
	wavFloat      = 3
	wavALaw       = 6
	wavMuLaw      = 7
	wavExtensible = 0xFFFE
)

// decodeWAV reads a RIFF (or RF64) WAVE file: integer PCM of 8 to 32
// bits, 32- or 64-bit float, or G.711 A-law and µ-law, the telephone
// codecs call recordings use.
func decodeWAV(data []byte) (raw, error) {
	if len(data) < 12 {
		return raw{}, errors.New("the WAV file is truncated")
	}
	var (
		format, channels, bits int
		rate                   int
		pcm                    []byte
		haveFmt                bool
		ds64                   uint64 // RF64's real data size
	)
	for off := 12; off+8 <= len(data); {
		id := string(data[off : off+4])
		size := uint64(binary.LittleEndian.Uint32(data[off+4:]))
		body := off + 8
		if id == "data" && size == math.MaxUint32 && ds64 > 0 {
			size = ds64
		}
		end := uint64(body) + size
		if end > uint64(len(data)) {
			if id != "data" {
				return raw{}, fmt.Errorf("the WAV file's %q chunk is truncated", id)
			}
			end = uint64(len(data)) // a recording cut short: read what is there
		}
		switch id {
		case "ds64":
			if size >= 16 {
				ds64 = binary.LittleEndian.Uint64(data[body+8:])
			}
		case "fmt ":
			if size < 16 {
				return raw{}, errors.New("the WAV file's format chunk is too short")
			}
			f := data[body:end]
			format = int(binary.LittleEndian.Uint16(f))
			channels = int(binary.LittleEndian.Uint16(f[2:]))
			rate = int(binary.LittleEndian.Uint32(f[4:]))
			bits = int(binary.LittleEndian.Uint16(f[14:]))
			if format == wavExtensible && len(f) >= 26 {
				format = int(binary.LittleEndian.Uint16(f[24:])) // the sub-format GUID's first two bytes
			}
			haveFmt = true
		case "data":
			pcm = data[body:end]
		}
		off = int(end)
		if size%2 == 1 {
			off++ // chunks are padded to even lengths
		}
		if pcm != nil && haveFmt {
			break
		}
	}
	if !haveFmt {
		return raw{}, errors.New("the WAV file has no format chunk")
	}
	if pcm == nil {
		return raw{}, errors.New("the WAV file has no data chunk")
	}
	if channels == 0 || rate == 0 {
		return raw{}, errors.New("the WAV file has no channels or sample rate")
	}
	var (
		s   []float32
		err error
	)
	switch format {
	case wavPCM:
		s, err = pcmSamples(pcm, bits, false, false)
	case wavFloat:
		s, err = pcmSamples(pcm, bits, false, true)
	case wavALaw:
		s = g711(pcm, alaw)
	case wavMuLaw:
		s = g711(pcm, ulaw)
	default:
		return raw{}, fmt.Errorf("WAV format 0x%04x is not read (dcide reads PCM, float, A-law and µ-law WAV); %s", format, convert)
	}
	if err != nil {
		return raw{}, err
	}
	return raw{samples: s, rate: rate, channels: channels}, nil
}

// g711 expands A-law or µ-law bytes.
func g711(b []byte, expand func(byte) int16) []float32 {
	out := make([]float32, len(b))
	for i, v := range b {
		out[i] = float32(expand(v)) / 32768
	}
	return out
}

// alaw expands one G.711 A-law byte to 16-bit linear PCM.
func alaw(v byte) int16 {
	v ^= 0x55
	t := int16(v&0x0F) << 4
	seg := (v & 0x70) >> 4
	switch seg {
	case 0:
		t += 8
	case 1:
		t += 0x108
	default:
		t += 0x108
		t <<= seg - 1
	}
	if v&0x80 != 0 {
		return t
	}
	return -t
}

// ulaw expands one G.711 µ-law byte to 16-bit linear PCM.
func ulaw(v byte) int16 {
	v = ^v
	t := (int16(v&0x0F) << 3) + 0x84
	t <<= (v & 0x70) >> 4
	if v&0x80 != 0 {
		return 0x84 - t
	}
	return t - 0x84
}
