# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.14",
#   "safetensors",
#   "huggingface_hub",
#   "onnx>=1.20",
#   "numpy",
# ]
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# ///
"""Write Cloudflare/clef-2 as dcide's own ONNX release.

clef-2 is Qwen4-35B-A3B (40 layers of Gated DeltaNet or sparse attention, 256
experts a layer, four hyper-connected residual streams, and an n-gram table
of 160 million rows) under clef-flash's joint schema head. Nobody publishes a
graph of it, so this writes one, node by node, from transformers' qwen4_moe
and Cloudflare's joint_schema_model.py. Its inputs and outputs are
clef-flash's (export_clef_flash.py), so dcide runs both alike.

    onnx/model_q4.onnx            computes in fp32: the CPU and WebGPU
    onnx/model_q4bf16.onnx        computes in bf16, the precision clef-2 was
                                  trained in: CUDA, whose QMoE has no fp32
    onnx/model_q4.onnx_data       the weights, which both read
    onnx/model_q4.onnx_data_1     the n-gram table
    onnx/model_q4bf16.onnx_data   what only the bf16 graph reads

Experts are 4-bit (com.microsoft QMoE), other large matrices 8-bit
(MatMulNBits), both in blocks of 32 with zero points, each block's scale
picked for the least squared error; embeddings, routers, norms and the joint
head stay bf16. The n-gram table is 4-bit (--ngram-bits 8 for 8): a row is 37
(or 70) uint16, its codes, then each block's scale as fp16 bits, then zero
points, so that a lookup reads one place on disk. It and the embeddings are
read with a uint16 GatherND, which ONNX Runtime has for the CPU alone: that
keeps 14 GB out of a GPU's memory, whatever loads the graph.

Tensors are streamed: it needs less than 10 GB of memory, and 40 GB of disk
beside the checkpoint's 114.

    uv run export_clef2.py --dry-run                        # names and shapes only, from the Hub
    uv run export_clef2.py --weights CLEF2_DIR --out OUT
"""
import argparse
import json
import math
import re
import shutil
import sys
import time
from pathlib import Path

import numpy as np
import onnx
import torch
from onnx import TensorProto as T
from onnx import helper, numpy_helper

REPO, REVISION = "Cloudflare/clef-2", "0fe0dd34811ce7402715d7f37ea48ae3147394df"
# Qwen4's tokenizer as a tokenizer.json; clef-2 itself ships a tiktoken.model.
TOKENIZER_REPO, TOKENIZER_SHA256 = "Qwen/Qwen4-35B-A3B", "acfb8b5f1aefe5b6705cb33f4bd82e0525efcd6c26658f26a15397696983262e"
MS = "com.microsoft"
BLOCK = 32
MULTIPLE = 64  # input_ids' length is a multiple of this; the sparse attention's groups need 4
MAX_TOKENS = 8192
ELEM = {T.FLOAT: np.float32, T.INT64: np.int64, T.UINT8: np.uint8, T.UINT16: np.uint16}
SIZE = {T.FLOAT: 4, T.INT64: 8, T.UINT8: 1, T.UINT16: 2, T.BFLOAT16: 2}
LM = "model.language_model."


# ---- the checkpoint ----

class Checkpoint:
    """A folder of safetensors: its tensors' shapes, and their values as fp32."""

    def __init__(self, folder: Path):
        from safetensors import safe_open
        index = folder / "model.safetensors.index.json"
        files = sorted(set(json.loads(index.read_text())["weight_map"].values())) if index.exists() else ["model.safetensors"]
        self.shapes, self.where = {}, {}
        for f in files + ["joint_head.safetensors"]:
            h = safe_open(str(folder / f), "pt")
            for k in h.keys():
                name = "head." + k if f == "joint_head.safetensors" else k
                self.shapes[name] = tuple(h.get_slice(k).get_shape())
                self.where[name] = (folder / f, k)
        self.config = json.loads((folder / "config.json").read_text())
        self.head = json.loads((folder / "joint_head_config.json").read_text())

    def get(self, name, part=None) -> torch.Tensor:
        # Opened anew each time, so that pages already read are given back.
        from safetensors import safe_open
        path, key = self.where[name]
        with safe_open(str(path), "pt") as f:
            t = f.get_tensor(key) if part is None else f.get_slice(key)[part]
        return t if t.dtype == torch.int64 else t.float()


class Headers:
    """The checkpoint's shapes alone, read from the Hub: for --dry-run."""

    def __init__(self):
        from huggingface_hub import HfApi, hf_hub_download
        api = HfApi()
        self.shapes = {}
        for f, meta in api.get_safetensors_metadata(REPO, revision=REVISION).files_metadata.items():
            self.shapes.update({k: tuple(t.shape) for k, t in meta.tensors.items()})
        head = api.parse_safetensors_file_metadata(REPO, "joint_head.safetensors", revision=REVISION)
        self.shapes.update({"head." + k: tuple(t.shape) for k, t in head.tensors.items()})
        self.config = json.loads(Path(hf_hub_download(REPO, "config.json", revision=REVISION)).read_text())
        self.head = json.loads(Path(hf_hub_download(REPO, "joint_head_config.json", revision=REVISION)).read_text())

    def get(self, name, part=None):
        raise RuntimeError(f"a dry run read {name}")


# ---- quantization ----

SHRINK = {4: (1.0, 0.96, 0.92, 0.88, 0.84, 0.8, 0.76), 8: (1.0,)}


def quantize(w: torch.Tensor, bits: int):
    """[..., K] in blocks of 32 along K: codes and zero points (uint8, a code each) and fp32 scales.

    Asymmetric, 0 exact, as MatMulNBits and QMoE read it: (code - zero point) * scale. At 4 bits a
    block's range is also tried narrower, and the one with the least squared error kept."""
    top = 2 ** bits - 1
    b = w.reshape(*w.shape[:-1], w.shape[-1] // BLOCK, BLOCK)
    lo, hi = b.amin(-1, keepdim=True).clamp(max=0), b.amax(-1, keepdim=True).clamp(min=0)
    best = None
    for f in SHRINK[bits]:
        scale = (hi - lo) * f / top
        scale = torch.where(scale == 0, torch.ones_like(scale), scale)
        zp = (-lo * f / scale).round_().clamp_(0, top)
        q = (b / scale).round_().add_(zp).clamp_(0, top)
        err = ((q - zp) * scale - b).square_().sum(-1, keepdim=True)
        if best is None:
            best = [err, q, scale, zp]
            continue
        better = err < best[0]
        for i, new in enumerate((err, q, scale, zp)):
            best[i] = torch.where(better, new, best[i])
    _, q, scale, zp = best
    return q.to(torch.uint8), scale.squeeze(-1), zp.squeeze(-1).to(torch.uint8)


def nibbles(q: torch.Tensor) -> torch.Tensor:
    """Pairs of 4-bit codes along the last axis, the first in the low half."""
    if q.shape[-1] % 2:
        q = torch.nn.functional.pad(q, (0, 1))
    return q[..., ::2] | q[..., 1::2] << 4


def pack(q, bits):
    return nibbles(q) if bits == 4 else q


def bf16(t: torch.Tensor) -> bytes:
    return t.to(torch.bfloat16).contiguous().view(torch.int16).numpy().tobytes()


# ---- the files ----

class DataFile:
    """External data, appended to; a dry run only counts."""

    def __init__(self, path: Path, dry: bool):
        self.name, self.offset, self.f = path.name, 0, None if dry else open(path, "wb")

    def tensor(self, name, elem, dims, chunks) -> onnx.TensorProto:
        """chunks yields the tensor's bytes in order; it is not run in a dry run."""
        pad = -self.offset % 4096  # pages, so that a tensor can be mapped
        size = math.prod(dims) * SIZE[elem]
        t = onnx.TensorProto(name=name, data_type=elem, dims=list(dims), data_location=T.EXTERNAL)
        for k, v in (("location", self.name), ("offset", self.offset + pad), ("length", size)):
            e = t.external_data.add()
            e.key, e.value = k, str(v)
        if self.f:
            self.f.write(b"\0" * pad)
            wrote = 0
            for c in chunks():
                self.f.write(c)
                wrote += len(c)
            if wrote != size:
                raise ValueError(f"{name}: wrote {wrote} bytes of {size}")
        self.offset += pad + size
        return t


class Store:
    """Every tensor written, by name: the second graph reads what the first wrote."""

    def __init__(self, ck, out: Path, dry: bool):
        self.ck, self.out, self.dry, self.written, self.files = ck, out, dry, {}, {}

    def put(self, file, name, elem, dims, chunks):
        if name not in self.written:
            if file not in self.files:
                self.files[file] = DataFile(self.out / file, self.dry)
            self.written[name] = self.files[file].tensor(name, elem, dims, chunks)
        return self.written[name]

    def close(self):
        for f in self.files.values():
            if f.f:
                f.f.close()


# ---- the graph ----

class Builder:
    """clef-2's graph. t is the type it computes in; quant False writes fp32 matrices and MoE,
    to compare the graph itself with PyTorch."""

    def __init__(self, store: Store, name: str, shared: str, t=T.FLOAT, quant=True, ngram_bits=4):
        self.store, self.ck, self.t, self.quant, self.ngram_bits = store, store.ck, t, quant, ngram_bits
        self.name, self.shared, self.own = name, shared, name + "_data"
        self.nodes, self.inits, self.consts, self.n = [], {}, {}, 0
        c = self.ck.config["text_config"]
        self.c, self.H, self.HC = c, c["hidden_size"], c["hc_count"]
        self.eps = c["rms_norm_eps"]
        self.used = set()
        want = dict(hidden_act="silu", output_gate_type="sigmoid", attention_bias=False, indexer_compress_ratio=4,
                    indexer_kv_heads=1, ngram_size=3, tie_word_embeddings=False)
        for k, v in want.items():
            if c.get(k) != v:
                raise ValueError(f"config.json's {k} is {c.get(k)}: this graph is written for {v}")
        if not c.get("norm_topk_prob", True) or not c["rope_parameters"].get("mrope_interleaved"):
            raise ValueError("this graph is written for normalized routing and interleaved mrope")

    # nodes and constants

    def op(self, kind, *ins, out=1, domain="", name=None, **attrs):
        self.n += 1
        base = name or f"{kind}_{self.n}"
        outs = [base] if out == 1 else [f"{base}_{i}" for i in range(out)]
        self.nodes.append(helper.make_node(kind, list(ins), outs, name=base, domain=domain, **attrs))
        return outs[0] if out == 1 else outs

    def const(self, value, dtype=np.int64):
        a = np.asarray(value, dtype)
        key = (a.dtype.str, a.shape, a.tobytes())
        if key not in self.consts:
            name = f"const_{len(self.consts)}"
            self.consts[key] = name
            self.inits[name] = numpy_helper.from_array(a, name)
        return self.consts[key]

    def num(self, x):
        """A scalar in the graph's own type."""
        v = self.const(x, np.float32)
        if self.t == T.FLOAT:
            return v
        name = f"{v}_t"
        self.inits[name] = helper.make_tensor(name, self.t, [], [x])
        return name

    def shape(self, name):
        self.used.add(name)
        return self.ck.shapes[name]

    def raw(self, key, elem, dims, chunks, own=False, file=None):
        t = self.store.put(file or (self.own if own else self.shared), key, elem, dims, chunks)
        self.inits[key] = t
        return key

    def tensor(self, name, dims=None, t=None):
        """A checkpoint tensor, kept bf16 (its own precision) and widened in the graph to t."""
        dims, t = dims or self.shape(name), t or self.t
        self.used.add(name)
        key = self.raw(name, T.BFLOAT16, dims, lambda: [bf16(self.ck.get(name))])
        if t == T.BFLOAT16:
            return key
        done = f"{name}:{t}"
        if done not in self.consts:
            self.consts[done] = self.op("Cast", key, to=t)
        return self.consts[done]

    def value(self, name, fn, dims, t=None):
        """fn of a checkpoint tensor, computed in fp32 and kept as t."""
        t = t or self.t
        self.used.add(name)
        data = (lambda: [fn(self.ck.get(name)).numpy().tobytes()]) if t == T.FLOAT else (lambda: [bf16(fn(self.ck.get(name)))])
        return self.raw(f"{name}:{fn.__name__}:{t}", t, dims, data, own=self.t != T.FLOAT and t == self.t)

    def cast(self, x, t):
        return self.op("Cast", x, to=t)

    def to_float(self, x):
        return x if self.t == T.FLOAT else self.cast(x, T.FLOAT)

    def from_float(self, x):
        return x if self.t == T.FLOAT else self.cast(x, self.t)

    def reshape(self, x, *dims):
        return self.op("Reshape", x, self.const(dims))

    def silu(self, x):
        return self.op("Mul", x, self.op("Sigmoid", x))

    # layers

    def linear(self, x, name, bits=8):
        """x @ W^T for a checkpoint's [N, K] weight: 8-bit when it is large."""
        N, K = self.shape(name)
        if not self.quant or min(N, K) < 256 or name.endswith(("mlp.gate.weight", "index_qk_proj.weight")):
            key = self.raw(name + ":T", T.BFLOAT16, (K, N), lambda: [bf16(self.ck.get(name).T)])
            return self.op("MatMul", x, key if self.t == T.BFLOAT16 else self.cast(key, self.t))
        if K % BLOCK:
            raise ValueError(f"{name}: {K} columns are not whole blocks")
        made = {}  # accuracy_level 0: activations are not rounded to 8 bits, for a tenth more time

        def part(i):
            def run():
                if not made:
                    made["q"] = quantize(self.ck.get(name), bits)
                q, s, z = made["q"]
                if i == 0:
                    return [pack(q, bits).numpy().tobytes()]
                if i == 1:
                    return [s.numpy().tobytes() if self.t == T.FLOAT else bf16(s)]
                return [pack(z, bits).numpy().tobytes()]
            return run
        nb = K // BLOCK
        q = self.raw(f"{name}:q{bits}", T.UINT8, (N, nb, BLOCK * bits // 8), part(0))
        s = self.raw(f"{name}:scales:{self.t}", self.t, (N * nb,), part(1), own=self.t != T.FLOAT)
        z = self.raw(f"{name}:zp", T.UINT8, (N, (nb * bits + 7) // 8), part(2))
        return self.op("MatMulNBits", x, q, s, z, domain=MS, K=K, N=N, bits=bits, block_size=BLOCK, accuracy_level=0)

    def rms(self, x, size, scale=None):
        """x / sqrt(mean(x^2) + eps), times scale."""
        if scale is None:
            ones = f"ones_{size}_{self.t}"
            if ones not in self.inits:
                self.inits[ones] = helper.make_tensor(ones, self.t, [size], [1.0] * size)
            scale = ones
        return self.op("SimplifiedLayerNormalization", x, scale, axis=-1, epsilon=self.eps, stash_type=1)

    def norm(self, x, name):
        """Qwen4MoeTextRMSNorm: its weight is kept less 1."""
        d, = self.shape(name)
        return self.rms(x, d, self.value(name, plus_one, (d,)))

    def norm_streams(self, x, name):
        """The same over each hyper-connection stream: [1, S, HC*H] in, [1, S, HC, H] out."""
        d, = self.shape(name)
        y = self.rms(self.reshape(x, 0, 0, self.HC, self.H), self.H)
        return self.op("Mul", y, self.reshape(self.value(name, plus_one, (d,)), self.HC, self.H))

    def flat(self, x):
        return self.reshape(x, 0, 0, self.HC * self.H)

    def mix(self, x, p, combine=True):
        """Qwen4MoeTextGatedResidual: the streams mixed into a layer's input, and what each takes back."""
        y = self.norm_streams(x, p + "hc_norm.weight")
        f = self.flat(y)
        share = self.num(1 / self.HC)
        g = self.silu(self.op("Mul", self.linear(f, p + "input_mix_weight_down.weight"), share))
        g = self.op("Sigmoid", self.linear(g, p + "input_mix_weight_up.weight"))
        mixed = self.op("ReduceMean", self.op("Mul", self.reshape(g, 0, 0, self.HC, self.H), y), self.const([2]), keepdims=0)
        if not combine:
            return mixed
        w = self.op("Sigmoid", self.op("Mul", self.linear(f, p + "block_inject_weight.weight"), share))
        return mixed, self.op("Mul", w, self.num(2))

    def inject(self, x, y, w):
        add = self.op("Mul", self.op("Unsqueeze", y, self.const([2])), self.op("Unsqueeze", w, self.const([3])))
        return self.op("Add", x, self.flat(add))

    def causal_conv(self, x, name, dilation=1):
        """A depthwise convolution over the tokens so far, then SiLU: [1, S, C] in and out."""
        C, _, k = self.shape(name)
        y = self.op("Conv", self.op("Transpose", x, perm=[0, 2, 1]), self.tensor(name), group=C, kernel_shape=[k],
                    dilations=[dilation], pads=[(k - 1) * dilation, 0])
        return self.op("Transpose", self.silu(y), perm=[0, 2, 1])

    def delta_net(self, x, p):
        """Qwen4MoeTextGatedDeltaNet. The recurrence runs in fp32, as transformers runs it."""
        c = self.c
        hk, hv, dk, dv = (c[k] for k in ("linear_num_key_heads", "linear_num_value_heads", "linear_key_head_dim", "linear_value_head_dim"))
        y = self.causal_conv(self.linear(x, p + "in_proj_qkv.weight"), p + "conv1d.weight")
        q, k, v = self.op("Split", self.to_float(y), self.const([hk * dk, hk * dk, hv * dv]), out=3, axis=-1)
        # x / sqrt(sum(x^2) + 1e-6), written as an RMS norm
        unit = self.const(np.full(dk, 1 / math.sqrt(dk)), np.float32)

        def heads(z):
            z = self.op("SimplifiedLayerNormalization", self.reshape(z, 0, 0, hk, dk), unit, axis=-1, epsilon=1e-6 / dk, stash_type=1)
            z = self.op("Expand", self.op("Unsqueeze", z, self.const([3])), self.const([1, 1, hk, hv // hk, dk]))
            return self.reshape(z, 0, 0, hv * dk)
        beta = self.op("Sigmoid", self.to_float(self.linear(x, p + "in_proj_b.weight")))
        a = self.op("Add", self.to_float(self.linear(x, p + "in_proj_a.weight")), self.tensor(p + "dt_bias", t=T.FLOAT))
        decay = self.op("Mul", self.op("Softplus", a), self.value(p + "A_log", minus_exp, (hv,), t=T.FLOAT))
        y, _ = self.op("LinearAttention", heads(q), heads(k), v, "", decay, beta, out=2, domain=MS, q_num_heads=hv,
                       kv_num_heads=hv, update_rule="gated_delta", scale=1 / math.sqrt(dk))
        y = self.rms(self.reshape(self.from_float(y), 0, 0, hv, dv), dv, self.tensor(p + "norm.weight"))
        gate = self.op("Sigmoid", self.linear(x, p + "in_proj_z.weight"))
        return self.linear(self.op("Mul", self.reshape(y, 0, 0, hv * dv), gate), p + "out_proj.weight")

    def rope(self, x, cos, sin, size):
        """The first R of each head's features turned: x is [1, S, heads, size]."""
        h = self.R // 2
        a, b, rest = self.op("Split", x, self.const([h, h, size - 2 * h]), out=3, axis=-1)
        turned = [self.op("Sub", self.op("Mul", a, cos), self.op("Mul", b, sin)),
                  self.op("Add", self.op("Mul", b, cos), self.op("Mul", a, sin))]
        return self.op("Concat", *turned, rest, axis=-1)

    def positions(self):
        """The rotary angles, and what every token may see whatever the scores: shared by the layers."""
        r = self.c["rope_parameters"]
        self.R = int(self.c["head_dim"] * r["partial_rotary_factor"])
        half = self.R // 2
        inv = 1.0 / (r["rope_theta"] ** (torch.arange(0, self.R, 2, dtype=torch.float) / self.R))
        axis = np.zeros(half, np.int64)  # temporal, unless height or width claims it
        for dim, offset in ((1, 1), (2, 2)):
            axis[offset:r["mrope_section"][dim] * 3:3] = dim
        weights = np.stack([(axis == a) * inv.numpy() for a in range(3)]).astype(np.float32)  # [3, half]
        pos = self.op("Transpose", self.cast("position_ids", T.FLOAT), perm=[1, 0])  # [S, 3]
        ang = self.reshape(self.op("MatMul", pos, self.const(weights, np.float32)), 1, -1, 1, half)
        self.cos, self.sin = (self.from_float(self.op(f, ang)) for f in ("Cos", "Sin"))
        every4 = [self.const([v]) for v in (0, 2 ** 62, 1, 4)]
        self.cos4, self.sin4 = (self.op("Slice", z, every4[0], every4[1], every4[2], every4[3]) for z in (self.cos, self.sin))
        # A token sees the groups of four that end at or before it, and its own unfinished group.
        S = self.op("Gather", self.op("Shape", "input_ids"), self.const(1))
        self.S = S
        self.G = self.op("Div", S, self.const(4))
        t = self.op("Range", self.const(0), S, self.const(1))
        done = self.op("Unsqueeze", self.op("Div", self.op("Add", t, self.const(1)), self.const(4)), self.const([1]))
        g = self.op("Range", self.const(0), self.G, self.const(1))
        self.complete = self.cast(self.op("Less", g, done), T.FLOAT)  # [S, G]
        own = self.op("And", self.op("GreaterOrEqual", t, self.op("Mul", done, self.const(4))),
                      self.op("LessOrEqual", t, self.op("Unsqueeze", t, self.const([1]))))
        self.unfinished = self.cast(own, T.FLOAT)  # [S, S]
        self.budget = self.op("Unsqueeze", self.op("Min", self.G, self.const(self.c["indexer_budget"] // 4)), self.const([0]))
        self.sg = self.op("Concat", self.const([1]), self.op("Unsqueeze", S, self.const([0])), self.op("Unsqueeze", self.G, self.const([0])), axis=0)

    def seen(self, x, p):
        """Qwen4MoeTextQSAIndexer as a mask to add: each token keeps the groups of four it scores highest."""
        c = self.c
        heads, d = c["indexer_n_heads"], c["indexer_head_dim"]
        q, k = self.op("Split", self.linear(x, p + "index_qk_proj.weight"), self.const([heads * d, d]), out=2, axis=-1)
        q = self.rope(self.norm(self.reshape(q, 0, 0, heads, d), p + "q_layernorm.weight"), self.cos, self.sin, d)
        k = self.op("ReduceMean", self.reshape(self.to_float(k), 1, -1, 4, d), self.const([2]), keepdims=1)  # [1, G, 1, d]
        k = self.rope(self.norm(self.from_float(k), p + "k_layernorm.weight"), self.cos4, self.sin4, d)
        s = self.op("MatMul", self.to_float(self.op("Transpose", q, perm=[0, 2, 1, 3])),
                    self.to_float(self.op("Transpose", k, perm=[0, 2, 3, 1])))
        s = self.op("ReduceSum", self.op("Relu", s), self.const([1]), keepdims=0)  # [1, S, G], none below 0
        s = self.op("Sub", self.op("Mul", self.op("Add", s, self.const(1, np.float32)), self.complete), self.const(1, np.float32))
        _, best = self.op("TopK", s, self.budget, out=2, axis=-1)
        zeros = self.op("Expand", self.const(0, np.float32), self.sg)
        ones = self.op("Expand", self.const(1, np.float32), self.op("Shape", best))
        kept = self.op("Mul", self.op("ScatterElements", zeros, best, ones, axis=-1), self.complete)
        kept = self.op("Expand", self.op("Unsqueeze", kept, self.const([3])), self.const([1, 1, 1, 4]))
        kept = self.op("Add", self.reshape(kept, 1, 0, -1), self.unfinished)
        hide = self.op("Mul", self.op("Sub", self.op("Min", kept, self.const(1, np.float32)), self.const(1, np.float32)), self.const(1e9, np.float32))
        return self.from_float(self.op("Unsqueeze", hide, self.const([1])))

    def attention(self, x, p):
        """Qwen4MoeTextAttention, its key and value heads repeated for MultiHeadAttention."""
        c = self.c
        n, kv, d = c["num_attention_heads"], c["num_key_value_heads"], c["head_dim"]
        q, gate = self.op("Split", self.reshape(self.linear(x, p + "q_proj.weight"), 0, 0, n, 2 * d), self.const([d, d]), out=2, axis=-1)
        q = self.rope(self.norm(q, p + "q_norm.weight"), self.cos, self.sin, d)
        k = self.norm(self.reshape(self.linear(x, p + "k_proj.weight"), 0, 0, kv, d), p + "k_norm.weight")
        k = self.rope(k, self.cos, self.sin, d)
        v = self.reshape(self.linear(x, p + "v_proj.weight"), 0, 0, kv, d)

        def repeat(z):
            z = self.op("Expand", self.op("Unsqueeze", z, self.const([3])), self.const([1, 1, kv, n // kv, d]))
            return self.reshape(z, 0, 0, n * d)
        y = self.op("MultiHeadAttention", self.reshape(q, 0, 0, n * d), repeat(k), repeat(v), "", "", self.seen(x, p + "indexer."),
                    domain=MS, num_heads=n, scale=1 / math.sqrt(d))
        return self.linear(self.op("Mul", y, self.op("Sigmoid", self.reshape(gate, 0, 0, n * d))), p + "o_proj.weight")

    def experts(self, x, p):
        """Qwen4MoeTextSparseMoeBlock. MoE and QMoE take the router's logits, for all their
        input's name (router_probs), and normalize the chosen ones' themselves."""
        c = self.c
        E, I, H = c["num_experts"], c["moe_intermediate_size"], self.H
        up, down = p + "experts.gate_up_proj", p + "experts.down_proj"
        if self.shape(up) != (E, 2 * I, H) or self.shape(down) != (E, H, I):
            raise ValueError(f"{p}: experts of {self.shape(up)} and {self.shape(down)}")
        router = self.linear(self.reshape(x, -1, H), p + "gate.weight")
        attrs = dict(domain=MS, k=c["num_experts_per_tok"], activation_type="swiglu", swiglu_fusion=1, activation_alpha=1.0,
                     activation_beta=0.0, normalize_routing_weights=1)

        def expert(name, e):
            w = self.ck.get(name, e)
            if name == up:  # gate rows then up rows; the operator wants them in turn
                w = torch.stack([w[:I], w[I:]], dim=1).reshape(2 * I, H)
            return w
        if self.quant:
            made = {}

            def part(name, i):
                def run():
                    if name not in made:
                        out = ([], [], [])
                        for e in range(E):
                            q, s, z = quantize(expert(name, e), 4)
                            for o, b in zip(out, (nibbles(q.flatten(-2)).numpy().tobytes(),
                                                  s.numpy().tobytes() if self.t == T.FLOAT else bf16(s), nibbles(z).numpy().tobytes())):
                                o.append(b)
                        made[name] = list(out)
                    chunks, made[name][i] = made[name][i], None
                    return chunks
                return run
            ins = []
            for name, rows, cols in ((up, 2 * I, H), (down, H, I)):
                ins.append([self.raw(name + ":q4", T.UINT8, (E, rows, cols // 2), part(name, 0)),
                            self.raw(f"{name}:scales:{self.t}", self.t, (E, rows, cols // BLOCK), part(name, 1), own=self.t != T.FLOAT),
                            self.raw(name + ":zp", T.UINT8, (E, rows, cols // BLOCK // 2), part(name, 2))])
            a, b = ins
            y = self.op("QMoE", x, router, a[0], a[1], "", b[0], b[1], "", "", "", "", a[2], b[2], expert_weight_bits=4,
                        block_size=BLOCK, weights_prepacked=0, **attrs)
        else:
            ws = [self.raw(n + ":fp32", T.FLOAT, (E, r, k), lambda n=n: [expert(n, e).contiguous().numpy().tobytes() for e in range(E)])
                  for n, r, k in ((up, 2 * I, H), (down, H, I))]
            y = self.op("MoE", x, router, ws[0], "", ws[1], "", **attrs)
        s = p + "shared_expert."
        z = self.op("Mul", self.silu(self.linear(x, s + "gate_proj.weight")), self.linear(x, s + "up_proj.weight"))
        z = self.op("Mul", self.linear(z, s + "down_proj.weight"), self.op("Sigmoid", self.linear(x, p + "shared_expert_gate.weight")))
        return self.op("Add", y, z)

    def rows(self, key, dims, chunks, ids, file=None):
        """Rows of a uint16 table, on the CPU whatever the provider: ids [...] in, [..., dims[1]] out."""
        return self.op("GatherND", self.raw(key, T.UINT16, dims, chunks, file=file), self.op("Unsqueeze", ids, self.const([-1])))

    def embedding(self, name, ids):
        """bf16 rows of an embedding, as fp32."""
        dims = self.shape(name)
        bits = self.rows(name + ":bits", dims, lambda: [bf16(self.ck.get(name))], ids)
        return self.cast(self.op("BitCast", bits, to=T.BFLOAT16), T.FLOAT)

    def ngrams(self, p):
        """Qwen4MoeTextNGramEmbedding: each token's hashed bigrams and trigrams, 16 rows side by side."""
        c = self.c
        eos = c["eos_token_id"]
        eos = eos[0] if isinstance(eos, list) else eos
        mult, sizes, offsets = hashing(c)
        for key, want in (("layer_multipliers", mult), ("ngram_heads_vocab_sizes", sizes), ("ngram_heads_offsets", offsets)):
            if p + key in self.ck.shapes:
                self.used.add(p + key)
                if not self.store.dry and self.ck.get(p + key).tolist() != want:
                    raise ValueError(f"the checkpoint's {key} are not what its config gives")
        ids = "input_ids"
        first = self.op("Slice", self.op("Concat", self.const([[eos]]), ids, axis=1), self.const([0]), self.const([-1]), self.const([1]))
        second = self.op("Slice", self.op("Concat", self.const([[eos, eos]]), ids, axis=1), self.const([0]), self.const([-2]), self.const([1]))
        # An end of text starts the counting again: nothing before it is seen.
        second = self.op("Where", self.op("Equal", first, self.const(eos)), self.const(eos), second)
        h2 = self.op("BitwiseXor", self.op("Mul", ids, self.const(mult[0])), self.op("Mul", first, self.const(mult[1])))
        h3 = self.op("BitwiseXor", h2, self.op("Mul", second, self.const(mult[2])))
        per = c["heads_per_ngram"]
        at = [self.op("Mod", self.op("Unsqueeze", h, self.const([2])), self.const(sizes[i * per:(i + 1) * per])) for i, h in enumerate((h2, h3))]
        at = self.op("Add", self.op("Concat", *at, axis=-1), self.const(offsets))  # [1, S, 16]

        parts = sorted((k for k in self.ck.shapes if re.fullmatch(re.escape(p) + r"ngram_embedding\.(shard_\d+\.)?weight", k)),
                       key=lambda k: int((re.findall(r"shard_(\d+)", k) or [0])[0]))
        self.used.update(parts)
        total, d = sum(self.ck.shapes[k][0] for k in parts), self.ck.shapes[parts[0]][1]
        pad = c["make_ngram_vocab_size_divisible_by"]
        if total != math.ceil(sum(sizes) / pad) * pad or len(parts) not in (1, c["split_ngram_parts"]):
            raise ValueError(f"the n-gram table has {total} rows in {len(parts)} parts, for {sum(sizes)} n-grams")
        if not self.quant:
            y = self.embedding_parts(p + "ngram", parts, (total, d), at)
            return self.reshape(y, 0, 0, -1)
        bits, nb = self.ngram_bits, d // BLOCK
        codes, zps = d * bits // 16, nb * bits // 16  # in uint16
        if d % BLOCK or nb * bits % 16:
            raise ValueError(f"n-gram rows of {d} do not pack")

        def table():
            for k in parts:
                for a in range(0, self.ck.shapes[k][0], 1 << 20):
                    q, s, z = quantize(self.ck.get(k, slice(a, a + (1 << 20))), bits)
                    n = q.shape[0]
                    row = [pack(q.reshape(n, -1), bits).numpy().view("<u2"), s.numpy().astype("<f2").view("<u2"),
                           pack(z, bits).numpy().view("<u2")]
                    yield np.concatenate(row, axis=1).tobytes()
        row = self.rows(f"{p}ngram:q{bits}", (total, codes + nb + zps), table, at, file=self.shared + "_1")
        q, s, z = self.op("Split", row, self.const([codes, nb, zps]), out=3, axis=-1)
        s = self.cast(self.op("BitCast", s, to=T.FLOAT16), T.FLOAT)

        def unpack(x):
            """The codes in each uint16, low bits first."""
            x = self.op("Unsqueeze", self.cast(x, T.INT32), self.const([4]))
            each = self.const([1 << i for i in range(0, 16, bits)], np.int32)
            return self.cast(self.op("Mod", self.op("Div", x, each), self.const(1 << bits, np.int32)), T.FLOAT)
        heads = len(sizes)
        q = self.reshape(unpack(q), 0, 0, heads * nb, BLOCK)
        z, s = self.reshape(unpack(z), 0, 0, heads * nb, 1), self.reshape(s, 0, 0, heads * nb, 1)
        return self.reshape(self.op("Mul", self.op("Sub", q, z), s), 0, 0, heads * d)

    def embedding_parts(self, key, parts, dims, ids):
        bits = self.rows(key + ":bits", dims, lambda: (bf16(self.ck.get(k)) for k in parts), ids)
        return self.cast(self.op("BitCast", bits, to=T.BFLOAT16), T.FLOAT)

    def per_layer_embedding(self, x, p):
        """Qwen4MoeTextPLELayer: what the n-grams add to every stream."""
        HC, H = self.HC, self.H
        e = self.from_float(self.ngrams(p + "ple_embedding."))
        key = self.norm_streams(self.linear(e, p + "key_proj.weight"), p + "norm_key.weight")
        value = self.linear(e, p + "value_proj.weight")
        g = self.to_float(self.op("Mul", key, self.norm_streams(x, p + "norm_query.weight")))
        g = self.op("Mul", self.op("ReduceSum", g, self.const([3]), keepdims=1), self.const(1 / math.sqrt(H), np.float32))
        g = self.op("Mul", self.op("Sqrt", self.op("Max", self.op("Abs", g), self.const(1e-6, np.float32))), self.op("Sign", g))
        gated = self.op("Mul", self.from_float(self.op("Sigmoid", g)), self.op("Unsqueeze", value, self.const([2])))
        gated = self.flat(gated)
        local = self.causal_conv(self.flat(self.norm_streams(gated, p + "norm_conv.weight")), p + "conv1d.weight", self.c["ngram_size"])
        return self.op("Add", gated, local)

    def backbone(self):
        c, cfg = self.c, self.ck.config
        x = self.embedding(LM + "embed_tokens.weight", "input_ids")
        media = self.op("Or", self.op("Equal", "input_ids", self.const(cfg["image_token_id"])),
                        self.op("Equal", "input_ids", self.const(cfg["video_token_id"])))
        where = self.op("Transpose", self.op("NonZero", media), perm=[1, 0])
        x = self.from_float(self.op("ScatterND", x, where, "vision_features"))
        x = self.op("Concat", *[x] * self.HC, axis=-1)
        self.positions()
        for i, kind in enumerate(c["layer_types"]):
            p = f"{LM}layers.{i}."
            if i + 1 in c["ple_layer_ids"]:
                if c["ple_layer_ids"] != [i + 1]:
                    raise ValueError("this graph is written for one n-gram layer")
                x = self.op("Add", x, self.per_layer_embedding(x, p + "ple."))
            y, w = self.mix(x, p + "attn_hyper_connection.")
            if kind == "linear_attention":
                y = self.delta_net(y, p + "linear_attn.")
            elif kind in ("full_attention", "indexed_attention"):
                y = self.attention(y, p + "self_attn.")
            else:
                raise ValueError(f"layer {i} is {kind}")
            x = self.inject(x, y, w)
            y, w = self.mix(x, p + "mlp_hyper_connection.")
            x = self.inject(x, self.experts(y, p + "mlp."), w)
            if not self.store.dry:
                print(f"  {self.name}: layer {i + 1} of {len(c['layer_types'])}, {time.time() - START:.0f} s", flush=True)
        return self.to_float(self.mix(x, LM + "hyper_connection_mixer.", combine=False))

    # the joint head: fp32 throughout

    def head_tensor(self, name):
        return self.tensor("head." + name, t=T.FLOAT)

    def head_linear(self, x, name, bias=True):
        N, K = self.shape(f"head.{name}.weight")
        key = self.raw(f"head.{name}.weight:T", T.BFLOAT16, (K, N), lambda: [bf16(self.ck.get(f"head.{name}.weight").T)])
        y = self.op("MatMul", x, self.cast(key, T.FLOAT))
        return self.op("Add", y, self.head_tensor(name + ".bias")) if bias else y

    def layer_norm(self, x, name):
        return self.op("LayerNormalization", x, self.head_tensor(name + ".weight"), self.head_tensor(name + ".bias"), axis=-1, epsilon=1e-5)

    def torch_attention(self, q, kv, name):
        """torch.nn.MultiheadAttention over [1, n, width]."""
        W = self.ck.head["width"]
        self.shape(f"head.{name}.in_proj_weight")
        cut = []
        for i in range(3):
            key = self.raw(f"head.{name}.in_proj_weight:{i}", T.BFLOAT16, (W, W),
                           lambda i=i: [bf16(self.ck.get(f"head.{name}.in_proj_weight")[i * W:(i + 1) * W].T)])
            cut.append(self.cast(key, T.FLOAT))
        biases = self.op("Split", self.head_tensor(name + ".in_proj_bias"), self.const([W, W, W]), out=3, axis=0)
        ins = [self.op("Add", self.op("MatMul", z, w), b) for z, w, b in zip((q, kv, kv), cut, biases)]
        return self.head_linear(self.op("MultiHeadAttention", *ins, domain=MS, num_heads=self.ck.head["heads"]), name + ".out_proj")

    def gelu_mlp(self, x, first, second):
        return self.head_linear(self.op("Gelu", self.head_linear(x, first), approximate="none"), second)

    def unit(self, x, eps):
        """x / max(|x|, eps) along the last axis."""
        n = self.op("ReduceL2", x, self.const([-1]), keepdims=1)
        return self.op("Div", x, self.op("Max", n, self.const(eps, np.float32)))

    def span_means(self, spans, values):
        """The mean of values [n, d] over each [start, end) of spans: [m, d]."""
        start, end = self.op("Split", spans, self.const([1, 1]), out=2, axis=1)
        inside = self.op("And", self.op("GreaterOrEqual", "token_positions", start), self.op("Less", "token_positions", end))
        w = self.op("Div", self.cast(inside, T.FLOAT), self.cast(self.op("Sub", end, start), T.FLOAT))
        return self.op("MatMul", w, values)

    def joint_head(self, hidden):
        """JointSchemaHead over one record: a logit per option."""
        W, lin = self.ck.head["width"], self.head_linear
        h = self.op("Gather", self.op("Squeeze", hidden, self.const([0])), "token_positions", axis=0)
        h = self.layer_norm(h, "hidden_norm")  # [n, H]
        memory = self.op("Unsqueeze", lin(h, "memory_projection", False), self.const([0]))
        last = self.op("Gather", h, self.const([-1]), axis=0)  # [1, H]
        questions = self.span_means("question_spans", h)
        ids = self.op("Gather", self.op("Squeeze", "input_ids", self.const([0])), "token_positions", axis=0)
        lexical = self.span_means("option_spans", self.embedding("lm_head.weight", ids))
        of = lambda x: self.op("Gather", x, "option_question", axis=0)  # a question's row for each of its options

        o = self.op("Add", self.op("Add", lin(self.span_means("option_spans", h), "option_context_projection", False),
                                   lin(lexical, "option_lexical_projection", False)),
                    of(lin(questions, "option_question_projection", False)))
        o = self.op("Unsqueeze", o, self.const([0]))
        for i in range(self.ck.head["routing_layers"]):
            p = f"evidence_layers.{i}."
            o = self.op("Add", o, self.torch_attention(self.layer_norm(o, p + "query_norm"), self.layer_norm(memory, p + "memory_norm"), p + "attention"))
            o = self.op("Add", o, self.gelu_mlp(self.layer_norm(o, p + "feedforward_norm"), p + "feedforward.0", p + "feedforward.3"))
        o = self.op("Squeeze", o, self.const([0]))  # [options, W]

        base = lin(questions, "question_projection", False)
        fit = self.op("Mul", self.op("ReduceSum", self.op("Mul", o, of(base)), self.const([1]), keepdims=0), self.const(1 / math.sqrt(W), np.float32))
        nq = self.op("Gather", self.op("Shape", "question_types"), self.const([0]))
        mine = self.op("Equal", self.op("Unsqueeze", self.op("Range", self.const(0), self.op("Squeeze", nq), self.const(1)), self.const([1])), "option_question")
        share = self.op("Softmax", self.op("Where", mine, fit, self.const(-1e30, np.float32)), axis=-1)  # [questions, options]
        f = self.op("Add", base, self.layer_norm(self.op("MatMul", share, o), "option_summary_norm"))
        f = self.op("Add", f, lin(last, "global_projection", False))
        f = self.op("Add", f, self.op("Gather", self.head_tensor("type_embedding.weight"), "question_types", axis=0))
        f = self.op("Unsqueeze", f, self.const([0]))
        for i in range(self.ck.head["layers"]):
            p = f"layers.{i}."
            y = self.layer_norm(f, p + "norm1")
            f = self.op("Add", f, self.torch_attention(y, y, p + "self_attn"))
            f = self.op("Add", f, self.torch_attention(self.layer_norm(f, p + "norm2"), memory, p + "multihead_attn"))
            f = self.op("Add", f, self.gelu_mlp(self.layer_norm(f, p + "norm3"), p + "linear1", p + "linear2"))
        f = of(self.layer_norm(self.op("Squeeze", f, self.const([0])), "field_norm"))
        o = self.layer_norm(o, "option_norm")

        dot = lambda a, b: self.op("ReduceSum", self.op("Mul", a, b), self.const([1]), keepdims=0)
        scale = lambda n: self.op("Exp", self.op("Min", self.head_tensor(n), self.const(math.log(100.0), np.float32)))
        prior = self.op("Mul", dot(self.unit(lexical, 1e-12), of(self.unit(self.op("Add", questions, last), 1e-12))), scale("prior_logit_scale"))
        joint = self.op("Mul", dot(self.unit(f, 1e-8), self.unit(o, 1e-8)), scale("joint_logit_scale"))
        features = self.op("Concat", f, o, self.op("Mul", f, o), self.op("Abs", self.op("Sub", f, o)), axis=-1)
        rest = self.op("Squeeze", self.gelu_mlp(features, "residual_scorer.0", "residual_scorer.3"), self.const([1]))
        joint = self.op("Mul", self.op("Add", joint, rest), self.op("Sigmoid", self.head_tensor("residual_gate")))
        self.op("Add", prior, joint, name="logits")

    def model(self) -> onnx.ModelProto:
        self.joint_head(self.backbone())
        i64 = lambda n, *d: helper.make_tensor_value_info(n, T.INT64, list(d))
        ins = [i64("input_ids", 1, "seq"), i64("token_positions", "tokens"), i64("position_ids", 3, "seq"),
               helper.make_tensor_value_info("vision_features", T.FLOAT, ["vision_tokens", self.H]),
               i64("question_spans", "questions", 2), i64("question_types", "questions"),
               i64("option_spans", "options", 2), i64("option_question", "options")]
        g = helper.make_graph(self.nodes, "clef-2", ins, [helper.make_tensor_value_info("logits", T.FLOAT, ["options"])],
                              list(self.inits.values()))
        return helper.make_model(g, opset_imports=[helper.make_opsetid("", 26), helper.make_opsetid(MS, 1)], ir_version=11,
                                 producer_name="dcide export_clef2.py")

    def unread(self):
        """The checkpoint's tensors that no node reads: only the vision tower's and the draft layer's may be."""
        return sorted(k for k in self.ck.shapes if k not in self.used and not k.startswith(("model.visual.", "mtp.")))


def plus_one(w):
    return w + 1


def minus_exp(w):
    return -w.exp()


def hashing(c):
    """The n-gram hash's multipliers, and each head's rows and first row (modeling_qwen4_moe.py)."""
    mask = (1 << 64) - 1

    def splitmix(v):
        v = (v + 0x9E3779B97F4A7C15) & mask
        v = ((v ^ (v >> 30)) * 0xBF58476D1CE4E5B9) & mask
        v = ((v ^ (v >> 27)) * 0x94D049BB133111EB) & mask
        return (v ^ (v >> 31)) & mask
    half = max(1, ((1 << 63) - 1) // c["vocab_size"] // 2)
    seed = c.get("seed", 1234)
    mult = [2 * (splitmix((seed + 0x9E3779B97F4A7C15 * (i + 1)) & mask) % half) + 1 for i in range(c["ngram_size"])]

    def prime(v):
        return v > 1 and all(v % d for d in range(2, math.isqrt(v) + 1))
    sizes, v = [], c["ngram_vocab_size_base"] - 1
    for _ in range((c["ngram_size"] - 1) * c["heads_per_ngram"]):
        v += 1
        while not prime(v):
            v += 1
        sizes.append(v)
    return mult, sizes, [sum(sizes[:i]) for i in range(len(sizes))]


# ---- the release ----

def decision(cfg) -> dict:
    """decision.json: what dcide reads of it, and the graph's contract for others."""
    H = cfg["text_config"]["hidden_size"]
    i64 = lambda shape, note: dict(dtype="int64", shape=shape, note=note)
    return dict(
        engine="onnx", family="clef", layout="clef-joint-v1", model="clef-2",
        upstream=dict(repo=REPO, revision=REVISION, code="joint_schema_model.py (encode_record, JointSchemaHead)"),
        contract=dict(
            inputs=dict(
                input_ids=i64([1, "seq"], "the request's ids; seq a multiple of 64; right-pad with the pad id"),
                token_positions=i64(["tokens"], "0..tokens-1"),
                position_ids=i64([3, "seq"], "3D rotary positions (get_rope_index) for every id, padding included"),
                vision_features=dict(dtype="float32", shape=["vision_tokens", H],
                                     note="the vision encoder's rows for the <|image_pad|> and <|video_pad|> ids, in order"),
                question_spans=i64(["questions", 2], "instruction tokens [start, end) per question"),
                question_types=i64(["questions"], "type_index"),
                option_spans=i64(["options", 2], "option tokens [start, end), every question's options in order"),
                option_question=i64(["options"], "the question index of each option")),
            outputs=dict(logits=dict(dtype="float32", shape=["options"], note="raw option logits")),
            seq_multiple=MULTIPLE, attention="causal; no mask input"),
        max_tokens=MAX_TOKENS, pad=cfg["text_config"]["pad_token_id"] or 248044,
        type_index=dict(noul=0, choice=1, score=2),
        option_logits=dict(noul="[true, false]", choice="labels sorted by code point", score="levels in order"),
        media=dict(image_token_id=cfg["image_token_id"], video_token_id=cfg["video_token_id"], hidden=H,
                   vision="onnx/vision_encoder_fp16.onnx (export_qwen35_vision.py)"))


def write(ck, out: Path, dry=False, quant=True, ngram_bits=4, cuda=True):
    """The graphs, into out/onnx."""
    folder = out / "onnx"
    if not dry:
        folder.mkdir(parents=True, exist_ok=True)
    store = Store(ck, folder, dry)
    base = "model_q4.onnx" if quant else "model.onnx"
    made = []
    graphs = [(base, T.FLOAT)] + ([("model_q4bf16.onnx", T.BFLOAT16)] if cuda and quant else [])
    for name, t in graphs:
        b = Builder(store, name, base + "_data", t, quant, ngram_bits)
        m = b.model()
        if b.unread():
            raise ValueError(f"the graph leaves out {b.unread()[:8]}")
        if not dry:
            onnx.save(m, str(folder / name))
        made.append(m)
        print(f"{name}: {len(m.graph.node)} nodes, {len(m.SerializeToString()) / 1e6:.1f} MB")
    store.close()
    for f in store.files.values():
        print(f"{f.name}: {f.offset / 1e9:.2f} GB")
    return made, sum(f.offset for f in store.files.values())


START = time.time()


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--weights", type=Path, help=f"{REPO} at {REVISION}")
    ap.add_argument("--out", type=Path, help="the release to write")
    ap.add_argument("--tokenizer", type=Path, help=f"{TOKENIZER_REPO}'s tokenizer-compat/tokenizer.json (else downloaded)")
    ap.add_argument("--ngram-bits", type=int, choices=(4, 8), default=4)
    ap.add_argument("--dry-run", action="store_true", help="build the graphs from the tensors' names and shapes on the Hub, writing nothing")
    a = ap.parse_args()
    if a.dry_run:
        write(Headers(), Path("."), dry=True, ngram_bits=a.ngram_bits)
        return
    if not a.weights or not a.out:
        ap.error("--weights and --out are needed (or --dry-run)")
    ck = Checkpoint(a.weights)
    tokenizer = a.tokenizer
    if tokenizer is None:
        from huggingface_hub import hf_hub_download
        tokenizer = Path(hf_hub_download(TOKENIZER_REPO, "tokenizer-compat/tokenizer.json"))
    import hashlib
    if hashlib.sha256(tokenizer.read_bytes()).hexdigest() != TOKENIZER_SHA256:
        raise SystemExit(f"{tokenizer} is not the tokenizer.json dcide was checked with")
    _, size = write(ck, a.out, dry=True, ngram_bits=a.ngram_bits)
    a.out.mkdir(parents=True, exist_ok=True)
    free = shutil.disk_usage(a.out).free
    if free < size * 1.05:
        raise SystemExit(f"{a.out} has {free / 1e9:.0f} GB free; the release takes {size / 1e9:.0f}")
    with torch.inference_mode():
        write(ck, a.out, ngram_bits=a.ngram_bits)
    (a.out / "decision.json").write_text(json.dumps(decision(ck.config), indent=2, ensure_ascii=False) + "\n")
    (a.out / "calibration.json").write_text(json.dumps(dict(
        temperature=[1.0, 1.0, 1.0], temperature_by_options={},
        source="none: upstream answers with a plain softmax of the head's logits"), indent=2) + "\n")
    shutil.copy(tokenizer, a.out / "tokenizer.json")
    for f in ("tokenizer_config.json", "LICENSE", "joint_head_config.json", "config.json", "preprocessor_config.json",
              "video_preprocessor_config.json"):
        shutil.copy(a.weights / f, a.out / f)
    print(f"wrote {a.out} in {(time.time() - START) / 60:.0f} minutes")


if __name__ == "__main__":
    sys.exit(main())
