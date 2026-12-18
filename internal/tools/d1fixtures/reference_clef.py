# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.9",
#   "transformers>=5,<6",
#   "onnx>=1.17",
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
"""Reference answers for clef-flash.

Each case is a TypeSafe request, serialized by Cloudflare's own
joint_schema_model.py (encode_record), answered by Ollaya's fp32 graph over
Cloudflare's weights (which Ollaya matched to the authors' PyTorch model within
4.3e-5) and by dcide's quantized graph (export_clef_flash.py). Written to
internal/d1/testdata/reference_clef.json with the ids and spans.

    uv run internal/tools/d1fixtures/reference_clef.py --weights CLEF-FLASH-DIR \\
        --ollaya OLLAYA/flash --q4 OUT [--out FILE]
"""
import argparse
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
]


def softmax(z):
    z = np.asarray(z, dtype=np.float64)
    e = np.exp(z - z.max())
    return (e / e.sum()).tolist()


def feeds(enc, pad, multiple=64):
    ids = list(enc.input_ids)
    n = len(ids)
    padded = ids + [pad] * ((multiple - n % multiple) % multiple)
    qs = enc.questions
    return dict(
        input_ids=np.array([padded], np.int64),
        token_positions=np.arange(n, dtype=np.int64),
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


def run(path, f, optimize=True):
    so = ort.SessionOptions()
    so.log_severity_level = 3
    if not optimize:
        so.graph_optimization_level = ort.GraphOptimizationLevel.ORT_DISABLE_ALL
    t0 = time.time()
    s = ort.InferenceSession(str(path), so, providers=["CPUExecutionProvider"])
    print(f"  loaded {path.name} in {time.time() - t0:.0f} s", flush=True)
    out = []
    for x in f:
        t0 = time.time()
        out.append(s.run(["logits"], x)[0].tolist())
        print(f"  ran in {time.time() - t0:.1f} s", flush=True)
    del s
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--weights", required=True, type=Path, help="Cloudflare/clef-flash at Ollaya's revision")
    ap.add_argument("--ollaya", required=True, type=Path, help="ollaya-dev/clef's flash/")
    ap.add_argument("--q4", type=Path, help="export_clef_flash.py's output")
    ap.add_argument("--rows-only", action="store_true", help="write the ids and spans only, without running the graphs")
    ap.add_argument("--out", default=str(Path(__file__).resolve().parents[2] / "d1" / "testdata" / "reference_clef.json"))
    a = ap.parse_args()

    sys.path.insert(0, str(a.weights))
    import joint_schema_model as J
    from transformers import AutoTokenizer
    tok = AutoTokenizer.from_pretrained(str(a.weights))
    decision = json.loads((a.ollaya / "decision.json").read_text())
    encs = [J.encode_record(tok, dict(state=c["state"], questions=c["questions"]), max_length=decision["max_tokens"])
            for c in CASES]
    f = [feeds(e, decision["pad"]) for e in encs]
    if a.rows_only:
        q4 = fp32 = [[0.0] * len(x["option_question"]) for x in f]
    else:
        q4 = run(a.q4 / "onnx" / "model_q4.onnx", f)
        fp32 = run(ollaya_dir(a.ollaya, a.weights) / "model-fp32.onnx", f, optimize=False)

    out, worst, flips = [], 0.0, 0
    for c, e, zf, zq in zip(CASES, encs, fp32, q4):
        rows, off = [], 0
        for q in e.questions:
            n = len(q.option_spans)
            pf, pq = softmax(zf[off:off + n]), softmax(zq[off:off + n])
            off += n
            worst = max(worst, max(abs(x - y) for x, y in zip(pf, pq)))
            flips += int(np.argmax(pf) != np.argmax(pq))
            rows.append(dict(question=q.question_id, options=list(q.option_ids), question_span=list(q.question_span),
                             option_spans=[list(s) for s in q.option_spans], fp32=pf, q4=pq))
            print(f"{c['name']}/{q.question_id}: {list(q.option_ids)} fp32 {[round(x, 3) for x in pf]} q4 {[round(x, 3) for x in pq]}")
        out.append(dict(name=c["name"], state=c["state"], questions=c["questions"], ids=list(e.input_ids), rows=rows))
    print(f"q4 against fp32: worst {worst:.4f}, {flips} picks changed")
    Path(a.out).write_text(json.dumps(dict(cases=out), ensure_ascii=False, indent=1) + "\n")
    print("wrote", a.out)


if __name__ == "__main__":
    main()
