# Questions

The "questions" object maps your names to these. All of a node's (or an ask's) cost one pass over the input.

- `{"type": "noul", "instructions": "Is it about billing?"}` gives `{"noul": P(yes)}`. Optional `"criteria": {"true": "what yes means", "false": "what no means"}`.
- `{"type": "choice", "instructions": "Which team?", "criteria": {"billing": "charges and refunds", "shipping": null}}` gives `{"choice", "confidence", "probabilities"}`. With `"multiple": true`, any number of them: `{"choices", "probabilities"}`.
- `{"type": "score", "instructions": "How urgent?", "criteria": ["low", "medium", "high"]}`, lowest first, gives `{"score": level from 0, "confidence", "probabilities", "legend"}`.
- `{"type": "number", "instructions": "The total charged", "unit": "USD"}` reads a number: `{"number", "found", "span", "lines", "text", "unit"}`. With `"range": [0, 100]` (and `"step"`) it estimates one: `{"number", "interval": [p10, p90]}`.
- `{"type": "text", "instructions": "The order number"}` and `{"type": "date", ...}` read a piece of the input: `{"text" or "date", "found", "span", "lines"}`.
- `{"type": "box", "instructions": "The dog"}` and `{"type": "boxes", ..., "max": 5}` locate things in exactly one picture.

Where a read is:

- "lines" is `[first, last]`, counted from 1, in the text as it was read. For a plain text file those are the file's own lines, in a window of it too. A document's (Word, PDF) are of the text taken out of it.
- "span" is `[from, to)` in characters of the text that was read, from 0: of the window's text, when a window was read.
- A read of JSON has "path" (a JSON pointer) in place of "lines", as JSON is laid out anew before it is read, and its "span" is in that layout.

A read points at one piece, of at most 512 tokens. For several pieces of evidence ask a question for each, or run over windows of the file and collect what each finds. For the lines around one, use snippet() in an expression.
