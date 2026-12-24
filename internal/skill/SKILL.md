---
name: dcide
description: Classify, filter, rate and read values out of text, documents, pictures, video and sound with calibrated probabilities, using the dcide MCP server (tools named ask, ask_each, flow_run, flow_check, flow_test, dcide_status). Use when a task means sorting, filtering or labelling many files or messages, answering yes-or-no or multiple-choice questions about pictures, recordings or videos, setting a threshold on a probability, or writing and testing a decision flow.
---

# Asking dcide

dcide runs a small decision model on this machine. It reads an input once and scores every typed question about it in that single pass, in a fraction of a second on a CPU. An answer is a probability, a pick, a level or a value read from the input. It is never prose. Use it to keep large or non-text inputs out of your context: ask it about them instead of reading them.

## Before the first call

If your client lists only tool names (Claude Code shows `mcp__dcide__*` as deferred tools), load the definitions of the tools you will use first. These are the argument shapes agents most often get wrong:

| Tool | Shape |
|---|---|
| `ask` | `{"questions": {"refund": {"type": "noul", "instructions": "Does the sender ask for money back?"}}, "text": "..."}`. The input can be `text`, `json`, `files: ["a.png"]` or `data: [{"base64": "...", "kind": "image"}]` |
| `ask_each` | `{"questions": {...}, "paths": ["photos/**/*.jpg"]}` or `"texts": ["...", "..."]`; add `"yes_only": true` with one noul question to get just the matching items |
| `flow_run` | `{"flow": "triage.flow.json", "files": ["mail/*.eml"]}` or `{"flow_json": {...}, "text": "..."}` |
| `flow_test` | `{"paths": ["**/*.tests.json"]}` |

`questions` is always an object that maps your names to questions. It is never a list or a bare string.

## Question types

- `noul` gives P(yes): `{"type": "noul", "instructions": "Is it spam?"}`. Add `"criteria": {"true": "...", "false": "..."}` when yes could be read two ways.
- `choice` picks one option: `{"type": "choice", "instructions": "Which team?", "criteria": {"billing": "charges, refunds", "shipping": "delivery", "other": "anything else"}}`. Add `"multiple": true` to allow several.
- `score` gives a level: `{"type": "score", "instructions": "How urgent?", "criteria": ["low", "medium", "high"]}`, lowest first.
- `number` reads a number: `{"type": "number", "instructions": "The total", "unit": "USD"}`. With `"range": [0, 100]` it estimates one instead.
- `text` and `date` read a span from the input.
- `box` and `boxes` locate something in exactly one picture.

## Writing good questions

1. One fact per question, phrased about the input: "Does the email ask for a refund?", not "Refund?".
2. A choice's options should cover every case. Add `other` rather than forcing a wrong pick.
3. Ask several questions about the same input in one call. They cost one pass.
4. Read the probability; don't round it in your head. 0.55 is a coin toss. When precision matters, threshold at 0.8 or above.
5. Questions answer only from the input. dcide knows nothing beyond what it is shown.

## Workflow for many items

1. Try the questions on two or three items with `ask` and check the answers look right.
2. Run `ask_each` over the glob. Use `yes_only` to filter, or the brief answers to sort. It refuses more than `limit` items (200 by default) rather than truncate. Narrow the glob or raise the limit.
3. Act on the results: move files, reply to messages, and so on. Spot-check the borderline ones (probabilities between 0.4 and 0.6) yourself.

## Flows

A flow is a series of questions in which each answer picks the next node, and the run finishes at an ending. Read the `guide` tool for the file format (sections: flows, questions, conditions, expressions, collections, tests, outputs, schema), and use `flow_examples` with `name` for a worked example. Then:

1. Write `NAME.flow.json` and run `flow_check` until it reports `ok`.
2. Run `flow_run` on a few inputs. The result shows the path the run took and each step's answers.
3. Write `NAME.tests.json`: inputs, each with the ending it should reach, and `assert` expressions for what it should have found. Give a node's `answers` to test the logic without the model. Run `flow_test` after every change to the flow. It reports which cases broke and which got fixed since the last run.
4. Keep what is worth keeping. A flow given as `flow_json` is gone once the model is unloaded, so save it as `NAME.flow.json`, with its tests beside it, and run it by path from then on.
5. When the flow runs others and the user will open it in the web page, or it goes to another machine, make one file of it with `flow_bundle` (`tests: true` adds its test set) and hand over that one. A browser cannot read the files beside a flow.

To ask the same of every file in a folder, or of every part of a long file, and then merge, check and report what was found, use one flow with `each` nodes rather than many runs: read `guide` with `{"section": "collections"}`, and start from the `review-code` example. To review a repository, give `flow_run` its folder in `files` (`include` and `exclude` narrow it; the flow's own `files` patterns say what it reads), and start from `review-repo`. Read `warnings` in what comes back: it says how many items failed. `flow_run` with `out_dir` writes its report; with `resume` it goes on from a run that failed or was stopped.

## The user can watch

Every call shows as it happens in the Agent tab of `dcide gui`, and of dcide's web page when it is served with `--http-activity`. When the user wants to see the work, tell them so: `dcide_status` says where, with the page's address. They can run your flows again, change them and save them, so read a flow file again before you edit it, and don't undo their changes.

## Pitfalls

- The first question can take a while. Loading the model takes seconds, and the first use on a machine downloads it (about 2 GB). `dcide_status` says whether it is downloaded and loaded. If a call times out during the download, call again: the download carries on in the background.
- Paths are relative to the folder the server was started in, usually the project root. Globs take `**` for any depth.
- Over HTTP (a remote dcide), files can't be named by path. Send `data` (base64) and `flow_json` instead, with the flows it runs in it (a bundle) or in `subflows`.
