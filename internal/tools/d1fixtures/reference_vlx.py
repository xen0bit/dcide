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
"""Reference answers for VLX-Decide-1.0-2B's text path.

Each question is rendered by VLX's own runtime (vlx_decide.data.make_example
and Collator: the chat prompt, its ids and each option's last token) and
answered by its PyTorch model (fp32, CPU) and by export_vlx_decide.py's
graphs. Written to internal/d1/testdata/reference_vlx.json.

    uv run internal/tools/d1fixtures/reference_vlx.py --weights VLX_DIR --onnx OUT [--out FILE]
"""
import argparse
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
    from vlx_decide.data import Collator, make_example
    from vlx_decide.model import build_model, resolve_source

    source = resolve_source(str(a.weights), None)
    model, tokenizer, codes = build_model(source, device="cpu", dtype=torch.float32, attn_implementation="sdpa")
    model.eval()
    collate = Collator(tokenizer, None, spans=True)
    sessions = {k: session(a.onnx / "onnx" / f) for k, f in (("fp32", "model.onnx"), ("q4", "model_q4.onnx"))}

    out, worst, flips = [], {"fp32": 0.0, "q4": 0.0}, 0
    for c in CASES:
        record = dict(state=c["state"], questions=c["questions"])
        rows = []
        for key in c["questions"]:
            ex = make_example(record, key, tokenizer, None, codes, with_target=False, loaded=([], []),
                              pointer_pool=model.pointer_pool)
            batch = collate([ex])
            ids = batch["inputs"]["input_ids"]
            with torch.inference_mode():
                logits = model(batch["counts"], **batch["inputs"]).float()
            n = len(ex["target"])
            pt = logits[0, :n].softmax(-1).tolist()
            oi = batch["inputs"]["option_index"][0].tolist()
            last = [max(t for t, j in enumerate(oi) if j == k) for k in range(n)]
            feeds = dict(input_ids=ids.numpy().astype(np.int64), option_positions=np.array(last, np.int64))
            row = dict(question=key, keys=ex["keys"], text=ex["text"], ids=ids[0].tolist(), option_positions=last,
                       pytorch=pt)
            for k, s in sessions.items():
                row[k] = softmax(s.run(["logits"], feeds)[0])
                worst[k] = max(worst[k], max(abs(x - y) for x, y in zip(pt, row[k])))
            flips += int(np.argmax(pt) != np.argmax(row["q4"]))
            rows.append(row)
            print(f"{c['name']}/{key}: pytorch {[round(x, 3) for x in pt]} q4 {[round(x, 3) for x in row['q4']]}",
                  flush=True)
        out.append(dict(name=c["name"], state=c["state"], questions=c["questions"], rows=rows))
    print(f"against PyTorch: fp32 graph {worst['fp32']:.4f}, q4 graph {worst['q4']:.4f}, {flips} picks changed")
    Path(a.out).write_text(json.dumps(dict(cases=out), ensure_ascii=False, indent=1) + "\n")
    print("wrote", a.out)


if __name__ == "__main__":
    main()
