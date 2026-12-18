# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.9",
#   "transformers>=5,<6",
#   "gliner2",
#   "onnxruntime>=1.22",
#   "huggingface-hub",
#   "numpy",
# ]
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# ///
"""Reference answers for the option-marker families: Julia-1 and GLiNER2.5-Decide.

Each case is a state and dcide's typed questions. They are serialized the way
the authors' own code does it (Julia's julia/data.py `sequence` over
julia/typed.py's rows; gliner2's processor over a classification schema),
scored by the authors' PyTorch model where this script can load it and by the
ONNX graph dcide pins, and written to internal/d1/testdata/reference_markers.json
with the token ids, so the Go side is checked on its serialization (always)
and its answers (with the graphs at hand).

    uv run internal/tools/d1fixtures/reference_markers.py \\
        --julia-onnx DIR --gliner-onnx DIR [--out FILE]
"""
import argparse
import json
import math
import sys
from pathlib import Path

import numpy as np
import onnxruntime as ort
import torch
from huggingface_hub import snapshot_download

JULIA = ("SupersonicLabs/Julia-1", "9c4e0c5870f7841fb74a23033eab723b3fea7bd7")
GLINER = ("fastino/GLiNER2.5-Decide", None)

TICKET = "Hi, I was charged twice for my Pro subscription this month, please fix. Also the app logs me out every hour."

CASES = [
    dict(name="choice-plain", state=TICKET, questions={
        "team": dict(type="choice", instructions="Which team should handle this?",
                     criteria={"billing": None, "technical support": None, "sales": None})}),
    dict(name="choice-described", state=TICKET, questions={
        "team": dict(type="choice", instructions="Which team should handle this?",
                     criteria={"billing": "charges, refunds, invoices", "technical": "bugs, outages, logins",
                               "sales": "pricing, upgrades"})}),
    dict(name="noul-and-score", state=TICKET, questions={
        "angry": dict(type="noul", instructions="Is the customer angry?"),
        "refund": dict(type="noul", instructions="Does the customer ask for money back?",
                       criteria={"true": "they ask for a refund", "false": "they do not ask for a refund"}),
        "urgency": dict(type="score", instructions="How urgent is this?",
                        criteria=["can wait", "this week", "today", "right now"])}),
    dict(name="json-state", state={"order": {"id": 4411, "status": "late", "days_late": 6},
                                   "customer": {"tier": "gold", "note": "asked twice, très fâché"}},
         questions={
        "action": dict(type="choice", instructions="What should we do next?",
                       criteria={"apologize": None, "refund": None, "wait": None}),
        "late": dict(type="noul", instructions="Is the order late?")}),
    dict(name="score-long-levels", state="The export button crashes in Safari but works in Chrome. Not blocking, we told users to switch browsers",
         questions={
        "severity": dict(type="score", instructions="How severe is this bug?",
                         criteria=["cosmetic", "degraded but there is a workaround", "blocking"]),
        "browser": dict(type="noul", instructions="Is the bug browser-specific?")}),
]


def softmax(z):
    z = np.asarray(z, dtype=np.float64)
    e = np.exp(z - z.max())
    return (e / e.sum()).tolist()


# --- Julia ------------------------------------------------------------------

def julia_labels(q):
    """julia/typed.py's labels for one of dcide's questions."""
    kind, crit = q["type"], q.get("criteria")
    if kind == "choice":
        return [v if v else k for k, v in crit.items()]
    if kind == "score":
        return list(crit)
    crit = crit or {}
    return [crit.get("false") or "false", crit.get("true") or "true"]


def julia(onnx_dir, parity_cases):
    path = snapshot_download(JULIA[0], revision=JULIA[1], allow_patterns=["julia/*.py", "tokenizer/*"])
    sys.path.insert(0, path)
    from julia.data import sequence
    from transformers import AutoTokenizer
    tok = AutoTokenizer.from_pretrained(Path(path) / "tokenizer")
    policy = dict(max_length=8192, head_length=512)  # inference-policy.json
    sess = ort.InferenceSession(str(Path(onnx_dir) / "model.onnx"), providers=["CPUExecutionProvider"])

    def run(item):
        ids = np.array([item["ids"]], dtype=np.int64)
        return sess.run(None, dict(
            input_ids=ids, attention_mask=np.ones_like(ids),
            marker_pos=np.array([item["markers"]], dtype=np.int64),
            marker_mask=np.ones((1, len(item["markers"])), dtype=bool),
            qtype=np.array([item["qtype"]], dtype=np.int64)))[0][0].tolist()

    out = []
    cases = list(CASES)
    for i, row in enumerate(parity_cases):
        r = row["request"]
        kind = r.get("type", "choice")
        if kind == "choice":
            crit = {o: None for o in r["options"]}
            if len(crit) != len(r["options"]):
                continue
        elif kind == "score":
            crit = r["options"]
        else:
            crit = {"false": r["options"][0], "true": r["options"][1]}
        cases.append(dict(name=f"parity-{i}", state=r["state"], pytorch=[row["pytorch_logits"]],
                          questions={"q": dict(type=kind, instructions=r["question"], criteria=crit)}))
    for case in cases:
        rows = []
        for name, q in case["questions"].items():
            row = dict(state=case["state"], question=q["instructions"], type=q["type"], options=julia_labels(q))
            item = sequence(tok, row, policy["max_length"], policy["head_length"], strict=True)
            logits = run(item)
            rows.append(dict(question=name, ids=item["ids"], markers=item["markers"], qtype=item["qtype"],
                             onnx=logits, probabilities=softmax(logits)))
        entry = dict(name=case["name"], state=case["state"], questions=case["questions"], rows=rows)
        if "pytorch" in case:
            entry["pytorch"] = case["pytorch"]
        out.append(entry)
    sys.path.remove(path)
    return out


# --- GLiNER2 ----------------------------------------------------------------

def gliner(onnx_dir):
    from gliner2 import AutoExtractor
    m = AutoExtractor.from_pretrained(GLINER[0])
    m.eval()
    proc = m.processor
    captured = {}
    orig = proc.collate_fn_inference

    def hook(batch, *a, **k):
        captured["out"] = orig(batch, *a, **k)
        return captured["out"]

    proc.collate_fn_inference = hook
    sess = ort.InferenceSession(str(Path(onnx_dir) / "onnx" / "model_q4.onnx"), providers=["CPUExecutionProvider"])
    out = []
    for case in CASES:
        schema = m.create_schema()
        labels = {}
        for name, q in case["questions"].items():
            task, kind, crit = q["instructions"], q["type"], q.get("criteria")
            if kind == "choice":
                names = list(crit)
                descs = {k: v for k, v in crit.items() if v}
            elif kind == "score":
                names, descs = list(crit), {}
            else:
                crit = crit or {}
                names = ["yes", "no"]
                descs = {k: crit[v] for k, v in (("yes", "true"), ("no", "false")) if crit.get(v)}
            schema.classification(task, names)
            if descs:
                schema.build()["classifications"][-1]["label_descriptions"] = descs
            labels[name] = names
        built = schema.build()
        text = case["state"] if isinstance(case["state"], str) else json.dumps(case["state"], ensure_ascii=False)
        m.extract(text, built, include_confidence=True)
        b = captured["out"]
        ids = b.input_ids[0].tolist()
        groups = [g[1:] for g in b.schema_special_indices[0]]
        flat = [p for g in groups for p in g]
        with torch.no_grad():
            h = m.encoder(input_ids=b.input_ids, attention_mask=b.attention_mask).last_hidden_state
            g = h[0, flat]
            ref = m.classifier(g).squeeze(-1).tolist()
        onnx = sess.run(["logits"], dict(input_ids=np.array([ids], dtype=np.int64),
                                         attention_mask=np.ones((1, len(ids)), dtype=np.int64),
                                         marker_positions=np.array([flat], dtype=np.int64)))[0][0].tolist()
        qs, off = [], 0
        for (name, _), grp in zip(case["questions"].items(), groups):
            n = len(grp)
            qs.append(dict(question=name, labels=labels[name], pytorch=ref[off:off + n], onnx=onnx[off:off + n],
                           probabilities=softmax(ref[off:off + n])))
            off += n
        out.append(dict(name=case["name"], state=case["state"], questions=case["questions"],
                        ids=ids, markers=flat, answers=qs))
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--julia-onnx", required=True, help="a folder with SupersonicLabs/Julia-1-ONNX's model.onnx")
    ap.add_argument("--julia-parity", help="Julia-1-ONNX's parity-cases.json: rows with PyTorch's logits")
    ap.add_argument("--parity-rows", type=int, default=8)
    ap.add_argument("--gliner-onnx", required=True, help="a folder with onnx-community/GLiNER2.5-Decide-ONNX's onnx/")
    ap.add_argument("--out", default=str(Path(__file__).resolve().parents[2] / "d1" / "testdata" / "reference_markers.json"))
    a = ap.parse_args()
    parity = json.loads(Path(a.julia_parity).read_text())[: a.parity_rows] if a.julia_parity else []
    res = dict(julia=julia(a.julia_onnx, parity), gliner=gliner(a.gliner_onnx))
    worst = 0.0
    for c in res["julia"]:
        for r, p in zip(c["rows"], c.get("pytorch", [])):
            worst = max(worst, max(abs(x - y) for x, y in zip(r["onnx"], p)))
    print("julia: onnx against pytorch, worst logit", worst)
    worst = 0.0
    for c in res["gliner"]:
        for q in c["answers"]:
            d = max(abs(x - y) for x, y in zip(softmax(q["onnx"]), q["probabilities"]))
            worst = max(worst, d)
            print(f"  gliner {c['name']}/{q['question']}: pytorch {[round(x, 3) for x in q['probabilities']]} q4 diff {d:.4f}")
    print("gliner: q4 against pytorch, worst probability", worst)
    Path(a.out).write_text(json.dumps(res, ensure_ascii=False, indent=1) + "\n")
    print("wrote", a.out)


if __name__ == "__main__":
    main()
