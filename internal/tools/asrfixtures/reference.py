"""Writes internal/asr/testdata from Cohere Transcribe 2's own Python code:

  - mel.json and mel.f32: CohereAsrFeatureExtractor's log-mel features (dither
    off) of each WAV given, which internal/asr's Go front end must reproduce;
  - reference.json: the model's greedy transcript of each, prompt and
    generated token ids, for the real-model test to compare against.

    uv run --python 3.12 --extra-index-url https://download.pytorch.org/whl/cpu \\
        --with torch --with numpy --with sentencepiece --with protobuf \\
        --with "transformers @ git+https://github.com/huggingface/transformers" \\
        python internal/tools/asrfixtures/reference.py OUT_DIR WAV...

The WAVs must be 16 kHz mono 16-bit PCM, which Go and Python read to the same
floats (sample / 32768). The model is CohereLabs/cohere-transcribe-2.0, read
in float32 on the CPU.
"""
import json
import os
import sys
import wave

import numpy as np
import torch
from transformers import AutoModelForSpeechSeq2Seq, AutoProcessor

MODEL = "CohereLabs/cohere-transcribe-2.0"


def read_wav(path):
    with wave.open(path) as w:
        if (w.getnchannels(), w.getsampwidth(), w.getframerate()) != (1, 2, 16000):
            sys.exit(f"{path}: want 16 kHz mono 16-bit PCM")
        raw = w.readframes(w.getnframes())
    return np.frombuffer(raw, dtype="<i2").astype(np.float32) / 32768


def main():
    out, wavs = sys.argv[1], sys.argv[2:]
    os.makedirs(out, exist_ok=True)
    processor = AutoProcessor.from_pretrained(MODEL)
    fe = processor.feature_extractor
    fe.dither = 0.0
    model = AutoModelForSpeechSeq2Seq.from_pretrained(MODEL, dtype=torch.float32).eval()

    mel_meta, blobs, offset = [], [], 0
    refs = []
    for path in wavs:
        name = os.path.basename(path)
        audio = read_wav(path)
        if len(audio) <= fe.max_audio_clip_s * fe.sampling_rate:
            feats = fe(audio, sampling_rate=16000, return_tensors="pt")
            mask = feats["attention_mask"][0]
            frames = feats["input_features"][0][: int(mask.sum())].numpy().astype("<f4")
            mel_meta.append({"name": name, "samples": len(audio), "frames": frames.shape[0], "offset": offset})
            blobs.append(frames.tobytes())
            offset += frames.size

        for language in ("en", None):
            inputs = processor.apply_transcription_request(audio, language=language)
            prompt = inputs["decoder_input_ids"].tolist()
            with torch.no_grad():
                ids = model.generate(**inputs, do_sample=False, num_beams=1)
            text = processor.decode(ids, skip_special_tokens=True, audio_chunk_index=inputs["audio_chunk_index"])[0]
            refs.append({
                "name": name,
                "language": language,
                "chunks": len(prompt),
                "prompt": prompt,
                "ids": ids.tolist(),
                "text": text,
            })
            print(name, language, repr(text), file=sys.stderr)

    with open(os.path.join(out, "mel.f32"), "wb") as f:
        f.write(b"".join(blobs))
    with open(os.path.join(out, "mel.json"), "w") as f:
        json.dump({"bins": fe.feature_size, "clips": mel_meta}, f, indent=1)
    with open(os.path.join(out, "reference.json"), "w") as f:
        json.dump(refs, f, indent=1, ensure_ascii=False)


if __name__ == "__main__":
    main()
