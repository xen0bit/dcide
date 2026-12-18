# Building smaller models

Scripts that build the model files dcide's lock pins beyond the ones
their authors publish. Each is a [uv](https://docs.astral.sh/uv/) script:
its dependencies are in its header, and `uv run SCRIPT.py --help` installs
them in a throwaway environment.

## `export_cohere_asr.py`: Cohere Transcribe 2.0 Nano

Exports a Cohere Transcribe 2 checkpoint to the two graphs
`internal/asr` runs (the layout of onnx-community's 2B export), fp32 and q4,
with the tokenizer and configs beside them:

```bash
uv run export_cohere_asr.py CohereLabs/cohere-transcribe-2.0-nano out \
    --revision bb5db01cc62986c11ea68c7e141ca95a262cc35b \
    --check ../../audio/testdata/speech.wav
```

`--check` writes a clip down greedily with PyTorch, the fp32 graphs and
the q4 graphs, and reports whether their tokens agree. All three agree on
`speech.wav`, and so does dcide over the q4 graphs on the CPU and WebGPU
(`DCIDE_TEST_ASR_DIR=out go test ./internal/asr -run TestRealModel`; the
fixture's tokens are the 2B's, which puts a comma where Nano puts a period).

The q4 files, the tokenizer, `config.json`, `processor_config.json`, the
2B's `preprocessor_config.json` (Nano's repo has none, and the front end is
the same) and Apache-2.0's LICENSE are published at
[billytesterman/cohere-transcribe-2.0-nano-ONNX](https://huggingface.co/billytesterman/cohere-transcribe-2.0-nano-ONNX),
which `internal/tools/d1assets/lock.go` pins by commit and sha256.

## `export_d1_3b.py`: d1-3B in d1-2B's graphs

Exports LiquidAI/d1-3B (LFM2.5-VL-3B, lfm1.0) to the decoder contract
d1-2B's ONNX release defines (`input_ids`, `question_ids`,
`image_features`, `slot_positions` in; the slots' logits out), with
questions packed after the state as d1-3B's own tree runner reads them:
each question over the state and itself, its positions and short
convolutions continuing from the state's end. Quantized as LiquidAI
quantizes d1-2B (the MLP's gate and up projections 4-bit, the rest 8-bit,
the embedding 8-bit `GatherBlockQuantized`), with onnx-community's 8-bit
vision encoder beside it:

```bash
uv run export_d1_3b.py --check          # export, quantize, and compare with the tree runner
```

The exported module matches d1-3B's tree runner within 6e-6 in log
probability; the q4 graphs keep every answer of
`internal/d1/testdata/reference_d1_3b.json` (within 0.005 on text, 0.089 on
a tiled picture). Published at
[billytesterman/d1-3B-dcide-ONNX](https://huggingface.co/billytesterman/d1-3B-dcide-ONNX).

## `export_clef_flash.py`: clef-flash at 4 and 8 bits

[ollaya-dev/clef](https://huggingface.co/ollaya-dev/clef) exports Cloudflare/clef-flash (a 9B Qwen3.5 backbone and
its joint schema head) as an fp32 graph that reads Cloudflare's bf16 safetensors by offset. Its authors checked it
against Cloudflare's code within 4.3e-5. This script streams the backbone's matrices out of the shards one at a time
and writes them as `MatMulNBits`:

- 4 bits: the MLP's gate and up projections.
- 8 bits: the rest of the backbone's matrices.
- bf16 as published: the embeddings, the LM head and the joint head.

```bash
uv run export_clef_flash.py --graph OLLAYA/flash/model-fp32.onnx --weights CLEF_FLASH_DIR --out OUT
```

Over `internal/d1/testdata/reference_clef.json` (`internal/tools/d1fixtures/reference_clef.py`), the result is
within 0.017 of Ollaya's fp32 graph, with no answer changed. It is published at
[billytesterman/clef-flash-dcide-ONNX](https://huggingface.co/billytesterman/clef-flash-dcide-ONNX).

## `export_vlx_decide.py`: VLX-Decide-1.0-2B

VLX-Decide is Qwen3.5-2B with noncausal full attention, plus two readouts: a code readout and a pointer over each
option's last token. The script rewrites onnx-community's Qwen3.5-2B decoder graph, which runs Gated DeltaNet as an
ONNX `Scan`:

1. Puts in VLX's weights.
2. Replaces `GroupQueryAttention`, which is causal, with noncausal attention.
3. Takes the 3D rotary positions as an input, and scatters the vision encoder's features into the picture and
   video placeholders.
4. Adds the readouts.
5. Quantizes it with d1-2B's mix, with an 8-bit `GatherBlockQuantized` embedding.

VLX's vision tower is Qwen3.5-2B's, unchanged, so `--vision` copies onnx-community's fp16 vision encoder beside the
decoder. Its features match PyTorch's to cosine 1.0000. onnx-community's 8-bit encoder only reaches 0.82 to 0.91,
and 8-bit `MatMulNBits` 0.994. All three take the same time on a CPU. The encoder reads one picture, or one pair of
video frames, a call: given a video's whole grid it attends across frames, which Qwen's vision tower does not.

```bash
uv run export_vlx_decide.py --graph QWEN35_2B/onnx/decoder_model_merged_q4.onnx --weights VLX_DIR --out OUT \
    --vision QWEN35_2B/onnx/vision_encoder_fp16.onnx
```

Against VLX's own runtime in PyTorch (`internal/tools/d1fixtures/reference_vlx.py`), over text, pictures and a
video:

- The fp32 graph, with the fp16 encoder, agrees within 0.0017.
- The quantized graph agrees within 0.093. It changed one near tie, in text.

It is published at
[billytesterman/VLX-Decide-1.0-2B-dcide-ONNX](https://huggingface.co/billytesterman/VLX-Decide-1.0-2B-dcide-ONNX)
under OmAI's license, which limits commercial use to organizations below US$10M annual revenue.

## `requant_d1.py`: a smaller d1-2B (shelved)

LiquidAI's q4 decoder (1.74 GB) is mostly 8-bit: only the MLP's gate and up
projections are 4-bit. This script re-rounds chosen 8-bit `MatMulNBits`
weights to 4 bits and trims the rotary caches to 65536 positions. Measured
against `internal/d1/testdata/reference.json` (11 cases, the largest
probability shift from the published q4):

| layers made 4-bit | size | largest shift |
|---|---|---|
| none (published q4) | 1.74 GB | |
| the short convolutions | 1.5 GB | 0.034 |
| the MLP's down projection | 1.4 GB | 0.05 |
| attention | 1.6 GB | 0.10 |
| all three | 1.3 GB | 0.113 |

Re-rounding 8-bit weights to 4 bits without calibration costs too much,
and `--lm-head` (the tied embedding, `GatherBlockQuantized`) writes a graph
ONNX Runtime refuses: the `Reshape` before it still asks for the 8-bit
shape. A smaller d1 wants a calibrated quantization (GPTQ or AWQ) from the
fp32 decoder, and an accuracy gate before it is pinned.
