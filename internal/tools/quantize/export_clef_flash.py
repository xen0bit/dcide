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


def convert(graph: Path, weights: Path, out: Path, name: str):
    m = onnx.load(str(graph), load_external_data=False)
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
    ap.add_argument("--out", required=True, type=Path)
    ap.add_argument("--name", default="model_q4")
    a = ap.parse_args()
    (a.out / "onnx").mkdir(parents=True, exist_ok=True)
    convert(a.graph, a.weights, a.out / "onnx", a.name)
    for f in ("decision.json", "calibration.json"):
        shutil.copy(a.graph.parent / f, a.out / f)
    for f in ("tokenizer.json", "tokenizer_config.json", "LICENSE", "joint_head_config.json"):
        shutil.copy(a.weights / f, a.out / f)
    decision = json.loads((a.out / "decision.json").read_text())
    print("prompt", json.dumps(decision["prompt"])[:120], "...")


if __name__ == "__main__":
    main()
