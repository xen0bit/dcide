package flow

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/domains"
)

// Case is a flow's case: its input.
type Case struct {
	Domain string         `json:"domain,omitempty"`
	ID     string         `json:"id"`
	Input  map[string]any `json:"input"`
}

// Check reports what is wrong with a case.
func (c Case) Check() error {
	if strings.TrimSpace(c.ID) == "" {
		return errors.New("a case has an id")
	}
	return nil
}

// LoadCase reads a case folder.
func LoadCase(folder string) (Case, error) {
	raw, err := domains.ReadCaseJSON(folder)
	if err != nil {
		return Case{}, err
	}
	var c Case
	if err := domains.StrictJSON(raw, &c); err != nil {
		return Case{}, fmt.Errorf("%s: %w", filepath.Join(folder, "case.json"), err)
	}
	if err := c.Check(); err != nil {
		return Case{}, fmt.Errorf("%s: %w", folder, err)
	}
	return c, nil
}

// Domain is the flow domain under flow file f.
func Domain(f *File, raw json.RawMessage) (harness.Domain[State], error) {
	if err := f.Err(); err != nil {
		return harness.Domain[State]{}, err
	}
	def, err := harness.DefinitionOf(f.Name, raw)
	if err != nil {
		return harness.Domain[State]{}, err
	}
	version := Version
	if f.Version != "" {
		version += "+" + f.Version
	}
	return harness.Domain[State]{
		Shared: harness.Shared{Name: Name, Version: version, Limits: f.Limits, Definition: &def},
		CaseID: func(folder string) (string, error) {
			c, err := LoadCase(folder)
			return c.ID, err
		},
		Load: func(_ context.Context, folder string) (harness.Machine[State], error) {
			c, err := LoadCase(folder)
			if err != nil {
				return nil, err
			}
			return NewMachine(f, f.Start, c.Input), nil
		},
		Outcome: func(r harness.RunResult[State]) any { return OutcomeOf(f, r.State, r.Ended) },
	}, nil
}

// Open reads a flow file, by path or by the name of an example flow.
func Open(nameOrPath string) (*File, json.RawMessage, error) {
	if nameOrPath == "" {
		return nil, nil, errors.New("the flow domain runs a flow file: give --flow <file>, or one of the example flows: " + strings.Join(ExampleFlows(), ", "))
	}
	var raw []byte
	if !strings.ContainsAny(nameOrPath, `/\.`) {
		raw, _ = fs.ReadFile(examples, "examples/flows/"+nameOrPath+".json")
	}
	if raw == nil {
		b, err := os.ReadFile(nameOrPath)
		if err != nil {
			return nil, nil, err
		}
		raw = b
	}
	f, err := Parse(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", nameOrPath, err)
	}
	if err := f.Err(); err != nil {
		return nil, nil, fmt.Errorf("%s: %w", nameOrPath, err)
	}
	return f, raw, nil
}

//go:embed examples
var examples embed.FS

// ExampleFlows are the names of the flows that come with the domain.
func ExampleFlows() []string {
	ents, _ := examples.ReadDir("examples/flows")
	var out []string
	for _, e := range ents {
		out = append(out, strings.TrimSuffix(e.Name(), ".json"))
	}
	return out
}

func init() {
	sub, _ := fs.Sub(examples, "examples")
	domains.Register(domains.Setup{
		Name:    Name,
		Summary: "Run a flow drawn in the Flow tab: a graph of question, pick, rule, set, child and end nodes",
		Flags:   []domains.Flag{{Name: "flow", Value: "file", Usage: "the flow file, or an example flow: " + strings.Join(ExampleFlows(), ", "), File: true}},
		New: func(flags map[string]string) (harness.Runner, error) {
			f, raw, err := Open(flags["flow"])
			if err != nil {
				return nil, err
			}
			d, err := Domain(f, raw)
			if err != nil {
				return nil, err
			}
			return harness.RunnerOf(d), nil
		},
		NewCase: func(id string) json.RawMessage {
			b, _ := json.MarshalIndent(Case{Domain: Name, ID: id, Input: map[string]any{"text": "The input the flow reads."}}, "", "  ")
			return b
		},
		CheckCase: func(raw json.RawMessage) error {
			var c Case
			if err := domains.StrictJSON(raw, &c); err != nil {
				return err
			}
			return c.Check()
		},
		Examples: sub,
	})
}
