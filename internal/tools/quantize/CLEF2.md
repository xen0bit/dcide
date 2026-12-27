# Finishing clef-2: download, export, check, upload, pin

Everything that does not need Cloudflare/clef-2's weights is on this branch and tested. What is left needs them, and
a bigger machine. Work through the steps in order; stop at a gate that fails.

Delete this file in the commit that pins the release.

## The machine

- 170 GB of free disk: the checkpoint is 114 GB, the release 40 GB.
- 64 GB of memory. The export should stay under 10 GB (not measured). The q4 graph takes 38 GB at 8,000 tokens (projected).
- `uv`, Go, and a Hugging Face login that can write to `billytesterman`.
- For step 7, an NVIDIA GPU. About 22 GB of weights go onto it. ONNX Runtime's allocator grows in powers of two
  and took twice the weights' size at load in a 4-layer test, so 48 GB should do and 32 GB may. 24 GB is unlikely to.

All commands run from the repository's root. `W` is the checkpoint, `OUT` the release:

```bash
export W=/big/clef-2 OUT=/big/clef-2-dcide-ONNX
```

## 1. Check the tools first (minutes, no weights)

```bash
uv run internal/tools/quantize/check_clef2.py        # tiny random model: the graphs against PyTorch
uv run internal/tools/quantize/export_clef2.py --dry-run   # real names and shapes, from the Hub
```

The first must end without `TOO FAR`; the second must print 25.02, 11.84 and 2.13 GB.

## 2. Download

```bash
uvx --from huggingface_hub hf download Cloudflare/clef-2 \
    --revision 0fe0dd34811ce7402715d7f37ea48ae3147394df --local-dir $W
```

If it stalls, set `HF_HUB_DISABLE_XET=1` and run it again: it resumes.

## 3. Export

```bash
uv run internal/tools/quantize/export_clef2.py --weights $W --out $OUT
uv run internal/tools/quantize/export_qwen35_vision.py --weights $W \
    --out $OUT/onnx/vision_encoder_fp16.onnx --check
```

The export stops by itself if a tensor is missing, unread or of another shape, or if the n-gram hash's constants in
the checkpoint are not those its config gives. **Gate:** the vision check's worst cosine is 0.999 or better (it exits
with an error below that; clef-flash's was 0.99993).

## 4. Reference answers

```bash
uv run internal/tools/d1fixtures/reference_clef2.py --weights $W --q4 $OUT | tee /big/reference_clef2.log
git diff --stat internal/d1/testdata/reference_clef2.json
```

It runs the checkpoint's own Python files. It fills in `reference_clef2.json`, which now holds ids and spans only:
those must not change (`TestClef2Rows` checks them against dcide).

**Gate:** the last lines compare q4 with PyTorch in fp32. Read the answers too: `ticket`, `short`, `picture` and the
three `long-*` cases have obvious ones, and PyTorch should get them. Expect no changed pick except where PyTorch
itself is near a tie. clef-flash is within 0.017; 4-bit experts may cost more here. If a clear answer changes:

1. Export again with `--ngram-bits 8` into another folder (a table of 22.4 GB instead of 11.84), and compare.
2. If that does not help, the experts are the likely cause. `QMoE` also takes 8 bits (`expert_weight_bits=8`), which
   the script does not write yet and which adds about 16 GB. Ask before publishing something that size.

## 5. dcide on the CPU and WebGPU

`clef-2` is not in the lock yet, so the test runs the folder as `clef-flash`, whose family it shares. The release's
`decision.json` tells dcide the rest.

```bash
mkdir -p /big/tok && cp $OUT/tokenizer.json /big/tok/clef2.json
DCIDE_TEST_TOKENIZERS=/big/tok go test ./internal/d1/ ./internal/d1/tokenizer -run 'Clef2Rows|Families' -v
LIB=$(ls ~/.cache/dcide/d1/runtime/onnxruntime-1.32.0-*-cpu/libonnxruntime.so* | head -1)   # after `dcide fetch`
DCIDE_TEST_CLEF2_DIR=$OUT DCIDE_TEST_ORT_LIB=$LIB go test ./internal/d1/ -run Clef2Answers -v -timeout 60m
echo "The server is on fire." | go run ./cmd/dcide -m clef-flash --model-dir $OUT --device cpu --no-daemon "Is this urgent?"
```

With a GPU that WebGPU can use, run the second test again with `DCIDE_TEST_DEVICE=webgpu`. **Gate:** they pass. The
CPU must match the reference's q4 answers within 0.002; a GPU must be within 0.15 of PyTorch's.

Write down the time and peak memory (`/usr/bin/time -v`) at about 1,000, 4,000 and 8,000 tokens.

## 6. Upload and pin

Fill in the `FILL IN` places of `clef2_model_card.md` and copy it to `$OUT/README.md`. Then:

```bash
uvx --from huggingface_hub hf upload billytesterman/clef-2-dcide-ONNX $OUT .
```

Put the commit's hash in `clef-2`'s `Revision` in `internal/tools/d1assets/lock.go` and remove its TODO. Run
`make d1.lock`. It must stop saying that clef-2 is left out, and the lock's diff must add `clef-2` and nothing else.

## 7. dcide on CUDA

CUDA has its own graph, which dcide only uses from its cache. Save downloading it again:

```bash
REV=the-revision; C=~/.cache/dcide/d1/models/billytesterman__clef-2-dcide-ONNX/$REV
mkdir -p $C && cp -r $OUT/. $C/
dcide fetch --gpu -m clef-2           # checks the files, and fetches the CUDA libraries
LIB=$(ls ~/.cache/dcide/d1/runtime/onnxruntime-1.32.0-*-cuda/libonnxruntime.so* | head -1)
DCIDE_TEST_DEVICE=cuda DCIDE_TEST_CLEF2_DIR=cache DCIDE_TEST_ORT_LIB=$LIB \
    go test ./internal/d1/ -run Clef2Answers -v -timeout 60m
```

## 8. Finish

- Correct the numbers for clef-2 in `README.md` (Models) and in the label in `lock.go` with those measured in 4, 5
  and 7. Memory is a projection there now.
- Add the accuracy to `README.md` in this folder.
- `make test lint`, delete this file, commit, and open the pull request. It is stacked on `onnxruntime-1.32` (#22).

## What has been checked, and what has not

Checked without the weights, on 2026-12-26 (i9-14900KF, 61 GB; RTX 4070 Ti SUPER, 16 GB):

| what | how | result |
|---|---|---|
| the graph's maths | tiny random model, fp32 graph against transformers and Cloudflare's head, 30 to 700 tokens, sparse attention past its budget, pictures, ends of text | within 6.5e-6 |
| quantized graph on the CPU | against PyTorch with the same weights quantized | within 1.0e-5 |
| CUDA (bf16) and WebGPU | each operator on the CPU's inputs | bf16's rounding; WebGPU's `QMoE` 1% (it rounds activations to 8 bits) |
| real widths | 4 layers and the head at clef-2's sizes, random weights, 1,000 to 8,000 tokens, all three backends | within 0.002 of the CPU's logits |
| `reference_clef2.py` | a tiny checkpoint in clef-2's layout, against Cloudflare's `load_release_model` | within 8.9e-7 |
| tokenizer.json | against clef-2's own tiktoken code, 20,043 texts | the same ids |
| prompt, positions, pixels | dcide against clef-2's own code, 12 cases | the same |
| dcide, end to end | the tiny checkpoint exported, on the CPU, CUDA and WebGPU | runs; the CPU gives Python's answers |
| the n-gram table | profiled | read on the CPU on every backend, never copied to the GPU |

Not checked, because it needs the weights or a bigger GPU: clef-2's real accuracy at 4 bits, all 40 layers at once on
any backend, the full 11.8 GB table (a tenth of it was tested), and macOS and Windows.

To rehearse the whole of this in minutes, make a tiny checkpoint with `check_clef2.py --rehearsal DIR --repo FILES`
(`FILES` is clef-2's repository without its safetensors) and use it as `W`. For step 5, point
`DCIDE_TEST_CLEF2_REFERENCE` at the file `reference_clef2.py --out` wrote.
