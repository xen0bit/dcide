package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
)

// Batch modes: what --each reads.
const (
	eachPaths = "paths" // stdin: one file path an item
	eachLines = "lines" // stdin: one text state an item
	eachJSONL = "jsonl" // stdin: one JSON state an item
	eachFiles = "files" // each -f FILE is an item
)

// item is one input of a batch, and its place in it.
type item struct {
	index   int
	name    string // how errors name it: the path, or "line N"
	shown   string // how output names it: the path, or the line itself
	line    int    // its stdin line, for lines and jsonl
	sources []input.Source
}

type outcome struct {
	item
	res *engine.Result
	err error
}

// runBatch asks the same questions of every item --each names, with one
// model for all of them: the loaded one, or one this call loads once.
// Items are read as they arrive, up to --jobs are in flight, and results
// come out in input order (or as they finish, with --unordered).
func runBatch(ctx context.Context, env Env, o *options, fs *pflag.FlagSet, stdin *stdinReader, kind input.Kind, jobOf func([]input.Source) work) (int, error) {
	if o.jobs < 1 {
		return ExitError, usagef("--jobs is 1 or more")
	}
	var shared []input.Source
	switch o.each {
	case eachPaths, eachLines, eachJSONL:
		if stdin.used != "" {
			return ExitError, usagef("--each %s reads its list from stdin, which is already %s", o.each, stdin.used)
		}
		for _, f := range o.files {
			if f == "-" {
				return ExitError, usagef("--each %s reads its list from stdin, so -f - cannot also be stdin", o.each)
			}
			shared = append(shared, input.Source{Name: f, Path: f})
		}
		stdin.used = "the --each list"
	case eachFiles:
		if len(o.files) == 0 {
			return ExitError, usagef("--each files asks of each -f FILE; give some")
		}
		for _, f := range o.files {
			if f == "-" {
				return ExitError, usagef("--each files reads files; -f - is not one")
			}
		}
	default:
		return ExitError, usagef("--each is paths, lines, jsonl or files, not %q", o.each)
	}
	if o.hasState {
		shared = append(shared, input.Source{Name: "--state", Data: []byte(o.state)})
	}
	if o.invert && !o.exitCode {
		return ExitError, usagef("--invert-match goes with --exit-code")
	}

	a, err := chooseAsker(ctx, env, o, fs)
	if err != nil {
		return ExitError, err
	}
	defer a.close()

	parent := ctx
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	items := make(chan item)
	readErr := make(chan error, 1)
	go func() {
		defer close(items)
		readErr <- produce(ctx, env.Stdin, o, kind, shared, items)
	}()

	w := &batchWriter{env: env, o: o, start: time.Now(), ctx: parent}
	slots := make(chan struct{}, o.jobs) // items in flight or waiting to print
	results := make(chan outcome)
	var wg sync.WaitGroup
	go func() {
		for it := range items {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				continue // drain
			}
			wg.Add(1)
			go func(it item) {
				defer wg.Done()
				res, err := a.ask(ctx, jobOf(it.sources))
				results <- outcome{it, res, err}
			}(it)
		}
		wg.Wait()
		close(results)
	}()

	pending := map[int]outcome{}
	next := 0
	for oc := range results {
		if o.unordered {
			w.write(oc)
			<-slots
		} else {
			pending[oc.index] = oc
			for {
				p, ok := pending[next]
				if !ok {
					break
				}
				delete(pending, next)
				w.write(p)
				<-slots
				next++
			}
		}
		if oc.err != nil && o.failFast && !w.stopped {
			w.stopped = true
			cancel()
		}
	}
	w.done()
	if err := <-readErr; err != nil && !errors.Is(err, context.Canceled) {
		return ExitError, fmt.Errorf("reading the --each list: %w", err)
	}
	if parent.Err() != nil {
		return ExitError, fmt.Errorf("interrupted after %d items", w.total)
	}
	if w.total == 0 {
		_, _ = fmt.Fprintln(env.Stderr, "dcide: --each found no items")
	}
	switch {
	case w.failed > 0:
		return ExitError, nil // each failure was reported as it happened
	case o.exitCode && w.matched == 0:
		return ExitNo, nil
	}
	return ExitOK, nil
}

// produce sends the batch's items: -f files for --each files, else stdin's
// lines (or NUL-separated items), each with the shared inputs after it.
func produce(ctx context.Context, r io.Reader, o *options, kind input.Kind, shared []input.Source, out chan<- item) error {
	send := func(it item) bool {
		select {
		case out <- it:
			return true
		case <-ctx.Done():
			return false
		}
	}
	if o.each == eachFiles {
		for i, f := range o.files {
			srcs := append([]input.Source{{Name: f, Path: f}}, shared...)
			if !send(item{index: i, name: f, shown: f, sources: srcs}) {
				return ctx.Err()
			}
		}
		return nil
	}
	sep := byte('\n')
	if o.null {
		sep = 0
	}
	br := bufio.NewReader(r)
	index, line := 0, 0
	for {
		raw, err := br.ReadString(sep)
		if len(raw) > 0 {
			line++
			text := strings.TrimSuffix(raw, string(sep))
			if !o.null {
				text = strings.TrimSuffix(text, "\r")
			}
			if strings.TrimSpace(text) != "" {
				var primary input.Source
				name := text
				switch o.each {
				case eachPaths:
					primary = input.Source{Name: text, Path: text}
				case eachLines:
					name = "line " + strconv.Itoa(line)
					primary = input.Source{Name: name, Data: []byte(text), Kind: input.Text}
					if kind == input.JSON {
						primary.Kind = input.JSON
					}
				case eachJSONL:
					name = "line " + strconv.Itoa(line)
					primary = input.Source{Name: name, Data: []byte(text), Kind: input.JSON}
				}
				srcs := append([]input.Source{primary}, shared...)
				it := item{index: index, name: name, shown: text, sources: srcs}
				if o.each != eachPaths {
					it.line = line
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

// batchWriter prints each item's result as it is settled, and keeps count.
type batchWriter struct {
	env   Env
	o     *options
	start time.Time
	ctx   context.Context // the caller's: done when interrupted

	total, failed, matched int
	progress               bool
	// stopped is --fail-fast having cancelled the rest: their cancellations
	// are not failures of their own.
	stopped bool
}

func (w *batchWriter) write(oc outcome) {
	if (w.stopped || w.interrupted()) && errors.Is(oc.err, context.Canceled) {
		return
	}
	w.total++
	w.clearProgress()
	if oc.err != nil {
		w.failed++
		// An input error names its input already.
		msg := strings.TrimPrefix(oc.err.Error(), oc.name+": ")
		_, _ = fmt.Fprintf(w.env.Stderr, "dcide: %s: %s\n", oc.name, msg)
		if !w.o.exitCode && !w.o.answer {
			_ = writeJSON(w.env.Stdout, batchRecord{Input: oc.shown, Line: oc.line, Error: msg}, false)
		}
		w.showProgress()
		return
	}
	res := oc.res
	switch {
	case w.o.exitCode:
		code, err := verdict(res.Answers[res.Names[0]], w.o.threshold)
		if err != nil {
			w.failed++
			_, _ = fmt.Fprintf(w.env.Stderr, "dcide: %s: %v\n", oc.name, err)
			break
		}
		if (code == ExitOK) != w.o.invert {
			w.matched++
			_, _ = fmt.Fprintln(w.env.Stdout, oc.shown)
		}
	case w.o.answer:
		fields := []string{tsvEscape(oc.shown)}
		for _, n := range res.Names {
			s, err := scalar(res.Answers[n])
			if err != nil {
				s = ""
			}
			fields = append(fields, tsvEscape(s))
		}
		_, _ = fmt.Fprintln(w.env.Stdout, strings.Join(fields, "\t"))
	default:
		answers, err := res.MarshalAnswers()
		if err != nil {
			w.failed++
			_, _ = fmt.Fprintf(w.env.Stderr, "dcide: %s: %v\n", oc.name, err)
			break
		}
		rec := batchRecord{Input: oc.shown, Line: oc.line, Answers: answers}
		if !w.o.raw {
			rec.InputTokens, rec.Seconds = &res.InputTokens, &res.Seconds
		}
		_ = writeJSON(w.env.Stdout, rec, false)
	}
	w.showProgress()
}

// batchRecord is one NDJSON line of a batch.
type batchRecord struct {
	Input       string          `json:"input"`
	Line        int             `json:"line,omitempty"`
	Answers     json.RawMessage `json:"answers,omitempty"`
	Error       string          `json:"error,omitempty"`
	InputTokens *int            `json:"input_tokens,omitempty"`
	Seconds     *float64        `json:"seconds,omitempty"`
}

func (w *batchWriter) interrupted() bool { return w.ctx != nil && w.ctx.Err() != nil }

func (w *batchWriter) showProgress() {
	if !w.env.StderrTTY {
		return
	}
	per := time.Since(w.start).Seconds() / float64(w.total)
	_, _ = fmt.Fprintf(w.env.Stderr, "\r\033[K%d done, %d failed, %.2fs/item", w.total, w.failed, per)
	w.progress = true
}

func (w *batchWriter) clearProgress() {
	if w.progress {
		_, _ = fmt.Fprint(w.env.Stderr, "\r\033[K")
		w.progress = false
	}
}

func (w *batchWriter) done() { w.clearProgress() }

// tsvEscape keeps a value on its line and in its column.
func tsvEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`, "\r", `\r`).Replace(s)
}
