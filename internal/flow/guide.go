package flow

import (
	"embed"
	"fmt"
	"strings"
)

//go:embed guide/*.md
var guideFS embed.FS

//go:embed schema/*.json
var schemaFS embed.FS

// GuideSections are the guide's parts, in the order to read them.
var GuideSections = []string{"flows", "questions", "conditions", "expressions", "collections", "tests", "outputs", "schema"}

// Guide is a section of the guide to writing flows, or all but the schemas
// when section is "".
func Guide(section string) (string, error) {
	switch section {
	case "":
		var parts []string
		for _, s := range GuideSections {
			if s == "schema" {
				continue
			}
			t, err := Guide(s)
			if err != nil {
				return "", err
			}
			parts = append(parts, strings.TrimSpace(t))
		}
		return strings.Join(parts, "\n\n") + "\n", nil
	case "expressions":
		return expressionsGuide(), nil
	case "schema":
		var b strings.Builder
		b.WriteString("# JSON Schemas\n")
		for _, s := range []string{"flow", "tests"} {
			t, err := Schema(s)
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "\nNAME.%s.json:\n\n```json\n%s```\n", s, t)
		}
		return b.String(), nil
	}
	b, err := guideFS.ReadFile("guide/" + section + ".md")
	if err != nil {
		return "", fmt.Errorf("the guide has no section %q; it has %s", section, strings.Join(GuideSections, ", "))
	}
	return string(b), nil
}

// Schema is the JSON Schema of flow files ("flow") or test sets ("tests").
func Schema(of string) (string, error) {
	b, err := schemaFS.ReadFile("schema/" + of + ".schema.json")
	if err != nil {
		return "", fmt.Errorf("there are schemas of flow and tests, not %q", of)
	}
	return string(b), nil
}

func expressionsGuide() string {
	var b strings.Builder
	b.WriteString(`# Expressions

"let", "with", "over", "result", an output's "value", a condition's "expr", a test's "assert", and {{...}} in questions and templates are expressions, in the language of expr-lang.org. They read:

- vars.NAME: a variable, or a param.
- answers.NODE.QUESTION: the whole answer object, ` + "`answers.read.spam.noul`" + `. A node whose id is not a plain word goes in brackets: ` + "`answers[\"review-memory\"].kind.choice`" + `. A sub-flow node has ending, result and its variables; an each node count, failed, collected, endings and errors.
- inputs: the run's files, {"file"} each. path: the nodes passed. ending: how the run ended, once it has.

A field of something missing is nil, not an error, but nil has no order: give it a value with ??, in brackets: ` + "`(answers.a.q.noul ?? 0) > 0.5`" + `.

Operators: + - * / % ** == != < <= > >= and or not in contains startsWith endsWith matches ?? and test ? a : b. Lists and objects: [1, 2], {"a": 1}. In a predicate a field is .name and the item itself #: ` + "`filter(vars.findings, .severity == \"high\" and .confidence > 0.6)`" + `. An object made there needs braces of its own: ` + "`map(vars.findings, { {\"file\": .file} })`" + `.

dcide's functions:

`)
	for _, f := range functions {
		fmt.Fprintf(&b, "- %s: %s.\n", f.use, f.help)
	}
	b.WriteString(`
And expr's own, among them: len, filter, map, count, any, all, none, one, find, sum, min, max, mean, reduce, sortBy(list, .field, "desc"), groupBy, uniq, first, last, take, concat, flatten, join, split, trim, lower, upper, replace, round, floor, ceil, abs, int, float, string, toJSON, fromJSON. There is no clock and no randomness: the same answers always give the same run.
`)
	return b.String()
}
