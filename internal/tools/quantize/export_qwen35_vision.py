# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.9",
#   "transformers>=5,<6",
#   "safetensors",
#   "onnx>=1.17",
#   "onnxruntime>=1.22",
#   "numpy",
#   "pillow",
# ]
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# ///
"""Export a Qwen3.5 checkpoint's vision tower to ONNX, as dcide calls it.

onnx-community publishes Qwen3.5-2B's vision encoder, which VLX-Decide uses as
it is; there is none for a 9B tower (27 blocks of 1152, merged to 4096), which
Cloudflare/clef-flash carries, or for Qwen4-35B-A3B's (the same 27 blocks,
merged to 2048), which Cloudflare/clef-2 carries. This writes one with the
same interface:

    pixel_values    float32 [patches, 1536]  one picture, or one pair of video frames
    image_grid_thw  int64   [1, 3]           1, rows, columns of 16-pixel patches
    image_features  float32 [patches/4, out_hidden]

dcide calls it once a picture or pair of frames, so the graph reads one grid:
the learned position table is resampled to it (bilinear, corners aligned),
every patch attends to every other (com.microsoft MultiHeadAttention), and
the merger folds each 2x2 block into one row. The tower's weights are
written in fp16 (float32 in and out); --check compares the graph with the
checkpoint's own PyTorch tower over a few grids.

    uv run internal/tools/quantize/export_qwen35_vision.py --weights CLEF-FLASH-DIR \\
        --out OUT/onnx/vision_encoder_fp16.onnx --check
"""
import argparse
import json
import time
from pathlib import Path

import numpy as np
import onnx
import onnxruntime as ort
import torch
from safetensors import safe_open
from transformers.models.qwen3_5.modeling_qwen3_5 import apply_rotary_pos_emb_vision
from transformers.vision_utils import _interpolation_axis_taps_weights


def tower_of(vision_config: dict):
    """An empty tower: Qwen4's is Qwen3.5's under another name (transformers 5.26 or later has it)."""
    if vision_config.get("model_type", "").startswith("qwen4"):
        from transformers.models.qwen4_moe.configuration_qwen4_moe import Qwen4MoeVisionConfig as Config
        from transformers.models.qwen4_moe.modeling_qwen4_moe import Qwen4MoeVisionModel as Tower
    else:
        from transformers.models.qwen3_5.configuration_qwen3_5 import Qwen3_5VisionConfig as Config
        from transformers.models.qwen3_5.modeling_qwen3_5 import Qwen3_5VisionModel as Tower
    vc = Config(**vision_config)
    vc._attn_implementation = "eager"
    return Tower(vc).float().eval()


def load_tower(weights: Path):
    cfg = json.loads((weights / "config.json").read_text())
    tower = tower_of(cfg["vision_config"])
    index = json.loads((weights / "model.safetensors.index.json").read_text())["weight_map"]
    state, prefix = {}, "model.visual."
    shards = sorted({f for k, f in index.items() if k.startswith(prefix)})
    for shard in shards:
        with safe_open(str(weights / shard), "pt") as f:
            for k in f.keys():
                if k.startswith(prefix):
                    state[k[len(prefix):]] = f.get_tensor(k).float()
    missing, unexpected = tower.load_state_dict(state, strict=False)
    missing = [k for k in missing if not k.endswith("inv_freq")]
    if missing or unexpected:
        raise ValueError(f"missing {missing}, unexpected {unexpected}")
    return tower


class MHA(torch.autograd.Function):
    """Full attention over one grid; exported as com.microsoft MultiHeadAttention."""

    @staticmethod
    def forward(ctx, q, k, v, heads: int):
        b, n, d = q.shape
        q, k, v = (x.view(b, n, heads, d // heads).transpose(1, 2) for x in (q, k, v))
        out = torch.nn.functional.scaled_dot_product_attention(q, k, v)
        return out.transpose(1, 2).reshape(b, n, d)

    @staticmethod
    def symbolic(g, q, k, v, heads):
        return g.op("com.microsoft::MultiHeadAttention", q, k, v, num_heads_i=heads)


class OneGrid(torch.nn.Module):
    """The tower over one picture or pair of frames, its grid read from image_grid_thw."""

    def __init__(self, tower):
        super().__init__()
        self.t = tower
        self.merge = tower.spatial_merge_size
        self.side = tower.num_grid_per_side
        self.heads = tower.config.num_heads

    def forward(self, pixel_values, image_grid_thw):
        t, m = self.t, self.merge
        h, w = image_grid_thw[0, 1], image_grid_thw[0, 2]
        within = torch.arange(pixel_values.shape[0], device=pixel_values.device)
        # Patches come in merge-block order: block row, block column, row and column within it.
        blocks_w = w // m
        row = within // (m * m * blocks_w) * m + (within // m) % m
        col = (within // (m * m)) % blocks_w * m + within % m
        h_taps, h_wts = _interpolation_axis_taps_weights(row, h, self.side, "bilinear", True)
        w_taps, w_wts = _interpolation_axis_taps_weights(col, w, self.side, "bilinear", True)
        idx = (h_taps[:, :, None] * self.side + w_taps[:, None, :]).reshape(-1, 4)
        wts = (h_wts[:, :, None] * w_wts[:, None, :]).reshape(-1, 4)

        x = t.patch_embed(pixel_values)
        x = x + (t.pos_embed(idx) * wts[:, :, None]).sum(1)
        cos, sin = t.rotary_emb(x, torch.stack([row, col], dim=-1))
        n = x.shape[0]
        for blk in t.blocks:
            a = blk.attn
            y = blk.norm1(x)
            q, k, v = a.qkv(y).reshape(n, 3, self.heads, -1).permute(1, 0, 2, 3).unbind(0)
            q, k = apply_rotary_pos_emb_vision(q, k, cos, sin)
            o = MHA.apply(q.reshape(1, n, -1), k.reshape(1, n, -1), v.reshape(1, n, -1), self.heads)
            x = x + a.proj(o.reshape(n, -1))
            x = x + blk.mlp(blk.norm2(x))
        return t.merger(x)


def grids():
    """Grids to check: square, wide, tall, small (rows and columns of patches, even)."""
    return [(1, 16, 16), (1, 24, 40), (1, 46, 20), (1, 8, 8), (1, 50, 72)]


def reference(tower, pixels, grid):
    with torch.no_grad():
        return tower(torch.from_numpy(pixels), torch.tensor([grid])).pooler_output.numpy()


def export(tower, out: Path):
    out.parent.mkdir(parents=True, exist_ok=True)
    tmp = out.with_name("vision_encoder_fp32_tmp.onnx")
    model = OneGrid(tower).eval()
    grid = (1, 16, 24)
    pixels = torch.randn(grid[1] * grid[2], tower.patch_embed.in_channels * 2 * 16 * 16)
    with torch.no_grad():
        torch.onnx.export(model, (pixels, torch.tensor([grid])), str(tmp), dynamo=False, opset_version=17,
                          input_names=["pixel_values", "image_grid_thw"], output_names=["image_features"],
                          dynamic_axes={"pixel_values": {0: "num_patches"}, "image_features": {0: "num_features"}},
                          custom_opsets={"com.microsoft": 1}, external_data=True)
    m = onnx.load(str(tmp))
    from onnxruntime.transformers.float16 import convert_float_to_float16
    m16 = convert_float_to_float16(m, keep_io_types=True, disable_shape_infer=True)
    data = out.name + "_data"
    if (out.parent / data).exists():
        (out.parent / data).unlink()
    onnx.save(m16, str(out), save_as_external_data=True, all_tensors_to_one_file=True, location=data,
              size_threshold=1024)
    for f in out.parent.glob(tmp.name + "*"):
        f.unlink()
    print(f"wrote {out}: {(out.parent / data).stat().st_size / 1e9:.2f} GB of weights")


def check(tower, path: Path):
    so = ort.SessionOptions()
    so.log_severity_level = 3
    s = ort.InferenceSession(str(path), so, providers=["CPUExecutionProvider"])
    rng = np.random.default_rng(0)
    worst = 1.0
    for grid in grids():
        n = grid[1] * grid[2]
        pixels = rng.uniform(-1, 1, (n, 1536)).astype(np.float32)
        t0 = time.time()
        got = s.run(["image_features"], dict(pixel_values=pixels, image_grid_thw=np.array([grid], np.int64)))[0]
        dt = time.time() - t0
        want = reference(tower, pixels, grid)
        if got.shape != want.shape:
            raise ValueError(f"{grid}: {got.shape}, want {want.shape}")
        cos = (got * want).sum(-1) / (np.linalg.norm(got, axis=-1) * np.linalg.norm(want, axis=-1))
        rel = np.abs(got - want).max() / np.abs(want).max()
        worst = min(worst, cos.min())
        print(f"  grid {grid}: {n} patches, {dt:.2f} s, cosine min {cos.min():.6f}, max rel diff {rel:.4f}")
    print(f"worst cosine {worst:.6f}")
    if worst < 0.999:
        raise SystemExit("the graph strays from the checkpoint's tower")


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--weights", required=True, type=Path, help="a Qwen3.5 or Qwen4 checkpoint, such as Cloudflare/clef-flash")
    ap.add_argument("--out", required=True, type=Path, help="the graph to write, such as OUT/onnx/vision_encoder_fp16.onnx")
    ap.add_argument("--check", action="store_true", help="compare the graph with the PyTorch tower")
    a = ap.parse_args()
    tower = load_tower(a.weights)
    if not a.out.exists():
        export(tower, a.out)
    if a.check:
        check(tower, a.out)


if __name__ == "__main__":
    main()
