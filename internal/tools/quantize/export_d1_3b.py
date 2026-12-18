#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.9",
#   "torchvision",
#   "transformers>=5.27",
#   "onnx>=1.17",
#   "onnxruntime>=1.22",
#   "numpy>=2",
#   "safetensors",
#   "pillow",
#   "onnx-ir",
# ]
#
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
#
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# torchvision = { index = "pytorch-cpu" }
# ///
"""Export LiquidAI/d1-3B's decoder to ONNX in the layout dcide runs d1-2B in.

LiquidAI publishes d1-2B and d1-Omni-2B as ONNX, and dcide's engine
(internal/d1) runs their decoder contract:

    in  input_ids, question_ids [1, T]  (question_ids: -1 on the state, k on question k)
        attention_mask [1, T], image_features [N, 2048], slot_positions [S]
    out logits [S, vocab]  (at the answer slots only)

d1-3B (LFM2.5-VL-3B underneath) ships PyTorch only. This writes its decoder
under the same contract. Several questions packed after one state are read
as d1-3B's own runner reads them (hybrid.py's Tree): the state causally, and
each question over the state and its own tokens, its positions continuing
from the state's end and its short convolutions from the state's last
tokens. So a row of many questions gives each the logits it would get alone.
Positions are worked out in the graph from question_ids; it takes no
position_ids or video_features (dcide feeds a graph only the inputs it has).

The vision encoder is onnx-community/d1-3B-ONNX's (d1-3B's SigLIP2 and
projector in LFM2.5-VL's graph, 8-bit), copied beside it.

Quantization follows LiquidAI's d1-2B q4: the MLP's gate and up projections
4-bit, every other MatMul and the embedding 8-bit (MatMulNBits and
GatherBlockQuantized, block 32), the LM head untied so it is quantized too.
decoder_q4f16 is the same with float16 activations, for CUDA.

    uv run export_d1_3b.py D1_3B_DIR OUT_DIR [--check]

D1_3B_DIR is LiquidAI/d1-3B at the pinned revision (model.safetensors,
config.json, tokenizer.json and its Python files). --check compares the
fp32 graph and the q4 one with d1-3B's own system_one (PyTorch, fp32) on
text, several questions at once, and a picture.
"""

import argparse
import json
import math
import os
import shutil
import sys

import numpy as np
import torch
from torch import nn
import torch.nn.functional as F

OPSET = 18
IMAGE_TOKEN = 124907


class RMSNorm(nn.Module):
    def __init__(self, w, eps):
        super().__init__()
        self.weight = nn.Parameter(w)
        self.eps = eps

    def forward(self, x):
        return x * torch.rsqrt(x.pow(2).mean(-1, keepdim=True) + self.eps) * self.weight


def linear(w):
    m = nn.Linear(w.shape[1], w.shape[0], bias=False)
    m.weight = nn.Parameter(w)
    return m


class Layer(nn.Module):
    def __init__(self, sd, i, kind, cfg):
        super().__init__()
        p = f"model.language_model.layers.{i}."
        eps = cfg["norm_eps"]
        self.kind = kind
        self.operator_norm = RMSNorm(sd[p + "operator_norm.weight"], eps)
        self.ffn_norm = RMSNorm(sd[p + "ffn_norm.weight"], eps)
        self.w1, self.w2, self.w3 = (linear(sd[p + f"feed_forward.{w}.weight"]) for w in ("w1", "w2", "w3"))
        if kind == "conv":
            self.in_proj = linear(sd[p + "conv.in_proj.weight"])
            self.out_proj = linear(sd[p + "conv.out_proj.weight"])
            self.taps = nn.Parameter(sd[p + "conv.conv.weight"][:, 0, :].t().contiguous())  # [3, C]
        else:
            a = p + "self_attn."
            self.q_proj, self.k_proj, self.v_proj, self.o_proj = (
                linear(sd[a + n + ".weight"]) for n in ("q_proj", "k_proj", "v_proj", "out_proj"))
            self.q_norm = RMSNorm(sd[a + "q_layernorm.weight"], eps)
            self.k_norm = RMSNorm(sd[a + "k_layernorm.weight"], eps)
            self.heads, self.kv_heads = cfg["num_attention_heads"], cfg["num_key_value_heads"]
            self.head_dim = cfg["hidden_size"] // self.heads

    def conv(self, x, tree):
        prev1, valid1, prev2, valid2 = tree
        b, c, u = self.in_proj(x).chunk(3, dim=-1)
        y = b * u
        z = (self.taps[2] * y + self.taps[1] * (y[prev1] * valid1) + self.taps[0] * (y[prev2] * valid2))
        return self.out_proj(c * z)

    def attend(self, x, cos, sin, bias):
        t = x.shape[0]
        q = self.q_norm(self.q_proj(x).view(t, self.heads, self.head_dim))
        k = self.k_norm(self.k_proj(x).view(t, self.kv_heads, self.head_dim))
        v = self.v_proj(x).view(t, self.kv_heads, self.head_dim)

        def rope(z):
            a, b = z.chunk(2, dim=-1)
            return z * cos[:, None] + torch.cat((-b, a), dim=-1) * sin[:, None]

        q, k = rope(q).transpose(0, 1), rope(k).transpose(0, 1)
        v = v.transpose(0, 1)
        g = self.heads // self.kv_heads
        k, v = k.repeat_interleave(g, dim=0), v.repeat_interleave(g, dim=0)
        w = torch.matmul(q, k.transpose(1, 2)) * (self.head_dim ** -0.5) + bias
        a = torch.matmul(torch.softmax(w, dim=-1), v)
        return self.o_proj(a.transpose(0, 1).reshape(t, -1))

    def forward(self, x, cos, sin, bias, tree):
        h = self.operator_norm(x)
        x = x + (self.conv(h, tree) if self.kind == "conv" else self.attend(h, cos, sin, bias))
        h = self.ffn_norm(x)
        return x + self.w2(F.silu(self.w1(h)) * self.w3(h))


class Decoder(nn.Module):
    def __init__(self, sd, cfg):
        super().__init__()
        emb = sd["model.language_model.embed_tokens.weight"]
        self.embed = nn.Embedding(emb.shape[0], emb.shape[1])
        self.embed.weight = nn.Parameter(emb)
        self.lm_head = linear(emb.clone())  # untied, so it is quantized as a MatMul
        self.layers = nn.ModuleList(Layer(sd, i, k if k == "conv" else "attn", cfg)
                                    for i, k in enumerate(cfg["layer_types"]))
        self.norm = RMSNorm(sd["model.language_model.embedding_norm.weight"], cfg["norm_eps"])
        theta = cfg["rope_parameters"]["rope_theta"]
        head_dim = cfg["hidden_size"] // cfg["num_attention_heads"]
        self.register_buffer("inv", 1.0 / theta ** (torch.arange(0, head_dim, 2).float() / head_dim), persistent=False)

    def forward(self, input_ids, attention_mask, image_features, question_ids, slot_positions):
        ids, qid = input_ids[0], question_ids[0]
        x = self.embed(ids)
        img = torch.nonzero(ids == IMAGE_TOKEN).squeeze(1)
        x = x.index_put((img,), image_features)

        idx = torch.cumsum(torch.ones_like(ids), 0) - 1
        trunk = qid < 0
        p = trunk.sum()
        qprev = torch.cat((torch.full_like(qid[:1], -2), qid[:-1]))
        first = (~trunk) & (qprev != qid)
        # the token before each one: the one before it in its chain, the state's last for a question's first
        before = torch.where(first, p - 1, idx - 1)
        valid1 = before >= 0
        prev1 = before.clamp(min=0)
        valid2 = valid1 & (before[prev1] >= 0)
        prev2 = before[prev1].clamp(min=0)
        tree = (prev1, valid1[:, None].to(x.dtype), prev2, valid2[:, None].to(x.dtype))

        same = qid[:, None] == qid[None, :]
        start = torch.where(same, idx[None, :], torch.full_like(same, 1 << 40, dtype=idx.dtype)).amin(dim=1)
        pos = torch.where(trunk, idx, p + idx - start)
        allowed = (idx[None, :] <= idx[:, None]) & (trunk[None, :] | same) & (attention_mask[0][None, :] > 0)
        bias = torch.where(allowed, 0.0, float("-inf"))[None]

        ang = pos[:, None].to(torch.float32) * self.inv
        ang = torch.cat((ang, ang), dim=-1)
        cos, sin = ang.cos(), ang.sin()
        for layer in self.layers:
            x = layer(x, cos, sin, bias, tree)
        return self.lm_head(self.norm(x[slot_positions]))


def load(src):
    from safetensors.torch import load_file
    sd = {k: v.float() for k, v in load_file(os.path.join(src, "model.safetensors")).items()
          if k.startswith("model.language_model.")}
    cfg = json.load(open(os.path.join(src, "config.json")))["text_config"]
    return Decoder(sd, cfg).eval()


def sample_inputs():
    # a state of 7 tokens (2 of them image tokens), then questions of 3, 1 and 2 tokens
    ids = torch.tensor([[1, 50, IMAGE_TOKEN, IMAGE_TOKEN, 60, 70, 80, 90, 91, 92, 93, 94, 95]])
    qids = torch.tensor([[-1] * 7 + [1, 1, 1, 2, 3, 3]])
    return (ids, torch.ones_like(ids), torch.randn(2, 2048), qids, torch.tensor([9, 10, 12]))


def export(dec, dst):
    tmp = dst + ".tmp"
    os.makedirs(tmp, exist_ok=True)
    path = os.path.join(tmp, "decoder.onnx")
    with torch.no_grad():
        torch.onnx.export(
            dec, sample_inputs(), path,
            input_names=["input_ids", "attention_mask", "image_features", "question_ids", "slot_positions"],
            output_names=["logits"],
            dynamic_axes={"input_ids": {1: "sequence_length"}, "attention_mask": {1: "sequence_length"},
                          "question_ids": {1: "sequence_length"}, "image_features": {0: "num_image_tokens"},
                          "slot_positions": {0: "num_slots"}, "logits": {0: "num_slots"}},
            opset_version=OPSET, dynamo=False, external_data=True)
    return path


def save(m, dst):
    import onnx
    data = dst + "_data"
    if os.path.exists(data):
        os.remove(data)
    onnx.save(m, dst, save_as_external_data=True, all_tensors_to_one_file=True,
              location=os.path.basename(data), size_threshold=1024)


def quantize_embedding(m):
    """The embedding Gather as 8-bit GatherBlockQuantized, laid out as d1-2B's graph has it.

    ONNX Runtime's quantizer writes Gather at 4 bits only (and logs an error for 8). The rows are
    quantized as MatMulNBits quantizes a [hidden, vocab] matrix (asymmetric, block 32), its blob read
    as [vocab, hidden].
    """
    import numpy as np
    from onnx import helper, numpy_helper
    from onnxruntime.quantization.matmul_nbits_quantizer import (DefaultWeightOnlyQuantConfig,
                                                                  DefaultWeightOnlyQuantizer)
    g = m.graph
    inits = {t.name: t for t in g.initializer}
    node = next(n for n in g.node if n.op_type == "Gather" and n.input[0] in inits
                and len(inits[n.input[0]].dims) == 2 and inits[n.input[0]].data_type == 1)
    init = inits[node.input[0]]
    e = numpy_helper.to_array(init)
    vocab, hidden = e.shape
    q = DefaultWeightOnlyQuantizer(DefaultWeightOnlyQuantConfig(block_size=32, is_symmetric=False, bits=8))
    packed, scales, zp = q.qbits_block_quant(np.ascontiguousarray(e.T))
    name = init.name
    g.initializer.remove(init)
    g.initializer.extend([numpy_helper.from_array(packed.reshape(vocab, hidden), name + "_q8"),
                          numpy_helper.from_array(scales.astype(np.float32), name + "_scales"),
                          numpy_helper.from_array(zp, name + "_zero_points")])
    new = helper.make_node("GatherBlockQuantized", [name + "_q8", node.input[1], name + "_scales", name + "_zero_points"],
                           list(node.output), name=node.name or name + "/GatherBlockQuantized", domain="com.microsoft",
                           bits=8, block_size=32, gather_axis=0, quantize_axis=1)
    nodes = [new if n is node else n for n in g.node]
    del g.node[:]
    g.node.extend(nodes)
    if not any(o.domain == "com.microsoft" for o in m.opset_import):
        m.opset_import.append(helper.make_opsetid("com.microsoft", 1))


def quantize(src):
    """d1-2B's mix: gate and up 4-bit, everything else (and the embedding) 8-bit."""
    import onnx
    from onnxruntime.quantization.matmul_nbits_quantizer import MatMulNBitsQuantizer
    m = onnx.load(src)
    names = [n.name for n in m.graph.node if n.op_type == "MatMul" and n.name]
    four = [n for n in names if any(f"/w{i}/" in n for i in (1, 3))]
    # The quantizer takes a MatMul when it is included *or* of a quantized op type: exclude the rest.
    q = MatMulNBitsQuantizer(m, bits=4, block_size=32, is_symmetric=False, accuracy_level=4,
                             nodes_to_exclude=[n for n in names if n not in four])
    q.process()
    q = MatMulNBitsQuantizer(q.model.model, bits=8, block_size=32, is_symmetric=False, accuracy_level=4)
    q.process()
    m = q.model.model
    quantize_embedding(m)
    bits = {}
    for n in m.graph.node:
        if n.op_type == "MatMulNBits":
            b = next(a.i for a in n.attribute if a.name == "bits")
            bits[b] = bits.get(b, 0) + 1
    print(f"MatMulNBits by bits: {bits}", file=sys.stderr)
    if bits.get(4) != len(four):
        raise ValueError(f"{bits.get(4)} 4-bit matrices, want {len(four)}")
    return m


def to_f16(m):
    """Float16 activations, the inputs and outputs still float32 (as d1-2B's q4f16)."""
    from onnxruntime.transformers.float16 import convert_float_to_float16
    return convert_float_to_float16(m, keep_io_types=True, disable_shape_infer=True,
                                    op_block_list=["SimplifiedLayerNormalization", "Softmax", "ReduceMean",
                                                   "Pow", "Sqrt", "Reciprocal", "Cos", "Sin"])


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("src")
    ap.add_argument("out")
    ap.add_argument("--check", action="store_true")
    ap.add_argument("--skip-export", action="store_true", help="reuse OUT/onnx/decoder.onnx")
    ap.add_argument("--skip-q4", action="store_true", help="reuse OUT/onnx/decoder_q4.onnx")
    ap.add_argument("--vision", help="onnx-community/d1-3B-ONNX's onnx/vision_encoder_quantized.onnx (and _data)")
    a = ap.parse_args()
    import onnx
    onnx_dir = os.path.join(a.out, "onnx")
    os.makedirs(onnx_dir, exist_ok=True)
    fp32 = os.path.join(onnx_dir, "decoder.onnx")
    if not a.skip_export:
        dec = load(a.src)
        print("exporting", file=sys.stderr)
        save(onnx.load(export(dec, fp32)), fp32)
        shutil.rmtree(fp32 + ".tmp")
        del dec
    print("quantizing", file=sys.stderr)
    q4 = os.path.join(onnx_dir, "decoder_q4.onnx")
    if not a.skip_q4:
        save(quantize(fp32), q4)
    print("float16", file=sys.stderr)
    save(to_f16(onnx.load(q4)), os.path.join(onnx_dir, "decoder_q4f16.onnx"))  # save() moved q4's weights out
    if a.vision:
        for suffix in ("", "_data"):
            shutil.copy(a.vision + suffix, os.path.join(onnx_dir, "vision_encoder_q8.onnx" + suffix))
        # the graph names its data file; rename it in the copy
        m = onnx.load(os.path.join(onnx_dir, "vision_encoder_q8.onnx"), load_external_data=False)
        for t in m.graph.initializer:
            for e in t.external_data:
                if e.key == "location":
                    e.value = "vision_encoder_q8.onnx_data"
        onnx.save(m, os.path.join(onnx_dir, "vision_encoder_q8.onnx"))
    for f in ("tokenizer.json", "tokenizer_config.json", "processor_config.json", "chat_template.jinja", "LICENSE"):
        shutil.copy(os.path.join(a.src, f), os.path.join(a.out, f))
    cfg = json.load(open(os.path.join(a.src, "config.json")))
    cfg.pop("auto_map", None)
    # what dcide's prompt builder reads (internal/d1/engine.go configFrom): d1-3B's prompt.py has no lead
    # before the answer, codes 00.. past 26 options, and "<image>" placeholders
    cfg.update({"d1_set_size": 16, "d1_layout": "tree", "d1_vision": "lfm2_vl", "d1_vision_max_pixels": 1024 * 1024,
                "d1_codes": 1, "d1_numbers": False, "d1_lead": "", "d1_image_token": "<image>",
                "d1_score_readout": "mean"})
    json.dump(cfg, open(os.path.join(a.out, "config.json"), "w"), indent=2)


if __name__ == "__main__":
    main()
