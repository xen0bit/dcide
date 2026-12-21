package session

import (
	"bufio"
	"context"
	"errors"
	"io"
	"strconv"
	"strings"
	"sync"

	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
)

// Batch modes: what each item of a batch is.
const (
	EachPaths = "paths" // a file named on a line of the list
	EachLines = "lines" // a line of the list, as text
	EachJSONL = "jsonl" // a line of the list, as JSON
	EachFiles = "files" // each of Files
)

// BatchModes lists every batch mode.
var BatchModes = []string{EachPaths, EachLines, EachJSONL, EachFiles}

// BatchSpec is a batch: the same questions asked of many items.
type BatchSpec struct {
	Mode string
	// List is the paths, lines or JSONL items; Null says they end in NUL
	// rather than newline. Unused for EachFiles.
	List io.Reader
	Null bool
	// Files are EachFiles' items.
	Files []string
	// Shared go with every item, after it.
	Shared []input.Source
	// Kind is input.JSON to read EachLines' lines as JSON.
	Kind input.Kind
	// Jobs is how many items are in flight at once (at least 1).
	Jobs int
	// Unordered reports items as they finish rather than in input order.
	Unordered bool
	// FailFast stops at the first item that fails.
	FailFast bool
	// Total is how many items there are, when known, for progress (0:
	// not known; EachFiles' is len(Files)).
	Total int
}

// Item is one input of a batch, and its place in it.
type Item struct {
	Index   int
	Name    string // how errors name it: the path, or "line N"
	Shown   string // how output names it: the path, or the line itself
	Line    int    // its line in the list, for lines and jsonl
	Sources []input.Source
}

// Outcome is an item's result, or why it failed.
type Outcome struct {
	Item
	Result *engine.Result
	Err    error
}

// RunBatch asks a of every item spec names, up to spec.Jobs at once, and
// calls emit with each outcome, in input order unless spec.Unordered,
// from the calling goroutine. Items stopped by FailFast or by ctx ending
// are not reported. It returns once every item is reported; the error is
// the list's, if reading it failed (other than by being cancelled).
//
// It reports its progress as a loop of rows; one at a time, each row's
// own progress is reported inside it.
func RunBatch(ctx context.Context, a Asker, spec BatchSpec, work func([]input.Source) Work, emit func(Outcome)) error {
	jobs := max(spec.Jobs, 1)
	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	total := spec.Total
	if total == 0 && spec.Mode == EachFiles {
		total = len(spec.Files)
	}
	reported := 0
	progress.Count(parent, "row", 0, total, "")
	askCtx := progress.Inside(ctx)
	if jobs > 1 {
		askCtx = progress.Detach(ctx)
	}

	items := make(chan Item)
	readErr := make(chan error, 1)
	go func() {
		defer close(items)
		readErr <- produce(ctx, spec, items)
	}()

	slots := make(chan struct{}, jobs) // items in flight or waiting to be reported
	results := make(chan Outcome)
	var wg sync.WaitGroup
	go func() {
		for it := range items {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				continue // drain
			}
			wg.Add(1)
			go func(it Item) {
				defer wg.Done()
				res, err := a.Ask(askCtx, work(it.Sources))
				results <- Outcome{it, res, err}
			}(it)
		}
		wg.Wait()
		close(results)
	}()

	stopped := false
	report := func(oc Outcome) {
		// Items cancelled by --fail-fast or an interrupt are not failures
		// of their own.
		if (stopped || parent.Err() != nil) && errors.Is(oc.Err, context.Canceled) {
			return
		}
		emit(oc)
		reported++
		progress.Count(parent, "row", reported, total, "")
	}
	pending := map[int]Outcome{}
	next := 0
	for oc := range results {
		if spec.Unordered {
			report(oc)
			<-slots
		} else {
			pending[oc.Index] = oc
			for {
				p, ok := pending[next]
				if !ok {
					break
				}
				delete(pending, next)
				report(p)
				<-slots
				next++
			}
		}
		if oc.Err != nil && spec.FailFast && !stopped {
			stopped = true
			cancel()
		}
	}
	if err := <-readErr; err != nil && !errors.Is(err, context.Canceled) {
		return err
	}
	return nil
}

// produce sends the batch's items: Files for EachFiles, else the list's
// lines (or NUL-separated items), each with the shared inputs after it.
func produce(ctx context.Context, spec BatchSpec, out chan<- Item) error {
	send := func(it Item) bool {
		select {
		case out <- it:
			return true
		case <-ctx.Done():
			return false
		}
	}
	if spec.Mode == EachFiles {
		for i, f := range spec.Files {
			srcs := append([]input.Source{{Name: f, Path: f}}, spec.Shared...)
			if !send(Item{Index: i, Name: f, Shown: f, Sources: srcs}) {
				return ctx.Err()
			}
		}
		return nil
	}
	sep := byte('\n')
	if spec.Null {
		sep = 0
	}
	br := bufio.NewReader(spec.List)
	index, line := 0, 0
	for {
		raw, err := br.ReadString(sep)
		if len(raw) > 0 {
			line++
			text := strings.TrimSuffix(raw, string(sep))
			if !spec.Null {
				text = strings.TrimSuffix(text, "\r")
			}
			if strings.TrimSpace(text) != "" {
				var primary input.Source
				name := text
				switch spec.Mode {
				case EachPaths:
					primary = input.Source{Name: text, Path: text}
				case EachLines:
					name = "line " + strconv.Itoa(line)
					primary = input.Source{Name: name, Data: []byte(text), Kind: input.Text}
					if spec.Kind == input.JSON {
						primary.Kind = input.JSON
					}
				case EachJSONL:
					name = "line " + strconv.Itoa(line)
					primary = input.Source{Name: name, Data: []byte(text), Kind: input.JSON}
				}
				srcs := append([]input.Source{primary}, spec.Shared...)
				it := Item{Index: index, Name: name, Shown: text, Sources: srcs}
				if spec.Mode != EachPaths {
					it.Line = line
				}
				if !send(it) {
					return ctx.Err()
				}
				index++
			}
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
}
