package audio

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
)

// decodeAIFF reads an AIFF or AIFF-C file: big-endian integer PCM, or in
// AIFF-C little-endian ("sowt"), float ("fl32", "fl64"), A-law or µ-law.
func decodeAIFF(data []byte) (raw, error) {
	if len(data) < 12 {
		return raw{}, errors.New("the AIFF file is truncated")
	}
	aifc := string(data[8:12]) == "AIFC"
	var (
		channels, bits int
		rate           float64
		comp           = "NONE"
		ssnd           []byte
		haveComm       bool
	)
	for off := 12; off+8 <= len(data); {
		id := string(data[off : off+4])
		size := int(binary.BigEndian.Uint32(data[off+4:]))
		body := off + 8
		end := body + size
		if end > len(data) || end < body {
			if id != "SSND" {
				return raw{}, fmt.Errorf("the AIFF file's %q chunk is truncated", id)
			}
			end = len(data)
		}
		switch id {
		case "COMM":
			if size < 18 {
				return raw{}, errors.New("the AIFF file's COMM chunk is too short")
			}
			c := data[body:end]
			channels = int(binary.BigEndian.Uint16(c))
			bits = int(binary.BigEndian.Uint16(c[6:]))
			rate = extended(c[8:18])
			if aifc && len(c) >= 22 {
				comp = string(c[18:22])
			}
			haveComm = true
		case "SSND":
			if end-body < 8 {
				return raw{}, errors.New("the AIFF file's SSND chunk is too short")
			}
			skip := int(binary.BigEndian.Uint32(data[body:]))
			start := body + 8 + skip
			if start > end {
				return raw{}, errors.New("the AIFF file's SSND offset is past its data")
			}
			ssnd = data[start:end]
		}
		off = end
		if size%2 == 1 {
			off++
		}
	}
	if !haveComm {
		return raw{}, errors.New("the AIFF file has no COMM chunk")
	}
	if ssnd == nil {
		return raw{}, errors.New("the AIFF file has no sound data")
	}
	if channels == 0 || rate <= 0 {
		return raw{}, errors.New("the AIFF file has no channels or sample rate")
	}
	// Integer samples are stored in whole bytes, left-justified.
	whole := (bits + 7) / 8 * 8
	var (
		s   []float32
		err error
	)
	switch comp {
	case "NONE", "twos":
		s, err = pcmSamples(ssnd, whole, true, false)
	case "sowt":
		if whole == 8 {
			s, err = pcmSamples(ssnd, 8, true, false) // 8-bit is signed either way
		} else {
			s, err = pcmSamples(ssnd, whole, false, false)
		}
	case "fl32", "FL32":
		s, err = pcmSamples(ssnd, 32, true, true)
	case "fl64", "FL64":
		s, err = pcmSamples(ssnd, 64, true, true)
	case "alaw", "ALAW":
		s = g711(ssnd, alaw)
	case "ulaw", "ULAW":
		s = g711(ssnd, ulaw)
	default:
		return raw{}, fmt.Errorf("AIFF-C compression %q is not read; %s", lower(comp), convert)
	}
	if err != nil {
		return raw{}, err
	}
	return raw{samples: s, rate: int(math.Round(rate)), channels: channels}, nil
}

// extended reads an 80-bit IEEE 754 extended float, as AIFF stores its
// sample rate.
func extended(b []byte) float64 {
	exp := int(binary.BigEndian.Uint16(b)&0x7FFF) - 16383
	mant := binary.BigEndian.Uint64(b[2:])
	v := float64(mant) * math.Pow(2, float64(exp-63))
	if b[0]&0x80 != 0 {
		v = -v
	}
	return v
}
