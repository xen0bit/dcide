# Notices

## Vendored from pwrq

`internal/d1/` and `internal/tools/{d1assets,d1fixtures}/` are a copy of
pwrq's `pkg/d1/` and `internal/tools/{d1assets,d1fixtures}/`
(<https://github.com/xen0bit/pwrq>, commit `a226ff4`, "d1: fix the ORT
out-parameter SIGSEGV and run-options race; explain GPU OOM"). The changes
since then are:

- import paths moved to `github.com/xen0bit/dcide/internal/d1/...`;
- settings read `DCIDE_*` first and pwrq's `PWRQ_D1_*` names second
  (`assets.Env`);
- the cache is `dcide/d1` in the user cache directory, and pwrq's cache is
  read without being written when it already holds the pinned files
  (`assets.Options.LegacyCache`);
- `video.IsVideoHeader` was split out of `video.IsVideo`, so stdin can be
  sniffed;
- user-facing hints name `dcide fetch` instead of `pwrq --d1 fetch`;
- `pkg/d1/suggest`, pwrq's IDE ranker, was left out.

When the copy in pwrq gets a fix, port it here by hand. Diff against the
commit above to see what changed.

Within that code, `ort/ort.go`, `assets/assets.go` and
`tokenizer/tokenizer.go` were themselves adapted from hotbutteredbeans. The
prompt, readout, parsing and vision code is a Go port of d1-2B's own Python
(`runner.py`, `image_processing_lfm3_vl.py`, `video_processing_lfm3_vl.py`,
`media.py`). The fixtures in `internal/d1/testdata` were generated from that
Python code.

## Ideas from switch

Flows (`internal/flow`) take ideas from switch, a harness for decision
models (<https://github.com/osolmaz/switch>, MIT License, Copyright (c) 2026
Onur Solmaz): questions as a graph whose answers pick the next step, runs
kept step by step, replayed and forked from any step, and sets of cases with
the outcome each should reach. The readers of Word, Excel, PowerPoint and
email files in `internal/input/docs` are ported from its rubric judge.

## The model

dcide does not include d1-2B. The first run, or `dcide fetch`, downloads it
from Hugging Face (`LiquidAI/d1-2B-ONNX`, pinned by revision and sha256 in
`internal/d1/assets/d1.lock.json`), together with its `LICENSE`. Use of the
model is governed by that license, which is LiquidAI's and not this
repository's. ONNX Runtime is downloaded the same way, from Microsoft's PyPI
wheels. With `dcide fetch --gpu` the same goes for NVIDIA's CUDA and cuDNN
wheels, each under its own license.

## The speech model

dcide does not include the speech model either. The first question about
sound, or `dcide fetch --audio`, downloads Cohere Transcribe 2 by Cohere and
Cohere Labs (<https://huggingface.co/CohereLabs/cohere-transcribe-2.0>,
Apache-2.0) as converted to ONNX by onnx-community
(`onnx-community/cohere-transcribe-2.0-ONNX`, Apache-2.0, pinned by
revision and sha256 in `internal/d1/assets/d1.lock.json`). Its use is
governed by the Apache License 2.0. The log-mel front end, the decoder
prompt and how windows' texts are joined in `internal/asr` follow
transformers' CohereAsrFeatureExtractor and CohereAsrV2Processor (Apache-2.0,
<https://github.com/huggingface/transformers>).

## Go modules

These are linked into the binary under their own licenses:

- github.com/ebitengine/purego (Apache-2.0)
- github.com/Eyevinn/mp4ff (MIT)
- github.com/oops1/go.264 (BSD-2-Clause)
- github.com/gen2brain/h265 (MIT)
- github.com/gen2brain/gav1d (BSD-2-Clause, a port of dav1d)
- github.com/thesyncim/govpx (BSD-3-Clause)
- github.com/mgvs/go-vp9 (BSD-2-Clause)
- github.com/mewkiz/flac, github.com/mewkiz/pkg, github.com/mewpkg/term
  (public domain, the Unlicense)
- github.com/hajimehoshi/go-mp3 (Apache-2.0)
- github.com/jfreymuth/oggvorbis, github.com/jfreymuth/vorbis (MIT)
- github.com/kazzmir/opus-go (BSD-3-Clause, libopus transpiled to Go)
- github.com/gen2brain/aac (MIT)
- github.com/icza/bitio (Apache-2.0)
- github.com/dlclark/regexp2 (MIT)
- github.com/spf13/pflag (BSD-3-Clause)
- github.com/modelcontextprotocol/go-sdk (Apache-2.0, with earlier
  contributions under MIT)
- github.com/google/jsonschema-go (MIT)
- github.com/yosida95/uritemplate/v3 (BSD-3-Clause)
- github.com/segmentio/encoding (MIT), github.com/segmentio/asm (MIT-0)
- golang.org/x/image, golang.org/x/sys, golang.org/x/text, golang.org/x/oauth2,
  golang.org/x/sync, golang.org/x/time (BSD-3-Clause)

Each release's SBOMs (`*.sbom.json`) list the exact versions.
