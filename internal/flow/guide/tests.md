# Test sets

NAME.tests.json, beside the flow:

    {"flow": "NAME.flow.json", "cases": [
      {"name": "refund", "inputs": [{"path": "emails/refund.txt"}], "expect": "refund"},
      {"name": "rubric", "tags": ["logic"], "inputs": [{"path": "a.c"}],
       "answers": {"scan/look": {"bad": 0.9, "kind": "memory", "line": {"text": "strcpy(a, b);", "lines": [12, 12]}}},
       "vars": {"strict": true},
       "expect": "critical",
       "assert": ["passes(\"scan\", \"rate\")", "vars.severity == \"critical\"",
                  "overlaps(vars.findings[0], [10, 14])"]}]}

Everything a case gives must hold:

- "expect": the ending.
- "expect_error": part of the error the run stops with.
- "assert": expressions that must be true once the run is over. Besides what every expression has (vars, answers, path, ending) they see `result`, `outputs["report.md"]`, `error`, and `runs("scan")`: an each or sub-flow node's runs, `{"item", "ending", "path", "answers", "vars", "result", "error"}` each. One that fails says what the values it names were.

"answers" fixes a node's answers, so its logic is tested without the model: by node id, or "review/scan" for node scan of the flow that node review runs. An object is used every time the node is asked; a list, one a time. Give every question of the node. In short form: true, false or P(yes); an option, or {"option": probability}; a level, or its index; a number; text, or {"text", "lines"}; null for a read that finds nothing. Boxes are written whole. Nodes not named ask the model. A test set that fixes every answer loads no model.

A flow file can hold its cases itself, under "tests", as a bundle made with `--tests` does: `dcide flow test NAME.flow.json` runs them.

"vars" are the flow's params. "tags" pick cases: `dcide flow test T.tests.json --tag logic`, or `--name rubric`.
