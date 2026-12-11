#!/usr/bin/env -S uv run --script
# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.9",
#   "transformers>=5.27",
#   "onnx>=1.17",
#   "onnxruntime>=1.22",
#   "numpy>=2",
#   "huggingface_hub",
#   "soundfile",
#   "onnx-ir",
# ]
#
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
#
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# ///
"""Export a Cohere Transcribe 2 checkpoint to ONNX, in the layout dcide reads.

dcide's speech model (internal/asr) runs the graphs onnx-community exports
for Transformers.js. For a checkpoint they have not exported (Cohere
Transcribe 2.0 Nano), this writes the same two graphs:

  onnx/encoder_model[_q4].onnx
      in  input_features [1, frames, 128]  (log-mel, as internal/asr computes)
      out last_hidden_state [1, encoder_frames, decoder_hidden]
          (the encoder output projected to the decoder's width)

  onnx/decoder_model_merged[_q4].onnx
      in  input_ids [1, tokens], encoder_hidden_states,
          past_key_values.{L}.decoder.{key,value} [1, kv_heads, past, head_dim]
          past_key_values.{L}.encoder.{key,value} [1, heads, enc_past, head_dim]
      out logits [1, tokens, vocab], present.{L}.decoder.*, present.{L}.encoder.*

"Merged" means one graph serves the first step and every later one, with no
If node: the cross-attention's keys and values are projected from
encoder_hidden_states when the encoder past is empty, and the past is passed
through when it is not (the encoder states are sliced to nothing first, so
the projection costs nothing then).

    uv run export_cohere_asr.py CohereLabs/cohere-transcribe-2.0-nano OUT_DIR \\
        --revision SHA [--check AUDIO.wav]

OUT_DIR gets the fp32 graphs, the q4 ones (MatMulNBits, block 32, as
onnx-community's q4), and tokenizer.json, config.json,
preprocessor_config.json and LICENSE from the checkpoint. --check runs a
greedy transcript through PyTorch and through ONNX Runtime (fp32 and q4)
and prints the three.
"""

import argparse
import os
import shutil
import sys

import numpy as np
import torch
from torch import nn
from transformers import AutoModelForSpeechSeq2Seq
from transformers.models.cohere_asr_v2 import modeling_cohere_asr_v2 as mod

OPSET = 18


class Encoder(nn.Module):
    def __init__(self, model):
        super().__init__()
        self.encoder = model.model.encoder
        self.projector = model.model.multi_modal_projector

    def forward(self, input_features):
        return self.projector(self.encoder(input_features).last_hidden_state)


class Decoder(nn.Module):
    """One decoder step over a key-value cache, as plain tensors."""

    def __init__(self, model):
        super().__init__()
        dec = model.model.decoder
        self.embed, self.layers, self.norm, self.rope = dec.embed_tokens, dec.layers, dec.norm, dec.rotary_emb
        self.proj_out = model.proj_out
        cfg = dec.config
        self.heads, self.kv_heads = cfg.num_attention_heads, cfg.num_key_value_heads
        self.head_dim = getattr(cfg, "head_dim", None) or cfg.hidden_size // cfg.num_attention_heads

    @staticmethod
    def attend(q, k, v, mask, scale):
        w = torch.matmul(q, k.transpose(2, 3)) * scale
        if mask is not None:
            w = w + mask
        return torch.matmul(torch.softmax(w, dim=-1, dtype=torch.float32), v)

    def forward(self, input_ids, encoder_hidden_states, *past):
        x = self.embed(input_ids)
        bsz, t = input_ids.shape
        past_len = past[0].shape[2]
        pos = (torch.arange(t, device=x.device) + past_len)[None]
        cos, sin = self.rope(x, pos)
        # query i (at past_len + i) sees keys 0 .. past_len + i
        k_pos = torch.arange(past_len + t, device=x.device)
        mask = torch.where(k_pos[None, :] <= pos[0][:, None], 0.0, float("-inf"))[None, None]
        # the encoder rows still to project: all of them on the first step, none after
        enc_past = past[2].shape[2]
        n = encoder_hidden_states.shape[1] * (enc_past == 0)
        src = encoder_hidden_states[:, :n]
        presents = []
        for i, layer in enumerate(self.layers):
            pk, pv, ek, ev = past[4 * i: 4 * i + 4]
            sa = layer.self_attn
            h = layer.input_layernorm(x)
            q = sa.q_norm(sa.q_proj(h).view(bsz, t, -1, self.head_dim)).transpose(1, 2)
            k = sa.k_norm(sa.k_proj(h).view(bsz, t, -1, self.head_dim)).transpose(1, 2)
            v = sa.v_proj(h).view(bsz, t, -1, self.head_dim).transpose(1, 2)
            q, k = mod.apply_rotary_pos_emb(q, k, cos, sin)
            k = torch.cat([pk, k], dim=2)
            v = torch.cat([pv, v], dim=2)
            presents += [k, v]
            g = self.heads // self.kv_heads
            a = self.attend(q, mod.repeat_kv(k, g), mod.repeat_kv(v, g), mask, sa.scaling)
            x = x + sa.o_proj(a.transpose(1, 2).reshape(bsz, t, -1))

            ca = layer.encoder_attn
            h = layer.post_attention_layernorm(x)
            q = ca.q_norm(ca.q_proj(h).view(bsz, t, -1, self.head_dim)).transpose(1, 2)
            # explicit head counts: a view of zero rows cannot infer a -1
            ck = ca.k_norm(ca.k_proj(src).view(bsz, src.shape[1], self.heads, self.head_dim)).transpose(1, 2)
            cv = ca.v_proj(src).view(bsz, src.shape[1], self.heads, self.head_dim).transpose(1, 2)
            ck = torch.cat([ek, ck], dim=2)
            cv = torch.cat([ev, cv], dim=2)
            presents += [ck, cv]
            a = self.attend(q, ck, cv, None, ca.scaling)
            x = x + ca.o_proj(a.transpose(1, 2).reshape(bsz, t, -1))

            x = x + layer.mlp(layer.final_layernorm(x))
        return (self.proj_out(self.norm(x)), *presents)


def names(layers):
    past, present = [], []
    for i in range(layers):
        for side in ("decoder", "encoder"):
            for kv in ("key", "value"):
                past.append(f"past_key_values.{i}.{side}.{kv}")
                present.append(f"present.{i}.{side}.{kv}")
    return past, present


def empty_past(layers, kv_heads, heads, head_dim):
    out = []
    for _ in range(layers):
        out += [torch.zeros(1, kv_heads, 0, head_dim), torch.zeros(1, kv_heads, 0, head_dim)]
        out += [torch.zeros(1, heads, 0, head_dim), torch.zeros(1, heads, 0, head_dim)]
    return out


def export(model, tmp):
    """Export both graphs into tmp, as torch lays out their weights."""
    enc_path = os.path.join(tmp, "encoder_model.onnx")
    dec_path = os.path.join(tmp, "decoder_model_merged.onnx")
    enc = Encoder(model).eval()
    feats = torch.randn(1, 700, 128)
    torch.onnx.export(enc, (feats,), enc_path, input_names=["input_features"], output_names=["last_hidden_state"],
                      dynamic_axes={"input_features": {1: "frames"}, "last_hidden_state": {1: "encoder_sequence_length"}},
                      opset_version=OPSET, dynamo=False, external_data=True)
    dec = Decoder(model).eval()
    layers = len(dec.layers)
    past_names, present_names = names(layers)
    hidden = enc(feats)
    ids = torch.tensor([[4, 5, 6]])
    past = empty_past(layers, dec.kv_heads, dec.heads, dec.head_dim)
    axes = {"input_ids": {1: "decoder_sequence_length"}, "encoder_hidden_states": {1: "encoder_sequence_length"},
            "logits": {1: "decoder_sequence_length"}}
    for p, q in zip(past_names, present_names):
        side = "decoder" if ".decoder." in p else "encoder"
        axes[p] = {2: f"past_{side}_sequence_length"}
        axes[q] = {2: f"present_{side}_sequence_length"}
    torch.onnx.export(dec, (ids, hidden, *past), dec_path,
                      input_names=["input_ids", "encoder_hidden_states", *past_names],
                      output_names=["logits", *present_names], dynamic_axes=axes,
                      opset_version=OPSET, dynamo=False, external_data=True)
    return enc_path, dec_path


def save(m, dst):
    """Write a graph with its weights in one fresh <name>_data file beside it
    (onnx.save appends to a data file that is already there)."""
    import onnx
    data = dst + "_data"
    if os.path.exists(data):
        os.remove(data)
    onnx.save(m, dst, save_as_external_data=True, all_tensors_to_one_file=True,
              location=os.path.basename(data), size_threshold=1024)


def quantize(m):
    from onnxruntime.quantization.matmul_nbits_quantizer import MatMulNBitsQuantizer
    q = MatMulNBitsQuantizer(m, block_size=32, is_symmetric=False, accuracy_level=4)
    q.process()
    return q.model.model


def greedy_ort(enc_path, dec_path, feats, prompt, eos, layers, steps=200):
    import onnxruntime as ort
    so = ort.SessionOptions()
    enc = ort.InferenceSession(enc_path, so, providers=["CPUExecutionProvider"])
    dec = ort.InferenceSession(dec_path, so, providers=["CPUExecutionProvider"])
    hidden = enc.run(["last_hidden_state"], {"input_features": feats})[0]
    past_names, present_names = names(layers)
    dims = {i.name: i.shape for i in dec.get_inputs()}
    past = {p: np.zeros((1, dims[p][1], 0, dims[p][3]), np.float32) for p in past_names}
    ids, out = list(prompt), []
    feed = np.array([ids], np.int64)
    for _ in range(steps):
        res = dec.run(None, {"input_ids": feed, "encoder_hidden_states": hidden, **past})
        logits, pres = res[0], dict(zip(present_names, res[1:]))
        nxt = int(logits[0, -1].argmax())
        if nxt == eos:
            break
        out.append(nxt)
        past = {p: pres[q] for p, q in zip(past_names, present_names)}
        feed = np.array([[nxt]], np.int64)
    return out


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("repo")
    ap.add_argument("out")
    ap.add_argument("--revision", default=None)
    ap.add_argument("--check", help="a 16 kHz mono WAV to transcribe with each graph")
    ap.add_argument("--language", default="en")
    args = ap.parse_args()

    torch.set_grad_enabled(False)
    model = AutoModelForSpeechSeq2Seq.from_pretrained(args.repo, revision=args.revision, dtype=torch.float32,
                                                      attn_implementation="eager").eval()
    import tempfile
    import onnx
    os.makedirs(os.path.join(args.out, "onnx"), exist_ok=True)
    with tempfile.TemporaryDirectory() as tmp:
        for p in export(model, tmp):
            m = onnx.load(p)
            dst = os.path.join(args.out, "onnx", os.path.basename(p))
            save(m, dst)  # which points m's weights at dst's data file: read them back
            save(quantize(onnx.load(dst)), dst.replace(".onnx", "_q4.onnx"))
            print(f"wrote {dst} and its q4", file=sys.stderr)
    enc_path = os.path.join(args.out, "onnx", "encoder_model.onnx")
    dec_path = os.path.join(args.out, "onnx", "decoder_model_merged.onnx")

    from huggingface_hub import hf_hub_download
    for f in ("tokenizer.json", "config.json", "preprocessor_config.json", "processor_config.json", "LICENSE"):
        try:
            shutil.copy(hf_hub_download(args.repo, f, revision=args.revision), os.path.join(args.out, f))
        except Exception as e:  # not every checkpoint carries every file
            print(f"{f}: {e}", file=sys.stderr)

    if args.check:
        from transformers import AutoProcessor
        import soundfile as sf
        proc = AutoProcessor.from_pretrained(args.repo, revision=args.revision)
        audio, rate = sf.read(args.check, dtype="float32")
        inputs = proc.apply_transcription_request(audio, language=args.language)
        gen = model.generate(**inputs, max_new_tokens=200, do_sample=False, num_beams=1)
        prompt = inputs["decoder_input_ids"][0].tolist()
        torch_ids = gen[0, len(prompt):].tolist()
        eos = model.generation_config.eos_token_id
        eos = eos[0] if isinstance(eos, list) else eos
        if torch_ids and torch_ids[-1] == eos:
            torch_ids = torch_ids[:-1]
        feats = inputs["input_features"].numpy().astype(np.float32)
        layers = model.config.decoder_config.num_hidden_layers
        print("torch :", proc.decode(torch_ids, skip_special_tokens=True))
        for tag, e, d in (("fp32  ", enc_path, dec_path), ("q4    ", enc_path.replace(".onnx", "_q4.onnx"),
                                                            dec_path.replace(".onnx", "_q4.onnx"))):
            ids = greedy_ort(e, d, feats, prompt, eos, layers)
            print(tag + ":", proc.decode(ids, skip_special_tokens=True), "| same tokens" if ids == torch_ids else "| DIFFERENT tokens")


if __name__ == "__main__":
    main()
