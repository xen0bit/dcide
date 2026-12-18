#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.9",
#   "torchvision",
#   "transformers>=5.27",
#   "onnxruntime>=1.22",
#   "numpy>=2",
#   "pillow",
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
"""Writes internal/d1/testdata/reference_d1_3b.json: d1-3B's own Python code answering requests that reach its
question types, several questions on one state, more than 26 options, a picture read whole and one cut into tiles.

Each request is answered twice:

- `torch`: d1-3B's `system_one` (its runner.py), the PyTorch checkpoint in float32;
- `onnx`: the same prompt rows through the graphs dcide ships (export_d1_3b.py's decoder_q4 and the 8-bit vision
  encoder), one SigLIP2 call a tile as dcide makes them. This is what the Go engine must reproduce.

Every request's token ids (the state, then each question after it, as dcide packs them) and every tile's pixels
(as bytes, hashed) are recorded too, so internal/d1's prompt builder and LFM2-VL tiling are checked in CI without
the model. The largest difference between the two answers is printed: the quantization's cost, for the model card.

    uv run internal/tools/d1fixtures/reference_d1_3b.py D1_3B_DIR ONNX_DIR internal/d1/testdata/reference_d1_3b.json

D1_3B_DIR is LiquidAI/d1-3B at the pinned revision; ONNX_DIR is export_d1_3b.py's output.
"""
import hashlib
import json
import math
import os
import sys

import numpy as np
import onnxruntime as ort
import torch
from PIL import Image
from transformers import AutoModel

TESTDATA = os.path.join(os.path.dirname(__file__), "..", "..", "d1", "testdata")
IMAGE_TOKEN = 124907

CASES = [
    {"name": "text-three", "state": "I was charged twice for my order #4471 last week. Please refund one of them, "
     "I've been waiting for days and nobody answers.",
     "questions": {
         "billing": {"type": "noul", "instructions": "Is this about billing?"},
         "team": {"type": "choice", "instructions": "Which team should handle this?",
                  "criteria": {"billing": "Charges, refunds, invoices", "technical": "App or site faults",
                               "sales": "Buying something new"}},
         "urgency": {"type": "score", "instructions": "How urgent is this?",
                     "criteria": ["Can wait", "This week", "Today", "Now"]},
         "angry": {"type": "noul", "instructions": "Is the customer upset?",
                   "criteria": {"true": "They complain or show frustration", "false": "They are calm"}}}},
    {"name": "json-many-options", "state": {"ticket": {"subject": "Wrong colour", "body": "The jacket I got is green, I ordered navy."},
                                            "customer": {"tier": "gold", "orders": 12}},
     "questions": {"reason": {"type": "choice", "instructions": "Why is the customer writing?",
                              "criteria": {f"reason_{i:02d}": d for i, d in enumerate(
                                  ["late delivery", "damaged item", "wrong item or variant", "missing item", "refund status",
                                   "billing error", "account access", "password reset", "address change", "cancel order",
                                   "return label", "size exchange", "warranty claim", "product question", "price match",
                                   "gift card", "loyalty points", "subscription", "newsletter", "privacy request",
                                   "complaint about staff", "praise", "store hours", "stock check", "pre-order",
                                   "bulk order", "partnership", "press enquiry", "job application", "something else"])}},
                   "gold": {"type": "noul", "instructions": "Is the customer in the gold tier?"}}},
    {"name": "picture-whole", "state": None, "media": ["shapes.png"],
     "questions": {"square": {"type": "noul", "instructions": "Is there a red square?"},
                   "count": {"type": "score", "instructions": "How many shapes are there?",
                             "criteria": ["none", "one", "two", "three or more"]}}},
    {"name": "picture-tiles", "state": "A photo from the warehouse camera.", "media": ["big.png"],
     "questions": {"colour": {"type": "choice", "instructions": "What colour dominates the picture?",
                              "criteria": {"red": None, "green": None, "blue": None, "other": None}}}},
]


def main(src, onnx_dir, out):
    model = AutoModel.from_pretrained(src, trust_remote_code=True, dtype=torch.float32).eval()
    eng = model.engine
    rec = {}

    one_pass = eng._one_pass

    def recording_one_pass(**kw):
        rec["rows"] = [kw["input_ids"][0].tolist()]
        rec["trunk"] = None
        if "pixel_values" in kw:
            rec["vision"] = {k: kw[k] for k in ("pixel_values", "pixel_attention_mask", "spatial_shapes")}
        return one_pass(**kw)

    tree = eng._tree_logz

    def recording_tree(trunk, rows, **vision):
        rec.setdefault("branches", []).extend(rows)
        rec["trunk"] = list(trunk)
        if vision:
            rec["vision"] = {k: vision[k] for k in ("pixel_values", "pixel_attention_mask", "spatial_shapes")}
        return tree(trunk, rows, **vision)

    eng._one_pass = recording_one_pass
    eng._tree_logz = recording_tree

    so = ort.SessionOptions()
    so.log_severity_level = 3
    dec = ort.InferenceSession(os.path.join(onnx_dir, "onnx", "decoder_q4.onnx"), so, providers=["CPUExecutionProvider"])
    vis = ort.InferenceSession(os.path.join(onnx_dir, "onnx", "vision_encoder_q8.onnx"), so, providers=["CPUExecutionProvider"])
    prompt = sys.modules[type(eng).__module__.rsplit(".", 1)[0] + ".prompt"]
    api = sys.modules[type(eng).__module__.rsplit(".", 1)[0] + ".api"]

    cases, worst = [], 0.0
    for c in CASES:
        rec.clear()
        images = [Image.open(os.path.join(TESTDATA, p)).convert("RGB") for p in c.get("media", [])]
        qs = {n: prompt.as_question(q) for n, q in c["questions"].items()}
        ans = model.system_one(c["state"], c["questions"], images or None)
        # the row dcide packs: the state then every question, -1 / k as question ids, a slot at each question's end
        if rec.get("trunk") is not None:
            trunk, branches = rec["trunk"], rec["branches"]
        else:
            ids = rec["rows"][0]
            suffix = prompt.suffix_text(eng.tokenizer, list(qs.values())[0], eng.lead, eng.option_style)
            n = len(eng.tokenizer.encode(suffix, add_special_tokens=False))
            trunk, branches = ids[:-n], [ids[-n:]]
        ids = trunk + [t for b in branches for t in b]
        qids = [-1] * len(trunk) + [k + 1 for k, b in enumerate(branches) for _ in b]
        slots, at = [], len(trunk)
        for b in branches:
            at += len(b)
            slots.append(at - 1)
        tiles, feats = [], np.zeros((0, 2048), np.float32)
        if "vision" in rec:
            v = rec["vision"]
            parts = []
            for i in range(v["pixel_values"].shape[0]):
                h, w = (int(x) for x in v["spatial_shapes"][i])
                px = v["pixel_values"][i, : h * w].float().numpy()
                u8 = np.rint(px * 127.5 + 127.5).astype(np.uint8)
                tiles.append({"rows": h, "cols": w, "sha256": hashlib.sha256(u8.tobytes()).hexdigest()})
                parts.append(vis.run(["image_features"], {"pixel_values": px[None], "pixel_attention_mask": np.ones((1, h * w), np.int64),
                                                          "spatial_shapes": np.array([[h, w]], np.int64)})[0])
            feats = np.concatenate(parts)
        logits = dec.run(["logits"], {"input_ids": np.array([ids], np.int64), "attention_mask": np.ones((1, len(ids)), np.int64),
                                      "image_features": feats, "question_ids": np.array([qids], np.int64),
                                      "slot_positions": np.array(slots, np.int64)})[0].astype(np.float64)
        onnx_answers = {}
        for (name, q), row in zip(qs.items(), logits):
            logz = row - (np.log(np.exp(row - row.max()).sum()) + row.max())
            onnx_answers[name] = api.answer(q, prompt.readout(eng.tokenizer, q, logz))
        for name in qs:
            a, b = ans["answers"][name], onnx_answers[name]
            pa = a.get("probabilities") or {"yes": a["noul"]}
            pb = b.get("probabilities") or {"yes": b["noul"]}
            d = max(abs(pa[k] - pb[k]) for k in pa)
            worst = max(worst, d)
            print(f"{c['name']}.{name}: torch {json.dumps(pa)[:80]} onnx {json.dumps(pb)[:80]} |d| {d:.4f}")
        cases.append({"name": c["name"], "state": c["state"], "questions": c["questions"],
                      "media": [{"type": "image", "path": p} for p in c.get("media", [])],
                      "ids": ids, "question_ids": qids, "slots": slots, "tiles": tiles,
                      "torch": ans["answers"], "answers": {"answers": onnx_answers, "usage": {"input_tokens": len(ids)}}})
    json.dump({"model": "LiquidAI/d1-3B", "cases": cases}, open(out, "w"), indent=1)
    print(f"largest |torch - onnx q4| probability difference: {worst:.4f}")


if __name__ == "__main__":
    main(*sys.argv[1:])
