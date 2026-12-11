package assets

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

// ASR is the speech-to-text model's files, resolved, on disk.
type ASR struct {
	Variant  string // its name in the lock, "" for a folder the user named
	Source   string // "dir", "cache", "download"
	Dir      string
	Revision string
}

// The speech model's files, as it runs them. Each graph's weights are in
// files beside it (the encoder's in two), which ONNX Runtime finds itself.
const (
	ASREncoder   = "onnx/encoder_model_q4.onnx"
	ASRDecoder   = "onnx/decoder_model_merged_q4.onnx"
	ASRTokenizer = "tokenizer.json"
)

// asrDirFiles are what a speech model folder the user names must hold. A
// graph's weights may run on into more files (the 2B encoder's do, into
// _data_1), which ONNX Runtime finds itself.
var asrDirFiles = []string{
	ASREncoder, ASREncoder + "_data",
	ASRDecoder, ASRDecoder + "_data", ASRTokenizer,
}

// Path is a file's path on disk.
func (a *ASR) Path(name string) string { return filepath.Join(a.Dir, filepath.FromSlash(name)) }

// ASROptions say which speech model to use and whether it may be fetched.
type ASROptions struct {
	Options
	Dir     string // a folder the user named: used as is
	Variant string // a variant's name in the lock; "": the default
	Fetch   bool   // download what is missing
}

// ASRVariants are the pinned speech models' names, the default first and
// the rest in order.
func ASRVariants() []string {
	l, err := Locked()
	if err != nil {
		return nil
	}
	out := []string{l.ASR.Default}
	var rest []string
	for name := range l.ASR.Variants {
		if name != l.ASR.Default {
			rest = append(rest, name)
		}
	}
	sort.Strings(rest)
	return append(out, rest...)
}

// ASRVariantOf is the named speech model ("" is the default) and its name.
func ASRVariantOf(name string) (string, ASRVariant, error) {
	l, err := Locked()
	if err != nil {
		return "", ASRVariant{}, err
	}
	if name == "" {
		name = l.ASR.Default
	}
	v, ok := l.ASR.Variants[name]
	if !ok {
		return "", ASRVariant{}, fmt.Errorf("speech model %q: want one of %s", name, strings.Join(ASRVariants(), ", "))
	}
	return name, v, nil
}

// ASRCacheDir is where a pinned speech model is kept.
func ASRCacheDir(o *Options, variant string) (string, error) {
	_, v, err := ASRVariantOf(variant)
	if err != nil {
		return "", err
	}
	return filepath.Join(o.Cache(), "models", safeName(v.Repo), v.Revision), nil
}

// ASRSize is the bytes a speech model downloads ("" is the default).
func ASRSize(variant string) int64 {
	_, v, err := ASRVariantOf(variant)
	if err != nil {
		return 0
	}
	return v.Size()
}

// ResolveASR finds the speech model: in a folder the user named, in the
// cache, or downloaded into it (when Fetch, and not Offline).
func ResolveASR(ctx context.Context, o ASROptions) (*ASR, error) {
	if o.Dir != "" {
		a := &ASR{Source: "dir", Dir: o.Dir, Revision: "local"}
		for _, f := range asrDirFiles {
			if _, err := os.Stat(a.Path(f)); err != nil {
				return nil, fmt.Errorf("speech model folder %s: %w", o.Dir, err)
			}
		}
		return a, nil
	}
	name, v, err := ASRVariantOf(o.Variant)
	if err != nil {
		return nil, err
	}
	dir, err := ASRCacheDir(&o.Options, name)
	if err != nil {
		return nil, err
	}
	a := &ASR{Variant: name, Source: "cache", Dir: dir, Revision: v.Revision}
	var missing []string
	for _, f := range v.Use {
		p := v.Files[f]
		if ok, _ := verified(a.Path(f), p.SHA256, p.Size); !ok {
			missing = append(missing, f)
		}
	}
	if len(missing) == 0 {
		return a, nil
	}
	if !o.Fetch {
		return nil, fmt.Errorf("the speech model %s is not in the cache (%s): %w", name, strings.Join(missing, ", "), ErrNotFetched)
	}
	header := http.Header{}
	if tok := os.Getenv("HF_TOKEN"); tok != "" {
		header.Set("Authorization", "Bearer "+tok)
	}
	for _, f := range missing {
		p := v.Files[f]
		url := fmt.Sprintf("%s/%s/resolve/%s/%s", HFEndpoint(), v.Repo, v.Revision, path.Clean(f))
		o.logf("downloading %s (%s)", f, HumanBytes(p.Size))
		if err := fetch(ctx, &o.Options, url, a.Path(f), p.SHA256, p.Size, header); err != nil {
			return nil, err
		}
	}
	a.Source = "download"
	return a, nil
}
