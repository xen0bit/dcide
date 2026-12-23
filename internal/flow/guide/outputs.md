# Outputs: reports

A flow's "outputs" are files it makes as it ends, by name:

    "outputs": {
      "findings.json": {"value": "vars.findings"},
      "report.md": {"template": [
        "# {{len(vars.findings)}} findings",
        "{{for f in vars.findings}}",
        "## {{f.title}} ({{f.severity}})",
        "{{f.file}}:{{f.lines[0]}}",
        "```",
        "{{snippet(f.file, f.lines, 2)}}",
        "```",
        "{{end}}"]}}

- "value" is an expression, written as JSON.
- "template" is text, or a list of lines. `{{expression}}` writes a value, `{{for x in list}} ... {{end}}` repeats, `{{if test}} ... {{else}} ... {{end}}` chooses. One of those alone on its line leaves no line behind.

Outputs are the same every time for the same answers, so a test can assert what they contain. dcide writes no prose: hand findings.json to whoever writes it up or fixes it.

`dcide flow run FLOW --out DIR` writes them into DIR; flow_run does with "out_dir", and returns their text without it. Only the flow that was run makes outputs, not the flows it runs.
