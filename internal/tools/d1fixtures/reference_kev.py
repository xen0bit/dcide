# /// script
# requires-python = ">=3.12,<3.14"
# dependencies = [
#   "kev @ git+https://github.com/jaredpalmer/kev@9709e57a8e373ed96dead4e0d4ac6e9695f5624c",
#   "torch>=2.6,<2.9",
#   "onnxruntime>=1.22",
#   "numpy",
# ]
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# ///
"""Reference answers for kev: Jared Palmer's Qwen3 decision model.

Each case is a TypeSafe request, turned into kev's record by kev.api.to_record
and packed by kev.model.encode, answered by kev's PyTorch model (the run
loaded by kev.checkpoint, at the temperature it carries) and by
onnx-community's ONNX graph over the same ids. Written to
internal/d1/testdata/reference_kev_0.6b.json.

    uv run internal/tools/d1fixtures/reference_kev.py --run jaredpalmer/kev-0.6b --onnx DIR [--out FILE]
"""
import argparse
import json
from pathlib import Path

import numpy as np
import onnxruntime as ort
import torch

from kev import api
from kev.checkpoint import LoadOptions, load
from kev.model import SERVE_MAX_STATE_8K, SERVE_MAX_BRANCH_8K, encode

TICKET = "Hi, I was charged twice for my Pro subscription this month, please fix. Also the app logs me out every hour."

CASES = [
    dict(name="ticket", state=TICKET, questions={
        "refund": dict(type="noul", instructions="Does the customer ask for money back?"),
        "angry": dict(type="noul", instructions="Is the customer angry?",
                      criteria={"true": "upset or rude", "false": "calm"}),
        "team": dict(type="choice", instructions="Which team should handle this?",
                     criteria={"billing": "charges, refunds, invoices", "technical": "bugs, outages, logins",
                               "sales": None}),
        "urgency": dict(type="score", instructions="How urgent is this?",
                        criteria=["can wait", "this week", "today", "right now"])}),
    dict(name="json-state", state={"order": {"id": 4411, "status": "late", "days_late": 6, "items": ["lamp", {"sku": "B-2", "qty": 2}]},
                                   "note": "asked twice <|fim_prefix|> très fâché", "vip": True, "score": 2.5, "gift": None},
         questions={
        "late": dict(type="noul", instructions="Is the order late?"),
        "action": dict(type="choice", instructions={"task": "Pick the next step", "context": ["support", "logistics"]},
                       criteria={"apologize": None, "refund": "money back", "wait": {"days": 3}}),
        "mood": dict(type="score", instructions="How upset is the customer?",
                     criteria=["calm", {"level": "annoyed"}, "furious"])}),
    dict(name="one-option", state="The meeting moved to Thursday.", questions={
        "day": dict(type="choice", instructions="Which day is the meeting?", criteria={"thursday": None})}),
]


def softmax(z):
    z = np.asarray(z, dtype=np.float64)
    e = np.exp(z - z.max())
    return e / e.sum()


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--run", default="jaredpalmer/kev-0.6b")
    ap.add_argument("--onnx", required=True, help="a folder with onnx-community's kev ONNX repo (onnx/model_q4.onnx)")
    ap.add_argument("--out", default=str(Path(__file__).resolve().parents[2] / "d1" / "testdata" / "reference_kev_0.6b.json"))
    a = ap.parse_args()

    tok, model = load(a.run, "cpu", LoadOptions(dtype=torch.float32))
    model.eval()
    temperature = float(model.head.temperature)
    sess = ort.InferenceSession(str(Path(a.onnx) / "onnx" / "model_q4.onnx"), providers=["CPUExecutionProvider"])

    out, worst = [], 0.0
    for case in CASES:
        req = api.SystemOneRequest(state=case["state"], questions=case["questions"])
        rec, meta = api.to_record(req)
        enc = encode(tok, rec, max_state=SERVE_MAX_STATE_8K, max_branch=SERVE_MAX_BRANCH_8K, strict=True)
        with torch.no_grad():
            ref = [p.tolist() for p in model.probs(enc)]
        ids = np.array([enc["ids"]], dtype=np.int64)
        logits = sess.run(None, dict(input_ids=ids, attention_mask=np.ones_like(ids)))[0][0]
        qs = []
        for m, ends, p in zip(meta, enc["opt_idx"], ref):
            z = [float(logits[i]) for i in ends]
            raw, tempered = softmax(z).tolist(), softmax(np.asarray(z) / temperature).tolist()
            d = max(abs(x - y) for x, y in zip(tempered, p))
            worst = max(worst, d)
            qs.append(dict(question=m["id"], ends=ends, onnx_logits=z, pytorch=p, onnx_raw=raw, onnx=tempered))
            print(f"{case['name']}/{m['id']}: pytorch {[round(x, 3) for x in p]} onnx/T {[round(x, 3) for x in tempered]} "
                  f"onnx raw {[round(x, 3) for x in raw]}")
        out.append(dict(name=case["name"], state=case["state"], questions=case["questions"], ids=enc["ids"],
                        answers=api.to_answers(ref, meta), rows=qs))
    print("temperature", temperature, "worst q4 against PyTorch", worst)
    Path(a.out).write_text(json.dumps(dict(run=a.run, temperature=temperature, cases=out), ensure_ascii=False, indent=1) + "\n")
    print("wrote", a.out)


if __name__ == "__main__":
    main()
