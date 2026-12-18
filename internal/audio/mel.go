package audio

import "math"

// SlaneyBank is transformers' mel_filter_bank with norm and mel_scale
// "slaney": triangular filters evenly spaced on the Slaney mel scale, each
// scaled to unit area.
func SlaneyBank(freqBins, mels int, fmin, fmax float64, rate int) [][]float64 {
	lo, hi := HzToMel(fmin), HzToMel(fmax)
	edges := make([]float64, mels+2)
	for i := range edges {
		edges[i] = MelToHz(lo + (hi-lo)*float64(i)/float64(mels+1))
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

// HzToMel is a frequency on the Slaney mel scale.
func HzToMel(f float64) float64 {
	if f < slaneyMinLogHz {
		return 3 * f / 200
	}
	return slaneyMinLogMel + math.Log(f/slaneyMinLogHz)*slaneyLogStep
}

// MelToHz is a Slaney mel back in hertz.
func MelToHz(m float64) float64 {
	if m < slaneyMinLogMel {
		return 200 * m / 3
	}
	return slaneyMinLogHz * math.Exp((m-slaneyMinLogMel)/slaneyLogStep)
}
