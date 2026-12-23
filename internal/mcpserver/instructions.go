package mcpserver

// instructions is the guidance a connected client hands its model.
const instructions = `dcide answers typed questions about text, JSON, documents, pictures, video and sound with calibrated probabilities, using a small decision model on this machine. It reads the input once and scores every question in that pass: a fraction of a second per input on a CPU, no tokens of yours spent reading the input. It classifies, rates, picks and reads values out; it never writes prose or reasons step by step.

Reach for it when:
- you would otherwise read many items to sort, filter or label them (ask_each over a glob: which of 300 photos show a receipt, which log lines are worth paging for, which tickets are refunds);
- the input is a picture, a video or a recording you cannot cheaply read yourself;
- you want a probability rather than a guess, to set a threshold on;
- a decision is a fixed series of questions: a flow (flow_run, flow_test);
- the same questions go to every file of a folder, or every window of a long file, and the findings should be merged, checked again and reported: a flow with each nodes.
Do not use it for open-ended questions, summaries, or anything needing world knowledge beyond the input.

Writing questions: one fact per question, phrased about the input ("Does the email ask for money back?"), with criteria saying what each answer means when it could be read two ways. Choices need options that cover the cases (add "other"). Several questions about one input go in one call: they cost one pass.

If the first call is slow, the model is loading (seconds) or being downloaded on first use (about 2 GB): dcide_status says which. Before writing a flow or a test set, read the guide tool: every node kind, conditions, expressions, running over files and findings, test assertions, reports, and JSON Schemas.

The user can watch your calls as you make them, in the Agent tab of the dcide window (dcide gui) or web page (dcide_status gives its address when it is served), and run, change and save the flows you make. Save a flow worth keeping as NAME.flow.json, its test set beside it, and run it by its path: one given as flow_json is gone once the model is unloaded. Read the file again before you change it, as the user may have edited it.

` + guide

// remoteNote is added over HTTP, where inputs come in the request.
const remoteNote = `
Over HTTP this server reads nothing of its disk for you: give inputs as text, json or data (base64), and flows as flow_json.`

// guide is the reference: question types and flows.
const guide = `Question types (the "questions" object maps your names to these):
- {"type": "noul", "instructions": "Is it about billing?"} -> {"noul": P(yes)}. Optional "criteria": {"true": "what yes means", "false": "what no means"}.
- {"type": "choice", "instructions": "Which team?", "criteria": {"billing": "charges and refunds", "shipping": "delivery"}} -> {"choice", "confidence", "probabilities"}. "multiple": true picks any number: {"choices", "probabilities"}. criteria may be a list of names.
- {"type": "score", "instructions": "How urgent?", "criteria": ["low", "medium", "high"]} (lowest first) -> {"score", "confidence", "probabilities", "legend"}.
- {"type": "number", "instructions": "The total charged", "unit": "USD"} reads a number from the input -> {"number", "found", "span", "lines", "text", "unit"}. With "range": [0, 100] (and "step") it estimates one instead -> {"number", "interval": [p10, p90]}.
- {"type": "text", "instructions": "The order number"} and {"type": "date", ...} read a span -> {"text"|"date", "found", "span", "lines"}; a date comes as ISO 8601, and "lines" is [first, last] in a text, from 1.
- {"type": "box", "instructions": "The dog"} / {"type": "boxes", ..., "max": 5} locate things in exactly one picture -> {"box": [x0, y0, x1, y1], "found"} as fractions of the picture.

Flows: a flow file (NAME.flow.json) is {"name", "summary", "start": "<node id>", "nodes": [...], "inputs": [sample inputs]}. Nodes:
- {"id": "start", "kind": "start", "next": "read"}
- {"id": "read", "kind": "ask", "questions": {<question object>}, "inputs": ["only these inputs, by name; all when absent"], "branches": [{"when": [<cond>, ...], "to": "<node>"}], "next": "<node when no branch holds>"}
- {"id": "check", "kind": "rule", "branches": [...], "next": "..."}: branches on answers so far and variables, without the model
- {"id": "count", "kind": "set", "set": {"flag": true}, "add": {"missing": 1}, "let": {"risk": "<expression>"}, "next": "..."}: variables
- {"id": "sub", "kind": "flow", "flow": "other.flow.json", "branches": [{"when": [{"ref": "ending", "is": "ok"}], "to": "..."}], "next": "..."}
- {"id": "scan", "kind": "each", "over": "windows(inputs, 200, 20)", "flow": "scan.flow.json", "collect": "findings", "next": "..."}: runs a flow over every file, window or finding, and lists the results
- {"id": "group", "kind": "jq", "jq": ".vars.findings | group_by(.file)", "into": "by_file", "next": "..."}: reshapes what the run has with a jq program
- {"id": "refund", "kind": "end", "ending": "refund"}
A condition is {"ref": "<question>" | "<node>.<question>" | "vars.<name>" | "ending", and any of: "is": "yes" | "no" | an option | a level | a value, "above": n, "below": n, "found": bool, "answered": bool, "not": true}; or {"expr": "<expression>"}. "above"/"below" test P(yes), an option's probability (with "is"), a score's level index, a number, or a count of boxes. Branches are tried in order; the first whose conditions all hold is taken. "is" picks the likeliest option however unlikely: add "above" to ask for more.
A test set (NAME.tests.json) is {"flow": "NAME.flow.json", "cases": [{"name", "inputs": [{"path": "..."} | {"text": "..."}], "expect": "<ending>", "assert": ["<expression>"], "answers": {<fixed answers, by node>}}]}. To review a repository, give flow_run its folder in "files"; the flow's own "files": ["*.c", "!test"] says which files it reads. The guide tool has the rest: expressions, params, results, outputs. Check a new flow with flow_check, then try it with flow_run, then write a test set and run flow_test after every change.`
