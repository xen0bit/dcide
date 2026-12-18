package d1

import (
	"context"
	"fmt"
	"math"
	"strings"
	"sync"

	"github.com/xen0bit/dcide/internal/audio"
	"github.com/xen0bit/dcide/internal/d1/ort"
)

// The log-mel front end an omni model's audio encoder reads, as
// transformers' Lfm3OmniFeatureExtractor computes it: the clip right-padded
// to whole hops, an STFT with no centring and a periodic Hann window of 400
// samples, the power spectrum through 128 Slaney mel filters, log10 floored
// at -12, then shifted and scaled by 4. Every 8 frames (80 ms) become one
// audio token.
const (
	omniRate       = audio.Rate
	omniMelBins    = 128
	omniFFT        = 400
	omniHop        = 160
	omniLogFloor   = -12.0
	omniNormOffset = 4.0
	omniNormDiv    = 4.0
	omniStride     = 8
	// MaxSoundSeconds bounds a clip an omni model hears: at 12.5 tokens a
	// second, ten minutes is 7500 tokens of a row's budget.
	MaxSoundSeconds = 600
)

var (
	omniOnce   sync.Once
	omniBank   [][]float64 // [mel][bin]
	omniWindow []float64
	omniCos    []float64 // [bin*omniFFT + n]
	omniSin    []float64
)

func omniSetup() {
	omniOnce.Do(func() {
		bins := omniFFT/2 + 1
		omniBank = audio.SlaneyBank(bins, omniMelBins, 0, omniRate/2, omniRate)
		omniWindow = make([]float64, omniFFT)
		for n := range omniFFT { // torch.hann_window: periodic
			omniWindow[n] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(n)/omniFFT)
		}
		omniCos = make([]float64, bins*omniFFT)
		omniSin = make([]float64, bins*omniFFT)
		for k := range bins {
			for n := range omniFFT {
				a := 2 * math.Pi * float64(k*n%omniFFT) / omniFFT
				omniCos[k*omniFFT+n], omniSin[k*omniFFT+n] = math.Cos(a), math.Sin(a)
			}
		}
	})
}

// omniPadded is the samples n are padded to: at least one window, then
// whole hops.
func omniPadded(n int) int {
	if n < omniFFT {
		return omniFFT
	}
	return n + (omniHop-(n-omniFFT)%omniHop)%omniHop
}

// omniFrames is how many feature frames n samples give.
func omniFrames(n int) int { return 1 + (omniPadded(n)-omniFFT)/omniHop }

// omniTokens is how many audio tokens frames give.
func omniTokens(frames int) int { return (frames + omniStride - 1) / omniStride }

// omniLogMel is the clip's features, [omniMelBins][frames] flat, and the
// number of frames.
func omniLogMel(s []float32) ([]float32, int) {
	omniSetup()
	frames := omniFrames(len(s))
	x := make([]float64, omniPadded(len(s)))
	for i, v := range s {
		x[i] = float64(v)
	}
	bins := omniFFT/2 + 1
	out := make([]float32, omniMelBins*frames)
	frame := make([]float64, omniFFT)
	power := make([]float64, bins)
	for t := range frames {
		at := t * omniHop
		for n := range omniFFT {
			frame[n] = x[at+n] * omniWindow[n]
		}
		for k := range bins {
			var re, im float64
			c, sn := omniCos[k*omniFFT:(k+1)*omniFFT], omniSin[k*omniFFT:(k+1)*omniFFT]
			for n, v := range frame {
				re += v * c[n]
				im -= v * sn[n]
			}
			power[k] = re*re + im*im
		}
		for m, filt := range omniBank {
			var v float64
			for k, w := range filt {
				v += w * power[k]
			}
			l := omniLogFloor
			if v > 0 {
				l = max(math.Log10(v), omniLogFloor)
			}
			out[m*frames+t] = float32((l + omniNormOffset) / omniNormDiv)
		}
	}
	return out, frames
}

// hear runs the audio encoder over a clip: its features and the markup that
// stands for them, one audio token per 80 ms between the span tokens.
func (m *Model) hear(ctx context.Context, s []float32) ([]float32, string, error) {
	if len(s) == 0 {
		return nil, "", fmt.Errorf("the sound is empty")
	}
	if secs := float64(len(s)) / omniRate; secs > MaxSoundSeconds {
		return nil, "", fmt.Errorf("the sound is %.0f s; %s hears at most %d s at once (cut it with --start and --end)", secs, m.info.Model, MaxSoundSeconds)
	}
	feats, frames := omniLogMel(s)
	out, err := m.aud.Run(ctx, map[string]ort.Tensor{
		"input_features": ort.F32Tensor(feats, 1, omniMelBins, int64(frames)),
	}, []string{"audio_features"})
	if err != nil {
		return nil, "", m.outOfMemory(fmt.Errorf("audio encoder: %w", err), omniTokens(frames), "sound")
	}
	f := out["audio_features"]
	want := omniTokens(frames)
	if len(f.Shape) != 2 || f.Shape[0] != int64(want) || f.Shape[1] != hiddenSize {
		return nil, "", fmt.Errorf("audio encoder returned %v for %d frames, want [%d %d]", f.Shape, frames, want, hiddenSize)
	}
	return f.F32, "<|vision_start|>" + strings.Repeat(audioToken, want) + "<|vision_end|>", nil
}

const audioToken = "<|audio|>"
