# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.9",
#   "torchvision",
#   "transformers>=5,<6",
#   "onnxruntime>=1.22",
#   "huggingface-hub",
#   "numpy",
#   "pillow",
#   "safetensors",
# ]
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# torchvision = { index = "pytorch-cpu" }
# ///
"""Reference answers for d1-omni-600M: text, pictures and sound.

Each case is serialized by d1-omni-600M's own prompt.py, its pictures cut by
its vision.py, and answered by its PyTorch model (system_one's
probabilities) and by onnx-community/d1-omni-600M-ONNX's graphs as dcide
runs them. Written to internal/d1/testdata/reference_omni600.json with the
token ids, marker positions and crops, so the Go side is checked on its
serialization and tiling (always) and its answers (with the graphs at hand).

    uv run internal/tools/d1fixtures/reference_omni600.py --onnx DIR [--out FILE]
"""
import argparse
import hashlib
import json
import math
import sys
from pathlib import Path

import numpy as np
import onnxruntime as ort
import torch
from PIL import Image

REPO, REVISION = "LiquidAI/d1-omni-600M", "02b55d7076f15129e59ab3f94783f32c4b088674"
TESTDATA = Path(__file__).resolve().parents[2] / "d1" / "testdata"

TICKET = "Hi, I was charged twice for my Pro subscription this month, please fix. Also the app logs me out every hour."

CASES = [
    dict(name="text", state=TICKET, questions={
        "refund": dict(type="noul", instructions="Does the customer ask for money back?"),
        "team": dict(type="choice", instructions="Which team should handle this?",
                     criteria={"billing": "charges, refunds, invoices", "technical": "bugs, outages, logins",
                               "sales": None}),
        "urgency": dict(type="score", instructions="How urgent is this?",
                        criteria=["can wait", "this week", "today", "right now"])}),
    dict(name="text-json", state={"order": {"id": 4411, "status": "late", "days_late": 6},
                                  "note": "asked twice <|mask|> très fâché"},
         questions={
        "late": dict(type="noul", instructions="Is the order late?",
                     criteria={"true": "it is overdue", "false": "it is on time"}),
        "action": dict(type="choice", instructions="What should we do next?",
                       criteria={f"option {i}": None for i in range(12)})}),
    dict(name="picture-whole", state=None, media=["shapes.png"], questions={
        "red": dict(type="noul", instructions="Is there a red square?"),
        "shape": dict(type="choice", instructions="Which shape is largest?",
                      criteria={"square": None, "circle": None, "triangle": None})}),
    dict(name="picture-tiles", state="A picture.", media=["big.png"], questions={
        "colour": dict(type="choice", instructions="What colour dominates?",
                       criteria={"red": None, "green": None, "blue": None, "white": None})}),
    dict(name="sound", state=None, media=["tone"], questions={
        "speech": dict(type="noul", instructions="Is someone speaking?"),
        "kind": dict(type="choice", instructions="What is it?",
                     criteria={"music": "A tune or a tone", "speech": "Someone talking", "noise": "Noise"})}),
]


def tone():
    """Two seconds of 440 and 880 Hz at 16 kHz, as markers_test.go makes it."""
    n = np.arange(32000, dtype=np.float64)
    x = 0.3 * np.sin(2 * math.pi * 440 * n / 16000) + 0.1 * np.sin(2 * math.pi * 880 * n / 16000)
    return x.astype(np.float32)


def softmax(z):
    z = np.asarray(z, dtype=np.float64)
    e = np.exp(z - z.max())
    return e / e.sum()


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--onnx", required=True, help="a folder with d1-omni-600M-ONNX's onnx/")
    ap.add_argument("--out", default=str(TESTDATA / "reference_omni600.json"))
    a = ap.parse_args()

    from transformers import AutoModel
    m = AutoModel.from_pretrained(REPO, revision=REVISION, trust_remote_code=True, dtype=torch.float32).eval()
    mod = type(m).__module__.rsplit(".", 1)[0]
    P, VIS, AUD = sys.modules[mod + ".prompt"], sys.modules[mod + ".vision"], sys.modules[mod + ".audio"]
    YES_NO = sys.modules[type(m).__module__].YES_NO
    cfg = m.config

    so = ort.SessionOptions()
    so.log_severity_level = 3
    cpu = ["CPUExecutionProvider"]
    d = Path(a.onnx) / "onnx"
    vis = ort.InferenceSession(str(d / "vision_encoder_fp16.onnx"), so, providers=cpu)
    aud = ort.InferenceSession(str(d / "audio_encoder_quantized.onnx"), so, providers=cpu)
    embeds = {k: ort.InferenceSession(str(d / f"embed_tokens_{k}.onnx"), so, providers=cpu) for k in ("quantized", "fp16")}
    dec = ort.InferenceSession(str(d / "decision_quantized.onnx"), so, providers=cpu)

    out = []
    worst = {}
    for case in CASES:
        media = case.get("media", [])
        images = [Image.open(TESTDATA / p).convert("RGB") for p in media if p != "tone"]
        audio = tone() if "tone" in media else None
        crops, prefix = [], None
        if images:
            feats = []
            for img in images:
                x = VIS.preprocess(img)
                for i, (h, w) in enumerate(x["spatial_shapes"].tolist()):
                    px = x["pixel_values"][i, : h * w].numpy()
                    u8 = np.round(px * 127.5 + 127.5).astype(np.uint8)
                    crops.append(dict(rows=h, cols=w, sha256=hashlib.sha256(u8.tobytes()).hexdigest()))
                    feats.append(vis.run(None, dict(
                        pixel_values=px[None].astype(np.float32),
                        pixel_attention_mask=np.ones((1, h * w), np.int64),
                        spatial_shapes=np.array([[h, w]], np.int64)))[0])
            prefix = np.concatenate(feats)
        elif audio is not None:
            prefix = aud.run(None, dict(input_values=AUD.waveform(audio).numpy()))[0][0]
        p_len = 0 if prefix is None else prefix.shape[0]
        if images:
            max_len, noul, calibrate, spoken = min(cfg.image_text_length, cfg.max_length - p_len), YES_NO, False, False
        elif audio is not None:
            max_len, noul, calibrate, spoken = min(cfg.audio_text_length, cfg.max_length - p_len), YES_NO, False, True
        else:
            max_len, noul, calibrate, spoken = cfg.max_length, None, True, False
        state = case["state"]
        if audio is not None and state is None:
            state = {}
        state = "" if state is None else state
        rows = []
        for name, q in case["questions"].items():
            qq = P.as_question(q)
            ids, markers = P.encode(m.tokenizer, state, qq, max_len, noul, spoken)
            ref = m.probabilities(case["state"], [q], images=images or None, audio=audio)[0]
            temp = cfg.temperatures.get(P.temperature_key(qq), cfg.temperatures.get(qq.type, 1.0)) if calibrate else 1.0
            onnx = {}
            for k, emb in embeds.items():
                e = emb.run(None, dict(input_ids=np.array([ids], np.int64)))[0]
                if prefix is not None:
                    e = np.concatenate([prefix[None], e], axis=1)
                z = dec.run(None, dict(inputs_embeds=e.astype(np.float32), attention_mask=np.ones((1, e.shape[1]), np.int64),
                                       prefix_len=np.array([p_len], np.int64), marker_pos=np.array([markers], np.int64),
                                       marker_mask=np.ones((1, len(markers)), np.int64),
                                       qtype=np.array([P.QTYPES[qq.type]], np.int64)))[0][0][: qq.options]
                p = softmax(np.asarray(z, np.float64) / temp).tolist()
                if qq.type == "noul":
                    p = p[::-1]
                onnx[k] = p
                worst[k] = max(worst.get(k, 0), max(abs(x - y) for x, y in zip(p, ref)))
            rows.append(dict(question=name, ids=ids, markers=markers, qtype=P.QTYPES[qq.type], temperature=temp,
                             pytorch=ref, onnx=onnx))
            print(f"{case['name']}/{name}: pytorch {[round(x, 3) for x in ref]} q8-embed "
                  f"{[round(x, 3) for x in onnx['quantized']]} fp16-embed {[round(x, 3) for x in onnx['fp16']]}")
        out.append(dict(name=case["name"], state=case["state"], media=media, questions=case["questions"],
                        prefix=p_len, crops=crops, rows=rows))
    print("worst against PyTorch:", worst)
    Path(a.out).write_text(json.dumps(dict(cases=out), ensure_ascii=False, indent=1) + "\n")
    print("wrote", a.out)


if __name__ == "__main__":
    main()
