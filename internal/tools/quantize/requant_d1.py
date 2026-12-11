#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = ["onnx>=1.17", "numpy>=2"]
# ///
"""Requantize d1-2B's published ONNX decoder smaller, in place.

LiquidAI's "q4" decoder (LiquidAI/d1-2B-ONNX, onnx/decoder_q4.onnx) is mixed
precision: only the MLP's gate and up projections are 4-bit. Attention, the
short convolutions, the MLP's down projection and the tied embedding /
lm_head are 8-bit (MatMulNBits / GatherBlockQuantized, bits=8, block 32,
asymmetric with uint8 zero points), and the rotary caches are float, sized
for 128k positions though dcide never reads past MaxRowTokens (65536).

This rewrites the chosen 8-bit MatMulNBits weights as 4-bit ones (block 32,
asymmetric, the layout ONNX Runtime's quantizer writes), and cuts the
rotary caches to --max-positions rows. The graph's nodes, inputs and outputs
are unchanged, so dcide runs the result as it runs the original.

The weights are dequantized from 8 bits and quantized again to 4: the 8-bit
step is far finer than the 4-bit one, so this adds little beyond what
quantizing the float weights would.

    uv run requant_d1.py SRC_DIR OUT_DIR --decoder decoder_q4 \\
        --layers attn,conv,down [--lm-head] [--max-positions 65536]

SRC_DIR is a d1-2B-ONNX checkout (onnx/<decoder>.onnx and its data);
OUT_DIR gets onnx/<decoder>.onnx and .onnx_data. Copy the vision encoder,
tokenizer.json, calibration.json, config.json, processor_config.json and
LICENSE beside them unchanged. uv installs onnx and numpy from the header.
"""

import argparse
import os
import re
import sys

import numpy as np
import onnx
from onnx import numpy_helper

KINDS = {
    "attn": re.compile(r"/attn/(q|k|v|o|gate)_proj/"),
    "conv": re.compile(r"/conv/(in|out)_proj/"),
    "down": re.compile(r"/mlp/down_proj/"),
}


def attrs(node):
    return {a.name: onnx.helper.get_attribute_value(a) for a in node.attribute}


def set_attr(node, name, value):
    for a in node.attribute:
        if a.name == name:
            a.i = value
            return
    node.attribute.append(onnx.helper.make_attribute(name, value))


def dequant8(q, scale, zp):
    """q [N, nb, 32] uint8, scale [N, nb], zp [N, nb] uint8 -> w [N, nb, 32] float32."""
    return (q.astype(np.float32) - zp.astype(np.float32)[..., None]) * scale.astype(np.float32)[..., None]


def _fit(w, lo, hi, scale_dtype):
    scale = (hi - lo) / 15.0
    scale = scale.astype(scale_dtype).astype(np.float32)  # round as stored
    safe = np.where(scale == 0, 1.0, scale)
    zp = np.clip(np.rint(-lo / safe), 0, 15)
    q = np.clip(np.rint(w / safe[..., None]) + zp[..., None], 0, 15)
    err = (((q - zp[..., None]) * scale[..., None] - w) ** 2).sum(axis=-1)
    return q.astype(np.uint8), scale, zp, err


def quant4(w, scale_dtype, search=0):
    """w [N, nb, 32] -> packed [N, nb, 16] uint8, scale [N, nb], packed zp [N, ceil(nb/2)] uint8.

    Asymmetric per block, as onnxruntime's MatMul4BitsQuantizer does: the
    range always holds 0, the zero point is a whole number in [0, 15].
    With search > 0, each block's range is also tried shrunk by up to 20%
    (search steps, each end on its own) and the one with the least squared
    error kept: clipping a block's outliers often buys the other 31 values
    a finer step."""
    lo0 = np.minimum(w.min(axis=-1), 0.0)
    hi0 = np.maximum(w.max(axis=-1), 0.0)
    q, scale, zp, err = _fit(w, lo0, hi0, scale_dtype)
    grid = np.linspace(1.0, 0.8, search + 1) if search else [1.0]
    for fl in grid:
        for fh in grid:
            if fl == 1.0 and fh == 1.0:
                continue
            q2, s2, z2, e2 = _fit(w, lo0 * fl, hi0 * fh, scale_dtype)
            better = e2 < err
            q[better], scale[better], zp[better], err[better] = q2[better], s2[better], z2[better], e2[better]
    packed = (q[..., 0::2] | (q[..., 1::2] << 4)).astype(np.uint8)
    n, nb = zp.shape
    zpu = zp.astype(np.uint8)
    if nb % 2:
        zpu = np.concatenate([zpu, np.zeros((n, 1), np.uint8)], axis=1)
    zp_packed = (zpu[:, 0::2] | (zpu[:, 1::2] << 4)).astype(np.uint8)
    return packed, scale.astype(scale_dtype), zp_packed


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("src")
    ap.add_argument("out")
    ap.add_argument("--decoder", default="decoder_q4", help="decoder_q4 or decoder_q4f16")
    ap.add_argument("--layers", default="attn,conv,down", help="8-bit layers to make 4-bit: attn, conv, down")
    ap.add_argument("--lm-head", action="store_true", help="also the tied lm_head / embedding (GatherBlockQuantized)")
    ap.add_argument("--search", type=int, default=0, help="clip-range steps per end to search per block (0: plain round-to-nearest)")
    ap.add_argument("--max-positions", type=int, default=65536, help="rows to keep of the rotary caches (0: all)")
    args = ap.parse_args()

    kinds = [KINDS[k] for k in args.layers.split(",") if k]
    src = os.path.join(args.src, "onnx", args.decoder + ".onnx")
    m = onnx.load(src)  # with its external data
    g = m.graph
    init = {t.name: t for t in g.initializer}
    users = {}
    for n in g.node:
        for i in n.input:
            users.setdefault(i, []).append(n)

    def replace(name, arr):
        t = numpy_helper.from_array(arr, name)
        init[name].CopyFrom(t)

    done = 0
    for n in g.node:
        if n.op_type != "MatMulNBits":
            continue
        a = attrs(n)
        if a.get("bits") != 8 or a.get("block_size") != 32:
            continue
        is_head = n.name.startswith("/lm_head/")
        if is_head and not args.lm_head:
            continue
        if not is_head and not any(k.search(n.name) for k in kinds):
            continue
        b, s, z = n.input[1], n.input[2], n.input[3]
        q = numpy_helper.to_array(init[b])
        scale = numpy_helper.to_array(init[s])
        zp = numpy_helper.to_array(init[z])
        w = dequant8(q, scale, zp)
        packed, scale4, zp4 = quant4(w, scale.dtype, args.search)
        replace(b, packed)
        replace(s, scale4)
        replace(z, zp4)
        set_attr(n, "bits", 4)
        if is_head:
            # The embedding reads the same tied weight through a Reshape.
            for u in users.get(b, []) + users.get(s, []):
                if u.op_type == "GatherBlockQuantized":
                    set_attr(u, "bits", 4)
                for r in users.get(u.output[0], []) if u.op_type == "Reshape" else []:
                    if r.op_type == "GatherBlockQuantized":
                        set_attr(r, "bits", 4)
        done += 1
        print(f"{n.name}: 8 -> 4 bits {list(q.shape)}", file=sys.stderr)

    if args.max_positions:
        for name in ("cos_cache", "sin_cache", "cos_cache_local", "sin_cache_local"):
            if name in init:
                arr = numpy_helper.to_array(init[name])
                if arr.shape[0] > args.max_positions:
                    replace(name, np.ascontiguousarray(arr[: args.max_positions]))
                    print(f"{name}: {arr.shape[0]} -> {args.max_positions} rows", file=sys.stderr)

    os.makedirs(os.path.join(args.out, "onnx"), exist_ok=True)
    dst = os.path.join(args.out, "onnx", args.decoder + ".onnx")
    onnx.save(m, dst, save_as_external_data=True, all_tensors_to_one_file=True,
              location=args.decoder + ".onnx_data", size_threshold=1024)
    print(f"{done} MatMulNBits made 4-bit; wrote {dst}", file=sys.stderr)


if __name__ == "__main__":
    main()
