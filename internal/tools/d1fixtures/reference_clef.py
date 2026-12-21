# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.14,<2.15",
#   "transformers==5.10.2",
#   "accelerate",
#   "safetensors",
#   "onnx>=1.17",
#   "onnxruntime>=1.22",
#   "numpy",
#   "pillow",
#   "torchvision>=0.29,<0.30",
# ]
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# torchvision = { index = "pytorch-cpu" }
# ///
"""Reference answers for clef-flash, over text, pictures and a video.

Each case is a TypeSafe request, serialized by Cloudflare's own
joint_schema_model.py (encode_record, its processor reading the pictures and
video) and answered three ways:

- pytorch: Cloudflare's model (load_release_model) in fp32 on the CPU, its own
  vision tower included: the ground truth.
- fp32: Ollaya's fp32 graph over Cloudflare's weights (which Ollaya matched to
  the authors' PyTorch model within 4.3e-5), rewritten by export_clef_flash.py
  --fp32-graph to read media, fed the PyTorch tower's features.
- q4: dcide's graph (export_clef_flash.py) and vision encoder
  (export_qwen35_vision.py), one encoder call a picture or pair of frames, as
  dcide makes them.

Pictures are read within 1,638,400 pixels and a clip within 4,194,304, as
dcide reads them for clef-flash (media_kwargs; the processor's own bounds are
higher). transformers is pinned to the version Cloudflare tested. Written to
internal/d1/testdata/reference_clef.json with the ids, their 3D positions,
each encoder call's grid and pixels' sha256, and the spans.

    uv run internal/tools/d1fixtures/reference_clef.py --weights CLEF-FLASH-DIR \\
        --ollaya OLLAYA/flash --fp32-graph OLLAYA/flash/model-fp32-media.onnx --q4 OUT [--out FILE]
"""
import argparse
import gc
import hashlib
import json
import os
import sys
import time
from pathlib import Path

import numpy as np
import onnx
import onnxruntime as ort

TICKET = "Hi, I was charged twice for my Pro subscription this month, please fix. Also the app logs me out every hour."

CASES = [
    dict(name="ticket", state=TICKET, questions={
        "refund": dict(type="noul", instructions="Does the customer ask for money back?"),
        "team": dict(type="choice", instructions="Which team should handle this?",
                     criteria={"technical": "bugs, outages, logins", "billing": "charges, refunds, invoices",
                               "sales": None}),
        "urgency": dict(type="score", instructions="How urgent is this?",
                        criteria=["can wait", "this week", "today", "right now"])}),
    dict(name="json-state", state={"order": {"id": 4411, "status": "late", "days_late": 6, "items": ["lamp", {"sku": "B-2", "qty": 2}]},
                                   "note": "asked twice, très fâché", "vip": True, "score": 2.5, "gift": None},
         questions={
        "late": dict(type="noul", instructions="Is the order late?",
                     criteria={"true": "it is overdue", "false": "it is on time"}),
        "action": dict(type="choice", instructions={"task": "Pick the next step", "context": ["support", "logistics"]},
                       criteria={"wait": {"days": 3}, "apologize": None, "Refund": "money back"}),
        "mood": dict(type="score", instructions="How upset is the customer?",
                     criteria=["calm", {"level": "annoyed"}, "furious"])}),
    dict(name="short", state="The meeting moved to Thursday.", questions={
        "day": dict(type="choice", instructions="Which day is the meeting?",
                    criteria={"thursday": None, "friday": None})}),
    dict(name="picture", state="", images=["shapes.png"], questions={
        "square": dict(type="noul", instructions="Is there a square in the picture?"),
        "count": dict(type="score", instructions="How many shapes are there?", criteria=["1", "2", "3", "4 or more"])}),
    dict(name="tall", state="A product photo.", images=["tall.png"], questions={
        "colour": dict(type="choice", instructions="What colour dominates?",
                       criteria={"red": None, "green": None, "blue": None, "white": "mostly blank"})}),
    dict(name="two-pictures", state={"task": "compare"}, images=["circle.png", "shapes.png"], questions={
        "same": dict(type="noul", instructions="Are the two pictures the same?")}),
    dict(name="big", state="", images=["big.png"], questions={
        "photo": dict(type="noul", instructions="Is this a photograph?")}),
    dict(name="tiny", state="An icon.", images=["tiny.png"], questions={
        "blank": dict(type="noul", instructions="Is the picture blank?")}),
    dict(name="video", state="", video=[f"frame{i}.png" for i in range(8)], questions={
        "moves": dict(type="noul", instructions="Does something move in the video?"),
        "what": dict(type="choice", instructions="What does the video show?",
                     criteria={"a moving shape": None, "text": None, "a person": None})}),
]


def softmax(z):
    z = np.asarray(z, dtype=np.float64)
    e = np.exp(z - z.max())
    return (e / e.sum()).tolist()


IMAGE_MAX, VIDEO_MAX = 1638400, 4194304  # dcide's bounds for clef-flash
FPS = 2.0  # the case's frames are two a second
HIDDEN = 4096


def feeds(enc, pad, positions, features, multiple=64):
    """The graph's inputs: positions [3, n] are get_rope_index's, carried on through the padding."""
    ids = list(enc.input_ids)
    n = len(ids)
    padded = ids + [pad] * ((multiple - n % multiple) % multiple)
    tail = np.arange(1, len(padded) - n + 1, dtype=np.int64) + positions.max()
    rope = np.concatenate([positions, np.broadcast_to(tail, (3, len(tail)))], axis=1)
    qs = enc.questions
    return dict(
        input_ids=np.array([padded], np.int64),
        token_positions=np.arange(n, dtype=np.int64),
        position_ids=np.ascontiguousarray(rope, np.int64),
        vision_features=np.asarray(features, np.float32).reshape(-1, HIDDEN),
        question_spans=np.array([q.question_span for q in qs], np.int64),
        question_types=np.array([q.question_type for q in qs], np.int64),
        option_spans=np.array([s for q in qs for s in q.option_spans], np.int64),
        option_question=np.array([i for i, q in enumerate(qs) for _ in q.option_spans], np.int64),
    )


def ollaya_dir(ollaya: Path, weights: Path) -> Path:
    """Ollaya's graph reads its weights from files named by their sha256: hard-link them to the
    shards (ONNX Runtime refuses external data that leads outside the graph's folder)."""
    m = onnx.load(str(ollaya / "model-fp32.onnx"), load_external_data=False)
    for t in m.graph.initializer:
        d = {e.key: e.value for e in t.external_data}
        if "location" in d and t.name.startswith("w:"):
            link = ollaya / d["location"]
            if not link.exists():
                os.link(weights / t.name.split(":")[1], link)
    return ollaya


def session(path, optimize=True):
    so = ort.SessionOptions()
    so.log_severity_level = 3
    if not optimize:
        so.graph_optimization_level = ort.GraphOptimizationLevel.ORT_DISABLE_ALL
    t0 = time.time()
    s = ort.InferenceSession(str(path), so, providers=["CPUExecutionProvider"])
    print(f"  loaded {path.name} in {time.time() - t0:.0f} s", flush=True)
    return s


def run(path, f, optimize=True):
    s = session(path, optimize)
    out = []
    for x in f:
        t0 = time.time()
        out.append(s.run(["logits"], x)[0].tolist())
        print(f"  ran in {time.time() - t0:.1f} s", flush=True)
    del s
    return out


def record_of(c, testdata):
    from PIL import Image
    from transformers.video_utils import VideoMetadata
    r = dict(state=c["state"], questions=c["questions"])
    if c.get("images"):
        r["images"] = [Image.open(testdata / f).convert("RGB") for f in c["images"]]
    if c.get("video"):
        frames = np.stack([np.asarray(Image.open(testdata / f).convert("RGB")) for f in c["video"]])
        r["videos"] = [frames]
        meta = VideoMetadata(total_num_frames=len(frames), fps=FPS, frames_indices=list(range(len(frames))))
        r["media_kwargs"] = dict(videos_kwargs=dict(size=dict(shortest_edge=4096, longest_edge=VIDEO_MAX),
                                                    video_metadata=[meta]))
    if c.get("images"):
        r.setdefault("media_kwargs", {})["images_kwargs"] = dict(size=dict(shortest_edge=65536, longest_edge=IMAGE_MAX))
    return r


def encoder_calls(media):
    """Each encoder call dcide makes, one a picture or pair of frames: its grid and pixels."""
    calls = []
    for pk, gk in (("pixel_values", "image_grid_thw"), ("pixel_values_videos", "video_grid_thw")):
        if pk not in media:
            continue
        pix, grids = media[pk].float().numpy(), media[gk].numpy().astype(np.int64)
        at = 0
        for t, h, w in grids.tolist():
            for _ in range(t):
                calls.append(([1, h, w], np.ascontiguousarray(pix[at:at + h * w], dtype=np.float32)))
                at += h * w
    return calls


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--weights", required=True, type=Path, help="Cloudflare/clef-flash at Ollaya's revision")
    ap.add_argument("--ollaya", required=True, type=Path, help="ollaya-dev/clef's flash/")
    ap.add_argument("--fp32-graph", type=Path, help="export_clef_flash.py --fp32-graph's output, in --ollaya")
    ap.add_argument("--q4", type=Path, help="export_clef_flash.py's output, its vision encoder beside it")
    ap.add_argument("--rows-only", action="store_true", help="write the ids and spans only, without running models")
    ap.add_argument("--out", default=str(Path(__file__).resolve().parents[2] / "d1" / "testdata" / "reference_clef.json"))
    a = ap.parse_args()

    sys.path.insert(0, str(a.weights))
    import torch
    import joint_schema_model as J
    from transformers import AutoProcessor
    proc = AutoProcessor.from_pretrained(str(a.weights))
    tok = proc.tokenizer
    testdata = Path(__file__).resolve().parents[2] / "d1" / "testdata"
    decision = json.loads((a.ollaya / "decision.json").read_text())
    encs = [J.encode_record(tok, record_of(c, testdata), max_length=decision["max_tokens"], processor=proc)
            for c in CASES]

    # PyTorch: positions, the tower's features, and the answers.
    positions, tower, pytorch = [], [], []
    model = None
    if not a.rows_only:
        t0 = time.time()
        model, _ = J.load_release_model(str(a.weights), device="cpu", dtype=torch.float32)
        print(f"loaded PyTorch in {time.time() - t0:.0f} s", flush=True)
    base = model.language_model.model if model else None
    for c, e in zip(CASES, encs):
        batch = J.collate_records([e], decision["pad"], torch.device("cpu"))
        media = batch["media"]
        ids = batch["input_ids"]
        if media:
            from transformers.models.qwen3_5.modeling_qwen3_5 import Qwen3_5Model
            rope_of = base.get_rope_index if base is not None else None
            if rope_of is None:  # rows only: the index needs no weights
                from transformers import AutoConfig
                shell = Qwen3_5Model.__new__(Qwen3_5Model)
                torch.nn.Module.__init__(shell)
                shell.config = AutoConfig.from_pretrained(str(a.weights))
                rope_of = shell.get_rope_index
            pos, _ = rope_of(ids, mm_token_type_ids=media["mm_token_type_ids"],
                             image_grid_thw=media.get("image_grid_thw"), video_grid_thw=media.get("video_grid_thw"),
                             attention_mask=batch["attention_mask"])
            positions.append(pos[:, 0].numpy())
        else:
            positions.append(np.broadcast_to(np.arange(ids.shape[1]), (3, ids.shape[1])).copy())
        if model is None:
            tower.append(None)
            pytorch.append(None)
            continue
        with torch.inference_mode():
            t0 = time.time()
            logits = model(batch)[0]
            pytorch.append([z.float().softmax(-1).tolist() for z in logits])
            feats = []
            for pk, gk in (("pixel_values", "image_grid_thw"), ("pixel_values_videos", "video_grid_thw")):
                if pk in media:
                    feats.append(base.visual(media[pk], grid_thw=media[gk]).pooler_output.float().numpy())
            tower.append(np.concatenate(feats) if feats else np.zeros((0, HIDDEN), np.float32))
        print(f"{c['name']}: PyTorch in {time.time() - t0:.1f} s", flush=True)
    del model, base
    gc.collect()

    calls = [encoder_calls(e.media or {}) for e in encs]
    if a.rows_only:
        fp32 = q4 = [[0.0] * sum(len(q.option_spans) for q in e.questions) for e in encs]
    else:
        vision = session(a.q4 / "onnx" / "vision_encoder_fp16.onnx")
        ours = []
        for cs in calls:
            fs = [vision.run(["image_features"], dict(pixel_values=px, image_grid_thw=np.array([g], np.int64)))[0]
                  for g, px in cs]
            ours.append(np.concatenate(fs) if fs else np.zeros((0, HIDDEN), np.float32))
        del vision
        q4 = run(a.q4 / "onnx" / "model_q4.onnx",
                 [feeds(e, decision["pad"], p, f) for e, p, f in zip(encs, positions, ours)])
        ollaya_dir(a.ollaya, a.weights)
        fp32 = run(a.fp32_graph, [feeds(e, decision["pad"], p, f) for e, p, f in zip(encs, positions, tower)],
                   optimize=False)

    out, worst, flips = [], dict(fp32=0.0, q4=0.0), 0
    for c, e, pos, cs, zf, zq, pt in zip(CASES, encs, positions, calls, fp32, q4, pytorch):
        rows, off = [], 0
        for qi, q in enumerate(e.questions):
            n = len(q.option_spans)
            pf, pq = softmax(zf[off:off + n]), softmax(zq[off:off + n])
            off += n
            row = dict(question=q.question_id, options=list(q.option_ids), question_span=list(q.question_span),
                       option_spans=[list(s) for s in q.option_spans], fp32=pf, q4=pq)
            if pt is not None:
                row["pytorch"] = pt[qi]
                worst["fp32"] = max(worst["fp32"], max(abs(x - y) for x, y in zip(pt[qi], pf)))
                worst["q4"] = max(worst["q4"], max(abs(x - y) for x, y in zip(pt[qi], pq)))
                flips += int(np.argmax(pt[qi]) != np.argmax(pq))
            rows.append(row)
            print(f"{c['name']}/{q.question_id}: {list(q.option_ids)} pytorch {[round(x, 3) for x in pt[qi]] if pt else '-'}"
                  f" fp32 {[round(x, 3) for x in pf]} q4 {[round(x, 3) for x in pq]}")
        out.append(dict(name=c["name"], state=c["state"], questions=c["questions"], images=c.get("images", []),
                        video=c.get("video", []), ids=list(e.input_ids), positions=pos.tolist(),
                        encoder=[dict(grid=g, sha256=hashlib.sha256(px.tobytes()).hexdigest()) for g, px in cs],
                        rows=rows))
    print(f"against PyTorch: fp32 graph worst {worst['fp32']:.4f}, q4 worst {worst['q4']:.4f}, {flips} picks changed")
    Path(a.out).write_text(json.dumps(dict(cases=out), ensure_ascii=False, indent=1) + "\n")
    print("wrote", a.out)


if __name__ == "__main__":
    main()
