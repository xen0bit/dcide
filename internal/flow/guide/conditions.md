# Conditions

A condition is `{"ref": ..., <tests>}` or `{"expr": "<expression>"}`; a branch's must all hold.

"ref" is a question of the node itself (`"spam"`), another node's (`"read.spam"`), a variable (`"vars.risk"`), how a sub-flow ended (`"ending"`, or `"sub.ending"`), a sub-flow's variable or result (`"sub.severity"`, `"sub.result"`), or an each node's `"scan.count"`, `"scan.failed"` or `"scan.collected"`.

Tests; all that are given must hold:

- `"is"`: "yes" or "no", an option, a level, or a value. A choice is its likeliest option **however unlikely**: 0.28 is enough when the others are lower.
- `"above"`, `"below"`: compare P(yes), the probability of the option "is" names, a score's level index, a number, a count of boxes. So `{"ref": "verdict", "is": "real", "above": 0.6}` needs real to be the choice, and at more than 0.6.
- `"found"`: whether a read or a box was found.
- `"answered"`: whether there is an answer at all. With a node's id as "ref", whether the run passed through it: `{"ref": "review-memory", "answered": true}`.
- `"not": true` turns the result over. Mind that a question never asked fails every test but answered and found, so with "not" it passes.

Send the unsure ones elsewhere by testing both ends: a branch for above 0.7, one for below 0.3, and "next" for the rest, to a tie-breaker or a person.

`{"expr": "..."}` holds when the expression is true: use it for or, for comparing two answers, and for lists.

A run's record says why each branch was not taken, in its steps' "missed": the condition, and what there was instead ("no, yes at 0.42", "never answered").
