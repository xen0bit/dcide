# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "onnx>=1.17",
#   "onnxruntime>=1.22",
#   "onnx-ir",
#   "numpy",
#   "ml_dtypes",
# ]
# ///
"""Quantize Ollaya's clef-flash graph into dcide's own clef-flash ONNX release.

Ollaya (ollaya-dev/clef) exports Cloudflare/clef-flash - a 9B Qwen3.5 backbone
and its joint schema head, joint_schema_model.py - as an fp32 graph whose bf16
weights are read from Cloudflare's own safetensors by byte offset; Ollaya
checked it against the authors' code to 4.3e-5. That graph needs 19 GB of
weights and computes them in fp32. This writes the same graph with the
backbone's matrices quantized as LiquidAI quantizes d1 (MatMulNBits, block 32,
asymmetric): the MLP's gate and up projections at 4 bits, its down projection
and the attention and linear-attention projections at 8 bits. The embeddings,
the LM head (which the joint head reads as option embeddings), the norms, the
short convolutions and the joint head stay bf16. Weights are streamed from the
shards one at a time, so the conversion needs a few GB of memory.

    uv run internal/tools/quantize/export_clef_flash.py \\
        --graph OLLAYA/flash/model-fp32.onnx --weights CLEF-FLASH-DIR --out OUT
"""
import argparse
import json
import os
import re
import shutil
from pathlib import Path

import numpy as np
import onnx
from onnx import TensorProto, helper, numpy_helper
from onnxruntime.quantization.matmul_nbits_quantizer import DefaultWeightOnlyQuantConfig, DefaultWeightOnlyQuantizer

BLOCK = 32
FOUR_BIT = re.compile(r"\.mlp\.(gate_proj|up_proj)\.weight$")
BACKBONE = re.compile(r"language_model\.layers\.\d+\.")


class Writer:
    """Appends tensors to one external data file, aligned, and returns their protos."""

    def __init__(self, path: Path):
        self.path, self.f, self.offset = path, open(path, "wb"), 0

    def add(self, name: str, data_type: int, dims, raw: bytes) -> onnx.TensorProto:
        pad = (-self.offset) % 64
        if pad:
            self.f.write(b"\0" * pad)
            self.offset += pad
        t = onnx.TensorProto(name=name, data_type=data_type, dims=list(dims))
        t.data_location = TensorProto.EXTERNAL
        for k, v in (("location", self.path.name), ("offset", str(self.offset)), ("length", str(len(raw)))):
            e = t.external_data.add()
            e.key, e.value = k, v
        self.f.write(raw)
        self.offset += len(raw)
        return t

    def close(self):
        self.f.close()


def source(t: onnx.TensorProto, weights: Path) -> tuple[Path, int, int]:
    """An Ollaya initializer's shard, offset and length: its name is w:FILE:TENSOR."""
    m = re.match(r"w:([^:]+):", t.name)
    if not m:
        raise ValueError(f"{t.name}: not a w:FILE:TENSOR initializer")
    d = {e.key: e.value for e in t.external_data}
    return weights / m.group(1), int(d.get("offset", 0)), int(d["length"])


def read(t: onnx.TensorProto, weights: Path) -> bytes:
    path, offset, length = source(t, weights)
    with open(path, "rb") as f:
        f.seek(offset)
        b = f.read(length)
    if len(b) != length:
        raise ValueError(f"{t.name}: {path} is short")
    return b


def bf16_to_f32(raw: bytes, dims) -> np.ndarray:
    u = np.frombuffer(raw, dtype=np.uint16).astype(np.uint32) << 16
    return u.view(np.float32).reshape(dims)


def subgraph_inputs(g: onnx.GraphProto) -> set[str]:
    """Every name a graph's nodes read, its subgraphs' included."""
    out = set()
    for n in g.node:
        out.update(n.input)
        for a in n.attribute:
            if a.type == onnx.AttributeProto.GRAPH:
                out |= subgraph_inputs(a.g)
            elif a.type == onnx.AttributeProto.GRAPHS:
                for sg in a.graphs:
                    out |= subgraph_inputs(sg)
    return out


def prune(g: onnx.GraphProto):
    """Drops nodes and initializers nothing reads any more."""
    while True:
        used = subgraph_inputs(g) | {o.name for o in g.output}
        keep = [n for n in g.node if any(o in used for o in n.output if o)]
        if len(keep) == len(g.node):
            break
        del g.node[:]
        g.node.extend(keep)
    used = subgraph_inputs(g)
    inits = [t for t in g.initializer if t.name in used]
    del g.initializer[:]
    g.initializer.extend(inits)


def multimodal(m: onnx.ModelProto, weights: Path) -> onnx.ModelProto:
    """Lets Ollaya's text-only graph read pictures and video as Qwen3.5 does.

    - position_ids [3, seq], int64: Qwen3.5's 3D rotary positions (get_rope_index), for every id
      input_ids holds, padding included. The graph turned 0..seq-1 into its rotary angles; it now
      takes each angle's axis from mrope_section, interleaved (temporal, height, width, temporal,
      ...), as Qwen3_5TextRotaryEmbedding does. Text alone has the same position on all three
      axes, so its answers do not change.
    - vision_features [vision_tokens, hidden], float32: the vision encoder's rows, which replace
      the embeddings of the <|image_pad|> and <|video_pad|> ids, in order.
    """
    cfg = json.loads((weights / "config.json").read_text())
    text = cfg["text_config"]
    rope = text["rope_parameters"]
    if not rope.get("mrope_interleaved"):
        raise ValueError("this graph rewrite knows interleaved mrope only")
    g = m.graph
    prod = {o: n for n in g.node for o in n.output}
    mul, embed = prod.get("mul_8"), prod.get("embedding")
    if mul is None or mul.op_type != "Mul" or embed is None or embed.op_type != "Cast":
        raise ValueError("Ollaya's graph has changed: no rotary mul_8 or widened embedding")
    inv_freq = next(i for i in mul.input if i != "unsqueeze" and i in prod)  # Unsqueeze(trunk.inv_freq)
    half = int(text["head_dim"] * rope["partial_rotary_factor"]) // 2
    section = rope["mrope_section"]
    axis = np.zeros(half, np.int64)  # temporal unless height or width claims it
    for dim, offset in ((1, 1), (2, 2)):
        axis[offset:section[dim] * 3:3] = dim
    onehot = np.stack([(axis == a) for a in range(3)]).astype(np.float32)[:, None, :]  # [3, 1, half]

    def const(name, value):
        g.initializer.append(numpy_helper.from_array(np.asarray(value), name))
        return name

    nodes = [
        helper.make_node("Cast", ["position_ids"], ["mm/pos_f"], to=TensorProto.FLOAT),
        helper.make_node("Unsqueeze", ["mm/pos_f", const("mm/ax2", np.array([2], np.int64))], ["mm/pos3"]),
        helper.make_node("Mul", ["mm/pos3", inv_freq], ["mm/freqs3"]),  # [3, seq, half]
        helper.make_node("Mul", ["mm/freqs3", const("mm/onehot", onehot)], ["mm/picked"]),
        helper.make_node("ReduceSum", ["mm/picked", const("mm/ax0", np.array([0], np.int64))], ["mul_8"],
                         keepdims=0),
        helper.make_node("Equal", ["input_ids", const("mm/image_id", np.array(cfg["image_token_id"], np.int64))],
                         ["mm/is_image"]),
        helper.make_node("Equal", ["input_ids", const("mm/video_id", np.array(cfg["video_token_id"], np.int64))],
                         ["mm/is_video"]),
        helper.make_node("Or", ["mm/is_image", "mm/is_video"], ["mm/is_vision"]),
        helper.make_node("NonZero", ["mm/is_vision"], ["mm/where"]),  # [2, N]: batch, position
        helper.make_node("Transpose", ["mm/where"], ["mm/where_t"], perm=[1, 0]),
        helper.make_node("ScatterND", ["mm/embedding_text", "mm/where_t", "vision_features"], ["embedding"]),
    ]
    embed.output[0] = "mm/embedding_text"
    at = list(g.node).index(mul)
    g.node.remove(mul)
    for i, n in enumerate(nodes[:5]):
        g.node.insert(at + i, n)
    at = list(g.node).index(embed) + 1
    for i, n in enumerate(nodes[5:]):
        g.node.insert(at + i, n)
    g.input.extend([
        helper.make_tensor_value_info("position_ids", TensorProto.INT64, [3, "64*chunks"]),
        helper.make_tensor_value_info("vision_features", TensorProto.FLOAT, ["vision_tokens", text["hidden_size"]]),
    ])
    prune(g)
    return m


def describe_media(decision: dict, weights: Path) -> dict:
    """decision.json's contract, with the inputs multimodal() adds."""
    cfg = json.loads((weights / "config.json").read_text())
    ins = decision["contract"]["inputs"]
    ins["position_ids"] = dict(dtype="int64", shape=[3, "seq"],
                               note="Qwen3.5's 3D rotary positions (get_rope_index) for every id, padding included")
    ins["vision_features"] = dict(dtype="float32", shape=["vision_tokens", cfg["text_config"]["hidden_size"]],
                                  note="the vision encoder's rows for the <|image_pad|> and <|video_pad|> ids, in order")
    decision["contract"]["positions"] = "position_ids"
    decision["media"] = dict(image_token_id=cfg["image_token_id"], video_token_id=cfg["video_token_id"],
                             vision="onnx/vision_encoder_fp16.onnx (export_qwen35_vision.py)")
    return decision


def convert(graph: Path, weights: Path, out: Path, name: str):
    m = multimodal(onnx.load(str(graph), load_external_data=False), weights)
    g = m.graph
    inits = {t.name: t for t in g.initializer}
    prod = {o: n for n in g.node for o in n.output}
    writer = Writer(out / f"{name}.onnx_data")
    quant = {b: DefaultWeightOnlyQuantizer(DefaultWeightOnlyQuantConfig(
        block_size=BLOCK, is_symmetric=False, accuracy_level=4, bits=b)) for b in (4, 8)}

    def weight_of(name):
        """The bf16 initializer a MatMul's B reads as Transpose(Identity(Cast(W))), else None."""
        n = prod.get(name)
        if n is None or n.op_type != "Transpose":
            return None
        chain = n.input[0]
        while chain in prod and prod[chain].op_type in ("Identity", "Cast"):
            chain = prod[chain].input[0]
        t = inits.get(chain)
        if t is None or t.data_type != TensorProto.BFLOAT16 or len(t.dims) != 2:
            return None
        return t

    counts = {4: 0, 8: 0}
    nodes = []
    for n in g.node:
        t = weight_of(n.input[1]) if n.op_type == "MatMul" else None
        if t is None or not BACKBONE.search(t.name) or min(t.dims) < 1024:
            nodes.append(n)
            continue
        bits = 4 if FOUR_BIT.search(t.name) else 8
        w = bf16_to_f32(read(t, weights), t.dims)  # [N, K]
        N, K = w.shape
        packed, scales, zp = quant[bits].qbits_block_quant(np.ascontiguousarray(w.T))
        base = t.name.split(":")[-1]
        q = writer.add(base + f"_Q{bits}", TensorProto.UINT8, packed.shape, packed.tobytes())
        s = writer.add(base + "_scales", TensorProto.FLOAT, scales.shape, scales.astype(np.float32).tobytes())
        z = writer.add(base + "_zero_points", TensorProto.UINT8, zp.shape, zp.tobytes())
        g.initializer.extend([q, s, z])
        nodes.append(helper.make_node("MatMulNBits", [n.input[0], q.name, s.name, z.name], list(n.output),
                                      name=(n.name or base) + f"_Q{bits}", domain="com.microsoft",
                                      K=K, N=N, bits=bits, block_size=BLOCK, accuracy_level=4))
        counts[bits] += 1
        print(f"  {base} [{N}x{K}] -> {bits} bits", flush=True)
    del g.node[:]
    g.node.extend(nodes)
    prune(g)

    # What stays bf16 is copied from the shards into the same file.
    kept = []
    for t in list(g.initializer):
        if t.data_location == TensorProto.EXTERNAL and t.name.startswith("w:"):
            nt = writer.add(t.name, t.data_type, t.dims, read(t, weights))
            kept.append((t, nt))
    for old, new in kept:
        g.initializer.remove(old)
        g.initializer.append(new)
    writer.close()
    if not any(o.domain == "com.microsoft" for o in m.opset_import):
        m.opset_import.append(helper.make_opsetid("com.microsoft", 1))
    onnx.save(m, str(out / f"{name}.onnx"))
    print(f"{counts[4]} matrices at 4 bits, {counts[8]} at 8; {len(kept)} tensors kept bf16; "
          f"{writer.offset / 1e9:.2f} GB")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--graph", required=True, type=Path, help="Ollaya's flash/model-fp32.onnx")
    ap.add_argument("--weights", required=True, type=Path, help="Cloudflare/clef-flash's files at Ollaya's revision")
    ap.add_argument("--out", type=Path, help="the release to write; leave out to write --fp32-graph only")
    ap.add_argument("--name", default="model_q4")
    ap.add_argument("--fp32-graph", type=Path,
                    help="also write Ollaya's fp32 graph, rewritten to read media, here (beside Ollaya's, whose "
                         "weights it reads), for reference_clef.py")
    ap.add_argument("--release", type=Path,
                    help="a release this script wrote before multimodal(): rewrite its graph rather than quantize "
                         "again; its weights file is kept byte for byte")
    a = ap.parse_args()
    if a.fp32_graph:
        onnx.save(multimodal(onnx.load(str(a.graph), load_external_data=False), a.weights), str(a.fp32_graph))
        print("wrote", a.fp32_graph)
    if a.out is None:
        return
    if a.release:
        src = a.release / "onnx" / f"{a.name}.onnx"
        dst = a.out / "onnx" / f"{a.name}.onnx"
        dst.parent.mkdir(parents=True, exist_ok=True)
        data = dst.with_name(f"{a.name}.onnx_data")
        if not data.exists():
            os.link(src.with_name(f"{a.name}.onnx_data"), data)
        onnx.save(multimodal(onnx.load(str(src), load_external_data=False), a.weights), str(dst))
        print("rewrote", src, "->", dst)
    (a.out / "onnx").mkdir(parents=True, exist_ok=True)
    if not (a.out / "onnx" / f"{a.name}.onnx").exists():
        convert(a.graph, a.weights, a.out / "onnx", a.name)
    shutil.copy(a.graph.parent / "calibration.json", a.out / "calibration.json")
    decision = describe_media(json.loads((a.graph.parent / "decision.json").read_text()), a.weights)
    (a.out / "decision.json").write_text(json.dumps(decision, indent=2, ensure_ascii=False) + "\n")
    for f in ("tokenizer.json", "tokenizer_config.json", "LICENSE", "joint_head_config.json", "config.json",
              "processor_config.json", "chat_template.jinja"):
        shutil.copy(a.weights / f, a.out / f)
    print("prompt", json.dumps(decision["prompt"])[:120], "...")


if __name__ == "__main__":
    main()
