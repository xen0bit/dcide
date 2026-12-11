package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/spf13/pflag"

	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// Batch modes: what --each reads.
const (
	eachPaths = session.EachPaths // stdin: one file path an item
	eachLines = session.EachLines // stdin: one text state an item
	eachJSONL = session.EachJSONL // stdin: one JSON state an item
	eachFiles = session.EachFiles // each -f FILE is an item
)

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
	defer a.Close()

	spec := session.BatchSpec{
		Mode: o.each, List: env.Stdin, Null: o.null, Shared: shared, Kind: kind,
		Jobs: o.jobs, Unordered: o.unordered, FailFast: o.failFast,
	}
	if o.each == eachFiles {
		spec.Files = o.files
	}
	w := &batchWriter{env: env, o: o, start: time.Now()}
	readErr := session.RunBatch(ctx, a, spec, jobOf, w.write)
	w.done()
	if readErr != nil {
		return ExitError, fmt.Errorf("reading the --each list: %w", readErr)
	}
	if ctx.Err() != nil {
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

// batchWriter prints each item's result as it is settled, and keeps count.
type batchWriter struct {
	env   Env
	o     *options
	start time.Time

	total, failed, matched int
	progress               bool
}

func (w *batchWriter) write(oc session.Outcome) {
	w.total++
	w.clearProgress()
	if oc.Err != nil {
		w.failed++
		// An input error names its input already.
		msg := strings.TrimPrefix(oc.Err.Error(), oc.Name+": ")
		_, _ = fmt.Fprintf(w.env.Stderr, "dcide: %s: %s\n", oc.Name, msg)
		if !w.o.exitCode && !w.o.answer {
			_ = writeJSON(w.env.Stdout, session.BatchRecord{Input: oc.Shown, Line: oc.Line, Error: msg}, false)
		}
		w.showProgress()
		return
	}
	res := oc.Result
	switch {
	case w.o.exitCode:
		code, err := verdict(res.Answers[res.Names[0]], w.o.threshold)
		if err != nil {
			w.failed++
			_, _ = fmt.Fprintf(w.env.Stderr, "dcide: %s: %v\n", oc.Name, err)
			break
		}
		if (code == ExitOK) != w.o.invert {
			w.matched++
			_, _ = fmt.Fprintln(w.env.Stdout, oc.Shown)
		}
	case w.o.answer:
		fields := []string{tsvEscape(oc.Shown)}
		for _, n := range res.Names {
			s, err := session.Scalar(res.Answers[n])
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
			_, _ = fmt.Fprintf(w.env.Stderr, "dcide: %s: %v\n", oc.Name, err)
			break
		}
		rec := session.BatchRecord{Input: oc.Shown, Line: oc.Line, Answers: answers}
		if !w.o.raw {
			rec.InputTokens, rec.Seconds = &res.InputTokens, &res.Seconds
		}
		_ = writeJSON(w.env.Stdout, rec, false)
	}
	w.showProgress()
}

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

// batchRecord is one NDJSON line of a batch.
type batchRecord = session.BatchRecord
