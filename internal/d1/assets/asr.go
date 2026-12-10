package assets

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"
)

// ASR is the speech-to-text model's files, resolved, on disk.
type ASR struct {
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

// asrDirFiles are what a speech model folder the user names must hold.
var asrDirFiles = []string{
	ASREncoder, ASREncoder + "_data", ASREncoder + "_data_1",
	ASRDecoder, ASRDecoder + "_data", ASRTokenizer,
}

// Path is a file's path on disk.
func (a *ASR) Path(name string) string { return filepath.Join(a.Dir, filepath.FromSlash(name)) }

// ASROptions say which speech model to use and whether it may be fetched.
type ASROptions struct {
	Options
	Dir   string // a folder the user named: used as is
	Fetch bool   // download what is missing
}

// ASRCacheDir is where the pinned speech model is kept.
func ASRCacheDir(o *Options) (string, error) {
	l, err := Locked()
	if err != nil {
		return "", err
	}
	return filepath.Join(o.Cache(), "models", safeName(l.ASR.Repo), l.ASR.Revision), nil
}

// ASRSize is the bytes the speech model downloads.
func ASRSize() int64 {
	l, err := Locked()
	if err != nil {
		return 0
	}
	var n int64
	for _, name := range l.ASR.Use {
		n += l.ASR.Files[name].Size
	}
	return n
}

// ResolveASR finds the speech model: in a folder the user named, in the
// cache, or downloaded into it (when Fetch, and not Offline).
func ResolveASR(ctx context.Context, o ASROptions) (*ASR, error) {
	l, err := Locked()
	if err != nil {
		return nil, err
	}
	if o.Dir != "" {
		a := &ASR{Source: "dir", Dir: o.Dir, Revision: "local"}
		for _, f := range asrDirFiles {
			if _, err := os.Stat(a.Path(f)); err != nil {
				return nil, fmt.Errorf("speech model folder %s: %w", o.Dir, err)
			}
		}
		return a, nil
	}
	dir, err := ASRCacheDir(&o.Options)
	if err != nil {
		return nil, err
	}
	a := &ASR{Source: "cache", Dir: dir, Revision: l.ASR.Revision}
	var missing []string
	for _, name := range l.ASR.Use {
		f := l.ASR.Files[name]
		if ok, _ := verified(a.Path(name), f.SHA256, f.Size); !ok {
			missing = append(missing, name)
		}
	}
	if len(missing) == 0 {
		return a, nil
	}
	if !o.Fetch {
		return nil, fmt.Errorf("the speech model is not in the cache (%s): %w", strings.Join(missing, ", "), ErrNotFetched)
	}
	header := http.Header{}
	if tok := os.Getenv("HF_TOKEN"); tok != "" {
		header.Set("Authorization", "Bearer "+tok)
	}
	for _, name := range missing {
		f := l.ASR.Files[name]
		url := fmt.Sprintf("%s/%s/resolve/%s/%s", HFEndpoint(), l.ASR.Repo, l.ASR.Revision, path.Clean(name))
		o.logf("downloading %s (%s)", name, HumanBytes(f.Size))
		if err := fetch(ctx, &o.Options, url, a.Path(name), f.SHA256, f.Size, header); err != nil {
			return nil, err
		}
	}
	a.Source = "download"
	return a, nil
}
