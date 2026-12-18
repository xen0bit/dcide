#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = ["torch>=2.9", "transformers>=5", "numpy", "soundfile"]
#
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
#
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# ///
"""Writes internal/d1/testdata/omni_mel.json: some frames of the log-mel features d1-Omni-2B's own
Lfm3OmniFeatureExtractor computes for a 16 kHz clip, which internal/d1's omni front end must match.

    uv run internal/tools/d1fixtures/omni_mel.py OMNI_DIR internal/audio/testdata/speech.wav internal/d1/testdata/omni_mel.json

OMNI_DIR holds feature_extraction_lfm3_omni.py from LiquidAI/d1-Omni-2B-ONNX at the pinned revision.
"""
import json
import os
import sys
import types

import numpy as np
import soundfile as sf

FRAMES = [0, 1, 2, 100, 301, 600, 601, 602]


def main(omni_dir, wav, out):
    code = open(os.path.join(omni_dir, "feature_extraction_lfm3_omni.py")).read()
    # Only the streaming path needs the model's cache class.
    code = code.replace("from .modeling_lfm3_omni import Lfm3OmniFeatureStreamingCache",
                        "Lfm3OmniFeatureStreamingCache = object")
    mod = types.ModuleType("feature_extraction_lfm3_omni")
    exec(compile(code, "feature_extraction_lfm3_omni.py", "exec"), mod.__dict__)
    wave, rate = sf.read(wav, dtype="float32")
    assert rate == 16000 and wave.ndim == 1, (rate, wave.shape)
    f = mod.Lfm3OmniFeatureExtractor()(wave, sampling_rate=16000)["input_features"][0]
    f = np.asarray(f, dtype=np.float32)
    frames = [t for t in FRAMES if t < f.shape[1]]
    with open(out, "w") as fh:
        json.dump({"source": wav, "frames": int(f.shape[1]), "at": frames,
                   "mel": [[round(float(f[m, t]), 6) for m in range(f.shape[0])] for t in frames]}, fh)


if __name__ == "__main__":
    main(*sys.argv[1:])
