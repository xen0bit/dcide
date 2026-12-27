# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.14",
#   "torchvision",
#   "transformers==5.27.1",
#   "accelerate",
#   "tiktoken",
#   "xgrammar",
#   "safetensors",
#   "onnx>=1.20",
#   "onnxruntime==1.32.0",
#   "numpy",
#   "pillow",
# ]
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# torchvision = { index = "pytorch-cpu" }
# ///
"""Reference answers for clef-2, over text (up to 4,865 tokens), pictures and a video.

reference_clef.py's cases and three long ones, serialized by clef-2's own
joint_schema_model.py and processor, and answered two ways:

- pytorch: transformers' and Cloudflare's code in fp32 on the CPU, the
  checkpoint's vision tower included: the ground truth. The model is 228 GB in
  fp32, so it is read a layer at a time, and the n-gram table row by row:
  about 20 GB of memory.
- q4: dcide's graph (export_clef2.py) and vision encoder
  (export_qwen35_vision.py), one encoder call a picture or pair of frames.

Written to internal/d1/testdata/reference_clef2.json, as reference_clef.json is.
--rows-only needs none of the weights: it writes the ids, positions, pixels'
sha256 and spans, which is what the Go test of the serialization reads.

It runs the checkpoint folder's own Python (the tokenizer and processor).

    uv run internal/tools/d1fixtures/reference_clef2.py --weights CLEF2_DIR --q4 OUT [--out FILE]
"""
import argparse
import gc
import hashlib
import importlib.util
import json
import sys
import time
from pathlib import Path

import numpy as np

HERE = Path(__file__).resolve().parent
sys.path[:0] = [str(HERE), str(HERE.parent / "quantize")]
import reference_clef as R  # noqa: E402
from export_clef2 import LM, MAX_TOKENS, Checkpoint, decision  # noqa: E402


def log_line(i):
    return f"{8 + i // 60:02d}:{i % 60:02d} worker-{i * 7 % 13} handled job {4000 + i * 37 % 911} in {20 + i * i % 180} ms"


def long_cases():
    """States past the 2,048 tokens that the sparse attention sees whole, what is asked about far from the questions."""
    chat = [f"Customer {i}: {t}" for i, t in enumerate(
        ["Where do I change my avatar?", "The export finished, thanks!", "Is there a student discount?", "Dark mode looks great."] * 45)]
    chat[6] = "Customer 6: Your last update deleted all of my projects and I want a full refund today."
    logs = [log_line(i) for i in range(210)]
    logs[25] = "08:25 ERROR payment gateway unreachable, 312 orders lost"
    orders = [dict(id=9000 + i, item=["lamp", "desk", "chair", "rug"][i % 4], qty=1 + i % 3, status="delivered") for i in range(230)]
    orders[40]["status"] = "lost in transit"
    return [
        dict(name="long-chat", state="\n".join(chat), questions={
            "refund": dict(type="noul", instructions="Does any customer ask for their money back?"),
            "worst": dict(type="choice", instructions="What is the most serious complaint about?",
                          criteria={"data loss": None, "pricing": None, "appearance": None})}),
        dict(name="long-log", state="\n".join(logs), questions={
            "outage": dict(type="noul", instructions="Did anything fail?"),
            "part": dict(type="choice", instructions="Which part failed?",
                         criteria={"payments": None, "search": None, "login": None, "nothing": "no failure"}),
            "severity": dict(type="score", instructions="How severe is the worst event?",
                             criteria=["routine", "minor", "major", "critical"])}),
        dict(name="long-orders", state=dict(orders=orders), questions={
            "all": dict(type="noul", instructions="Were all of the orders delivered?")}),
    ]


def load_schema(weights: Path):
    spec = importlib.util.spec_from_file_location("joint_schema_model", weights / "joint_schema_model.py")
    J = importlib.util.module_from_spec(spec)
    sys.modules["joint_schema_model"] = J
    spec.loader.exec_module(J)
    return J


def rope(cfg, ids, media):
    """[3, n]: transformers' get_rope_index, which needs the config and no weights."""
    import torch
    from transformers.models.qwen4_moe.modeling_qwen4_moe import Qwen4MoeModel
    if not media:
        return np.broadcast_to(np.arange(ids.shape[1]), (3, ids.shape[1])).copy()
    shell = Qwen4MoeModel.__new__(Qwen4MoeModel)
    torch.nn.Module.__init__(shell)
    shell.config = cfg
    pos, _ = shell.get_rope_index(ids, mm_token_type_ids=media["mm_token_type_ids"], image_grid_thw=media.get("image_grid_thw"),
                                  video_grid_thw=media.get("video_grid_thw"), attention_mask=torch.ones_like(ids))
    return pos[:, 0].numpy()


class Rows:
    """The n-gram table's nn.Embedding, read from the checkpoint a row at a time."""

    def __init__(self, ck):
        import re
        import torch
        self.ck, self.weight = ck, torch.empty(0)
        at = re.compile(re.escape(LM) + r"layers\.\d+\.ple\.ple_embedding\.ngram_embedding\.shard_(\d+)\.weight")
        self.parts = sorted((k for k in ck.shapes if at.fullmatch(k)), key=lambda k: int(at.fullmatch(k)[1]))
        self.size, self.dim = ck.shapes[self.parts[0]]

    def __call__(self, ids):
        import torch
        from safetensors import safe_open
        flat, order = torch.unique(ids, return_inverse=True)
        out = torch.empty(len(flat), self.dim)
        for part in torch.unique(flat // self.size).tolist():
            path, key = self.ck.where[self.parts[part]]
            mine = (flat // self.size == part).nonzero()[:, 0]
            with safe_open(str(path), "pt") as f:
                t = f.get_slice(key)
                for i in mine.tolist():
                    r = int(flat[i]) - part * self.size
                    out[i] = t[r:r + 1][0].float()
        return out[order]


def load_into(module, ck, prefix):
    """The checkpoint's tensors in place of a module's empty ones, in fp32."""
    state = {k: ck.get(prefix + k) for k in module.state_dict() if prefix + k in ck.shapes}
    missing = [k for k in module.state_dict() if k not in state and "ngram_embedding" not in k]
    if missing:
        raise ValueError(f"the checkpoint has no {prefix}{missing[0]}")
    module.load_state_dict(state, strict=False, assign=True)


def pytorch(ck, cfg, J, encs, batches, positions, pad):
    """The logits of every case, and the vision tower's rows, a layer of the model at a time."""
    import torch
    from transformers.models.qwen4_moe import modeling_qwen4_moe as Q
    tc = cfg.text_config
    tc._attn_implementation = "sdpa"
    hidden, features = [], []
    embed = ck.get(LM + "embed_tokens.weight")
    tower = None
    with torch.inference_mode():
        for b in batches:
            h, media, feats = embed[b["input_ids"]], b["media"], []
            if media and tower is None:
                sys.path.insert(0, str(HERE.parent / "quantize"))
                from export_qwen35_vision import tower_of
                tower = tower_of(cfg.vision_config.to_dict())
                load_into(tower, ck, "model.visual.")
            for pk, gk, tid in (("pixel_values", "image_grid_thw", cfg.image_token_id), ("pixel_values_videos", "video_grid_thw", cfg.video_token_id)):
                if pk in media:
                    f = tower(media[pk].float(), grid_thw=media[gk]).pooler_output
                    h[b["input_ids"] == tid] = f
                    feats.append(f.numpy())
            hidden.append(h)
            features.append(np.concatenate(feats) if feats else np.zeros((0, tc.hidden_size), np.float32))
        del embed, tower

        with torch.device("meta"):
            model = Q.Qwen4MoeTextModel(tc)
        model.rotary_emb = Q.Qwen4MoeTextRotaryEmbedding(tc)
        layers, mixer = model.layers, model.hyper_connection_mixer
        calls = []

        class Spy(torch.nn.Module):
            """Takes what the model would hand its first layer: the masks and angles are the same for all."""

            def forward(self, h, **kw):
                calls.append((h, kw))
                return h
        # The model's own loop runs over the spy alone, then over nothing.
        model.layers, model.hyper_connection_mixer = torch.nn.ModuleList([Spy()]), torch.nn.Identity()
        for b, h, p in zip(batches, hidden, positions):
            model(inputs_embeds=h, ple_input_ids=b["input_ids"], position_ids=torch.from_numpy(p)[:, None], use_cache=False)
        hs = [h for h, _ in calls]
        for i, layer in enumerate(layers):
            t0 = time.time()
            if layer.ple is not None:
                layer.ple.ple_embedding.ngram_embedding = None
                table = Rows(ck)
                layer.ple.ple_embedding.__dict__["ngram_embedding"] = table
                del layer.ple.ple_embedding._modules["ngram_embedding"]
            load_into(layer, ck, f"{LM}layers.{i}.")
            layer.eval()
            hs = [layer(h, **kw) for h, (_, kw) in zip(hs, calls)]
            layers[i] = torch.nn.Identity()
            del layer
            gc.collect()
            print(f"  PyTorch: layer {i + 1} of {len(layers)} in {time.time() - t0:.0f} s", flush=True)
        load_into(mixer, ck, LM + "hyper_connection_mixer.")
        head = J.JointSchemaHead(**ck.head).float().eval()
        load_into(head, ck, "head.")
        lm = ck.get("lm_head.weight")
        out = []
        for b, h, e in zip(batches, hs, encs):
            out.append(head(mixer(h), b["input_ids"], b["attention_mask"], [e], lm)[0])
    return [[z.softmax(-1).tolist() for z in zs] for zs in out], features


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--weights", required=True, type=Path, help="Cloudflare/clef-2 (--rows-only: its files without the weights)")
    ap.add_argument("--q4", type=Path, help="export_clef2.py's output, its vision encoder beside it")
    ap.add_argument("--rows-only", action="store_true", help="write the ids and spans only, without running models")
    ap.add_argument("--out", type=Path, default=HERE.parents[1] / "d1" / "testdata" / "reference_clef2.json")
    a = ap.parse_args()
    if not a.rows_only and not a.q4:
        ap.error("--q4 is needed (or --rows-only)")
    import torch
    from transformers import AutoConfig, AutoProcessor
    J = load_schema(a.weights)
    proc = AutoProcessor.from_pretrained(str(a.weights), trust_remote_code=True, local_files_only=True)
    cfg = AutoConfig.from_pretrained(str(a.weights), local_files_only=True)
    testdata = HERE.parents[1] / "d1" / "testdata"
    d = decision(json.loads((a.weights / "config.json").read_text()))
    R.HIDDEN = cfg.text_config.hidden_size
    cases = R.CASES + long_cases()
    encs = [J.encode_record(proc.tokenizer, R.record_of(c, testdata), max_length=MAX_TOKENS, processor=proc) for c in cases]
    batches = [J.collate_records([e], d["pad"], torch.device("cpu")) for e in encs]
    positions = [rope(cfg, b["input_ids"], b["media"]) for b in batches]
    print("tokens:", {c["name"]: len(e.input_ids) for c, e in zip(cases, encs)})

    pt = q4 = None
    if not a.rows_only:
        ck = Checkpoint(a.weights)
        pt, tower = pytorch(ck, cfg, J, encs, batches, positions, d["pad"])
        vision = R.session(a.q4 / "onnx" / "vision_encoder_fp16.onnx")
        ours = []
        for e, want in zip(encs, tower):
            fs = [vision.run(["image_features"], dict(pixel_values=px, image_grid_thw=np.array([g], np.int64)))[0]
                  for g, px in R.encoder_calls(e.media or {})]
            ours.append(np.concatenate(fs) if fs else want)
            if fs:
                got = ours[-1]
                cos = (got * want).sum(-1) / (np.linalg.norm(got, axis=-1) * np.linalg.norm(want, axis=-1))
                print(f"  vision encoder against PyTorch's: {len(got)} rows, cosine at least {cos.min():.5f}")
        del vision
        q4 = R.run(a.q4 / "onnx" / "model_q4.onnx", [R.feeds(e, d["pad"], p, f) for e, p, f in zip(encs, positions, ours)])

    out, worst, diffs, flips = [], 0.0, [], 0
    for ci, (c, e, pos) in enumerate(zip(cases, encs, positions)):
        rows, off = [], 0
        for qi, q in enumerate(e.questions):
            n = len(q.option_spans)
            row = dict(question=q.question_id, options=list(q.option_ids), question_span=list(q.question_span),
                       option_spans=[list(s) for s in q.option_spans])
            if pt:
                row.update(pytorch=pt[ci][qi], q4=R.softmax(q4[ci][off:off + n]))
                diffs.append(max(abs(x - y) for x, y in zip(row["pytorch"], row["q4"])))
                flips += int(np.argmax(row["pytorch"]) != np.argmax(row["q4"]))
                print(f"{c['name']}/{q.question_id}: {row['options']} pytorch {[round(x, 3) for x in row['pytorch']]}"
                      f" q4 {[round(x, 3) for x in row['q4']]}")
            off += n
            rows.append(row)
        rec = dict(name=c["name"], state=c["state"], questions=c["questions"], images=c.get("images", []), video=c.get("video", []),
                   ids=list(e.input_ids), encoder=[dict(grid=g, sha256=hashlib.sha256(px.tobytes()).hexdigest())
                                                   for g, px in R.encoder_calls(e.media or {})], rows=rows)
        if e.media:  # a text's are 0, 1, 2...
            rec["positions"] = pos.tolist()
        out.append(json.dumps(rec, ensure_ascii=False))
    if diffs:
        print(f"q4 against PyTorch: worst {max(diffs):.4f}, mean {np.mean(diffs):.4f}, {flips} of {len(diffs)} picks changed")
    a.out.write_text('{"cases": [\n' + ",\n".join(out) + "\n]}\n")
    print("wrote", a.out)


if __name__ == "__main__":
    main()
