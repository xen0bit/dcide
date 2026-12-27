package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"

	"github.com/xen0bit/dcide/internal/d1/assets"
)

// The pins `lock` writes. Change these, run `make d1.lock`, and commit the
// lock: every build and every download then agrees on the same bytes.
const (
	ortVersion = "1.32.0"
	// webgpuVersion is onnxruntime-ep-webgpu's: the WebGPU execution provider
	// as a plugin, loaded into the CPU build above (1.24.4 or newer). It took
	// over from onnxruntime-webgpu, a whole build, whose last is 1.27.0.
	webgpuVersion = "0.6.0"
	// The CPython tag of the wheels the runtime is taken from. Only the shared
	// library inside is used; the tag just picks one of the identical copies.
	pyTag = "cp312"
)

// decisionDefault is the decision model used unless another is chosen.
const decisionDefault = "d1-2B"

// d1Common are the small files every d1-family repo carries.
var d1Common = []string{"tokenizer.json", "calibration.json", "config.json", "processor_config.json", "LICENSE"}

// decisionVariants are the decision models questions may be asked of. cpu
// is what a CPU run needs; gpu is fetched only for CUDA, in place of the
// CPU decoder.
var decisionVariants = map[string]assets.DecisionVariant{
	// d1-2B (LFM3-VL, lfm1.0) as LiquidAI exports it.
	"d1-2B": {
		Label: "d1-2B: LiquidAI, 2B, text, pictures and video (the default)", Family: assets.FamilyD1,
		Repo: "LiquidAI/d1-2B-ONNX", Revision: "2fd61486312020c30a1e3aa5aa677424672b2b37", License: "lfm1.0",
		Modalities: []string{assets.Text, assets.Image, assets.Video},
		Graphs:     assets.Graphs{Decoder: "onnx/decoder_q4.onnx", DecoderGPU: "onnx/decoder_q4f16.onnx", Vision: "onnx/vision_encoder_q8.onnx"},
		CPU: append([]string{
			"onnx/decoder_q4.onnx", "onnx/decoder_q4.onnx_data",
			"onnx/vision_encoder_q8.onnx", "onnx/vision_encoder_q8.onnx_data",
		}, d1Common...),
		GPU: []string{"onnx/decoder_q4f16.onnx", "onnx/decoder_q4f16.onnx_data"},
	},
	// d1-Omni-2B (LFM3-Omni, lfm1.0) as LiquidAI exports it: d1-2B's decoder
	// inputs plus audio_features, and an audio encoder over 16 kHz log-mel.
	"d1-omni-2B": {
		Label: "d1-Omni-2B: LiquidAI, 2B, text, pictures, video and sound heard directly", Family: assets.FamilyD1,
		Repo: "LiquidAI/d1-Omni-2B-ONNX", Revision: "1b702520237e41b5e9d8bbbb128c84e5becd0b19", License: "lfm1.0",
		Modalities: []string{assets.Text, assets.Image, assets.Video, assets.Audio},
		Graphs: assets.Graphs{
			Decoder: "onnx/decoder_q4.onnx", DecoderGPU: "onnx/decoder_q4f16.onnx",
			Vision: "onnx/vision_encoder_q8.onnx", Audio: "onnx/audio_encoder.onnx",
		},
		CPU: append([]string{
			"onnx/decoder_q4.onnx", "onnx/decoder_q4.onnx_data",
			"onnx/vision_encoder_q8.onnx", "onnx/vision_encoder_q8.onnx_data",
			"onnx/audio_encoder.onnx", "onnx/audio_encoder.onnx_data",
		}, d1Common...),
		GPU: []string{"onnx/decoder_q4f16.onnx", "onnx/decoder_q4f16.onnx_data"},
	},
	// d1-omni-600M (lfm1.0) as onnx-community exports it: a bidirectional
	// LFM2.5 encoder that scores each option's <|mask|>, after a prefix of
	// picture (LFM2-VL tiles through SigLIP2) or sound (raw 16 kHz samples)
	// embeddings. Its 8-bit decision graph, fed by the fp16 token embedding,
	// which keeps to PyTorch's answers where the 8-bit one does not.
	"d1-omni-600M": {
		Label: "d1-omni-600M: LiquidAI, 0.6B, text, pictures and sound heard directly, quick (choice, score, noul)", Family: assets.FamilyOmni,
		Repo: "onnx-community/d1-omni-600M-ONNX", Revision: "4ebc1b97bf1477485371c79d1cf8d5e4e8eebfa0", License: "lfm1.0",
		Modalities: []string{assets.Text, assets.Image, assets.Audio}, Questions: []string{"noul", "choice", "score"},
		Graphs: assets.Graphs{
			Decoder: "onnx/decision_quantized.onnx", Embed: "onnx/embed_tokens_fp16.onnx",
			Vision: "onnx/vision_encoder_fp16.onnx", Audio: "onnx/audio_encoder_quantized.onnx",
		},
		CPU: []string{
			"onnx/decision_quantized.onnx", "onnx/decision_quantized.onnx_data",
			"onnx/embed_tokens_fp16.onnx", "onnx/embed_tokens_fp16.onnx_data",
			"onnx/vision_encoder_fp16.onnx", "onnx/vision_encoder_fp16.onnx_data",
			"onnx/audio_encoder_quantized.onnx", "onnx/audio_encoder_quantized.onnx_data",
			"tokenizer.json", "tokenizer_config.json", "config.json", "preprocessor_config.json", "LICENSE",
		},
	},
	// kev-0.6b and kev-4b (Apache-2.0), Jared Palmer's Qwen3 kev, as
	// onnx-community exports them: the block-causal mask derived in-graph
	// from the delimiters, a logit for every token read at each </opt>.
	// The q4 graphs; the q4f16 ones return float16.
	"kev-0.6b": {
		Label: "kev-0.6b: Jared Palmer, 0.6B, text only, quick (choice, score, noul)", Family: assets.FamilyKev,
		Repo: "onnx-community/kev-0.6b-ONNX", Revision: "5a827091b3d58fe4fdfc02a5a5b2ce364047d678", License: "apache-2.0",
		Modalities: []string{assets.Text}, Questions: []string{"noul", "choice", "score"},
		Graphs: assets.Graphs{Decoder: "onnx/model_q4.onnx", DecoderGPU: "onnx/model_q4f16.onnx"},
		CPU:    []string{"onnx/model_q4.onnx", "onnx/model_q4.onnx_data", "tokenizer.json", "tokenizer_config.json", "config.json"},
		GPU:    []string{"onnx/model_q4f16.onnx", "onnx/model_q4f16.onnx_data"},
	},
	// clef-flash (Apache-2.0): Cloudflare's 9B joint schema model, from
	// Ollaya's fp32 graph quantized to 4 and 8 bits and rewritten to read
	// pictures and video by internal/tools/quantize/export_clef_flash.py,
	// beside its own vision tower (export_qwen35_vision.py).
	"clef-flash": {
		Label: "clef-flash: Cloudflare, 9B, text, pictures and video, slow on a CPU (choice, score, noul)", Family: assets.FamilyClef,
		Repo: "billytesterman/clef-flash-dcide-ONNX", Revision: "0b954a00de375b18a933cb46ef6ebb1563d10a18", License: "apache-2.0",
		Modalities: []string{assets.Text, assets.Image, assets.Video}, Questions: []string{"noul", "choice", "score"},
		Graphs: assets.Graphs{Decoder: "onnx/model_q4.onnx", Vision: "onnx/vision_encoder_fp16.onnx"},
		CPU: []string{
			"onnx/model_q4.onnx", "onnx/model_q4.onnx_data",
			"onnx/vision_encoder_fp16.onnx", "onnx/vision_encoder_fp16.onnx_data",
			"tokenizer.json", "tokenizer_config.json", "decision.json", "calibration.json", "config.json", "LICENSE",
		},
	},
	// clef-2 (Apache-2.0): Cloudflare's joint schema head on Qwen4-35B-A3B,
	// written by internal/tools/quantize/export_clef2.py (its vision tower by
	// export_qwen35_vision.py). CUDA's graph computes in bf16 and reads the
	// CPU graph's weights too, so they are in both lists; the last _data_1 is
	// the n-gram table, read from disk on every backend.
	"clef-2": {
		Label: "clef-2: Cloudflare, 35B (3B active), text, pictures and video, needs 38 GB of memory (choice, score, noul)", Family: assets.FamilyClef,
		Repo: "billytesterman/clef-2-dcide-ONNX", Revision: "", License: "apache-2.0", // TODO: the revision, once uploaded (see quantize/CLEF2.md)
		Modalities: []string{assets.Text, assets.Image, assets.Video}, Questions: []string{"noul", "choice", "score"},
		MaxTokens: 8192,
		Graphs:    assets.Graphs{Decoder: "onnx/model_q4.onnx", DecoderGPU: "onnx/model_q4bf16.onnx", Vision: "onnx/vision_encoder_fp16.onnx"},
		CPU: []string{
			"onnx/model_q4.onnx", "onnx/model_q4.onnx_data", "onnx/model_q4.onnx_data_1",
			"onnx/vision_encoder_fp16.onnx", "onnx/vision_encoder_fp16.onnx_data",
			"tokenizer.json", "tokenizer_config.json", "decision.json", "calibration.json", "config.json", "LICENSE",
		},
		GPU: []string{
			"onnx/model_q4bf16.onnx", "onnx/model_q4bf16.onnx_data",
			"onnx/model_q4.onnx_data", "onnx/model_q4.onnx_data_1",
		},
	},
	// VLX-Decide-1.0-2B (OmAI Model License v1.0: commercial use only below
	// US$10M annual revenue): its text path, exported from onnx-community's
	// Qwen3.5-2B graph with noncausal attention and VLX's readouts by
	// internal/tools/quantize/export_vlx_decide.py.
	"vlx-decide-2b": {
		Label:  "VLX-Decide-1.0-2B: OmAI, 2B, pictures and video (choice, score, noul; commercial use under US$10M revenue)",
		Family: assets.FamilyVLX,
		Repo:   "billytesterman/VLX-Decide-1.0-2B-dcide-ONNX", Revision: "3b5de8af851d70554e63630fc447df502260b079",
		License:    "other (OmAI Model License v1.0)",
		Modalities: []string{assets.Text, assets.Image, assets.Video}, Questions: []string{"noul", "choice", "score"},
		Graphs: assets.Graphs{Decoder: "onnx/model_q4.onnx", Vision: "onnx/vision_encoder_fp16.onnx"},
		CPU: []string{
			"onnx/model_q4.onnx", "onnx/model_q4.onnx_data",
			"onnx/vision_encoder_fp16.onnx", "onnx/vision_encoder_fp16.onnx_data",
			"tokenizer.json", "tokenizer_config.json", "decision_config.json", "config.json", "LICENSE", "NOTICE",
		},
	},
	"kev-4b": {
		Label: "kev-4b: Jared Palmer, 4B, text only (choice, score, noul)", Family: assets.FamilyKev,
		Repo: "onnx-community/kev-4b-ONNX", Revision: "195bdf73096df2bca7150223c9279af7893163c4", License: "apache-2.0",
		Modalities: []string{assets.Text}, Questions: []string{"noul", "choice", "score"},
		Graphs: assets.Graphs{Decoder: "onnx/model_q4.onnx", DecoderGPU: "onnx/model_q4f16.onnx"},
		CPU: []string{
			"onnx/model_q4.onnx", "onnx/model_q4.onnx_data", "onnx/model_q4.onnx_data_1", "onnx/model_q4.onnx_data_2",
			"tokenizer.json", "tokenizer_config.json", "config.json",
		},
		GPU: []string{
			"onnx/model_q4f16.onnx", "onnx/model_q4f16.onnx_data", "onnx/model_q4f16.onnx_data_1", "onnx/model_q4f16.onnx_data_2",
		},
	},
	// Julia-1 (Apache-2.0) as SupersonicLabs exports it: an mmBERT encoder
	// that scores each option's <mask> marker, one question a pass.
	"julia-1": {
		Label: "Julia-1: Supersonic Labs, 150M, text only, quick (choice, score, noul)", Family: assets.FamilyJulia,
		Repo: "SupersonicLabs/Julia-1-ONNX", Revision: "82a2fadf8fccfccdc5fd4e1009ba8f1a265eb7a8", License: "apache-2.0",
		Modalities: []string{assets.Text}, Questions: []string{"noul", "choice", "score"},
		Graphs: assets.Graphs{Decoder: "model.onnx"},
		CPU:    []string{"model.onnx", "model.onnx.data", "tokenizer.json", "tokenizer_config.json"},
	},
	// GLiNER2.5-Decide (Apache-2.0) as onnx-community exports it: a
	// DeBERTa-v3-large encoder over gliner2's classification schemas. Its
	// fp16 graph, which keeps to PyTorch's answers; the q4 ones flip close
	// calls.
	"gliner2.5-decide": {
		Label: "GLiNER2.5-Decide: fastino, 0.4B, text only, quick (choice, score, noul)", Family: assets.FamilyGLiNER,
		Repo: "onnx-community/GLiNER2.5-Decide-ONNX", Revision: "18271032588167fe9a3fbb8c5a4900b1231f8119", License: "apache-2.0",
		Modalities: []string{assets.Text}, Questions: []string{"noul", "choice", "score"},
		Graphs: assets.Graphs{Decoder: "onnx/model_fp16.onnx"},
		CPU:    []string{"onnx/model_fp16.onnx", "onnx/model_fp16.onnx_data", "tokenizer.json", "config.json", "tokenizer_config.json"},
	},
	// d1-3B (LFM2.5-VL, lfm1.0), exported to d1-2B's decoder contract by
	// internal/tools/quantize/export_d1_3b.py: pictures as LFM2-VL tiles
	// (d1_vision in its config.json), no video, no calibration release.
	"d1-3B": {
		Label: "d1-3B: LiquidAI, 3B, text and pictures (the previous generation)", Family: assets.FamilyD1,
		Repo: "billytesterman/d1-3B-dcide-ONNX", Revision: "f1aa15e1b4559e5f2d04fd385b5ce264349a9887", License: "lfm1.0",
		Modalities: []string{assets.Text, assets.Image},
		Questions:  []string{"noul", "choice", "score"},
		Graphs:     assets.Graphs{Decoder: "onnx/decoder_q4.onnx", DecoderGPU: "onnx/decoder_q4f16.onnx", Vision: "onnx/vision_encoder_q8.onnx"},
		CPU: []string{
			"onnx/decoder_q4.onnx", "onnx/decoder_q4.onnx_data",
			"onnx/vision_encoder_q8.onnx", "onnx/vision_encoder_q8.onnx_data",
			"tokenizer.json", "config.json", "processor_config.json", "LICENSE",
		},
		GPU: []string{"onnx/decoder_q4f16.onnx", "onnx/decoder_q4f16.onnx_data"},
	},
}

// asrDefault is the speech model used unless another is chosen.
const asrDefault = "cohere-transcribe-2"

// asrVariants are the speech-to-text models sound may be transcribed with:
// the q4 encoder and cached decoder of each, and the tokenizer and
// configuration they are read with.
var asrVariants = map[string]struct {
	label, repo, revision string
	files                 []string
}{
	// Cohere Transcribe 2 (2B, Apache-2.0) as onnx-community exports it.
	"cohere-transcribe-2": {
		"Cohere Transcribe 2: 2B, the most accurate", "onnx-community/cohere-transcribe-2.0-ONNX", "03597dd031704c6ca168d70cfe7026176dd952b5",
		[]string{
			"onnx/encoder_model_q4.onnx", "onnx/encoder_model_q4.onnx_data", "onnx/encoder_model_q4.onnx_data_1",
			"onnx/decoder_model_merged_q4.onnx", "onnx/decoder_model_merged_q4.onnx_data",
			"tokenizer.json", "config.json", "preprocessor_config.json",
		},
	},
	// Cohere Transcribe 2.0 Nano (450M, Apache-2.0), exported to the same
	// layout by internal/tools/quantize/export_cohere_asr.py.
	"cohere-transcribe-2-nano": {
		"Cohere Transcribe 2.0 Nano: 450M, a quarter of the download, about 3x faster on a CPU", "billytesterman/cohere-transcribe-2.0-nano-ONNX", "0eba965166f24d2c607570603ec8fcfca696bab3",
		[]string{
			"onnx/encoder_model_q4.onnx", "onnx/encoder_model_q4.onnx_data",
			"onnx/decoder_model_merged_q4.onnx", "onnx/decoder_model_merged_q4.onnx_data",
			"tokenizer.json", "config.json", "preprocessor_config.json",
		},
	},
}

// wheelPlatforms maps a Go platform to the PyPI wheel platform tag that
// carries ONNX Runtime's shared library, and the library's path inside.
var wheelPlatforms = map[string]struct{ tag, lib string }{
	"linux/amd64":   {"manylinux_2_28_x86_64", "onnxruntime/capi/libonnxruntime.so." + ortVersion},
	"linux/arm64":   {"manylinux_2_28_aarch64", "onnxruntime/capi/libonnxruntime.so." + ortVersion},
	"darwin/arm64":  {"macosx_14_0_arm64", "onnxruntime/capi/libonnxruntime." + ortVersion + ".dylib"},
	"windows/amd64": {"win_amd64", "onnxruntime/capi/onnxruntime.dll"},
	"windows/arm64": {"win_arm64", "onnxruntime/capi/onnxruntime.dll"},
}

// gpuPlatforms are those onnxruntime-gpu ships for.
var gpuPlatforms = map[string]struct{ tag, lib string }{
	"linux/amd64":   {"manylinux_2_28_x86_64", "onnxruntime/capi/libonnxruntime.so." + ortVersion},
	"windows/amd64": {"win_amd64", "onnxruntime/capi/onnxruntime.dll"},
}

// webgpuPlatforms are those onnxruntime-ep-webgpu ships for. Its library has
// Dawn linked in; on Windows Dawn loads the DirectX shader compiler and a
// Direct3D 12 runtime, which the wheel carries beside it (see assets'
// companions).
var webgpuPlatforms = map[string]struct{ tag, lib string }{
	"linux/amd64":   {"manylinux_2_28_x86_64", "onnxruntime_ep_webgpu/libonnxruntime_providers_webgpu.so"},
	"linux/arm64":   {"manylinux_2_28_aarch64", "onnxruntime_ep_webgpu/libonnxruntime_providers_webgpu.so"},
	"darwin/arm64":  {"macosx_14_0_universal2", "onnxruntime_ep_webgpu/libonnxruntime_providers_webgpu.dylib"},
	"windows/amd64": {"win_amd64", "onnxruntime_ep_webgpu/onnxruntime_providers_webgpu.dll"},
	"windows/arm64": {"win_arm64", "onnxruntime_ep_webgpu/onnxruntime_providers_webgpu.dll"},
}

// cudaWheels are NVIDIA's CUDA 13 and cuDNN 9 libraries, the versions
// onnxruntime-gpu 1.30 was built against; 1.32 asks for the same majors.
var cudaWheels = []struct{ name, version string }{
	{"nvidia-cuda-runtime", "13.0.96"},
	{"nvidia-cublas", "13.1.1.3"},
	{"nvidia-curand", "10.4.0.35"},
	{"nvidia-cufft", "12.0.0.61"},
	{"nvidia-cudnn-cu13", "9.24.0.43"},
	{"nvidia-cuda-nvrtc", "13.0.88"},
}

var cudaTags = map[string][]string{
	"linux/amd64":   {"manylinux_2_27_x86_64", "manylinux2014_x86_64", "manylinux_2_17_x86_64", "manylinux_2_28_x86_64", "manylinux_2_12_x86_64"},
	"windows/amd64": {"win_amd64"},
}

type pypiRelease struct {
	URLs []struct {
		Filename string `json:"filename"`
		URL      string `json:"url"`
		Size     int64  `json:"size"`
		Digests  struct {
			SHA256 string `json:"sha256"`
		} `json:"digests"`
	} `json:"urls"`
}

func getJSON(ctx context.Context, u string, body io.Reader, into any) error {
	method := http.MethodGet
	if body != nil {
		method = http.MethodPost
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}
	if tok := os.Getenv("HF_TOKEN"); tok != "" && strings.Contains(u, "huggingface.co") {
		req.Header.Set("Authorization", "Bearer "+tok)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("%s: HTTP %d", u, resp.StatusCode)
	}
	return json.NewDecoder(resp.Body).Decode(into)
}

func pypi(ctx context.Context, name, version string) (pypiRelease, error) {
	var r pypiRelease
	err := getJSON(ctx, fmt.Sprintf("https://pypi.org/pypi/%s/%s/json", name, version), nil, &r)
	return r, err
}

func pickWheel(r pypiRelease, name string, tags []string, needPy bool) (assets.Wheel, bool) {
	for _, tag := range tags {
		for _, u := range r.URLs {
			if !strings.HasSuffix(u.Filename, ".whl") || !strings.Contains(u.Filename, tag) {
				continue
			}
			if needPy && !strings.Contains(u.Filename, "-"+pyTag+"-") {
				continue
			}
			return assets.Wheel{Name: name, File: u.Filename, URL: u.URL, SHA256: u.Digests.SHA256, Size: u.Size}, true
		}
	}
	return assets.Wheel{}, false
}

func lock(ctx context.Context, out string) error {
	l := assets.Lock{}
	l.Decision.Default, l.Decision.Variants = decisionDefault, map[string]assets.DecisionVariant{}
	for name, v := range decisionVariants {
		if v.Revision == "" { // not uploaded yet
			fmt.Fprintf(os.Stderr, "d1assets: %s has no revision: left out of the lock\n", name)
			continue
		}
		files, err := pinRepo(ctx, v.Repo, v.Revision, append(append([]string(nil), v.CPU...), v.GPU...))
		if err != nil {
			return err
		}
		v.Files = files
		l.Decision.Variants[name] = v
	}
	l.ASR.Default, l.ASR.Variants = asrDefault, map[string]assets.ASRVariant{}
	for name, v := range asrVariants {
		files, err := pinRepo(ctx, v.repo, v.revision, v.files)
		if err != nil {
			return err
		}
		l.ASR.Variants[name] = assets.ASRVariant{Label: v.label, Repo: v.repo, Revision: v.revision, Use: v.files, Files: files}
	}

	l.ONNXRuntime.Version = ortVersion
	l.ONNXRuntime.CPU, l.ONNXRuntime.CUDA = map[string]assets.Wheel{}, map[string]assets.Wheel{}
	cpu, err := pypi(ctx, "onnxruntime", ortVersion)
	if err != nil {
		return err
	}
	for plat, w := range wheelPlatforms {
		wh, ok := pickWheel(cpu, "onnxruntime", []string{w.tag}, true)
		if !ok {
			return fmt.Errorf("no onnxruntime %s wheel for %s", ortVersion, plat)
		}
		wh.Libs = []string{w.lib}
		l.ONNXRuntime.CPU[plat] = wh
	}
	gpu, err := pypi(ctx, "onnxruntime-gpu", ortVersion)
	if err != nil {
		return err
	}
	for plat, w := range gpuPlatforms {
		wh, ok := pickWheel(gpu, "onnxruntime-gpu", []string{w.tag}, true)
		if !ok {
			return fmt.Errorf("no onnxruntime-gpu %s wheel for %s", ortVersion, plat)
		}
		wh.Libs = []string{w.lib}
		l.ONNXRuntime.CUDA[plat] = wh
	}

	l.ONNXRuntime.WebGPU = map[string]assets.Wheel{}
	webgpu, err := pypi(ctx, "onnxruntime-ep-webgpu", webgpuVersion)
	if err != nil {
		return err
	}
	for plat, w := range webgpuPlatforms {
		wh, ok := pickWheel(webgpu, "onnxruntime-ep-webgpu", []string{w.tag}, false)
		if !ok {
			return fmt.Errorf("no onnxruntime-ep-webgpu %s wheel for %s", webgpuVersion, plat)
		}
		wh.Version, wh.Libs = webgpuVersion, []string{w.lib}
		l.ONNXRuntime.WebGPU[plat] = wh
	}

	l.CUDA = map[string][]assets.Wheel{}
	for plat, tags := range cudaTags {
		for _, c := range cudaWheels {
			r, err := pypi(ctx, c.name, c.version)
			if err != nil {
				return err
			}
			wh, ok := pickWheel(r, c.name, tags, false)
			if !ok {
				return fmt.Errorf("no %s %s wheel for %s", c.name, c.version, plat)
			}
			l.CUDA[plat] = append(l.CUDA[plat], wh)
		}
		sort.SliceStable(l.CUDA[plat], func(i, j int) bool { return l.CUDA[plat][i].Name < l.CUDA[plat][j].Name })
	}

	raw, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(out, append(raw, '\n'), 0o644)
}

// pinRepo is the sha256 and size of each of paths in a Hugging Face repo
// at a revision: an LFS file's from its pointer, a small file's from its
// bytes.
func pinRepo(ctx context.Context, repo, revision string, paths []string) (map[string]assets.File, error) {
	form := url.Values{}
	for _, p := range paths {
		form.Add("paths", p)
	}
	var info []struct {
		Path string `json:"path"`
		Size int64  `json:"size"`
		LFS  *struct {
			OID string `json:"oid"`
		} `json:"lfs"`
	}
	endpoint := fmt.Sprintf("https://huggingface.co/api/models/%s/paths-info/%s", repo, revision)
	if err := getJSON(ctx, endpoint, strings.NewReader(form.Encode()), &info); err != nil {
		return nil, err
	}
	files := map[string]assets.File{}
	for _, f := range info {
		sum := ""
		if f.LFS != nil {
			sum = f.LFS.OID
		} else { // a small file kept in git: hash its bytes
			raw, err := download(ctx, fmt.Sprintf("https://huggingface.co/%s/resolve/%s/%s", repo, revision, f.Path))
			if err != nil {
				return nil, err
			}
			h := sha256.Sum256(raw)
			sum = hex.EncodeToString(h[:])
		}
		files[f.Path] = assets.File{SHA256: sum, Size: f.Size}
	}
	for _, p := range paths {
		if _, ok := files[p]; !ok {
			return nil, fmt.Errorf("%s has no %s at %s", repo, p, revision)
		}
	}
	return files, nil
}

func download(ctx context.Context, u string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: HTTP %d", u, resp.StatusCode)
	}
	var b bytes.Buffer
	_, err = io.Copy(&b, resp.Body)
	return b.Bytes(), err
}
