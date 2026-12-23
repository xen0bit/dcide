# Collections: running over files and findings

An each node runs another flow once for each item of a list, in order, one at a time:

    {"id": "scan", "kind": "each", "over": "inputs", "flow": "scan.flow.json",
     "as": "item", "with": {"strict": "true"}, "collect": "findings",
     "on_error": "skip", "branches": [...], "next": "..."}

- "over" is an expression that gives a list:
  - `inputs`: the run's files, `{"file": "src/a.c"}` each, named from the folder dcide runs in. Give a run a folder to have it read the files in it (see the flows section).
  - `windows(inputs, 200, 20)`: files longer than 200 lines in pieces of 200 that overlap by 20, `{"file", "window": [from, to]}`. Answers still count lines from the start of the file.
  - `vars.findings`, or any list: `filter(vars.findings, .severity != "low")`.
- The flow gets the item as the variable "as" names ("item" by default) and the values in "with". It should list them in its "params".
- What it reads: an item with a "file" has the flow read that file alone (that "window" of it, if it has one), and any inline text. So a flow over findings reads the file each is in. Any other item leaves it every input.
- "result", on the flow it runs, is an expression worked out as each run ends: `ending == "found" ? {"file": vars.item.file, "lines": answers.look.line.lines, "kind": value(answers.look.kind)} : nil`. The results are listed in the variable "collect" names: a list adds its items, nil adds nothing. Without a "result", each run gives `{"item", "ending", "vars"}`.
- "on_error": "fail" (the default) stops the run; "skip" goes on; "collect" goes on, and lists `{"item", "error"}` among the results. When every run fails, so does this one, whatever "on_error" says. When some do, the run ends as it would, with a warning: "scan: 3 of 4 items failed". Say so in the report too, with `answers.scan.failed`.
- Its answers are `count`, `failed`, `collected`, `endings` (`{"clean": 7}`) and `errors`.

The model does not see variables. Say what a question needs of a finding in the question: `"Can untrusted input reach line {{vars.item.lines[0]}}, {{vars.item.text}}?"`.

A review, in steps: an each over windows(inputs, ...) collects raw findings; a set node dedupes them, `dedupe(vars.raw, "file", "kind", "lines")`; an each over those verifies them, each result being `merge(vars.item, {"verdict": ...})`; then outputs.

A list has no fields: `vars.findings.lines` is an error. Ask its items, `map(vars.findings, .lines)`, or one of them, `vars.findings[0].lines`.

## Reshaping with jq

For what expressions are clumsy at, such as grouping, joining lists and pairing items, a jq node runs a jq program over the run and keeps its value in a variable:

    {"id": "group", "kind": "jq", "into": "by_file", "next": "...",
     "jq": ["[.vars.findings | group_by(.file)[]",
            " | {file: .[0].file, count: length, worst: (map(.confidence) | max)}]"]}

- It reads `.vars`, `.answers.NODE.QUESTION` (`.answers["my-node"].q.noul` when the id has a dash), `.inputs` (`{"file"}` each) and `.path` (the nodes run so far).
- It must give one value: put several in `[ ]`.
- Every pair of findings, to ask about each with an each node: `.vars.findings as $f | [range($f | length) as $i | range($i + 1; $f | length) as $j | {file: $f[$i].file, a: $f[$i], b: $f[$j]}]`.
- It is jq as gojq has it. It reaches no file, network, clock or environment, and has no modules.

To find duplicates that share no lines, run an each over the findings with a question that quotes the others: `"Is this the same problem as one of these? {{for f in vars.others}}..."`.

A long run that is stopped, or fails, is kept in the history with what it did so far: `dcide flow replay ID`, or flow_run with "resume": ID, goes on from there. Items are matched by what they are, so a list with more in it only runs the new ones. It does not notice that a file's text has changed.
