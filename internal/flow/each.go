package flow

import (
	"path"
	"slices"
	"strings"
)

// A flow run over each of several files, on its own: one run a file, all
// with the same batch id.

// ItemName is what an ask node's inputs list calls the file a run over
// each file is about, whatever the file is called.
const ItemName = "item"

// textName is the text box's, and --state's, input name.
const textName = "text"

// ReadBy reports whether a node whose inputs list is names reads in: every
// input when it is empty, else those it names.
func (in Input) ReadBy(names []string) bool {
	name := in.Label() // a folder's file is named by its path, or its name
	return len(names) == 0 || containsFold(names, name) || containsFold(names, path.Base(name)) || in.Item && containsFold(names, ItemName)
}

// Each is ins as one run's inputs for each file among them: the file,
// marked as the item, and the texts, which go with every file. It is nil
// when there is no file.
func Each(ins []Input) [][]Input {
	var shared []Input
	for _, in := range ins {
		if !in.isFile() {
			in.Item = false
			shared = append(shared, in)
		}
	}
	var out [][]Input
	for _, in := range ins {
		if in.isFile() {
			in.Item = true
			out = append(out, append([]Input{in}, shared...))
		}
	}
	return out
}

func (in Input) isFile() bool { return in.Path != "" || in.Data != nil }

// NamesFiles reports whether an ask node of f names a file it reads, so
// that its files are read together, by one run, unless told otherwise; or
// goes over them itself, with an each node.
func (f *Flow) NamesFiles() bool {
	for _, n := range f.Nodes {
		if n.Kind == KindEach {
			return true
		}
		if n.Kind == KindAsk && slices.ContainsFunc(n.Inputs, func(s string) bool {
			return !strings.EqualFold(s, ItemName) && !strings.EqualFold(s, textName)
		}) {
			return true
		}
	}
	return false
}

// TextClash is the first ask node that would read two of texts, a run's
// text inputs, at once ("" for none): the model reads one a question.
func (f *Flow) TextClash(texts []Input) string {
	for _, n := range f.Nodes {
		if n.Kind != KindAsk {
			continue
		}
		reads := 0
		for _, in := range texts {
			if in.ReadBy(n.Inputs) {
				reads++
			}
		}
		if reads > 1 {
			return n.ID
		}
	}
	return ""
}
