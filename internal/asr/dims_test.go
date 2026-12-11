package asr

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDimsFrom(t *testing.T) {
	nano := `{"encoder_config": {"hidden_size": 768}, "decoder_config": {"num_hidden_layers": 4, "num_attention_heads": 8, "num_key_value_heads": 4, "head_dim": 128, "hidden_size": 1024}}`
	d, err := dimsFrom([]byte(nano))
	if err != nil || d != (dims{Layers: 4, KVHeads: 4, CrossHeads: 8, HeadDim: 128, Width: 1024}) {
		t.Errorf("nano: %+v, %v", d, err)
	}
	if d, err := dimsFrom([]byte(`{}`)); err != nil || d != defaultDims {
		t.Errorf("an empty config: %+v, %v", d, err)
	}
	if d, _ := dimsFrom([]byte(`{"decoder_config": {"num_attention_heads": 16, "hidden_size": 2048}}`)); d.HeadDim != 128 || d.Width != 2048 || d.CrossHeads != 16 {
		t.Errorf("head_dim from the width: %+v", d)
	}
	if _, err := dimsFrom([]byte(`{`)); err == nil {
		t.Error("a broken config read")
	}
	// A downloaded model's own config, when the test is pointed at one.
	if dir := os.Getenv("DCIDE_TEST_ASR_DIR"); dir != "" {
		raw, err := os.ReadFile(filepath.Join(dir, "config.json"))
		if err != nil {
			t.Fatal(err)
		}
		d, err := dimsFrom(raw)
		if err != nil || d.Layers < 1 || d.Width != 1024 {
			t.Errorf("%s: %+v, %v", dir, d, err)
		}
		t.Logf("%s: %+v", dir, d)
	}
}
