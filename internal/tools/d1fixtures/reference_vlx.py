# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.8",
#   "torchvision",
#   "transformers==5.17.0",
#   "accelerate>=1.10",
#   "safetensors",
#   "einops",
#   "pillow",
#   "opencv-python-headless",
#   "onnxruntime>=1.22",
#   "numpy",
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
"""Reference answers for VLX-Decide-1.0-2B, over text, pictures and a video.

Each question is rendered by VLX's own runtime (vlx_decide.data.make_example
and Collator: the chat prompt, its ids and each option's last token, after
its pictures and video as VLX's processor reads them) and answered by its
PyTorch model (fp32, CPU) and by export_vlx_decide.py's graphs. Each row
also records its 3D positions (Qwen3.5's get_rope_index) and the grid and
SHA-256 of each vision encoder call's pixels. Written to internal/d1/testdata/reference_vlx.json.

    uv run internal/tools/d1fixtures/reference_vlx.py --weights VLX_DIR --onnx OUT [--out FILE]
"""
import argparse
import hashlib
import json
import sys
import time
from pathlib import Path

import numpy as np
import onnxruntime as ort
import torch

TICKET = "Hi, I was charged twice for my Pro subscription this month, please fix. Also the app logs me out every hour."
DAYS = {d: None for d in ("monday", "tuesday", "wednesday", "thursday", "friday", "saturday", "sunday")}
MANY = {f"option {i}": f"choice number {i}" for i in range(30)}
MANY["the meeting"] = "the one on Thursday"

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
    dict(name="days", state="The meeting moved to Thursday.", questions={
        "day": dict(type="choice", instructions="Which day is the meeting?", criteria=DAYS),
        "many": dict(type="choice", instructions="Which is it?", criteria=MANY)}),
    dict(name="empty", state="", questions={
        "anything": dict(type="noul", instructions="Is there any information?")}),
    dict(name="picture", state="", images=["shapes.png"], questions={
        "square": dict(type="noul", instructions="Is there a square in the picture?"),
        "count": dict(type="score", instructions="How many shapes are there?", criteria=["1", "2", "3", "4 or more"])}),
    dict(name="tall", state="A product photo.", images=["tall.png"], questions={
        "colour": dict(type="choice", instructions="What colour dominates?",
                       criteria={"red": None, "green": None, "blue": None, "white": "mostly blank"})}),
    dict(name="two-pictures", state={"task": "compare"}, images=["circle.png", "shapes.png"], questions={
        "same": dict(type="noul", instructions="Are the two pictures the same?")}),
    dict(name="video", state="", video=[f"frame{i}.png" for i in range(8)], questions={
        "moves": dict(type="noul", instructions="Does something move in the video?"),
        "what": dict(type="choice", instructions="What does the video show?",
                     criteria={"a moving shape": None, "text": None, "a person": None})}),
]


def softmax(z):
    z = np.asarray(z, dtype=np.float64)
    e = np.exp(z - z.max())
    return (e / e.sum()).tolist()


def session(path):
    so = ort.SessionOptions()
    so.log_severity_level = 3
    t0 = time.time()
    s = ort.InferenceSession(str(path), so, providers=["CPUExecutionProvider"])
    print(f"loaded {path.name} in {time.time() - t0:.0f} s", flush=True)
    return s


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--weights", required=True, type=Path, help="omlab/VLX-Decide-1.0-2B at the pinned revision")
    ap.add_argument("--onnx", required=True, type=Path, help="export_vlx_decide.py's output")
    ap.add_argument("--out", default=str(Path(__file__).resolve().parents[2] / "d1" / "testdata" / "reference_vlx.json"))
    a = ap.parse_args()

    sys.path.insert(0, str(a.weights))
    from vlx_decide.compat.core_runtime import load_image, load_video
    from vlx_decide.data import Collator, load_media_processor, make_example
    from vlx_decide.model import build_model, resolve_source

    source = resolve_source(str(a.weights), None)
    model, tokenizer, codes = build_model(source, device="cpu", dtype=torch.float32, attn_implementation="sdpa")
    model.eval()
    processor = load_media_processor(source.path)
    collate = Collator(tokenizer, processor, spans=True)
    sessions = {k: session(a.onnx / "onnx" / f) for k, f in (("fp32", "model.onnx"), ("q4", "model_q4.onnx"))}
    vision = session(a.onnx / "onnx" / "vision_encoder_fp16.onnx")
    testdata = Path(__file__).resolve().parents[2] / "d1" / "testdata"
    backbone = model.backbone

    out, worst, flips = [], {"fp32": 0.0, "q4": 0.0}, 0
    for c in CASES:
        record = dict(state=c["state"], questions=c["questions"])
        images = [load_image(str(testdata / f)) for f in c.get("images", [])]
        videos = []
        if c.get("video"):
            from PIL import Image
            videos = [load_video([Image.open(testdata / f).convert("RGB") for f in c["video"]])]
        rows = []
        for key in c["questions"]:
            ex = make_example(record, key, tokenizer, processor, codes, with_target=False, loaded=(images, videos),
                              pointer_pool=model.pointer_pool)
            batch = collate([ex])
            inputs = batch["inputs"]
            ids = inputs["input_ids"]
            with torch.inference_mode():
                logits = model(batch["counts"], **inputs).float()
                positions, _ = backbone.get_rope_index(
                    ids, mm_token_type_ids=inputs.get("mm_token_type_ids", torch.zeros_like(ids)),
                    image_grid_thw=inputs.get("image_grid_thw"), video_grid_thw=inputs.get("video_grid_thw"))
            n = len(ex["target"])
            pt = logits[0, :n].softmax(-1).tolist()
            oi = inputs["option_index"][0].tolist()
            last = [max(t for t, j in enumerate(oi) if j == k) for k in range(n)]
            encoder, features = [], []
            for pk, gk in (("pixel_values", "image_grid_thw"), ("pixel_values_videos", "video_grid_thw")):
                if pk not in inputs:
                    continue
                pix, grids = inputs[pk].float().numpy(), inputs[gk].numpy().astype(np.int64)
                at = 0
                # One encoder call a picture or pair of video frames, as dcide makes them: given a video's
                # whole grid the graph attends across frames, which the vision tower does not.
                for t, h, w in grids.tolist():
                    for _ in range(t):
                        chunk = np.ascontiguousarray(pix[at:at + h * w], dtype=np.float32)
                        at += h * w
                        encoder.append(dict(grid=[1, h, w], sha256=hashlib.sha256(chunk.tobytes()).hexdigest()))
                        features.append(vision.run(["image_features"], dict(
                            pixel_values=chunk, image_grid_thw=np.array([[1, h, w]], np.int64)))[0])
            feats = np.concatenate(features) if features else np.zeros((0, 2048), np.float32)
            feeds = dict(input_ids=ids.numpy().astype(np.int64), position_ids=positions.numpy().astype(np.int64),
                         vision_features=feats.astype(np.float32), option_positions=np.array(last, np.int64))
            row = dict(question=key, keys=ex["keys"], text=ex["text"], ids=ids[0].tolist(),
                       positions=positions[:, 0].tolist(), encoder=encoder, option_positions=last, pytorch=pt)
            for k, s in sessions.items():
                row[k] = softmax(s.run(["logits"], feeds)[0])
                worst[k] = max(worst[k], max(abs(x - y) for x, y in zip(pt, row[k])))
            flips += int(np.argmax(pt) != np.argmax(row["q4"]))
            rows.append(row)
            print(f"{c['name']}/{key}: pytorch {[round(x, 3) for x in pt]} q4 {[round(x, 3) for x in row['q4']]}",
                  flush=True)
        out.append(dict(name=c["name"], state=c["state"], questions=c["questions"], images=c.get("images", []),
                        video=c.get("video", []), rows=rows))
    print(f"against PyTorch: fp32 graph {worst['fp32']:.4f}, q4 graph {worst['q4']:.4f}, {flips} picks changed")
    Path(a.out).write_text(json.dumps(dict(cases=out), ensure_ascii=False, indent=1) + "\n")
    print("wrote", a.out)


if __name__ == "__main__":
    main()
