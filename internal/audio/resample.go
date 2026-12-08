package audio

import "math"

// Resample converts one channel of samples from rate from to rate to the
// way torchaudio's functional.resample does by default: a Hann-windowed
// sinc over six zero crossings, cut at 99% of the lower Nyquist, one
// filter for each output phase of the reduced ratio.
func Resample(s []float32, from, to int) []float32 {
	if from == to || len(s) == 0 {
		return s
	}
	g := gcd(from, to)
	orig, next := from/g, to/g
	const zeros, rolloff = 6.0, 0.99
	base := float64(min(orig, next)) * rolloff
	width := int(math.Ceil(zeros * float64(orig) / base))
	taps := 2*width + orig
	scale := base / float64(orig)

	// One filter a phase, kept only where its window is not zero.
	type filter struct {
		lo int
		k  []float32
	}
	filters := make([]filter, next)
	for j := range next {
		k := make([]float32, taps)
		lo, hi := taps, -1
		for i := range taps {
			t := (-float64(j)/float64(next) + float64(i-width)/float64(orig)) * base
			t = math.Max(-zeros, math.Min(zeros, t))
			w := math.Cos(t * math.Pi / zeros / 2)
			w *= w
			t *= math.Pi
			v := 1.0
			if t != 0 {
				v = math.Sin(t) / t
			}
			k[i] = float32(v * w * scale)
			if k[i] != 0 {
				lo, hi = min(lo, i), max(hi, i)
			}
		}
		if hi < lo {
			lo, hi = 0, 0
		}
		filters[j] = filter{lo: lo, k: k[lo : hi+1]}
	}

	// The input padded with width zeros before and width+orig after, read
	// with a stride of orig: output j+next*m is filter j at m*orig.
	n := (next*len(s) + orig - 1) / orig
	out := make([]float32, n)
	at := func(i int) float32 { // padded index
		i -= width
		if i < 0 || i >= len(s) {
			return 0
		}
		return s[i]
	}
	for o := range n {
		m, j := o/next, o%next
		f := filters[j]
		start := m*orig + f.lo
		var sum float32
		// The middle of the input needs no bounds checks.
		if start-width >= 0 && start-width+len(f.k) <= len(s) {
			seg := s[start-width : start-width+len(f.k)]
			for i, k := range f.k {
				sum += seg[i] * k
			}
		} else {
			for i, k := range f.k {
				sum += at(start+i) * k
			}
		}
		out[o] = sum
	}
	return out
}

func gcd(a, b int) int {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}
