# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "onnx>=1.17",
#   "onnxruntime>=1.22",
#   "onnx-ir",
#   "numpy",
#   "safetensors",
#   "torch>=2.8",
# ]
#
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
#
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# ///
"""Export omlab/VLX-Decide-1.0-2B to ONNX for dcide: a decoder graph, and Qwen3.5-2B's vision encoder.

VLX-Decide is Qwen3.5-2B fine-tuned to decide one question per forward pass:
its full-attention layers see the whole prompt (non-causal; the Gated
DeltaNet layers keep their causal scan), and two readouts score the options
from the last hidden state - a 255-way code readout (one code A, B, ... per
option) and a pointer readout over each option's last token:

    logits[j] = readout[j] . h_last + gate * <W_q h_last, W_k h_option_j> / sqrt(256)

onnx-community's Qwen3.5-2B decoder (Qwen/Qwen3.5-2B, same architecture)
already runs Gated DeltaNet as an ONNX Scan. This rewrites that graph:

- VLX's weights in place of Qwen's (the RMSNorms stored as 1 + w, as there).
- Noncausal attention in place of GroupQueryAttention, which is causal.
- input_ids, position_ids (Qwen3.5's 3D rotary positions), vision_features
  (the vision encoder's rows for the picture and video placeholders, in
  order) and option_positions (each option's last token) in, with the mask
  and the empty caches made in the graph; the readouts after the final
  norm, and logits [options] out.

VLX's vision tower is Qwen3.5-2B's unchanged, so --vision copies
onnx-community's fp16 vision encoder beside the decoder.
It reads one picture, or one pair of video frames, a call: given a video's
whole grid it attends across frames, which Qwen's vision tower does not.

It is then quantized as LiquidAI quantizes d1 (MatMulNBits block 32: the
MLP's gate and up projections 4-bit, the rest 8-bit, the embedding 8-bit
GatherBlockQuantized); the readouts stay fp32.

    uv run export_vlx_decide.py --graph QWEN35_2B/onnx/decoder_model_merged_q4.onnx \\
        --weights VLX_DIR --out OUT

The graph needs only onnx-community's .onnx file, not its weights.
"""
import argparse
import json
import re
import shutil
from pathlib import Path

import numpy as np
import onnx
import torch
from onnx import TensorProto, helper, numpy_helper
from safetensors import safe_open

GROUP = {"attn": "self_attn", "gdn": "linear_attn", "mlp": "mlp"}


class Weights:
    def __init__(self, path: Path):
        self.f = safe_open(str(path), "pt")

    def __call__(self, key: str) -> np.ndarray:
        return self.f.get_tensor("language_model." + key).float().numpy()


def graphs(g: onnx.GraphProto):
    yield g
    for n in g.node:
        for a in n.attribute:
            if a.type == onnx.AttributeProto.GRAPH:
                yield from graphs(a.g)


def small_weight(name: str, w: Weights) -> np.ndarray | None:
    """The VLX value of one of the graph's non-matrix initializers, None for its constants."""
    m = re.fullmatch(r"model\.layers\.(\d+)\.(.+)", name)
    if not m:
        return None
    i, rest = m.groups()
    one_plus = {"input_layernorm.weight": "input_layernorm.weight",
                "post_attention_layernorm.weight": "post_attention_layernorm.weight",
                "attn.q_norm.layernorm.weight": "self_attn.q_norm.weight",
                "attn.k_norm.layernorm.weight": "self_attn.k_norm.weight"}
    if rest in one_plus:
        return 1.0 + w(f"layers.{i}.{one_plus[rest]}")
    if rest == "final_norm_layernorm.weight":
        return 1.0 + w("norm.weight")
    if rest == "gdn.A_neg_exp":
        return -np.exp(w(f"layers.{i}.linear_attn.A_log"))
    if rest in ("gdn.dt_bias", "gdn.norm.weight"):
        return w(f"layers.{i}.linear_attn.{rest[4:]}")
    if rest == "gdn.conv1d.weight":
        return w(f"layers.{i}.linear_attn.conv1d.weight").reshape(-1, 4)
    if rest == "gdn.conv1d.weight_3d":
        return w(f"layers.{i}.linear_attn.conv1d.weight")
    raise ValueError(f"no VLX weight for {name}")


def const(g, name, value, dtype=np.int64):
    g.initializer.append(numpy_helper.from_array(np.asarray(value, dtype=dtype), name))
    return name


def attention(g, gqa: onnx.NodeProto, heads: int, kv: int, dim: int) -> list[onnx.NodeProto]:
    """Noncausal grouped-query attention over GroupQueryAttention's q, k and v (rotated already)."""
    p = gqa.name or gqa.output[0]
    scale = next(a.f for a in gqa.attribute if a.name == "scale")
    rep = heads // kv
    q, k, v = gqa.input[:3]
    s4 = const(g, p + "/s4", [0, 0, kv, dim])
    n = [
        helper.make_node("Reshape", [q, const(g, p + "/sq", [0, 0, heads, dim])], [p + "/q4"]),
        helper.make_node("Transpose", [p + "/q4"], [p + "/qt"], perm=[0, 2, 1, 3]),
        helper.make_node("Reshape", [k, s4], [p + "/k4"]),
        helper.make_node("Transpose", [p + "/k4"], [p + "/kt"], perm=[0, 2, 3, 1]),  # [B, kv, dim, S]
        helper.make_node("Unsqueeze", [p + "/kt", const(g, p + "/ax2", [2])], [p + "/ku"]),
        helper.make_node("Expand", [p + "/ku", const(g, p + "/rep", [1, 1, rep, 1, 1])], [p + "/ke"]),
        helper.make_node("Reshape", [p + "/ke", const(g, p + "/sk", [0, heads, dim, -1])], [p + "/kh"]),
        helper.make_node("Reshape", [v, s4], [p + "/v4"]),
        helper.make_node("Transpose", [p + "/v4"], [p + "/vt"], perm=[0, 2, 1, 3]),  # [B, kv, S, dim]
        helper.make_node("Unsqueeze", [p + "/vt", p + "/ax2"], [p + "/vu"]),
        helper.make_node("Expand", [p + "/vu", p + "/rep"], [p + "/ve"]),
        helper.make_node("Reshape", [p + "/ve", const(g, p + "/sv", [0, heads, -1, dim])], [p + "/vh"]),
        helper.make_node("MatMul", [p + "/qt", p + "/kh"], [p + "/qk"]),
        helper.make_node("Mul", [p + "/qk", const(g, p + "/scale", scale, np.float32)], [p + "/qks"]),
        helper.make_node("Softmax", [p + "/qks"], [p + "/w"], axis=-1),
        helper.make_node("MatMul", [p + "/w", p + "/vh"], [p + "/o"]),
        helper.make_node("Transpose", [p + "/o"], [p + "/ot"], perm=[0, 2, 1, 3]),
        helper.make_node("Reshape", [p + "/ot", const(g, p + "/so", [0, 0, heads * dim])], [gqa.output[0]]),
    ]
    return n


def prune(g: onnx.GraphProto):
    def reads(x):
        out = set()
        for n in x.node:
            out.update(n.input)
            for a in n.attribute:
                if a.type == onnx.AttributeProto.GRAPH:
                    out |= reads(a.g)
        return out

    while True:
        used = reads(g) | {o.name for o in g.output}
        keep = [n for n in g.node if any(o in used for o in n.output if o)]
        if len(keep) == len(g.node):
            break
        del g.node[:]
        g.node.extend(keep)
    used = reads(g) | {o.name for o in g.output}
    inits = [t for t in g.initializer if t.name in used]
    del g.initializer[:]
    g.initializer.extend(inits)
    ins = [i for i in g.input if i.name in used]
    del g.input[:]
    g.input.extend(ins)


def rewrite(graph: Path, vlx: Path) -> onnx.ModelProto:
    cfg = json.loads((vlx / "config.json").read_text())["text_config"]
    heads, kv, dim = cfg["num_attention_heads"], cfg["num_key_value_heads"], cfg["head_dim"]
    w = Weights(vlx / "model.safetensors")
    m = onnx.load(str(graph), load_external_data=False)
    g = m.graph

    # Matrices: MatMulNBits over Qwen's weights becomes MatMul over VLX's, fp32.
    nodes = []
    for n in g.node:
        if n.op_type != "MatMulNBits":
            nodes.append(n)
            continue
        if n.output[0] == "logits":
            continue  # the LM head: VLX reads the hidden states
        mm = re.fullmatch(r"model_layers_(\d+)_(attn|gdn|mlp)_(\w+)_MatMul_weight_quant", n.input[1])
        if not mm:
            raise ValueError(f"unexpected MatMulNBits {n.name} over {n.input[1]}")
        i, grp, proj = mm.groups()
        name = f"vlx.layers.{i}.{GROUP[grp]}.{proj}"
        wt = w(f"layers.{i}.{GROUP[grp]}.{proj}.weight")  # [N, K]
        k_attr = next(a.i for a in n.attribute if a.name == "K")
        n_attr = next(a.i for a in n.attribute if a.name == "N")
        if wt.shape != (n_attr, k_attr):
            raise ValueError(f"{name}: VLX's {wt.shape}, the graph's [{n_attr}, {k_attr}]")
        g.initializer.append(numpy_helper.from_array(np.ascontiguousarray(wt.T), name))
        nodes.append(helper.make_node("MatMul", [n.input[0], name], list(n.output), name=name))
    del g.node[:]
    g.node.extend(nodes)

    # Every other weight in every (sub)graph.
    for sg in graphs(g):
        for t in sg.initializer:
            v = small_weight(t.name, w)
            if v is None:
                continue
            if tuple(v.shape) != tuple(t.dims):
                v = v.reshape(tuple(t.dims))
            t.CopyFrom(numpy_helper.from_array(v.astype(np.float32), t.name))
    theta = cfg["rope_parameters"]["rope_theta"]
    rot = int(dim * cfg["rope_parameters"]["partial_rotary_factor"])
    inv = 1.0 / theta ** (np.arange(0, rot, 2, dtype=np.float64) / rot)
    have = next(numpy_helper.to_array(t) for t in g.initializer if t.name == "model.inv_freq").reshape(-1)
    if not np.allclose(have, inv, rtol=1e-6):
        raise ValueError("VLX's rotary frequencies differ from the graph's")

    # Attention: noncausal, without the KV cache.
    nodes = []
    for n in g.node:
        nodes.extend(attention(g, n, heads, kv, dim) if n.op_type == "GroupQueryAttention" else [n])
    del g.node[:]
    g.node.extend(nodes)

    # Inputs: the ids, their 3D rotary positions (Qwen3.5's get_rope_index), the vision encoder's
    # features for the picture and video placeholders in prompt order, and the options' last
    # tokens. The mask and the empty caches are made here.
    vcfg = json.loads((vlx / "config.json").read_text())
    image_id, video_id = vcfg["image_token_id"], vcfg["video_token_id"]
    old = {i.name: i for i in g.input}
    del g.input[:]
    g.input.extend([
        helper.make_tensor_value_info("input_ids", TensorProto.INT64, [1, "sequence_length"]),
        helper.make_tensor_value_info("position_ids", TensorProto.INT64, [3, 1, "sequence_length"]),
        helper.make_tensor_value_info("vision_features", TensorProto.FLOAT, ["vision_tokens", cfg["hidden_size"]]),
        helper.make_tensor_value_info("option_positions", TensorProto.INT64, ["options"]),
    ])
    embed = w("embed_tokens.weight")
    g.initializer.append(numpy_helper.from_array(embed, "vlx.embed_tokens"))
    head = [
        helper.make_node("Gather", ["vlx.embed_tokens", "input_ids"], ["vlx/text_embeds"], name="vlx.embed_tokens/Gather"),
        helper.make_node("Shape", ["input_ids"], ["vlx/ids_shape"]),
        helper.make_node("ConstantOfShape", ["vlx/ids_shape"], ["attention_mask"],
                         value=numpy_helper.from_array(np.array([1], np.int64))),
        # vision_features replace the embeddings of the placeholders, in order.
        helper.make_node("Equal", ["input_ids", const(g, "vlx/image_id", image_id)], ["vlx/is_image"]),
        helper.make_node("Equal", ["input_ids", const(g, "vlx/video_id", video_id)], ["vlx/is_video"]),
        helper.make_node("Or", ["vlx/is_image", "vlx/is_video"], ["vlx/is_vision"]),
        helper.make_node("Squeeze", ["vlx/is_vision", const(g, "vlx/ax0", [0])], ["vlx/is_vision1"]),
        helper.make_node("NonZero", ["vlx/is_vision1"], ["vlx/where"]),  # [1, N]
        helper.make_node("Transpose", ["vlx/where"], ["vlx/where_t"], perm=[1, 0]),  # [N, 1]
        helper.make_node("Squeeze", ["vlx/text_embeds", "vlx/ax0"], ["vlx/embeds1"]),
        helper.make_node("ScatterND", ["vlx/embeds1", "vlx/where_t", "vision_features"], ["vlx/embeds_v"]),
        helper.make_node("Unsqueeze", ["vlx/embeds_v", "vlx/ax0"], ["inputs_embeds"]),
    ]
    for name, vi in old.items():
        if name in ("inputs_embeds", "attention_mask", "position_ids"):
            continue
        dims = [d.dim_value if d.HasField("dim_value") else (1 if "batch" in d.dim_param else 0)
                for d in vi.type.tensor_type.shape.dim]
        head.append(helper.make_node("ConstantOfShape", [const(g, f"vlx/shape/{name}", dims)], [name],
                                     value=numpy_helper.from_array(np.array([0], np.float32))))

    # Readouts over the final norm's output.
    hidden = "/model/layers.24/final_norm_layernorm/output_0"
    if not any(hidden in n.output for n in g.node):
        raise ValueError("no final norm")
    readout = safe_open(str(vlx / "readout.safetensors"), "pt").get_tensor("weight").float().numpy()
    ptr = safe_open(str(vlx / "pointer.safetensors"), "pt")
    wq, wk = ptr.get_tensor("query.weight").float().numpy(), ptr.get_tensor("key.weight").float().numpy()
    gate = float(ptr.get_tensor("gate").float().reshape(-1)[0])
    for name, value in (("vlx.readout", readout.T), ("vlx.pointer.query", wq.T), ("vlx.pointer.key", wk.T)):
        g.initializer.append(numpy_helper.from_array(np.ascontiguousarray(value), name))
    tail = [
        helper.make_node("Gather", [hidden, const(g, "vlx/minus1", -1)], ["vlx/last"], axis=1),  # [1, H]
        helper.make_node("MatMul", ["vlx/last", "vlx.readout"], ["vlx/code"], name="vlx.readout"),  # [1, 255]
        helper.make_node("Shape", ["option_positions"], ["vlx/k"]),
        helper.make_node("Slice", ["vlx/code", const(g, "vlx/zero1", [0]), "vlx/k", const(g, "vlx/ax1", [1])],
                         ["vlx/code_k"]),
        helper.make_node("Gather", [hidden, "option_positions"], ["vlx/pooled"], axis=1),  # [1, K, H]
        helper.make_node("MatMul", ["vlx/last", "vlx.pointer.query"], ["vlx/q"], name="vlx.pointer.query"),
        helper.make_node("MatMul", ["vlx/pooled", "vlx.pointer.key"], ["vlx/kk"], name="vlx.pointer.key"),
        helper.make_node("Unsqueeze", ["vlx/q", const(g, "vlx/axm1", [-1])], ["vlx/qc"]),  # [1, dim, 1]
        helper.make_node("MatMul", ["vlx/kk", "vlx/qc"], ["vlx/s"]),  # [1, K, 1]
        helper.make_node("Reshape", ["vlx/s", const(g, "vlx/row", [1, -1])], ["vlx/s2"]),
        helper.make_node("Mul", ["vlx/s2", const(g, "vlx/gate", gate / np.sqrt(wq.shape[0]), np.float32)],
                         ["vlx/ptr"]),
        helper.make_node("Add", ["vlx/code_k", "vlx/ptr"], ["vlx/z"]),
        helper.make_node("Reshape", ["vlx/z", const(g, "vlx/flat", [-1])], ["logits"]),
    ]
    nodes = head + list(g.node) + tail
    del g.node[:]
    g.node.extend(nodes)
    del g.output[:]
    g.output.append(helper.make_tensor_value_info("logits", TensorProto.FLOAT, ["options"]))
    prune(g)
    print(f"gate {gate:.4f}; {sum(1 for n in g.node if n.op_type == 'MatMul')} MatMuls")
    return m


def save(m, path: Path):
    path.parent.mkdir(parents=True, exist_ok=True)
    data = path.name + "_data"
    if (path.parent / data).exists():
        (path.parent / data).unlink()
    onnx.save(m, str(path), save_as_external_data=True, all_tensors_to_one_file=True, location=data,
              size_threshold=1024)


def quantize_embedding(m: onnx.ModelProto, gather: str):
    """An embedding Gather as 8-bit GatherBlockQuantized, laid out as LiquidAI's d1 graphs have it.

    ONNX Runtime's quantizer writes Gather at 4 bits only. The rows are quantized as MatMulNBits
    quantizes a [hidden, vocab] matrix (asymmetric, block 32), its blob read as [vocab, hidden].
    """
    from onnxruntime.quantization.matmul_nbits_quantizer import (DefaultWeightOnlyQuantConfig,
                                                                  DefaultWeightOnlyQuantizer)

    g = m.graph
    node = next(n for n in g.node if n.name == gather)
    init = next(t for t in g.initializer if t.name == node.input[0])
    e = numpy_helper.to_array(init)
    vocab, hidden = e.shape
    q = DefaultWeightOnlyQuantizer(DefaultWeightOnlyQuantConfig(block_size=32, is_symmetric=False, bits=8))
    packed, scales, zp = q.qbits_block_quant(np.ascontiguousarray(e.T))
    del e
    name = init.name
    g.initializer.remove(init)
    g.initializer.extend([numpy_helper.from_array(packed.reshape(vocab, hidden), name + "_q8"),
                          numpy_helper.from_array(scales.astype(np.float32), name + "_scales"),
                          numpy_helper.from_array(zp, name + "_zero_points")])
    new = helper.make_node("GatherBlockQuantized", [name + "_q8", node.input[1], name + "_scales", name + "_zero_points"],
                           list(node.output), name=gather, domain="com.microsoft",
                           bits=8, block_size=32, gather_axis=0, quantize_axis=1)
    nodes = [new if n.name == gather else n for n in g.node]
    del g.node[:]
    g.node.extend(nodes)


def quantize(src: Path, dst: Path):
    """d1-2B's mix: the MLP's gate and up projections 4-bit, the rest and the embedding 8-bit."""
    from onnxruntime.quantization.matmul_nbits_quantizer import MatMulNBitsQuantizer

    m = onnx.load(str(src))
    names = [n.name for n in m.graph.node if n.op_type == "MatMul" and n.name]
    four = [n for n in names if re.search(r"\.mlp\.(gate|up)_proj$", n)]
    keep = [n for n in names if n.startswith("vlx.readout") or n.startswith("vlx.pointer")]
    # The quantizer takes a MatMul when it is included *or* of a quantized op type: exclude the rest.
    q = MatMulNBitsQuantizer(m, bits=4, block_size=32, is_symmetric=False, accuracy_level=4,
                             nodes_to_exclude=[n for n in names if n not in four])
    q.process()
    q = MatMulNBitsQuantizer(q.model.model, bits=8, block_size=32, is_symmetric=False, accuracy_level=4,
                             nodes_to_exclude=keep)
    q.process()
    m = q.model.model
    quantize_embedding(m, "vlx.embed_tokens/Gather")
    bits = {}
    for n in m.graph.node:
        if n.op_type == "MatMulNBits":
            b = next(a.i for a in n.attribute if a.name == "bits")
            bits[b] = bits.get(b, 0) + 1
    print(f"MatMulNBits by bits: {bits}")
    if bits.get(4) != len(four):
        raise ValueError(f"{bits.get(4)} 4-bit matrices, want {len(four)}")
    save(m, dst)


def copy_vision(src: Path, dst: Path):
    """VLX's vision tower is Qwen3.5-2B's, unchanged (every visual.* tensor equal): onnx-community's fp16
    encoder of it, float32 in and out, as it is, its data file renamed to go with it. Its features are
    PyTorch's to cosine 1.0000 and it runs as fast on a CPU as the fp32 or 8-bit graphs; onnx-community's
    8-bit encoder strays to cosine 0.82-0.91, and 8-bit MatMulNBits to 0.994."""
    dst.parent.mkdir(parents=True, exist_ok=True)
    shutil.copy(src.with_name(src.name + "_data"), dst.with_name(dst.name + "_data"))
    m = onnx.load(str(src), load_external_data=False)
    for t in m.graph.initializer:
        for e in t.external_data:
            if e.key == "location":
                e.value = dst.name + "_data"
    onnx.save(m, str(dst))


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--graph", required=True, type=Path, help="onnx-community/Qwen3.5-2B-ONNX's decoder_model_merged_q4.onnx")
    ap.add_argument("--weights", required=True, type=Path, help="omlab/VLX-Decide-1.0-2B at the pinned revision")
    ap.add_argument("--out", required=True, type=Path)
    ap.add_argument("--fp32-only", action="store_true")
    ap.add_argument("--vision", type=Path,
                    help="onnx-community/Qwen3.5-2B-ONNX's onnx/vision_encoder_fp16.onnx (and _data beside it)")
    a = ap.parse_args()
    fp32 = a.out / "onnx" / "model.onnx"
    if not fp32.exists():
        save(rewrite(a.graph, a.weights), fp32)
    q4 = a.out / "onnx" / "model_q4.onnx"
    if not a.fp32_only and (not q4.exists() or q4.stat().st_mtime < fp32.stat().st_mtime):
        quantize(fp32, q4)
    for f in ("tokenizer.json", "tokenizer_config.json", "chat_template.jinja", "decision_config.json",
              "config.json", "preprocessor_config.json", "video_preprocessor_config.json", "LICENSE", "NOTICE"):
        shutil.copy(a.weights / f, a.out / f)
    if a.vision:
        copy_vision(a.vision, a.out / "onnx" / "vision_encoder_fp16.onnx")


if __name__ == "__main__":
    main()
