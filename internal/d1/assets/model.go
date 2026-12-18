package assets

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// Model is a decision model's files, resolved, on disk.
type Model struct {
	Name     string // the variant's name in the lock
	Source   string // "dir", "cache", "download"
	Dir      string // the folder holding the files, when they are on disk
	Revision string
	Variant  string // "q4" (CPU) or "q4f16" (CUDA)
	Pin      DecisionVariant
	// Files holds small files already read, by name.
	Files map[string][]byte
}

// Decoder is the decoder graph the variant runs.
func (m *Model) Decoder() string {
	if m.Variant == "q4f16" && m.Pin.Graphs.DecoderGPU != "" {
		return m.Pin.Graphs.DecoderGPU
	}
	return m.Pin.Graphs.Decoder
}

// Vision is the vision encoder's graph, "" when the model has none. d1's
// q8 one has no GroupQueryAttention, so it runs on CUDA as it is.
func (m *Model) Vision() string { return m.Pin.Graphs.Vision }

// Audio is the audio encoder's graph, "" when the model has none.
func (m *Model) Audio() string { return m.Pin.Graphs.Audio }

// Embed is the token embedding's graph, "" when the decoder embeds itself.
func (m *Model) Embed() string { return m.Pin.Graphs.Embed }

// Path is a file's path on disk.
func (m *Model) Path(name string) string {
	if m.Dir == "" {
		return ""
	}
	return filepath.Join(m.Dir, filepath.FromSlash(name))
}

// Bytes reads a small file: tokenizer.json, calibration.json, config.json.
func (m *Model) Bytes(name string) ([]byte, error) {
	if b, ok := m.Files[name]; ok {
		return b, nil
	}
	return os.ReadFile(m.Path(name))
}

// ModelOptions say which model to use and whether it may be fetched.
type ModelOptions struct {
	Options
	Name  string // a decision model's name in the lock; "": the default
	Dir   string // a folder the user named: used as is, read as Name's layout
	GPU   bool   // the GPU decoder, for CUDA
	Fetch bool   // download what is missing
}

// HFEndpoint is Hugging Face, or HF_ENDPOINT.
func HFEndpoint() string {
	if e := os.Getenv("HF_ENDPOINT"); e != "" {
		return strings.TrimRight(e, "/")
	}
	return "https://huggingface.co"
}

// ModelCacheDir is where the default decision model is kept.
func ModelCacheDir(o *Options) (string, error) { return DecisionCacheDir(o, "") }

// wanted lists the files a variant needs: on CUDA, its GPU files in place of
// the CPU decoder's.
func wanted(v DecisionVariant, gpu bool) []string {
	if !gpu || len(v.GPU) == 0 {
		return v.CPU
	}
	cpuDecoder := v.Graphs.Decoder
	var out []string
	for _, f := range v.CPU {
		if f != cpuDecoder && !strings.HasPrefix(f, cpuDecoder+"_data") && !strings.HasPrefix(f, cpuDecoder+".data") {
			out = append(out, f)
		}
	}
	return append(out, v.GPU...)
}

// ResolveModel finds a decision model.
func ResolveModel(ctx context.Context, o ModelOptions) (*Model, error) {
	if o.Name == "" {
		o.Name = o.Model
	}
	name, v, err := DecisionVariantOf(o.Name)
	if err != nil {
		return nil, err
	}
	variant := "q4"
	if o.GPU && len(v.GPU) > 0 {
		variant = "q4f16"
	}
	if o.Dir != "" {
		m := &Model{Name: name, Source: "dir", Dir: o.Dir, Revision: "local", Variant: variant, Pin: v, Files: map[string][]byte{}}
		for _, f := range []string{m.Decoder(), m.Vision(), m.Audio(), "tokenizer.json"} {
			if f == "" {
				continue
			}
			if _, err := os.Stat(m.Path(f)); err != nil {
				return nil, fmt.Errorf("model folder %s: %w", o.Dir, err)
			}
		}
		return m, nil
	}
	dir, err := DecisionCacheDir(&o.Options, name)
	if err != nil {
		return nil, err
	}
	m := &Model{Name: name, Source: "cache", Dir: dir, Revision: v.Revision, Variant: variant, Pin: v, Files: map[string][]byte{}}
	files := wanted(v, variant == "q4f16")
	var missing []string
	for _, f := range files {
		p := v.Files[f]
		if ok, _ := verified(m.Path(f), p.SHA256, p.Size); !ok {
			missing = append(missing, f)
		}
	}
	if len(missing) == 0 {
		return m, nil
	}
	if lo := o.legacy(); lo != nil {
		if ld, err := DecisionCacheDir(lo, name); err == nil && !slices.ContainsFunc(files, func(f string) bool {
			p := v.Files[f]
			ok, _ := verified(filepath.Join(ld, filepath.FromSlash(f)), p.SHA256, p.Size)
			return !ok
		}) {
			return &Model{Name: name, Source: "pwrq-cache", Dir: ld, Revision: v.Revision, Variant: variant, Pin: v, Files: map[string][]byte{}}, nil
		}
	}
	if !o.Fetch {
		return nil, fmt.Errorf("%s is not in the cache (%s): %w", name, strings.Join(missing, ", "), ErrNotFetched)
	}
	header := http.Header{}
	if tok := os.Getenv("HF_TOKEN"); tok != "" {
		header.Set("Authorization", "Bearer "+tok)
	}
	for _, f := range missing {
		p := v.Files[f]
		url := fmt.Sprintf("%s/%s/resolve/%s/%s", HFEndpoint(), v.Repo, v.Revision, path.Clean(f))
		o.logf("downloading %s (%s)", f, HumanBytes(p.Size))
		if err := fetch(ctx, &o.Options, url, m.Path(f), p.SHA256, p.Size, header); err != nil {
			return nil, err
		}
	}
	m.Source = "download"
	return m, nil
}
