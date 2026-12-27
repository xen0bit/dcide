# /// script
# requires-python = ">=3.11,<3.14"
# dependencies = [
#   "torch>=2.14",
#   "transformers==5.27.1",
#   "safetensors",
#   "huggingface_hub",
#   "onnx>=1.20",
#   "onnxruntime==1.32.0",
#   "numpy",
# ]
# [[tool.uv.index]]
# name = "pytorch-cpu"
# url = "https://download.pytorch.org/whl/cpu"
# explicit = true
# [tool.uv.sources]
# torch = { index = "pytorch-cpu" }
# ///
"""Check export_clef2.py's graphs against transformers and Cloudflare's joint head, on a tiny model.

It makes a small clef-2 of random weights (every kind of layer, the n-gram
table, a joint head), exports it as the real one is, and compares logits
with PyTorch's in fp32:

- fp32: the graph itself, unquantized;
- q4 and q4bf16: the graphs a release holds, against PyTorch running the
  same weights quantized and widened again, so that what is left is
  arithmetic and not the loss of quantizing.

The sparse attention's budget is made 64 tokens, so that inputs here run
well past it. Ties there are broken as ONNX breaks them (the first wins).

    uv run check_clef2.py                                  # the CPU
    uv run check_clef2.py --keep DIR --no-run              # write the tiny releases and their cases
    python check_clef2.py --run DIR --provider cuda        # with onnxruntime-gpu; or webgpu, with
                                                           # --plugin LIB (onnxruntime-ep-webgpu's)

--run needs numpy and onnxruntime only.

    uv run check_clef2.py --rehearsal DIR --repo CLEF2_FILES

writes a tiny checkpoint with clef-2's own files, token ids and layout, a
vision tower too: export_clef2.py, export_qwen35_vision.py, reference_clef2.py
and dcide itself run on it in seconds, as they will on the real one. --repo is
a folder with clef-2's files other than its weights. Its answers mean nothing.
"""
import argparse
import json
import sys
import tempfile
from pathlib import Path

import numpy as np

HERE = Path(__file__).resolve().parent
TEXT = dict(
    vocab_size=512, hidden_size=256, num_hidden_layers=5, num_attention_heads=4, num_key_value_heads=2, head_dim=64,
    layer_types=["linear_attention", "linear_attention", "full_attention", "linear_attention", "full_attention"],
    linear_num_key_heads=4, linear_num_value_heads=8, linear_key_head_dim=32, linear_value_head_dim=32, linear_conv_kernel_dim=4,
    num_experts=8, num_experts_per_tok=2, moe_intermediate_size=64, shared_expert_intermediate_size=256, hc_count=4, hc_lowrank=256,
    indexer_budget=64, indexer_compress_ratio=4, indexer_head_dim=32, indexer_kv_heads=1, indexer_n_heads=4,
    ngram_size=3, ngram_vocab_size_base=1000, heads_per_ngram=2, make_ngram_vocab_size_divisible_by=512, split_ngram_parts=4,
    ple_layer_ids=[2], ple_embed_dim=512, ple_conv_kernel_size=4, hidden_act="silu", output_gate_type="sigmoid", attention_bias=False,
    rms_norm_eps=1e-6, tie_word_embeddings=False, norm_topk_prob=True, eos_token_id=500, bos_token_id=500, pad_token_id=None,
    max_position_embeddings=4096, model_type="qwen4_moe_text",
    rope_parameters=dict(mrope_interleaved=True, mrope_section=[3, 3, 2], partial_rotary_factor=0.25, rope_theta=10000000, rope_type="default"))
HEAD = dict(dropout=0.1, feedforward=256, heads=4, hidden_size=256, layers=2, routing_layers=2, width=128)
IMAGE, VIDEO = 510, 511
SIZES = (30, 64, 150, 700)
VISION = dict(model_type="qwen4_moe_vision", depth=2, hidden_size=64, num_heads=4, intermediate_size=128, in_channels=3, patch_size=16,
              temporal_patch_size=2, spatial_merge_size=2, num_position_embeddings=2304, out_hidden_size=256, hidden_act="gelu_pytorch_tanh",
              deepstack_visual_indexes=[])


def tiny(folder: Path, J, seed=0):
    """A random checkpoint in clef-2's own layout: bf16 tensors, the table in parts."""
    import torch
    from safetensors.torch import save_file
    from transformers.models.qwen4_moe.configuration_qwen4_moe import Qwen4MoeTextConfig
    from transformers.models.qwen4_moe.modeling_qwen4_moe import Qwen4MoeTextModel
    torch.manual_seed(seed)
    model = Qwen4MoeTextModel(Qwen4MoeTextConfig(**TEXT))
    out = {}
    for k, v in model.state_dict().items():
        if v.dtype == torch.int64:
            out["model.language_model." + k] = v
            continue
        if k.endswith("A_log"):
            w = torch.log(torch.empty_like(v).uniform_(0.01, 16))
        elif v.ndim == 1:
            w = torch.randn_like(v) * 0.2 + (1 if k.endswith("linear_attn.norm.weight") else 0)
        elif "conv1d" in k:
            w = torch.randn_like(v) * 0.5
        elif "embed" in k:
            w = torch.randn_like(v)
        else:
            w = torch.randn_like(v) * 1.5 / v.shape[-1] ** 0.5
        if "ngram_embedding.weight" in k:
            for i, part in enumerate(w.chunk(TEXT["split_ngram_parts"])):
                out["model.language_model." + k.replace("weight", f"shard_{i}.weight")] = part.contiguous()
        else:
            out["model.language_model." + k] = w
    out["lm_head.weight"] = torch.randn(TEXT["vocab_size"], TEXT["hidden_size"])
    head = J.JointSchemaHead(**HEAD)
    folder.mkdir(parents=True, exist_ok=True)
    half = lambda d: {k: v if v.dtype == torch.int64 else v.to(torch.bfloat16).contiguous() for k, v in d.items()}
    save_file(half(out), str(folder / "model.safetensors"))
    save_file(half({k: v.detach() + 0.1 * torch.randn_like(v) for k, v in head.state_dict().items()}), str(folder / "joint_head.safetensors"))
    (folder / "config.json").write_text(json.dumps(dict(text_config=TEXT, image_token_id=IMAGE, video_token_id=VIDEO)))
    (folder / "joint_head_config.json").write_text(json.dumps(HEAD))


def rehearsal(folder: Path, repo: Path, J):
    """tiny with clef-2's own token ids, files and vision tower."""
    import shutil
    import torch
    from safetensors.torch import load_file, save_file
    from transformers.models.qwen4_moe.configuration_qwen4_moe import Qwen4MoeVisionConfig
    from transformers.models.qwen4_moe.modeling_qwen4_moe import Qwen4MoeVisionModel
    real = json.loads((repo / "config.json").read_text())
    TEXT.update({k: real["text_config"].get(k) for k in ("vocab_size", "eos_token_id", "bos_token_id", "pad_token_id")})
    tiny(folder, J)
    parts = load_file(str(folder / "model.safetensors"))
    tower = Qwen4MoeVisionModel(Qwen4MoeVisionConfig(**VISION))
    parts.update({"model.visual." + k: v.to(torch.bfloat16).contiguous() for k, v in tower.state_dict().items()})
    save_file(parts, str(folder / "model.safetensors"))
    index = dict(weight_map={k: "model.safetensors" for k in parts})
    (folder / "model.safetensors.index.json").write_text(json.dumps(index))
    for f in repo.iterdir():
        if f.is_file() and f.suffix != ".safetensors" and f.name not in ("model.safetensors.index.json", "joint_head_config.json"):
            shutil.copy(f, folder / f.name)
    real.update(text_config=TEXT, vision_config=VISION)
    (folder / "config.json").write_text(json.dumps(real, indent=1))
    print("wrote", folder)


def cases():
    """Random inputs as dcide feeds them, padded; every second one has a picture, and texts end inside."""
    rng, out = np.random.default_rng(1), []
    for i, n in enumerate(SIZES):
        ids = rng.integers(0, 500, n)
        ids[rng.integers(0, n, max(1, n // 40))] = TEXT["eos_token_id"]
        pos = np.broadcast_to(np.arange(n), (3, n)).copy()
        feats = np.zeros((0, TEXT["hidden_size"]), np.float32)
        if i % 2:
            ids[5:17] = IMAGE  # a grid of 3 rows and 4 columns
            pos[:, 5:17] = np.stack([np.full(12, 5), 5 + np.arange(12) // 4, 5 + np.arange(12) % 4])
            pos[:, 17:] = np.arange(n - 17) + 9
            feats = rng.normal(0, 1, (12, TEXT["hidden_size"])).astype(np.float32)
        total = -(-n // 64) * 64
        tail = pos.max() + 1 + np.arange(total - n)
        at = np.sort(rng.choice(np.arange(18, n), 10, replace=False)).tolist()
        out.append(dict(
            input_ids=np.concatenate([ids, np.full(total - n, TEXT["eos_token_id"])])[None].astype(np.int64),
            token_positions=np.arange(n, dtype=np.int64),
            position_ids=np.concatenate([pos, np.broadcast_to(tail, (3, total - n))], 1).astype(np.int64),
            vision_features=feats,
            question_spans=np.array([[at[0], at[1]], [at[4], at[5]]], np.int64), question_types=np.array([1, 2], np.int64),
            option_spans=np.array([[at[1], at[2]], [at[2], at[3]], [at[3], at[4]], [at[6], at[7]], [at[8], at[9]]], np.int64),
            option_question=np.array([0, 0, 0, 1, 1], np.int64)))
    return out


def pytorch(folder: Path, J, X, quantized: bool):
    """transformers' and Cloudflare's own code over the checkpoint, in fp32."""
    import torch
    import transformers.models.qwen4_moe.modeling_qwen4_moe as Q
    from transformers.models.qwen4_moe.configuration_qwen4_moe import Qwen4MoeTextConfig
    first_wins = Q.select_topk_indices
    Q.select_topk_indices = lambda scores, budget, deterministic=False: first_wins(scores, budget, True)
    ck = X.Checkpoint(folder)
    model = Q.Qwen4MoeTextModel(Qwen4MoeTextConfig(**TEXT, attn_implementation="eager")).float().eval()
    get = lambda k: widened(X, k, ck.get(k)) if quantized else ck.get(k)
    state = {}
    for k in model.state_dict():
        full = X.LM + k
        if full in ck.shapes:
            state[k] = get(full)
        else:
            state[k] = torch.cat([get(full.replace("weight", f"shard_{i}.weight")) for i in range(TEXT["split_ngram_parts"])])
    model.load_state_dict(state)
    head = J.JointSchemaHead(**HEAD).float().eval()
    head.load_state_dict({k: ck.get("head." + k) for k in head.state_dict()})
    lm = ck.get("lm_head.weight")
    out = []
    with torch.inference_mode():
        for c in cases():
            n = len(c["token_positions"])
            ids = torch.from_numpy(c["input_ids"][:, :n])
            embeds = model.embed_tokens(ids)
            embeds[ids == IMAGE] = torch.from_numpy(c["vision_features"])
            hidden = model(inputs_embeds=embeds, ple_input_ids=ids, position_ids=torch.from_numpy(c["position_ids"][:, None, :n]),
                           use_cache=False).last_hidden_state
            spans = [tuple(s) for s in c["option_spans"].tolist()]
            qs = tuple(J.EncodedQuestion(str(i), int(t), tuple(s), tuple(o for o, q in zip(spans, c["option_question"]) if q == i), ())
                       for i, (s, t) in enumerate(zip(c["question_spans"].tolist(), c["question_types"])))
            rec = J.EncodedRecord(tuple(ids[0].tolist()), qs, "tiny")
            out.append(torch.cat(head(hidden, ids, torch.ones_like(ids), [rec], lm)[0]).numpy())
    return out


def widened(X, name, w):
    """What the q4 graph holds of a weight."""
    import torch
    bits = 0
    if "experts." in name and "shared" not in name or "ngram_embedding" in name:
        bits = 4
    elif w.ndim == 2 and min(w.shape) >= 256 and not name.endswith(("mlp.gate.weight", "index_qk_proj.weight", "embed_tokens.weight")):
        bits = 8
    if not bits:
        return w
    q, s, z = X.quantize(w, bits)
    if "ngram_embedding" in name:
        s = s.half().float()
    return ((q.float() - z.unsqueeze(-1).float()) * s.unsqueeze(-1)).reshape(w.shape).to(torch.float32)


def session(path: Path, provider: str, plugin):
    import onnxruntime as ort
    so = ort.SessionOptions()
    so.log_severity_level = 3
    if provider == "webgpu":
        if "webgpu" not in session.__dict__:
            ort.register_execution_provider_library("WebGpuExecutionProvider", str(plugin))
            session.webgpu = [d for d in ort.get_ep_devices() if d.ep_name == "WebGpuExecutionProvider"][:1]
        so.add_provider_for_devices(session.webgpu, {})
        return ort.InferenceSession(str(path), so)
    if provider == "cuda":
        ort.preload_dlls()
        s = ort.InferenceSession(str(path), so, providers=["CUDAExecutionProvider", "CPUExecutionProvider"])
        if "CUDAExecutionProvider" not in s.get_providers():
            raise SystemExit("onnxruntime did not start CUDA")
        return s
    return ort.InferenceSession(str(path), so, providers=["CPUExecutionProvider"])


def run(folder: Path, provider: str, plugin) -> bool:
    want = np.load(folder / "want.npz")
    # A random model routes on near ties, so a little rounding goes far: PyTorch in bf16 strays from
    # itself in fp32 by up to 0.16 here. A wrong operator strays by about the logits' whole range.
    graphs = [("fp32", "model.onnx", 2e-4), ("q4", "model_q4.onnx", 2e-4)]
    if provider == "cuda":  # its MoE and QMoE have no fp32
        graphs = [("q4bf16", "model_q4bf16.onnx", 0.5)]
    elif provider == "webgpu":  # it has no MoE, and its QMoE rounds activations to 8 bits
        graphs = [("q4", "model_q4.onnx", 0.3)]
    ok = True
    for kind, name, most in graphs:
        s = session(folder / kind.replace("bf16", "") / "onnx" / name, provider, plugin)
        for i, c in enumerate(cases()):
            got, w = s.run(["logits"], c)[0], want[f"{'fp32' if kind == 'fp32' else 'q4'}_{i}"]
            d = float(np.abs(got - w).max())
            bad = not d <= most
            ok &= not bad
            print(f"{provider} {kind}: {len(c['token_positions'])} tokens, logits off by {d:.1e} of {np.ptp(w):.2f}{'  TOO FAR' if bad else ''}")
    return ok


def main():
    ap = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    ap.add_argument("--keep", type=Path, help="write the tiny model, its exports and cases here")
    ap.add_argument("--no-run", action="store_true")
    ap.add_argument("--run", type=Path, help="run what --keep wrote")
    ap.add_argument("--provider", choices=("cpu", "cuda", "webgpu"), default="cpu")
    ap.add_argument("--plugin", type=Path)
    ap.add_argument("--rehearsal", type=Path, help="write a tiny checkpoint in clef-2's own layout here")
    ap.add_argument("--repo", type=Path, help="clef-2's files, for --rehearsal")
    ap.add_argument("--schema-model", type=Path, help="clef-2's joint_schema_model.py (else downloaded)")
    a = ap.parse_args()
    folder = a.run
    if folder is None:
        import importlib.util
        import torch
        sys.path.insert(0, str(HERE))
        import export_clef2 as X
        path = a.schema_model
        if path is None:
            from huggingface_hub import hf_hub_download
            path = hf_hub_download(X.REPO, "joint_schema_model.py", revision=X.REVISION)
        spec = importlib.util.spec_from_file_location("joint_schema_model", path)
        J = importlib.util.module_from_spec(spec)
        sys.modules["joint_schema_model"] = J
        spec.loader.exec_module(J)
        if a.rehearsal:
            if not a.repo:
                ap.error("--rehearsal needs --repo")
            rehearsal(a.rehearsal, a.repo, J)
            return
        folder = a.keep or Path(tempfile.mkdtemp(prefix="clef2-tiny-"))
        tiny(folder / "checkpoint", J)
        want = {}
        with torch.inference_mode():
            for kind in ("fp32", "q4"):
                X.write(X.Checkpoint(folder / "checkpoint"), folder / kind, quant=kind == "q4")
        for kind in ("fp32", "q4"):
            for i, z in enumerate(pytorch(folder / "checkpoint", J, X, kind == "q4")):
                want[f"{kind}_{i}"] = z
        np.savez(folder / "want.npz", **want)
    if not a.no_run and not run(folder, a.provider, a.plugin):
        raise SystemExit("the graph strays from PyTorch")


if __name__ == "__main__":
    main()
