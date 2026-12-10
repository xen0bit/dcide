package asr

import (
	"math"
	"math/cmplx"
	"math/rand/v2"
	"sync"

	"github.com/xen0bit/dcide/internal/audio"
)

// The log-mel front end, as transformers' CohereAsrFeatureExtractor computes
// it (NeMo's): preemphasis, a centred STFT with a symmetric Hann window,
// the power spectrum through 128 Slaney mel filters, its log, and each mel
// bin normalised to zero mean and unit variance over the clip.
const (
	melBins     = 128
	nFFT        = 512
	winLength   = 400
	hopLength   = 160
	preemphasis = 0.97
	logGuard    = 1.0 / (1 << 24) // 2^-24
	normEpsilon = 1e-5
	// dither is the Gaussian noise added to the sound first, as the
	// extractor does by default. Without it digital silence has no
	// spectrum at all, every feature normalises to exactly zero, and the
	// model, which never heard that, makes words up.
	dither = 1e-5
)

var (
	melOnce   sync.Once
	melBank   [][]float64 // [melBins][nFFT/2+1]
	melWindow []float64   // [nFFT]: the Hann window, centred, zero beyond winLength
)

func melSetup() {
	melOnce.Do(func() {
		melWindow = make([]float64, nFFT)
		off := (nFFT - winLength) / 2
		for n := range winLength {
			melWindow[off+n] = 0.5 - 0.5*math.Cos(2*math.Pi*float64(n)/float64(winLength-1))
		}
		melBank = slaneyBank(nFFT/2+1, melBins, 0, audio.Rate/2, audio.Rate)
	})
}

// melFrames is how many feature frames n samples give.
func melFrames(n int) int { return n / hopLength }

// logMel is the normalised log-mel features of s, [frames][melBins] flat,
// and the number of frames. Noise of standard deviation dither is added
// first, seeded by the length as the extractor seeds it, so a sound always
// gives the same features (though not the extractor's own: its noise is
// torch's).
func logMel(s []float32, dither float64) ([]float32, int) {
	melSetup()
	frames := melFrames(len(s))
	if frames <= 0 {
		return nil, 0
	}
	// preemphasis, then the zero padding torch.stft's center adds
	pad := nFFT / 2
	in := make([]float64, len(s))
	for i, v := range s {
		in[i] = float64(v)
	}
	if dither > 0 {
		r := rand.New(rand.NewPCG(uint64(len(s)), 0))
		for i := range in {
			in[i] += dither * r.NormFloat64()
		}
	}
	x := make([]float64, len(s)+2*pad)
	x[pad] = in[0]
	for i := 1; i < len(in); i++ {
		x[pad+i] = in[i] - preemphasis*in[i-1]
	}
	bins := nFFT/2 + 1
	out := make([]float64, frames*melBins)
	buf := make([]complex128, nFFT)
	power := make([]float64, bins)
	for t := range frames {
		at := t * hopLength
		for i := range nFFT {
			buf[i] = complex(x[at+i]*melWindow[i], 0)
		}
		fft(buf)
		for k := range bins {
			a := cmplx.Abs(buf[k])
			power[k] = a * a
		}
		row := out[t*melBins : (t+1)*melBins]
		for m, filt := range melBank {
			var v float64
			for k, w := range filt {
				v += w * power[k]
			}
			row[m] = math.Log(v + logGuard)
		}
	}
	feats := make([]float32, len(out))
	for m := range melBins {
		var sum float64
		for t := range frames {
			sum += out[t*melBins+m]
		}
		mean := sum / float64(frames)
		var sq float64
		for t := range frames {
			d := out[t*melBins+m] - mean
			sq += d * d
		}
		std := 0.0
		if frames > 1 {
			std = math.Sqrt(sq / float64(frames-1))
		}
		for t := range frames {
			feats[t*melBins+m] = float32((out[t*melBins+m] - mean) / (std + normEpsilon))
		}
	}
	return feats, frames
}

// fft transforms a in place; len(a) is a power of two.
func fft(a []complex128) {
	n := len(a)
	for i, j := 1, 0; i < n; i++ {
		bit := n >> 1
		for ; j&bit != 0; bit >>= 1 {
			j ^= bit
		}
		j ^= bit
		if i < j {
			a[i], a[j] = a[j], a[i]
		}
	}
	for size := 2; size <= n; size <<= 1 {
		w := cmplx.Exp(complex(0, -2*math.Pi/float64(size)))
		for start := 0; start < n; start += size {
			wk := complex(1, 0)
			for k := range size / 2 {
				u, v := a[start+k], a[start+k+size/2]*wk
				a[start+k], a[start+k+size/2] = u+v, u-v
				wk *= w
			}
		}
	}
}

// slaneyBank is transformers' mel_filter_bank with norm and mel_scale
// "slaney": triangular filters evenly spaced on the Slaney mel scale, each
// scaled to unit area.
func slaneyBank(freqBins, mels int, fmin, fmax float64, rate int) [][]float64 {
	lo, hi := hzToMel(fmin), hzToMel(fmax)
	edges := make([]float64, mels+2)
	for i := range edges {
		edges[i] = melToHz(lo + (hi-lo)*float64(i)/float64(mels+1))
	}
	fftFreqs := make([]float64, freqBins)
	for k := range fftFreqs {
		fftFreqs[k] = float64(rate) / 2 * float64(k) / float64(freqBins-1)
	}
	bank := make([][]float64, mels)
	for m := range mels {
		row := make([]float64, freqBins)
		enorm := 2 / (edges[m+2] - edges[m])
		for k, f := range fftFreqs {
			down := (f - edges[m]) / (edges[m+1] - edges[m])
			up := (edges[m+2] - f) / (edges[m+2] - edges[m+1])
			row[k] = float64(float32(max(0, min(down, up)) * enorm))
		}
		bank[m] = row
	}
	return bank
}

const (
	slaneyMinLogHz  = 1000.0
	slaneyMinLogMel = 15.0
)

var slaneyLogStep = 27.0 / math.Log(6.4)

func hzToMel(f float64) float64 {
	if f < slaneyMinLogHz {
		return 3 * f / 200
	}
	return slaneyMinLogMel + math.Log(f/slaneyMinLogHz)*slaneyLogStep
}

func melToHz(m float64) float64 {
	if m < slaneyMinLogMel {
		return 200 * m / 3
	}
	return slaneyMinLogHz * math.Exp((m-slaneyMinLogMel)/slaneyLogStep)
}
