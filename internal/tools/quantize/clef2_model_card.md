---
license: apache-2.0
base_model: Cloudflare/clef-2
library_name: onnxruntime
pipeline_tag: image-text-to-text
tags:
  - onnx
  - decision-model
---

# clef-2, quantized ONNX

[Cloudflare/clef-2](https://huggingface.co/Cloudflare/clef-2) as ONNX graphs for
[dcide](https://github.com/xen0bit/dcide) and any ONNX Runtime 1.32 or later that has the `com.microsoft` contrib
ops. clef-2 is Qwen4-35B-A3B (a mixture of 256 experts a layer) with a joint schema head. It reads text, JSON,
pictures and video.

| file | what |
|---|---|
| `onnx/model_q4.onnx` | the decision graph, computing in fp32: for the CPU and WebGPU |
| `onnx/model_q4bf16.onnx` | the same in bf16, clef-2's own precision: for CUDA |
| `onnx/model_q4.onnx_data` | 25.0 GB of weights, which both read |
| `onnx/model_q4.onnx_data_1` | the 11.8 GB n-gram table, which both read |
| `onnx/model_q4bf16.onnx_data` | 2.1 GB that only the bf16 graph reads |
| `onnx/vision_encoder_fp16.onnx` | clef-2's vision tower, in fp16 |

The n-gram table is looked up on the CPU whatever runs the rest, a few rows a token, so it needs disk and not memory.

## Precision

- 4 bits (`QMoE`, block 32, asymmetric): the experts. The n-gram table is 4-bit in blocks of 32 too.
- 8 bits (`MatMulNBits`, block 32, asymmetric): the attention, linear-attention, shared expert, hyper-connection and
  n-gram projections.
- bf16 as published: the embeddings, the LM head, the routers, the norms, the convolutions and the joint schema head,
  which always runs in fp32.

## Inputs

`decision.json` describes them:

- `input_ids`: [1, seq], padded with 248044 to a multiple of 64.
- `token_positions`: [tokens], 0 to tokens-1.
- `position_ids`: [3, seq], 3D rotary positions (`get_rope_index`), carried on through the padding.
- `vision_features`: [vision_tokens, 2048], the vision encoder's rows for the `<|image_pad|>` and `<|video_pad|>`
  ids, in order. It is [0, 2048] for text alone.
- `question_spans`: [questions, 2].
- `question_types`: noul 0, choice 1, score 2.
- `option_spans`: [options, 2].
- `option_question`: [options].

The output is `logits`, one per option. A question's answer is the softmax of its options' logits. Requests are
serialized by `encode_record` in Cloudflare's `joint_schema_model.py`.

The vision encoder takes `pixel_values` [patches, 1536] and `image_grid_thw` [1, 3] (1, rows, columns of 16-pixel
patches), and returns `image_features` [patches/4, 2048]. Call it once per picture, or per pair of video frames, and
concatenate the rows.

`tokenizer.json` is Qwen's own conversion of the tokenizer (Qwen/Qwen4-35B-A3B, `tokenizer-compat`). It gives the
same ids as clef-2's `tiktoken.model` on 20,043 test texts.

## Accuracy

The reference is Cloudflare's PyTorch code in fp32, over the 12 cases (21 questions, up to 4,865 tokens) in dcide's
`internal/d1/testdata/reference_clef2.json`. On the CPU, the q4 graphs are within 0.0374 of PyTorch's probabilities
(mean 0.0079) and change no picks.

## Speed and memory

On an Intel Core i7-7700 (4 cores, 8 threads) with 62 GiB of RAM, on the CPU with ONNX Runtime 1.32, one question
takes 28.2 s at 1,042 tokens, 110.9 s at 3,868 tokens and 250.0 s at 8,062 tokens, peaking at 24.2 GiB, 26.2 GiB and
30.0 GiB of resident memory. A GPU was not measured.

## How it was made

`internal/tools/quantize/export_clef2.py` and `export_qwen35_vision.py` in dcide, from Cloudflare/clef-2 at
`0fe0dd34811ce7402715d7f37ea48ae3147394df`.
