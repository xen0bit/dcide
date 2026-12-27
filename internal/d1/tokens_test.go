package d1

import (
	"testing"

	"github.com/xen0bit/dcide/internal/d1/assets"
)

// TestVariantTokens: what assets says a model reads is what is enforced here.
func TestVariantTokens(t *testing.T) {
	want := map[string]int{
		assets.FamilyD1: MaxRowTokens, assets.FamilyVLX: MaxRowTokens, assets.FamilyGLiNER: MaxRowTokens,
		assets.FamilyJulia: juliaMaxLength, assets.FamilyKev: kevMaxTokens,
		assets.FamilyOmni: omniMaxLength, assets.FamilyClef: clefMaxTokens,
	}
	for _, name := range assets.DecisionVariants() {
		_, v, err := assets.DecisionVariantOf(name)
		if err != nil {
			t.Fatal(err)
		}
		reads := want[v.Family]
		if v.MaxTokens > 0 { // its own files' number, as clef-2's decision.json
			reads = v.MaxTokens
		}
		if n := assets.TokensOf(name); n == 0 || n != reads {
			t.Errorf("%s: %d tokens, and it reads %d", name, n, reads)
		}
	}
	if assets.TokensOf("someone-elses") != 0 {
		t.Error("a model not in the lock has a limit")
	}
}

// TestMaxTokensByDevice: a GPU is given shorter rows of the d1 family than
// the CPU, and --max-tokens only lowers either.
func TestMaxTokensByDevice(t *testing.T) {
	for _, tc := range []struct {
		family, device string
		set, want      int
	}{
		{assets.FamilyD1, CPU, 0, MaxRowTokens}, {assets.FamilyD1, GPU, 0, d1GPUTokens}, {assets.FamilyD1, WebGPU, 0, d1GPUTokens},
		{assets.FamilyD1, GPU, 60000, d1GPUTokens}, {assets.FamilyD1, GPU, 5000, 5000}, {assets.FamilyD1, CPU, 60000, 60000},
		{assets.FamilyVLX, GPU, 0, MaxRowTokens},
	} {
		m := &Model{info: Info{Family: tc.family, Device: tc.device}}
		m.SetMaxTokens(tc.set)
		if n := m.MaxTokens(); n != tc.want {
			t.Errorf("%+v: %d", tc, n)
		}
	}
}
