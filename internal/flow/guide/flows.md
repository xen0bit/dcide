# Flows

A flow file, NAME.flow.json, is questions that branch on their answers:

    {"name", "summary", "start": "<node id>", "nodes": [...],
     "inputs": [sample inputs], "max_steps": 100,
     "params": [...], "result": "<expression>", "outputs": {...}, "files": ["*.c", "!test"]}

Nodes. Every one has "id" (a word), "kind", and may have "title".

- `{"id": "start", "kind": "start", "next": "read"}`: where runs begin.
- `{"id": "read", "kind": "ask", "questions": {...}, "inputs": ["only these, by name"], "branches": [...], "next": "..."}`: asks the model. See the questions section. One node reads at most one text (and any pictures), so a flow over two texts asks about each in its own node, or runs over each with an each node.
- `{"id": "check", "kind": "rule", "branches": [...], "next": "..."}`: branches without the model.
- `{"id": "count", "kind": "set", "set": {"flag": true}, "add": {"missing": 1}, "let": {"severity": "<expression>"}, "next": "..."}`: gives variables constants, adds to them, or computes them.
- `{"id": "sub", "kind": "flow", "flow": "other.flow.json", "with": {"param": "<expression>"}, "branches": [...], "next": "..."}`: runs another flow on the same inputs.
- `{"id": "scan", "kind": "each", "over": "inputs", "flow": "scan.flow.json", "collect": "findings", "next": "..."}`: runs a flow once for each file or list item. See the collections section.
- `{"id": "group", "kind": "jq", "jq": ".vars.findings | group_by(.file)", "into": "by_file", "next": "..."}`: reshapes what the run has, with a jq program. See the collections section.
- `{"id": "refund", "kind": "end", "ending": "refund"}`: ends the run.

"branches" is `[{"when": [<condition>, ...], "to": "<node>"}]`, on ask, rule, flow and each nodes: tried in order, the first whose conditions all hold is taken, else "next".

"let" goes on any node but start and end. It is worked out when the node has done its work and before its branches are tried, so an ask node can both ask and derive. None of a node's lets sees another's.

A question's instructions and criteria can hold {{expressions}}: `"Is the problem at line {{vars.item.lines[0]}} real?"`.

A flow over many files can be given a folder, such as a repository: `dcide flow run review.flow.json ./repo`, or a folder in flow_run's "files". "files" says which of the folder's files it reads: `*.c` is a name at any depth, `src/**/*.py` a path from the folder, and `!test` leaves out a file or a whole folder. Without it, every text file is read. Dot folders, node_modules, vendor, binaries and what git ignores are always left out. `--include` and `--exclude` ("include" and "exclude") stand in for a flow's own patterns. Files given by name are read whatever the patterns say.

A run that meets trouble with the model itself, such as a GPU error, stops, and can be gone on with. A model that cannot answer one of the flow's question types, or its sub-flows', is refused before anything is asked.

Work on a flow by checking it (flow_check), running it (flow_run), then writing a test set (flow_test) and running that after every change.
