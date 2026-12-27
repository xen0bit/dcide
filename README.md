# dcide

dcide asks typed questions about text, pictures, video and sound, and prints
calibrated answers. The answers come from a decision model,
[LiquidAI's d1-2B](https://huggingface.co/LiquidAI/d1-2B-ONNX) unless you
pick another (see [Models](#models)), which runs on your own machine: on the
CPU, on an NVIDIA GPU through CUDA, or on any other GPU (AMD, Intel,
integrated) through WebGPU. For d1-2B, sound is first written down by
Cohere's
[Cohere Transcribe 2](https://huggingface.co/CohereLabs/cohere-transcribe-2.0)
speech model, on the same machine; d1-Omni-2B hears it directly.

![Asking about a receipt photo in dcide's web page: a yes-or-no, a choice, an estimate and a box, with the total located on the picture](docs/screenshots/web-ask.png)

*Ask: four kinds of question about one receipt photo, answered in a single pass.
The same page is served by `dcide load --http 127.0.0.1:8080` at `/ui/`; see
[In a browser](#in-a-browser).*

![The check-receipt example flow in the web page: a graph of ask and end nodes, the path the run took lit, and its steps and answers below](docs/screenshots/web-flow.png)

*Flows: the built-in `check-receipt` example run on a photo. Each step's
answers pick the branch taken; see [Flows](#flows-ask-with-branches).*

```console
$ echo "I was charged twice for my order" | dcide "Is this a billing issue?"
{"answers":{"q1":{"noul":0.974,"type":"noul"}},"input_tokens":58,"seconds":0.49,"device":"cpu"}

$ dcide -f photo.jpg -c "Which animal?" --options cat,dog,bird -a
cat

$ if git log -1 --format=%B | dcide -e "Does this commit fix a bug?"; then echo bugfix; fi

$ dcide -f voicemail.m4a -c "Which team?" --options billing,shipping,other -a
billing
```

d1-2B doesn't generate text. It reads the input once and scores each typed
question in that one pass, so an answer is a probability rather than prose,
and on a CPU it takes a fraction of a second.

## Install

**apt** (Debian/Ubuntu, amd64 and arm64):

```bash
sudo curl -fsSL https://xen0bit.github.io/dcide/dcide-archive-keyring.gpg \
     -o /usr/share/keyrings/dcide-archive-keyring.gpg
echo "deb [signed-by=/usr/share/keyrings/dcide-archive-keyring.gpg] https://xen0bit.github.io/dcide stable main" \
     | sudo tee /etc/apt/sources.list.d/dcide.list
sudo apt update && sudo apt install dcide
```

**Release archives** for Linux (amd64, arm64), macOS (Apple silicon) and
Windows (amd64, arm64), plus `.rpm` and `.apk` packages, are on
[GitHub Releases](https://github.com/xen0bit/dcide/releases). `checksums.txt`
is signed with cosign (keyless):

```bash
cosign verify-blob checksums.txt --signature checksums.txt.sig --certificate checksums.txt.pem \
  --certificate-identity-regexp 'https://github.com/xen0bit/dcide/' \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

**From source** (Go 1.27+, no cgo):

```bash
go install github.com/xen0bit/dcide/cmd/dcide@latest
```

The first question downloads the model (about 2 GB) and ONNX Runtime into
the user cache directory, and the first question about sound downloads the
speech model (2.3 GB, or 0.5 GB for Nano: see [Sound](#sound)). To do it ahead
of time, run `dcide fetch`; add `--audio` for the speech model and `--gpu` for what your GPU runs on: the
CUDA libraries on an NVIDIA GPU, else the WebGPU plugin of ONNX Runtime
(5 to 19 MB; `--gpu-backend cuda|webgpu` picks one). If pwrq has already
downloaded the same pinned files, dcide reads them from pwrq's cache. It never
writes there.

## Input

dcide reads stdin when something is piped in and no `-f` or `--state` is
given. It works out what the input is from its first bytes:

| input | read as |
|---|---|
| text | the state, with a trailing newline dropped |
| a JSON object or array | a JSON state, key order kept (`-t text` keeps it as text) |
| PNG, JPEG, GIF, WebP, BMP | a picture |
| MP4, MOV, M4V, 3GP, MKV, WebM (H.264, HEVC, VP8, VP9, AV1) | a video, 2 frames/s, at least 4 and at most 768 frames, and its sound track written down |
| WAV, AIFF, FLAC, MP3, Ogg Vorbis, Opus, AAC, M4A, MKA | sound, written down and read as text (see [Sound](#sound)) |

`-f FILE` adds an input and can be repeated. `-f -` is stdin. `--state TEXT`
gives the text inline. Each call reads one text or JSON state, any number of
sounds, and any number of pictures and videos. `--start`/`--end` choose the
seconds of video and sound to read. `-t` forces what stdin is: `text`,
`json`, `image`, `video` or `audio`.

A pass of d1 reads a video within one pixel budget, so the longer the clip
the smaller its frames: 90 seconds of 1080p read whole are frames of
256×160. dcide therefore reads a long video in segments by default
(`--segment auto`). It cuts the video into the fewest equal segments whose
frames keep 360 pixels on their short side (`--min-frame-side`, or
`$DCIDE_MIN_FRAME_SIDE`), asks each segment in a pass of its own, and
combines the answers:

- a yes or no is the largest of the segments' ("does it happen anywhere"),
  with `.all` the smallest and `.mean` the average over the video;
- a choice averages each option's probability, weighted by segment length
  (a multiple choice takes each option's largest);
- a score averages its levels' probabilities;
- a read (text, number, date) takes the segment most sure it found one.

Each answer then carries `.segments`: every segment's `start`, `end` and
own answer, which says when in the video something happens. A clip short
enough to keep its frames that large is read in one pass, as before.
`--segment whole` (or `0`) always reads in one pass, and `--segment 10`
cuts the video every 10 seconds. The sound track is written down once for
the whole video; a model that hears sound gets each segment's share.

## Models

dcide runs one decision model at a time. `dcide models` lists those it can
run, what each reads, its size and whether it is downloaded:

| model | reads | download | |
|---|---|---|---|
| `d1-2B` (default) | text, pictures, video | 1.8 GB | [LiquidAI/d1-2B-ONNX](https://huggingface.co/LiquidAI/d1-2B-ONNX), lfm1.0 |
| `d1-omni-2B` | text, pictures, video, sound | 2.3 GB | [LiquidAI/d1-Omni-2B-ONNX](https://huggingface.co/LiquidAI/d1-Omni-2B-ONNX), lfm1.0 |
| `d1-3B` | text, pictures | 3.1 GB | [billytesterman/d1-3B-dcide-ONNX](https://huggingface.co/billytesterman/d1-3B-dcide-ONNX), lfm1.0: LiquidAI/d1-3B exported to d1-2B's graphs |
| `d1-omni-600M` | text, pictures, sound: choice, score, noul | 0.8 GB | [onnx-community/d1-omni-600M-ONNX](https://huggingface.co/onnx-community/d1-omni-600M-ONNX), lfm1.0 |
| `kev-0.6b` | text: choice, score, noul | 0.4 GB | [onnx-community/kev-0.6b-ONNX](https://huggingface.co/onnx-community/kev-0.6b-ONNX), Apache-2.0 |
| `kev-4b` | text: choice, score, noul | 2.5 GB | [onnx-community/kev-4b-ONNX](https://huggingface.co/onnx-community/kev-4b-ONNX), Apache-2.0 |
| `clef-flash` | text, pictures, video: choice, score, noul | 11.6 GB | [billytesterman/clef-flash-dcide-ONNX](https://huggingface.co/billytesterman/clef-flash-dcide-ONNX), Apache-2.0: Cloudflare/clef-flash, 4 and 8 bits |
| `clef-2` | text, pictures, video: choice, score, noul | 39.9 GB | [billytesterman/clef-2-dcide-ONNX](https://huggingface.co/billytesterman/clef-2-dcide-ONNX), Apache-2.0: Cloudflare/clef-2, 4 and 8 bits |
| `vlx-decide-2b` | text, pictures, video: choice, score, noul | 2.5 GB | [billytesterman/VLX-Decide-1.0-2B-dcide-ONNX](https://huggingface.co/billytesterman/VLX-Decide-1.0-2B-dcide-ONNX), OmAI Model License: commercial use only below US$10M annual revenue |
| `julia-1` | text: choice, score, noul | 0.6 GB | [SupersonicLabs/Julia-1-ONNX](https://huggingface.co/SupersonicLabs/Julia-1-ONNX), Apache-2.0 |
| `gliner2.5-decide` | text: choice, score, noul | 0.8 GB | [onnx-community/GLiNER2.5-Decide-ONNX](https://huggingface.co/onnx-community/GLiNER2.5-Decide-ONNX), Apache-2.0 |

```bash
dcide -m d1-omni-2B -f call.wav "Is the caller asking for a refund?"   # one call
dcide models use d1-omni-2B          # from now on, here, in the window and in a daemon loaded after
dcide models use --reset decision    # back to d1-2B
DCIDE_MODEL=d1-omni-2B dcide ...     # the environment beats the saved choice; --model beats both
```

A model that hears sound (`d1-omni-2B`, `d1-omni-600M`) is given sound files and videos'
sound tracks as they are, with no speech model and no transcript in
between. A model that reads text only refuses pictures, and reads a video as
its sound track, as `d1-3B` does a video; a question type a model does not
answer is refused. `d1-omni-600M`, `kev-*`, `clef-flash`, `clef-2`,
`vlx-decide-2b`, `julia-1` and `gliner2.5-decide` answer only choice, score
and noul questions;
d1-omni-600M reads pictures or one sound (up to 30 seconds) a request, not
both. kev's published graphs are 4-bit throughout: they keep its PyTorch
model's picks on the checks in `internal/d1/testdata`, but move its
probabilities by up to 0.17. clef-flash is a 9B model: a request takes
seconds on a CPU, and it reads at most 4096 tokens: its pictures and video,
the state and the questions together. So it reads a picture within
1,638,400 pixels (at most 1600 tokens) and a clip as its processor does, two
frames a second, but within 4,194,304 pixels in all (at most 2048 tokens),
where the checkpoint's processor allows 16,777,216 and 25,165,824; media
under those bounds are read exactly as the checkpoint would. clef-2 is
clef-flash's successor, a mixture of experts of 35B parameters, 3B of them
used for each token. It reads media by the same bounds and up to 8192 tokens
in all. It needs 25 to 30 GB of memory on a CPU, the more the longer the
request, or a GPU that holds its 22 to 24 GB of weights with room to spare; 12 GB
of its download is a table that stays on disk and is read a few rows a token.
VLX-Decide reads one question a pass, so a request costs a pass a question; its
pictures and videos are encoded once for them all. It reads a video as its
own runtime does: two frames a second, 4 to 32 of them spread over the clip,
each within 200,704 pixels, and at most 16,384 tokens of video a request.
`dcide load --model NAME` keeps
another model loaded; a call that asks for another `--model` than the
loaded one is refused rather than answered by the wrong model.

## Sound

d1-2B itself reads no sound, so dcide writes sound down first, with Cohere
Transcribe 2 (2B, Apache-2.0, q4, run through ONNX Runtime), and d1-2B reads
the transcript as text. It understands 14 languages: Arabic, Chinese, Dutch,
English, French, German, Greek, Italian, Japanese, Korean, Polish,
Portuguese, Spanish and Vietnamese. It detects which is spoken; on clips
under 4 s, or to be sure, say it with `--language` (`ar`, `de`, `el`, `en`,
`es`, `fr`, `it`, `ja`, `ko`, `nl`, `pl`, `pt`, `vi`, `zh`). It writes
words, not sounds: a question about a dog barking or music playing cannot be
answered from its transcript.

```bash
dcide -f call.wav "Is the caller asking for a refund?"
dcide -f meeting.mp4 -c "Topic?" --options budget,hiring,roadmap   # frames and what is said
dcide -f clip.mkv --no-audio "Is it outdoors?"                     # frames only
dcide transcribe interview.mp3                                     # just the words
dcide transcribe --language ja --json a.flac b.opus                # JSON lines
```

- What a sound says is the state. Beside text, or beside another sound, the
  state is a JSON object of each input's name to its text, in order:
  `{"notes.txt": "...", "call.wav": "..."}`.
- A video's sound track is read too, unless `--no-audio` is given. A video
  whose sound track cannot be read (an unsupported codec) is read for its
  frames, with a warning. So is one whose sound needs a speech model that
  is not downloaded while dcide is offline.
- Sound is decoded in Go, as video is: PCM, A-law and µ-law WAV, AIFF, FLAC,
  MP3, Ogg Vorbis, Opus, ADTS AAC, and AAC, MP3, Opus, Vorbis, FLAC or PCM in
  MP4, MOV, M4A, MKV, MKA and WebM. AC-3, AMR, ALAC, WMA and DTS are refused:
  convert them first, e.g. `ffmpeg -i in -vn -ar 16000 -ac 1 out.wav`.
- Long recordings are cut at quiet moments into windows of at most 35 s.
- It runs on the GPU when d1 does (`--asr-device auto`, the default), and
  on the GPU with `--asr-device gpu` alone, as `dcide transcribe` has no d1
  to follow; `--asr-device cpu` keeps it on the CPU. On the GPU it needs
  the same GPU build d1 does (`dcide fetch --gpu`) and up to about 4 GB
  of video memory beside d1's. If auto cannot open it there, it runs on the CPU
  and says why with `-v`.
- Words are not timed yet: `dcide transcribe --json` gives `"words": []`.
- Two speech models are pinned. `dcide models` lists them and shows which are
  downloaded; `dcide models use NAME` makes one the default for every dcide,
  the window and a daemon loaded later included (it is saved in
  `~/.config/dcide/config.json`, or `$DCIDE_CONFIG`); `--asr-model NAME` or
  `DCIDE_ASR_MODEL` picks one for a call.

  | name | download | |
  |---|---|---|
  | `cohere-transcribe-2` (default) | 2.3 GB | Cohere Transcribe 2, 2B: the most accurate |
  | `cohere-transcribe-2-nano` | 0.5 GB | [Cohere Transcribe 2.0 Nano](https://huggingface.co/CohereLabs/cohere-transcribe-2.0-nano), 450M: about 3× faster on a CPU and a quarter of the memory. Exported to ONNX by [`internal/tools/quantize/export_cohere_asr.py`](internal/tools/quantize/export_cohere_asr.py) |

  ```bash
  dcide models use cohere-transcribe-2-nano   # from now on
  dcide fetch --asr-model cohere-transcribe-2-nano
  dcide transcribe --asr-model cohere-transcribe-2 call.wav   # this once
  ```
- `--asr-dir`/`DCIDE_ASR_DIR` points at a folder holding the speech model's
  files, used as is. The speech model loads only when a question has sound,
  and a loaded daemon keeps it once loaded, with the language and device
  of the daemon's own flags.

## Questions

A bare argument is a yes-or-no ("noul") question. Every other type has its
own flag, and the modifier flags that follow it shape it. Prefix `NAME=` to
name a question; unnamed ones are `q1`, `q2`, ... in the order given.

| flag | answer |
|---|---|
| `QUESTION`, `-q Q` [`--if-yes T` `--if-no T`] | `{"noul": P(yes)}` |
| `-c Q -o a -o b=desc` / `--options a,b` [`--multiple`] | `{"choice", "confidence", "probabilities"}` / `{"choices", "probabilities"}` |
| `--score Q --levels low,mid,high` | `{"score", "confidence", "probabilities", "legend"}` |
| `-n Q` [`--unit EUR`] | a number read from the input: `{"number", "found", "span", "text", "unit"}` |
| `-n Q --range 0,100` [`--step 5`] | an estimate: `{"number", "interval": [p10, p90]}` |
| `--text Q`, `--date Q` | a span read from the input, a date as ISO 8601 |
| `--box Q`, `--boxes Q` [`--max N`] | edges as fractions of the picture (exactly one picture) |

`--schema` takes the d1 / TypeSafe question object as JSON: inline, from a
file, or `-` for stdin. A saved request with a `"questions"` member works as
is. Its questions come after any given with flags.

```bash
dcide -f ticket.txt -s '{
  "urgent":  {"type": "noul",   "instructions": "Does this need action today?"},
  "team":    {"type": "choice", "instructions": "Which team owns it?",
              "criteria": {"billing": "Charges and refunds", "shipping": "Delivery"}},
  "amount":  {"type": "number", "instructions": "The amount in dispute", "unit": "USD"}
}'
```

## Output

| flag | prints |
|---|---|
| (default) | `{"answers": {...}, "input_tokens", "seconds", "device"}`, indented on a terminal |
| `--raw` | just the answers object |
| `-a`, `--answer` | one bare value per question per line: P(yes), the choice (`a,b` for multiple), the score, the value read (empty if not found), a box as JSON |
| `-e`, `--exit-code` | for one yes-or-no: exit 0 when P(yes) ≥ `--threshold` (0.5), else 1; prints nothing unless `-a`/`--raw` is also given |

Errors exit with status 2, as grep's do.

## Batches

`--each` asks the same questions of many inputs. The model is loaded once,
and results stream out as items finish, so `tail -f` works.

```bash
find photos -name '*.jpg' | dcide --each paths -e "Is there a dog?"     # the matching files
find . -name '*.png' -print0 | dcide --each paths -0 -a -c "Shape?" --options circle,square
tail -f app.log | dcide --each lines -e "Is this worth paging someone for?"
dcide --each jsonl "Is it a refund request?" < tickets.jsonl          # NDJSON out
dcide --each files -f a.txt -f b.txt "Is it signed?"
```

| mode | each item is |
|---|---|
| `paths` | a file named on a stdin line: text, JSON, picture or video |
| `lines` | a stdin line, as text |
| `jsonl` | a stdin line, as JSON |
| `files` | each `-f FILE` |

`-f` files and `--state` given beside `paths`, `lines` or `jsonl` go with every
item: `--each lines -f reference.png` asks each line about the same picture.

| flag | |
|---|---|
| `-0`, `--null` | stdin items end in NUL (`find -print0`) |
| `-j`, `--jobs N` | items in flight (2) |
| `--unordered` | print as items finish, not in input order |
| `--fail-fast` | stop at the first failure |
| `--invert-match` | with `-e`, list the items that are no |

The output is one record per item. By default that is a JSON line,
`{"input", "answers", "input_tokens", "seconds"}`, or `{"input", "error"}`
(lines and jsonl add `"line"`). `--raw` drops the timing. `-a` prints
`input<TAB>answer...`, with tabs and newlines escaped. `-e` prints the inputs
that are yes, like `grep -l`. The exit status is 0, 1 when `-e` matched
nothing, or 2 if any item failed; a failed item doesn't stop the rest.

## Keeping the model loaded

Without anything else, each call loads d1-2B (a second or two, and 2–4 GB)
and frees it on exit. To keep it loaded:

```bash
dcide load                 # or: dcide load --device cpu --idle-timeout 30m
echo hi | dcide "Is it a greeting?"   # ~0.3 s instead of ~2.5 s
dcide status               # "daemon": pid, device, requests, ...
dcide unload
```

`dcide load` starts a background `dcide serve` holding the model and waits
until it is ready. Every call after that uses it automatically, batches
included. Answers are the same as a call's own model on the same device. It
stays loaded until `dcide unload`, its `--idle-timeout`, or a reboot.

- A call asking for another `--device`, `--model-dir` or `--ort-lib` than the
  loaded model's is refused, never quietly given a second model. Use
  `dcide unload` first, or `--no-daemon` to load one just for that call.
- `--no-daemon` (or `DCIDE_DAEMON=never`) ignores the loaded model.
- Load-time settings (`--threads`, `--max-tokens`) are the daemon's; a call's
  own are ignored.
- The daemon listens on a unix socket, readable by you alone, in
  `$XDG_RUNTIME_DIR/dcide`, or `~/.cache/dcide/run` (macOS: `~/Library/Caches`,
  Windows: `%LocalAppData%`). Its log is `dcide.log` there.
  `DCIDE_RUNTIME_DIR` moves the folder; `--socket`/`DCIDE_SOCKET` names the
  socket, so you can run several.
- `dcide unload` lets requests in flight finish; `--force` kills it if it
  won't stop.

### Over HTTP: the System One API

`--http ADDR` also serves the loaded model as a System One API: TypeSafe's
`POST /v1/systemone`, as llama.cpp's `llama-server` serves it for decision
models. Clients written for either work unchanged, pointed at dcide:

```bash
dcide load --http 127.0.0.1:8080
curl -s localhost:8080/v1/systemone -H 'Content-Type: application/json' -d '{
  "state": "I was charged twice for my subscription this month.",
  "questions": {"billing": {"type": "noul", "instructions": "Is this message about billing?"}}
}'
# {"model":"d1-2B","answers":{"billing":{"noul":0.96,"type":"noul"}},"usage":{"input_tokens":35,"output_tokens":0}}
```

`GET /v1/models` names the loaded model and what it reads, and lists under
`available` every model this dcide could load. A request's `model` may name
the loaded one or anything that is not one of dcide's models (an SDK's
default is served by what is loaded); naming another of dcide's models is
`409 Conflict`, and a picture sent to a model that reads text only is
`400`.

```python
from typesafe_sdk import Noul, TypeSafeClient   # pip install typesafe-sdk

client = TypeSafeClient(base_url="http://127.0.0.1:8080", api_key="unused-on-localhost")
r = client.system_one(state="I was charged twice.", questions={"billing": Noul(instructions="Is this about billing?")})
```

(or set `TYPESAFE_BASE_URL=http://127.0.0.1:8080` for any TypeSafe SDK.)

| endpoint | |
|---|---|
| `POST /v1/systemone` | `state` (text, JSON, or `null` with pictures alone), `questions` by name (`noul`, `choice`, `score`, `box`, and d1's `boxes`, `number`, `text`, `date`), and the request's pictures, sounds and videos. Answers by name, with `model` and `usage` |
| `GET /v1/models` | the model, in both llama-server's (`data`) and TypeSafe's (`models`) shapes |
| `GET /health`, `/v1/health` | `{"status": "ok"}` once loaded, 503 before; needs no key |

Pictures, sounds and videos come as either:

- TypeSafe `assets` (`{"ref": {"type": "image", "format": "png", "data_base64": "..."}}`,
  or a multipart form's parts), each read where the state or a question names it;
- llama-server's `images`, `audio` or `files` lists of `data:` URLs, or
  `image_url` and `input_audio` parts of chat messages in the state.

Sound is written down by the speech model first, as on the command line.
Request bodies may be gzip or zstd compressed (the TypeSafe SDKs compress
with zstd). Errors carry both llama-server's `{"error": {"code", "message",
"type"}}` and TypeSafe's `"detail"`. A score is the probability-weighted
mean of its levels, as both APIs define it; llama-server's optional
`score_readout` (`mean`, `median`, `argmax`), `abstain_below` and `set_size`
change how answers are read. A question's `instructions` and criteria may be
objects or lists, as both APIs allow, and are read as their JSON. A `box` is
never `null` (the TypeSafe SDKs refuse one): its `found` says whether what it
locates is there.

The port is guarded:

- API keys (`DCIDE_API_KEY`, comma-separated, or `--api-key-file FILE`, one
  a line, as llama-server reads them; never a flag, which `ps` would show):
  every request but `/health` then needs `Authorization: Bearer KEY`. An
  address other machines can reach (`0.0.0.0:8080`, `:8080`) is refused
  without one, unless `--http-public` says anyone may ask (see
  [On the internet](#on-the-internet)). dcide speaks plain HTTP: beyond
  your machine, put it behind a TLS proxy;
- without a key, only requests addressed to `localhost`, `127.0.0.1` or
  `[::1]` are answered (against DNS rebinding);
- web pages are refused unless `--http-allow-origin https://your.app`
  allows theirs (`*`: any); llama-server allows any by default, dcide none;
- a request is at most `--http-max-body` MiB (256), compressed or not.

`DCIDE_HTTP` sets the address for every `dcide load`, the systemd unit's
included. `dcide` itself talks to the loaded model over its socket.

### On the internet

`--http-public` serves anyone who can reach the address, without a key:

```bash
dcide serve --http 127.0.0.1:8080 --http-public --http-trust-proxy --log-format json
# behind a TLS reverse proxy (Caddy, nginx) that forwards to 127.0.0.1:8080
```

Whoever calls it, a caller over HTTP can ask the model held about what it
sends, and nothing more:

- **No file on the server is read for a caller.** Inputs come in the
  request (text, base64, or an upload to the web page, kept in a private
  temporary folder); a path is refused, on every endpoint and over MCP.
- **No model is loaded, changed or downloaded** unless the server runs with
  `--http-allow-model-changes`; that includes the speech model, which is
  used if it is already here and otherwise refused.
- **No program outside dcide runs on a caller's file** unless
  `--http-allow-converters`: PDFs and old Office files are refused.
- **MCP needs a key**, public or not; with `--http-public` and `--mcp`, keys
  are required. Keys are optional for everything else: a caller with one
  skips the rate limit, and a wrong one is still refused.
- **Requests queue for the model**, which runs one at a time: at most
  `--http-max-queue` (32) wait, and more get `503` with `Retry-After`.
  With `--http-public` each request takes at most `--http-request-timeout`
  (10 minutes, `504` after), and each address without a key may make
  `--http-rate` (30) requests a minute that ask or upload (`429` after).
  Reading the page, the status and the help is not counted.
- **Uploads are bounded**: `--http-max-body` per request (256 MiB),
  `--http-max-media` kept at once (4 GiB, least recently used dropped
  first), a thousand files, and an hour unused. A batch or test set takes
  at most 10,000 items.
- **Errors name no folder of the server**: the temporary folder, home,
  cache and model folder read as `$TMPDIR`, `~`, `$CACHE` and
  `$MODEL_DIR`, and `/v1/status` leaves paths out.
- A file that crashes a decoder fails its request, not the server.

`--log-format json` writes a JSON line an event, and one for each request:
its method, path, status, bytes, time, client address (from
`X-Forwarded-For` with `--http-trust-proxy`), whether it carried a key
(never the key), how long it waited for the model and how long the model
took, and events such as `rate_limited`, `queue_full`, `auth_failed` or
`timeout`. What a request asked about is never logged. `--log-level debug`
adds the page's own files and `/health`.

### In a browser

With `--http`, the same port serves a web page at `http://ADDR/ui/` (`/`
goes there): everything [the window](#the-window) does, in a browser, with
the model the daemon holds. Ask, Flows, Batch, Transcribe, Models,
Settings and Agent are there; a box on a picture, a video's frames, a flow's graph
and its lit path are drawn as the window draws them.

```bash
dcide load --http 127.0.0.1:8080   # then open http://127.0.0.1:8080/ui/
```

- Files are sent once, as they are added, and asked about by name after;
  the daemon keeps them in a private temporary folder, never in its own,
  and removes them when it stops. The page cannot name a file on the
  server's disk.
- **Add folder…** on the Flows tab, or dropping a folder there, adds the files
  the flow wants, named by their paths (`src/a.c`), up to 1000. A browser
  cannot ask git, so what `.gitignore` names is not left out; dot folders,
  `node_modules`, `vendor` and binaries are. **Open folder…** reads a flow
  with the flows it runs, samples and test set, asking which when the folder
  has several.
- A browser cannot read the files beside the one you open. A flow opened alone
  says which flows it runs are missing, and **Select sub-flows…** or **Open
  folder…** takes them; a [bundle](#one-file) needs none. From then on they are
  kept with the flow: **Save** and **Download** take them along, and **Edit**,
  on a node that runs one, opens it in place.
- What the page makes stays in the browser: flows, test sets, saved asks,
  the history of runs, and the files they name. Settings shows how much,
  with a Clear button for each; **Download** and the **File** menu write
  them out as the `.flow.json`, `.tests.json` and `.dcide` files the
  window and `dcide flow` read.
- **Models** shows the model held and the ones this dcide could load. With
  `--http-allow-model-changes` (or `DCIDE_HTTP_MODEL_CHANGES=1`) it also
  loads another in place of the one held (downloading it first if need be,
  with progress); questions asked meanwhile wait for it. Without it, the
  default, those controls are greyed out and nothing the page does
  downloads or changes a model. It never unloads the daemon nor changes
  `dcide models use`.
- PDFs and old Office files (`.doc`, `.xls`, `.ppt`, `.rtf`, OpenDocument)
  need pdftotext or LibreOffice, programs outside dcide; over HTTP they are
  refused unless the server runs with `--http-allow-converters`. Word,
  Excel and PowerPoint's current formats and email are read by dcide
  itself, and always taken.
- Behind API keys, the page asks for one and keeps it for the tab only
  (or takes `?key=KEY` once, and drops it from the address). The page
  itself needs no key; everything it calls does. It loads nothing from
  elsewhere, and its Content Security Policy says so.
- **Agent** shows what AI agents do with dcide, as they do it (see
  [Watching an agent work](#watching-an-agent-work)), when the server runs
  with `--http-activity` (or `DCIDE_HTTP_ACTIVITY=1`). It is off otherwise,
  since anyone who may use the page then sees what the agents read, and
  refused with `--http-public`.
- `--no-web`, or `DCIDE_WEB=0`, leaves it out.

The page is built with [bun](https://bun.sh) and embedded in release
binaries. A dcide built with plain `go build` or `make build` serves a note
saying so instead; `make build-web` builds one with it.

To have it loaded from login, the packages install a systemd user unit:
`systemctl --user enable --now dcide`. On macOS, see
`contrib/launchd/io.github.xen0bit.dcide.plist` in the release archive.

## Flows: Ask with branches

One ask is one pass of the model. Often the answer decides what to ask next,
or what to do: is this email spam? if not, is it about billing? then does
the sender want money back? A **flow** is such questions drawn as a graph.
**Ask** nodes ask typed questions (any of the types above) about the run's
inputs; their **branches** test the answers ("topic is billing", "total is
above 100", "where is not found") and go to the next node; **End** nodes say
how the run ended. **Rule** nodes branch on answers already given, **Set**
nodes keep counts and flags in variables, **Sub-flow** nodes run another
flow file, **Each** nodes run one over every file, or every finding, and
**jq** nodes reshape what the run has with a [jq](https://jqlang.org) program. A
flow is a JSON file, `NAME.flow.json`; `dcide flow guide` says how to write one.

```bash
dcide flow examples ./examples            # six flows, their inputs and tests
dcide flow run examples/support-triage/support-triage.flow.json \
    examples/support-triage/emails/refund.txt
dcide flow test examples/support-triage/support-triage.tests.json
dcide flow history                        # every run, the GUI's too
dcide flow replay RUN --fork 3 --answers '{"refund": {"type": "noul", "noul": 0.1}}'
```

`flow run` prints each step, its answers and the branch taken, and the
ending; `--json` prints the whole run, and `--expect ENDING` exits 1 when
the run ends otherwise, for scripts. Inputs are files (text, Word, Excel,
PowerPoint, PDF with pdftotext installed, email, pictures, video, sound) or
`--state` text; an Ask node reads all of them, or the ones it names. With
`--each`, the flow runs over each file on its own instead, with `--state`'s
text beside every one, and the endings are counted at the end:

```bash
dcide flow run examples/support-triage/support-triage.flow.json \
    --each examples/support-triage/emails/*.txt
```

There an Ask node can call the file `item`, whatever its name, and `--json`
prints a run a line. Every run is kept in the
history (`DCIDE_HISTORY`, else your config folder), so `replay` can run it
again through the flow as it is now, with its answers, asking the model only
where the flow has changed; `--fork N` asks again from step N, and
`--answers` changes that step's answers first.

A **test set**, `NAME.tests.json` beside the flow, lists inputs and the
ending each should reach. `dcide flow test` runs them all and says which
pass, and which changed since the last test: run it after changing the flow,
or with another model. `flow check` lists what would stop a flow running,
`flow show` prints it as an outline, `flow export` as SVG or Graphviz DOT,
and `flow new` writes a starter. `dcide help flow` lists all of it.

### Over many files, and what is found in them

An **Each** node runs another flow once for each item of a list, and lists
the results in a variable. The list is the run's files (`inputs`), long
files in overlapping pieces (`windows(inputs)`), or anything an
earlier step made, such as its findings:

```json
{"id": "scan", "kind": "each", "over": "windows(inputs)",
 "flow": "scan.flow.json", "collect": "raw", "on_error": "skip", "next": "merge"},
{"id": "merge", "kind": "set",
 "let": {"unique": "dedupe(vars.raw, \"file\", \"kind\", \"lines\")"}, "next": "verify"},
{"id": "verify", "kind": "each", "over": "vars.unique", "as": "finding",
 "flow": "verify.flow.json", "collect": "findings", "next": "route"}
```

Pieces are measured in characters and sized to the model, so there is
nothing to set: `windows(inputs)` reads closely, up to 3000 characters at a
time, because models miss more in longer texts, and
`windows(inputs, 8000, 500)` sets the size and the overlap yourself. A single
huge line is cut too. Over plain `inputs` a file is read whole when it fits,
and in pieces when it is very long, or the model or the GPU's memory
refuses it.

Each run reads its item's file alone, and gives the list its flow's
`result`: here the file, the line and what is wrong. The `let`, `over`,
`result` and the rest are expressions
([expr](https://expr-lang.org), with functions of dcide's for answers and
findings). They can also be a branch's condition (`{"expr": "..."}`), and a
question can quote them: `"Can an attacker misuse this code:
{{vars.finding.text}}"`. A question that is to say `{{` itself writes it
`{{"{{"}}`.

A flow's `outputs` are files it makes as it ends, a report or JSON, from
the same expressions; `flow run --out DIR` writes them. dcide fills in what
you wrote and never writes prose of its own.

When every item of an Each node fails, the run fails: a review that read
nothing is never `clean`. When some fail and `on_error` says to go on, the run
keeps its ending with a warning ("scan: 3 of 4 items failed"), shown beside it
everywhere. Trouble with the model itself, such as a GPU error, stops the run,
and a model that cannot answer one of the flow's question types is refused
before anything is asked.

Give a flow a folder to review a repository:

```bash
dcide flow run review-repo.flow.json ./repo --out review
dcide flow run review-repo.flow.json ./repo --include 'src/**/*.py' --exclude test
```

A flow says which of a folder's files it reads with `"files": ["*.c",
"!test"]`; without it, every text file is read. `--include` and `--exclude`
stand in for the flow's own. Dot folders, `node_modules`, `vendor` and
binaries are left out, and in a git repository what git ignores. dcide says
how many files it took, and how many it left out and why, before it runs.

A **jq** node groups, joins and pairs what expressions are clumsy at:

```json
{"id": "gather", "kind": "jq", "into": "by_file", "next": "recheck",
 "jq": "[.vars.raw | group_by(.file)[] | {file: .[0].file, places: length}]"}
```

It reads the run as `.vars`, `.answers`, `.inputs` and `.path`, and gives one
value. It runs in dcide ([gojq](https://github.com/itchyny/gojq)), and
reaches no file, network or environment, so it works over HTTP too.

```bash
dcide flow run examples/review-code/review-code.flow.json src/*.c --out review
dcide flow run review.flow.json --why ...      # why each branch was not taken
dcide flow test review.tests.json --tag logic  # only the cases tagged so
```

A long run that fails or is stopped is kept with what it did so far, and
`flow replay RUN` goes on from there.

### One file

A Sub-flow or Each node names the flow it runs. That is a file beside the flow,
or one in the flow itself, under `subflows`. Files are easier to work on; one
file is easier to hand over, and is what a browser can open:

```bash
dcide flow export review-repo.flow.json --bundle --tests -o review.flow.json
dcide flow run review.flow.json ./repo      # needs no other file
dcide flow test review.flow.json            # its tests are in it too
```

The bundle holds every flow it runs, its sample inputs and, with `--tests`, its
test set. A flow that is in neither place is named before anything is asked.

A test case can say more than the ending: `assert` lists expressions that
must be true of the run (`"passes(\"scan\", \"rate\")"`,
`"overlaps(vars.findings[0], [10, 14])"`), `expect_error` the error it
should stop with, and `answers` gives nodes' answers in place of the
model's, so a flow's logic is tested in milliseconds without one.
`dcide flow guide` covers all of this, and `dcide flow guide schema` prints
JSON Schemas of flow files and test sets.

The examples run offline, and their tests pass with d1-2B:

- **support-triage** sorts support emails into ignore, escalate, refund,
  billing and queue.
- **grade-memo** grades a decision memo, as text or a Word file, against a
  rubric, counting what is missing.
- **check-receipt** checks expense photos: is it a receipt, is the total
  over $100, and where is it printed.
- **review-code** reviews source files: it scans each for security holes,
  merges what it finds, checks every finding again, and writes a report with
  the lines.
- **review-repo** reviews a folder, such as a repository: it scans the code in
  it, gathers what it finds by file with jq, checks each file again, and
  writes a report. It asks only yes/no and choice questions, so every
  decision model can run it.
- **review-repo-bundle** is review-repo as one file, with the flows it runs,
  sample code and tests in it.

Over HTTP, `dcide serve --http ADDR` runs a flow sent in the request body:
`POST /v1/flows/run` with `{"flow": {...}, "inputs": [{"text": "..."}]}`
(pictures as base64 `data`), and returns the run. The flows it runs are in it,
as in a [bundle](#one-file), or in `subflows`, by file name; `vars` has its
params, and `script` the steps of an earlier run to go on from.

## Agents: dcide over MCP

`dcide mcp` serves dcide to an agent over the
[Model Context Protocol](https://modelcontextprotocol.io). With it, Claude
Code, opencode or any other MCP client can ask typed questions about text,
files, pictures, video and sound, and run flows. The agent gets a
calibrated answer instead of reading the input itself: it can label 300
photos or sort a folder of recordings without spending its context on them.

```bash
dcide mcp install claude      # claude mcp add, plus the agent skill
dcide mcp install opencode    # opencode mcp add, plus the skill
```

Both commands register this dcide through the agent's own command line, so
the entry is in the shape that version expects, and install the agent skill
(`~/.claude/skills/dcide/SKILL.md`; opencode reads it there too). The skill
tells the agent when to reach for dcide, the shapes of its tools'
arguments, and how to write questions. `--project` registers dcide for the
current project only. `--model` and `--device` pin the server to a model
and a device. `--fetch` downloads the model now rather than on the first
question. `-n` prints what would be done. If an agent's program is not on
`PATH`, set `CLAUDE` or `OPENCODE` to it; with neither, the command prints
the entry to add by hand. `dcide skill install` and `dcide skill print` deal
with the skill alone.

| tool | |
|---|---|
| `ask` | questions about `text`, `json`, `files` (paths or globs) or `data` (base64), read together in one pass |
| `ask_each` | the same questions of many items, files by glob (`photos/**/*.jpg`) or folder, or texts, with brief answers; `yes_only` returns just the items that are yes, as `grep -l` does |
| `flow_run`, `flow_check`, `flow_show` | run a flow (a file, or `flow_json`) over inputs (`files` takes paths, globs and folders), and return the path taken, the ending and the files it makes; go on with a run that stopped (`resume`); check one; outline one |
| `flow_test` | run test sets, by path or glob, and say what passes, what fails and what changed |
| `guide` | how to write flows and test sets, a section at a time, with JSON Schemas |
| `flow_bundle` | write a flow as [one file](#one-file), with the flows it runs, its sample inputs and its tests in it |
| `flow_examples` | the built-in flows: listed, read, or copied out |
| `dcide_status` | what answers, without loading anything: the models, what is downloaded, the loaded model |

The server's instructions and the `dcide://guide` resource spell out every
question type; the `guide` tool has the whole flow format. Paths and globs are relative to the folder
the agent started the server in, and `**` matches any depth.

Questions go to the loaded model (`dcide load`) when one is running, as it
was loaded. When none is running, the first question starts one, exactly as
a bare `dcide load` would with the configured defaults (`DCIDE_MODEL`,
`DCIDE_DEVICE`, `dcide models use`, `DCIDE_HTTP`). Every agent session on
the machine then shares that one model, and it outlives the session. The
first question on a new machine downloads the model, which can take
minutes; the server reports progress to clients that ask for it. `dcide mcp
--no-daemon` loads a model of the server's own instead.

Agents on other machines can reach the same tools over HTTP:
`dcide load --http ADDR --mcp` serves them at `http://ADDR/mcp`, behind the
System One API's guards (API keys, the Host check, origins). Over HTTP,
inputs come in the request, as `text`, `json`, `data` and `flow_json`: the
server reads nothing from its own disk for a caller, and `flow_test` is not
offered.

```bash
claude mcp add --transport http dcide http://gpu-box:8080/mcp --header "Authorization: Bearer $KEY"
```

### Watching an agent work

The **Agent** tab, in the window and on the web page, shows each thing an
agent asks as it asks it: the questions, the picture or text they are about,
and the answers; an `ask_each` filling in a row at a time; a flow's path
lighting up on its graph; a test set's cases passing and failing.

```bash
dcide gui                                              # the Agent tab, or
dcide load --http 127.0.0.1:8080 --http-activity       # http://127.0.0.1:8080/ui/#agent
```

- **Follow** keeps the newest call in view; selecting an older one stops
  it. On the other tabs, a dot on the Agent tab and a line on the status bar
  say something is going on. Nothing takes you away from what you are doing.
- You only watch: stopping an agent, or approving what it does, is done in
  the agent.
- What it makes is yours. **Flows** lists every flow it checked, ran or
  tested, in its latest version: **Run again** runs one on the same inputs,
  **Run on other inputs…** lets you swap them, and **Open in Flows** puts it
  in the editor with its inputs, sub-flows, tests and last run, to inspect,
  change, fork and save. **Open in Ask** does the same for a question.
- In the window, a flow that has a file opens as that file, so saving it
  changes what the agent runs next. When both of you have changed it, the
  window says so and overwrites nothing until you choose. The web page
  cannot write to your project: **Download** gives you the file to put there.
- The calls are kept in the daemon's memory, for as long as it runs or until
  **Clear**. Runs of flows are kept in the History too. A flow the agent
  never saved to a file, nor ran, goes with the daemon.
- `dcide mcp --no-daemon` and `DCIDE_DAEMON=never` have no daemon to show it through.

## The window

```bash
dcide gui                     # or: dcide gui photo.jpg call.wav
```

`dcide gui` opens everything above in a window: the same code answers, so a
question asked there and on the command line gets the same answer.

- **Ask**: add files (or paste their paths, or type text), build questions
  with a form or write them as the JSON `--schema` takes, and see the answers
  drawn: probability bars, the score's distribution, the span each read
  points at highlighted in the text, and boxes drawn on the picture.
  Several files are asked about each on its own (`dcide --each files`), with
  each file's answer beside it; select a file to see its answer in full. Or
  choose together, as one input (`dcide -f A -f B`), to compare pictures, say.
  **Copy as command** gives the `dcide` command that asks the same, and
  **Copy as curl** the request to the HTTP API above. A selected video shows
  the frames d1 reads of it, between the start and end given.
- **Batch**: files, every matching file in a folder, lines, JSON lines, or
  the lines of a growing file, as `--each` does; a live table, and export as
  the JSON lines, TSV or matches `--each` prints.
- **Transcribe**: what sound and video say, as `dcide transcribe`.
- **Models**: `dcide status`, `fetch` with progress, `load` and `unload`,
  and the speech model to download and **Set as default** (`dcide models use`).
- **File > Save ask…** and **Save batch…** keep the questions, what they
  are asked about (files, text, the video and sound window) and how (the
  Advanced options; a batch's items, source and settings) in a `.dcide`
  file; **Open ask or batch…** (or `dcide gui FILE.dcide`) brings it back.
  Paths beside the file or below it are kept relative to it, so a folder
  with its saved ask can be moved or shared. Answers are not kept: Save
  answer and a batch's Export do that. Its `"questions"` are the `--schema`
  object, so `dcide -s FILE.dcide` asks them from the command line.
- **Settings**: the model flags, kept in your config folder
  (`~/.config/dcide/gui.json`); empty fields take the `DCIDE_*` environment.
- **Flows**: flows, drawn and run. Open an example from the library on the
  left and press **▶ Run**: the path the run takes lights up on the graph,
  and the **Result** tab lists each step with its answers, drawn as the Ask
  tab draws them. Select a node to edit it on the right: an Ask node's
  questions in the Ask tab's question builder (every type, or JSON), and its
  branches picked from its questions and their options, never typed.
  **+ Ask**, **+ Rule** and the others add nodes, wired from the selected
  one; drag a port (●) onto a node to wire it. The status above the graph
  says what would stop the flow running. **Fork here** and **Edit answers…**
  run on from any step. With several files under **Inputs**, the flow runs
  over **each on its own**, and **Aggregate results**, beside the graph,
  charts how they ended and the answers to each of the flow's questions, a
  bar a file; a click on a bar opens its **Result**. Choose **together** when one
  run should read all the files, such as a photo and the policy it is
  checked against, each Ask node naming what it **Reads**; that is the
  default for a flow whose nodes name files. **I answer** has you answer the questions in a
  dialog instead of the model, to try every branch. **Save as test** keeps a
  run's inputs and ending in the test set, and the **Tests** tab runs it.
  **History** lists past runs, the Ask tab's included: show one, replay it
  through the flow as it is now, run it again, or compare two. On the Ask
  tab, **Make a flow** turns the questions into a flow to add branches to.
- **Agent**: what AI agents are doing with dcide, as they do it. See
  [Watching an agent work](#watching-an-agent-work).

Ctrl+Enter runs, Esc cancels, and F1 shows help for the tab in view, with what dcide's words mean. The packages add dcide to
the desktop's menus and "Open with" lists.

On Linux the window is an X11 client (XWayland is fine), and needs libX11,
libXft and libXss, which most desktops have; the command line needs none of
them. It is drawn with Tk, through
[modernc.org/tk9.0](https://gitlab.com/cznic/tk9.0), so dcide stays one
static binary; Tcl/Tk is unpacked into your cache folder on first use.
`make build-nogui` builds a dcide without it.

## Model and runtime

| flag | environment | default |
|---|---|---|
| `--model`, `-m` | `DCIDE_MODEL` | `dcide models use`'s choice, else `d1-2B`. See [Models](#models) |
| `--device` | `DCIDE_DEVICE` | `auto`: CUDA when an NVIDIA GPU (driver ≥ 580) and the CUDA 13 / cuDNN 9 libraries are present, else WebGPU when there is a GPU and the WebGPU plugin is downloaded (Linux and Windows), else CPU. Also `cpu`, `gpu` (the best GPU), `cuda`, `webgpu`, `coreml` (macOS) |
| `--threads` | `DCIDE_THREADS` | ONNX Runtime's choice |
| `--gpu-id` | `DCIDE_GPU_ID` | 0 (CUDA) |
| `--model-dir` | `DCIDE_MODEL_DIR` | the cache |
| `--asr-model` | `DCIDE_ASR_MODEL` | `dcide models use`'s choice, else `cohere-transcribe-2` |
| `--asr-dir` | `DCIDE_ASR_DIR` | the cache (the speech model) |
| `--asr-device` | `DCIDE_ASR_DEVICE` | `auto`: the GPU when d1 runs on it, else CPU. Also `cpu`, `gpu`, `cuda`, `webgpu` |
| `--language` | `DCIDE_ASR_LANGUAGE` | detected by the speech model |
| `--cache-dir` | `DCIDE_CACHE_DIR` | `~/.cache/dcide/d1`, `~/Library/Caches/dcide/d1`, `%LocalAppData%\dcide\d1` |
| `--ort-lib` | `DCIDE_ORT_LIB`, `ONNXRUNTIME_LIB` | the pinned ONNX Runtime: 1.32, with the WebGPU plugin 0.6 for WebGPU |
| `--offline` | `DCIDE_OFFLINE=1` | download what is missing |
| `--max-tokens` | `DCIDE_MAX_TOKENS` | what the model reads: 65536; 16384 for d1-omni, 8192 for kev, Julia and clef-2, 4096 for clef-flash; 11500 for the d1 models on a GPU, whose attention overflows past that (`--device cpu` reads the rest, slowly, in memory that grows with the square of the length) |
| | `DCIDE_CUDA_PATH` | where to look first for CUDA libraries |
| `--daemon` | `DCIDE_DAEMON` | `auto`: use a loaded model when there is one; `never` |
| `--socket` | `DCIDE_SOCKET` | `dcide.sock` in the runtime folder |
| `--http` (load, serve) | `DCIDE_HTTP` | none. See [Over HTTP](#over-http-the-system-one-api) |
| `--api-key-file` | `DCIDE_API_KEY` | none: loopback addresses only |
| `--no-web` (load, serve) | `DCIDE_WEB=0` | with `--http`, the web page at `/ui/`. See [In a browser](#in-a-browser) |
| `--http-activity` (load, serve) | `DCIDE_HTTP_ACTIVITY=1` | off: the web page does not show what agents ask. See [Watching an agent work](#watching-an-agent-work) |
| | `DCIDE_RUNTIME_DIR` | `$XDG_RUNTIME_DIR/dcide`, else the cache's `dcide/run` |
| | `HF_ENDPOINT`, `HF_TOKEN` | Hugging Face mirror and token |
| | `DCIDE_CONFIG` | `config.json` in dcide's user config folder: the defaults `dcide models use` saves |

pwrq's `PWRQ_D1_*` names are honoured too, so a machine already set up for
pwrq works unchanged. `dcide status` reports the loaded model, what is
cached, the GPU, and where the model would run. It never downloads anything.

WebGPU runs on Vulkan on Linux (the GPU's Vulkan driver and `libvulkan.so.1`
must be installed: Mesa's RADV for AMD, ANV for Intel), Direct3D 12 on
Windows and Metal on macOS (`--device webgpu`; `auto` there keeps to the
CPU). It runs the same q4 decoder the CPU does, so it needs nothing more
than the plugin, 5 to 19 MB; answers differ from the CPU's by a hundredth or two
of probability, as CUDA's do. Loading compiles shaders, which takes a few
seconds the first time, so keep the model loaded (`dcide load`) when you ask
often. On NVIDIA's Vulkan driver Dawn prints two harmless "maxDynamic...
reduced" warnings to stderr.

Platforms: Linux, macOS and Windows on amd64 or arm64, except Intel Macs,
which have no ONNX Runtime build. dcide compiles everywhere Go does; on other
platforms it explains why it can't load the model.

## Development

```bash
make build        # ./dcide
make build-web    # ./dcide with its web page (needs bun)
make test         # offline: never downloads the model
make test-web     # the web page's tests, its build, and the embedded copy's check
make test-model   # also the tests that run the real model, from dcide's or pwrq's cache
make bench        # time the typical workflows end to end with the real model
make lint
make snapshot     # goreleaser dry run into dist/
```

The web page's sources are in `internal/web/src`: plain JavaScript modules,
no framework and no dependencies, bundled by bun into `internal/web/dist`.
While working on it, `make web.build` and
`DCIDE_WEB_DIR=internal/web/dist dcide serve --http 127.0.0.1:8080` serve
the fresh build without rebuilding dcide. Its server side is
`internal/webui`, under `/ui/api/`.

Long work reports how far along it is through its context
(`internal/progress`): the stage it is in, and its counted loops (a video's
segments, a batch's rows, a flow's steps, a test set's cases). The window,
the web page and the daemon's socket (an ask with `"progress": true`
answers in newline-delimited JSON) show it as a bar with the time elapsed
and an estimate of the time left. `make bench` uses the same reports to say
where each workflow's time goes; `BENCH_ARGS="-json before.json"`, then
`BENCH_ARGS="-compare before.json"` after a change, measures it.

The d1 runtime in `internal/d1` is vendored from pwrq. See
[NOTICE.md](NOTICE.md) for what changed and where it came from.

CI (`.github/workflows/ci.yml`) runs:

- tests on Go 1.27 and the latest Go on Linux, and on Go 1.27 on Windows;
- gofmt, vet, golangci-lint and govulncheck;
- a cross-build of every target;
- the web page's tests (`bun test`) and build, and the build dcide embeds;
- a release dry run that builds the packages and a signed apt repository,
  then reads that repository with apt.

Pushing a `v*` tag runs `release.yml`, which runs GoReleaser and then
publishes the apt repository to GitHub Pages. That needs two things set up
once:

- an `APT_SIGNING_KEY` secret: an armored GPG private key with no passphrase;
- Pages enabled with the source set to "GitHub Actions" (the workflow enables
  it on its first run).
