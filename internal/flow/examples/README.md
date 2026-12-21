# Example flows

Each folder is a flow, the inputs it was made for, and a test set
(`*.tests.json`) saying which ending each input should reach.

- `support-triage`: sorts support emails (text) into ignore, escalate,
  refund, billing and queue.
- `grade-memo`: grades a decision memo (text, or a Word file) against a
  rubric, counting missing items in a variable.
- `check-receipt`: checks an expense photo (a picture): is it a receipt, is
  its total over $100, and where the total is printed.

Copy them out with `dcide flow examples DIR`, or open them from the Flows
tab's library.
