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
