#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11"
# dependencies = ["tokenizers>=0.21,<1"]
# ///
"""Writes internal/d1/testdata/tokenizer_families.json: Hugging Face tokenizers' ids for the decision models'
tokenizers beyond d1-2B's (internal/d1/tokenizer's pipeline.go), over tokenizer_fixtures.py's corpus and a few
more texts, and internal/d1/testdata/tokenizer_d1_3b_patch.json: what d1-3B's tokenizer.json changes from
d1-2B's (its pre-tokenizer and added tokens; the vocabulary and merges are the same), so CI checks it with the
tokenizer it already has.

    uv run internal/tools/d1fixtures/tokenizer_families.py OUT_DIR D1_2B_TOKENIZER NAME=tokenizer.json...

Families that are not named keep what the file has.

The Go test reads the tokenizers themselves from DCIDE_TEST_TOKENIZERS (a folder of NAME.json), except d1-3B's.
"""
import json
import os
import sys

from tokenizers import Tokenizer

sys.path.insert(0, os.path.dirname(__file__))
from tokenizer_fixtures import CORPUS  # noqa: E402

MORE = [
    "▁already▁metaspace ▁ and  double  spaces\tand tabs",
    "The QUICK brown fox's 12345 jumps; naïve façade — “quotes” ‘and’ «guillemets»",
    "( [P] Which team? ( [L] billing [L] technical support ) ) [SEP_TEXT] the export button crashes .",
    "<bos><start_of_turn>user\nIs it urgent?<end_of_turn>\n<start_of_turn>model\n",
    "<|im_start|>system\nRead the complete state and schema.<|im_end|>\n<|im_start|>user\nSTATE:\nhello",
    "combining a\u0301 e\u0300 n\u0303 and precomposed á è ñ",
    "x\u00a0y\u2009z\u3000w",
    "trailing spaces   ",
    "\n\nleading newlines",
    "ß ẞ İ ı ǅ ﬁ",
    "🙂" * 5 + " rare: \U0001fae0 \U00010348",
]


def main(out_dir, d1_2b, *named):
    texts = CORPUS + MORE
    out = os.path.join(out_dir, "tokenizer_families.json")
    fam = json.load(open(out, encoding="utf-8")) if os.path.exists(out) else {}
    for spec in named:
        name, path = spec.split("=", 1)
        tok = Tokenizer.from_file(path)
        fam[name] = [{"text": t, "ids": tok.encode(t, add_special_tokens=False).ids} for t in texts]
        if name == "d1-3B":
            mine, base = json.load(open(path)), json.load(open(d1_2b))
            assert mine["model"] == base["model"], "d1-3B's vocabulary or merges differ from d1-2B's"
            json.dump({"pre_tokenizer": mine["pre_tokenizer"], "added_tokens": mine["added_tokens"]},
                      open(os.path.join(out_dir, "tokenizer_d1_3b_patch.json"), "w"), ensure_ascii=False)
    with open(out, "w", encoding="utf-8") as f:
        json.dump(fam, f, ensure_ascii=False)


if __name__ == "__main__":
    main(*sys.argv[1:])
