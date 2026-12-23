package mcpserver

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/xen0bit/dcide/internal/activity"
	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/files"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// Limits on what one call takes on.
const (
	defaultEachLimit = 200
	maxEachLimit     = 2000
	defaultJobs      = 2
	maxJobs          = 8
)

type tools struct {
	opts Options
	log  *slog.Logger
	// server tells this server's sessions from another's.
	server string
}

func text(s string) []mcp.Content { return []mcp.Content{&mcp.TextContent{Text: s}} }

func jsonText(v any) ([]mcp.Content, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return text(string(b)), nil
}

var no = false

func readOnly(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, ReadOnlyHint: true, IdempotentHint: true, OpenWorldHint: &no}
}

func writes(title string) *mcp.ToolAnnotations {
	return &mcp.ToolAnnotations{Title: title, DestructiveHint: &no, OpenWorldHint: &no}
}

// addTool registers a handler that returns content blocks, with what every
// tool needs: a log line per call, and a recover so a panic fails one call
// rather than the server.
func addTool[In any](s *mcp.Server, t *tools, tool *mcp.Tool, h func(context.Context, *mcp.CallToolRequest, In) ([]mcp.Content, error)) {
	if tool.InputSchema == nil {
		tool.InputSchema = inputSchema[In]()
	}
	mcp.AddTool(s, tool, func(ctx context.Context, req *mcp.CallToolRequest, in In) (res *mcp.CallToolResult, out any, err error) {
		started := time.Now()
		ctx, tr := t.track(ctx, req, tool.Name)
		defer func() { tr.end(ctx, err) }()
		defer func() {
			level, attrs := slog.LevelInfo, []any{"tool", tool.Name, "duration", time.Since(started).Round(time.Millisecond).String()}
			if err != nil {
				level, attrs = slog.LevelWarn, append(attrs, "error", err.Error())
			}
			t.log.Log(ctx, level, "tool call", attrs...)
		}()
		defer func() {
			if r := recover(); r != nil {
				res, out, err = nil, nil, fmt.Errorf("%s failed unexpectedly: %v", tool.Name, r)
			}
		}()
		c, err := h(ctx, req, in)
		if err != nil {
			return nil, nil, err
		}
		return &mcp.CallToolResult{Content: c}, nil, nil
	})
}

// objectArgs are the arguments read from the raw request, which may come
// as JSON in a string.
var objectArgs = map[string]bool{"questions": true, "flow_json": true, "subflows": true}

// inputSchema is In's schema, with the questions argument's description
// written out: a struct tag cannot hold a constant.
func inputSchema[In any]() *jsonschema.Schema {
	sc, err := jsonschema.For[In](nil)
	if err != nil {
		panic(err) // a programming error, as mcp.AddTool treats it
	}
	for name, p := range sc.Properties {
		if p.Description == "QUESTIONS" {
			p.Description = questionsHelp
		}
		// Some clients send an object argument as a string of JSON; the
		// handlers read either.
		if objectArgs[name] {
			p.Type, p.Types = "", []string{"object", "string"}
		}
	}
	return sc
}

// progressOf reports to the client when it asked for progress (gave a
// progress token), at most a few times a second.
func progressOf(ctx context.Context, req *mcp.CallToolRequest) Progress {
	if req == nil || req.Params == nil || req.Session == nil {
		return nil
	}
	tok := req.Params.GetProgressToken()
	if tok == nil {
		return nil
	}
	var mu sync.Mutex
	var last time.Time
	var sent float64
	return func(msg string, done, total float64) {
		mu.Lock()
		defer mu.Unlock()
		final := total > 0 && done >= total
		if !final && time.Since(last) < 300*time.Millisecond {
			return
		}
		last = time.Now()
		// Progress must only grow, though each download starts again at 0.
		if done <= sent {
			done, total = sent+1, 0
		}
		sent = done
		_ = req.Session.NotifyProgress(ctx, &mcp.ProgressNotificationParams{ProgressToken: tok, Message: msg, Progress: done, Total: total})
	}
}

// --- arguments ---------------------------------------------------------------

const questionsHelp = `the questions, by name, as the d1 / TypeSafe question object: {"name": {"type": "noul", "instructions": "Is it ...?"}}. Types: noul (yes or no: answers P(yes)), choice (criteria: {"option": "what it means"}; multiple: true for several), score (criteria: ["low", "mid", "high"], lowest first), number (read from the input; unit, or range [lo, hi] and step to estimate), text and date (read a span), box and boxes (locate in a picture; max). Names are your own; answers come back under them, in order`

type dataArg struct {
	Name   string `json:"name,omitempty" jsonschema:"how answers and flows name it"`
	Kind   string `json:"kind,omitempty" jsonschema:"auto (default: from the bytes), text, json, image, video or audio"`
	Base64 string `json:"base64" jsonschema:"the bytes, base64-encoded"`
}

type knobArgs struct {
	SetSize      int      `json:"set_size,omitempty" jsonschema:"questions read together in one pass (default 16, as trained)"`
	ScoreReadout string   `json:"score_readout,omitempty" jsonschema:"how a score reads its level: median (default), mean or argmax"`
	AbstainBelow *float64 `json:"abstain_below,omitempty" jsonschema:"a choice answers its \"I don't know\" option below this confidence"`
	Uncalibrated bool     `json:"uncalibrated,omitempty" jsonschema:"skip the model's calibration"`
}

func (k knobArgs) options() engine.Options {
	return engine.Options{SetSize: k.SetSize, ScoreReadout: k.ScoreReadout, AbstainBelow: k.AbstainBelow, Uncalibrated: k.Uncalibrated}
}

type mediaArgs struct {
	Start   float64 `json:"start,omitempty" jsonschema:"read videos and sound from this many seconds in"`
	End     float64 `json:"end,omitempty" jsonschema:"read videos and sound up to this many seconds in (0: the end)"`
	NoAudio bool    `json:"no_audio,omitempty" jsonschema:"leave videos' sound tracks unread"`
	Segment string  `json:"segment,omitempty" jsonschema:"how a long video is read: auto (default: in equal segments, one pass each, so frames keep min_frame_side pixels; answers then carry .segments, each segment's own answer with its start and end), whole (one pass, frames shrinking with length), or seconds a segment"`
	// MinFrameSide is the short side auto segments keep.
	MinFrameSide int `json:"min_frame_side,omitempty" jsonschema:"the short side, in pixels, auto segments keep each frame at (default 360)"`
}

// input is how the media are read, or why the arguments do not say.
func (m mediaArgs) input(warn func(string, ...any)) (input.Options, error) {
	seg, err := input.ParseSegment(m.Segment)
	if err != nil {
		return input.Options{}, err
	}
	if m.MinFrameSide < 0 {
		return input.Options{}, fmt.Errorf("min_frame_side is a positive number of pixels, not %d", m.MinFrameSide)
	}
	return input.Options{Start: m.Start, End: m.End, NoAudio: m.NoAudio, Segment: seg, MinFrameSide: m.MinFrameSide, Warn: warn}, nil
}

type askArgs struct {
	Questions any       `json:"questions" jsonschema:"QUESTIONS"`
	Text      string    `json:"text,omitempty" jsonschema:"text to ask about"`
	JSON      any       `json:"json,omitempty" jsonschema:"structured state to ask about (any JSON), e.g. a record or an app's state"`
	Files     []string  `json:"files,omitempty" jsonschema:"files to ask about, by path or glob (relative to the server's working folder): text, JSON, Word, Excel, PowerPoint, PDF, email, pictures, video, sound"`
	Data      []dataArg `json:"data,omitempty" jsonschema:"inputs given whole, base64-encoded: pictures, sound, video, documents"`
	mediaArgs
	knobArgs
}

type askEachArgs struct {
	Questions any      `json:"questions" jsonschema:"QUESTIONS"`
	Paths     []string `json:"paths,omitempty" jsonschema:"the items: files by path or glob, e.g. photos/**/*.jpg (** is any depth), or a folder, for the text files in it; each file is one item"`
	Include   []string `json:"include,omitempty" jsonschema:"of a folder in paths, only the files these patterns take, e.g. *.c or src/**/*.py"`
	Exclude   []string `json:"exclude,omitempty" jsonschema:"of a folder in paths, not the files these patterns take, e.g. test"`
	Texts     []string `json:"texts,omitempty" jsonschema:"the items: texts, each one item"`
	Shared    []string `json:"shared,omitempty" jsonschema:"files asked about with every item, after it (e.g. a reference picture)"`
	SharedTxt string   `json:"shared_text,omitempty" jsonschema:"text asked about with every item, after it"`
	YesOnly   bool     `json:"yes_only,omitempty" jsonschema:"for one noul question: return only the items whose answer is yes (P(yes) >= threshold), as grep -l does"`
	Threshold *float64 `json:"threshold,omitempty" jsonschema:"what yes_only counts as yes (default 0.5)"`
	Brief     *bool    `json:"brief,omitempty" jsonschema:"answers as bare values (P(yes), the choice, the score, the value read) rather than whole answer objects; default true"`
	Limit     int      `json:"limit,omitempty" jsonschema:"refuse more items than this (default 200, at most 2000)"`
	Jobs      int      `json:"jobs,omitempty" jsonschema:"items in flight at once (default 2, at most 8)"`
	mediaArgs
	knobArgs
}

// schemaArg reads a call's questions from its raw arguments rather than
// the decoded map, so they keep the order they were written in: answers
// come back in it, and d1 reads questions in sets of set_size in order.
func schemaArg(req *mcp.CallToolRequest, field string) ([]prompt.Named, []byte, error) {
	var raw json.RawMessage
	if req != nil && req.Params != nil {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(req.Params.Arguments, &m); err != nil {
			return nil, nil, fmt.Errorf("reading the arguments: %w", err)
		}
		raw = m[field]
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil, fmt.Errorf("no %s: give them as {\"name\": {\"type\": \"noul\", \"instructions\": \"Is it ...?\"}}", field)
	}
	// Some clients send an object argument as a JSON string.
	var s string
	if json.Unmarshal(raw, &s) == nil {
		raw = json.RawMessage(s)
	}
	sc, err := session.ParseSchema(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", field, err)
	}
	qs, obj, err := session.BuildQuestions(nil, sc)
	if err != nil {
		return nil, nil, err
	}
	if len(qs) == 0 {
		return nil, nil, fmt.Errorf("%s is empty", field)
	}
	schema, err := session.SchemaJSON(obj)
	return qs, schema, err
}

// warnings collects what inputs were read without.
type warnings struct {
	mu   sync.Mutex
	list []string
}

func (w *warnings) add(format string, args ...any) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.list) < 20 {
		w.list = append(w.list, fmt.Sprintf(format, args...))
	}
}

func (w *warnings) get() []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.list
}

// paths are files named by path or glob, refused unless the client
// shares this machine; folders says how one is read, nil to refuse it.
func (t *tools) paths(what string, patterns []string, folders *files.Options) ([]string, error) {
	if len(patterns) == 0 {
		return nil, nil
	}
	if !t.opts.Local {
		return nil, fmt.Errorf("%s: over HTTP, inputs are given whole (data, text), not by path: this server reads nothing of its disk for a caller", what)
	}
	return files.Expand(patterns, t.opts.Base, folders)
}

// fileSources are files as inputs, named as the client would name them.
func (t *tools) fileSources(paths []string) []input.Source {
	out := make([]input.Source, len(paths))
	for i, f := range paths {
		out[i] = input.Source{Name: files.Shown(f, t.opts.Base), Path: f}
	}
	return out
}

func dataSources(data []dataArg) ([]input.Source, error) {
	var out []input.Source
	for i, d := range data {
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(d.Base64))
		if err != nil {
			return nil, fmt.Errorf("data %d: not base64: %w", i+1, err)
		}
		kind := input.Auto
		if d.Kind != "" {
			if kind, err = input.ParseKind(d.Kind); err != nil {
				return nil, fmt.Errorf("data %d: %w", i+1, err)
			}
		}
		name := d.Name
		if name == "" {
			name = fmt.Sprintf("data %d", i+1)
		}
		out = append(out, input.Source{Name: name, Data: b, Kind: kind})
	}
	return out, nil
}

// brief is answers as bare values, by name.
func brief(res *engine.Result) map[string]string {
	out := make(map[string]string, len(res.Names))
	for _, n := range res.Names {
		out[n] = briefValue(res.Answers[n])
	}
	return out
}

// briefValue is an answer as a bare value: a probability of yes to three
// decimals, which is all a threshold needs, and the rest as session.Scalar
// has them.
func briefValue(a any) string {
	if m, ok := a.(map[string]any); ok && m["type"] == prompt.Noul {
		if p, ok := m[prompt.Noul].(float64); ok {
			return strconv.FormatFloat(math.Round(p*1000)/1000, 'f', -1, 64)
		}
	}
	s, err := session.Scalar(a)
	if err != nil {
		return "?"
	}
	return s
}

// --- registration --------------------------------------------------------------

func (t *tools) register(s *mcp.Server) {
	t.registerAsk(s)
	t.registerFlows(s)
}

func (t *tools) registerAsk(s *mcp.Server) {
	askDesc := "Ask typed questions about text, JSON, files, pictures, video or sound, and get calibrated answers in one pass of a decision model on this machine (a fraction of a second on a CPU once loaded). It classifies and reads; it never writes prose. Give the questions as a d1 / TypeSafe question object and the input as text, json, files (paths or globs) or data (base64); several inputs are read together. Returns {answers, input_tokens, seconds, device}: a noul answer is {\"noul\": P(yes)}, a choice {\"choice\", \"confidence\", \"probabilities\"}, a score {\"score\", ...}, a read {\"number\"|\"text\"|\"date\", \"found\", \"span\"}. The first question after the model is unloaded takes seconds to load it, and the very first downloads it (about 2 GB); dcide_status says whether it is cached."
	if !t.opts.Local {
		askDesc = strings.Replace(askDesc, "files (paths or globs) or data (base64)", "data (base64)", 1)
	}
	addTool(s, t, &mcp.Tool{
		Name:        "ask",
		Description: askDesc,
		Annotations: readOnly("Ask"),
	}, func(ctx context.Context, req *mcp.CallToolRequest, a askArgs) ([]mcp.Content, error) {
		qs, schema, err := schemaArg(req, "questions")
		if err != nil {
			return nil, err
		}
		paths, err := t.paths("files", a.Files, nil)
		if err != nil {
			return nil, err
		}
		sources := t.fileSources(paths)
		data, err := dataSources(a.Data)
		if err != nil {
			return nil, err
		}
		sources = append(sources, data...)
		if a.JSON != nil {
			b, err := json.Marshal(a.JSON)
			if err != nil {
				return nil, err
			}
			sources = append(sources, input.Source{Name: "json", Data: b, Kind: input.JSON})
		}
		if a.Text != "" {
			sources = append(sources, input.Source{Name: "text", Data: []byte(a.Text), Kind: input.Text})
		}
		if len(sources) == 0 {
			return nil, errors.New("nothing to ask about: give text, json, files or data")
		}
		var warn warnings
		in, err := a.input(warn.add)
		if err != nil {
			return nil, err
		}
		tr := trackerOf(ctx)
		if tr != nil {
			tr.start(activity.Call{Questions: schema, Inputs: activityInputs(sources), Items: []activity.Item{{State: activity.Running, Inputs: upto(0, len(sources))}}})
		}
		job := engine.Job{Questions: qs, Sources: sources, Options: a.options(), Input: in}
		res, err := t.opts.Backend.Ask(tr.context(ctx), session.Work{Job: job, Schema: schema}, tr.progress(progressOf(ctx, req)))
		tr.model()
		tr.answered(ctx, 0, res, err)
		if err != nil {
			return nil, err
		}
		answers, err := res.MarshalAnswers()
		if err != nil {
			return nil, err
		}
		out := struct {
			session.Envelope
			Warnings []string `json:"warnings,omitempty"`
		}{session.Envelope{Answers: answers, InputTokens: res.InputTokens, Seconds: res.Seconds, Device: res.Device, Fallback: res.Fallback, Segments: res.Segments}, warn.get()}
		return jsonText(out)
	})

	eachDesc := "Ask the same questions of many items - files matched by globs (photos/**/*.jpg), or texts - and get one answer per item: the way to sort, filter or label a folder of pictures, documents, recordings or a list of messages without reading them yourself. The model is loaded once; items run a few at a time. With yes_only and one noul question, returns just the items that are yes (as grep -l). Answers are brief (bare values) unless brief=false. Refuses more than limit items (default 200) rather than truncate."
	if !t.opts.Local {
		eachDesc = "Ask the same questions of many texts, and get one answer per text. With yes_only and one noul question, returns just the texts that are yes. Answers are brief (bare values) unless brief=false."
	}
	addTool(s, t, &mcp.Tool{
		Name:        "ask_each",
		Description: eachDesc,
		Annotations: readOnly("Ask each"),
	}, func(ctx context.Context, req *mcp.CallToolRequest, a askEachArgs) ([]mcp.Content, error) {
		return t.askEach(ctx, req, a)
	})

	addTool(s, t, &mcp.Tool{
		Name:        "dcide_status",
		Description: "What answers dcide's questions, without loading anything: the decision model selected and the others available (with what each reads: text, pictures, video, sound), whether they are downloaded, the GPU, and the loaded model (the daemon), if any: its device, state and requests. Call it when a question fails to load the model, or to see whether the first question will have to download it.",
		Annotations: readOnly("Status"),
	}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) ([]mcp.Content, error) {
		st, err := t.opts.Backend.Status(ctx)
		if err != nil {
			return nil, err
		}
		return jsonText(st)
	})
}

type eachItem struct {
	Input   string            `json:"input"`
	Answers json.RawMessage   `json:"answers,omitempty"`
	Brief   map[string]string `json:"brief,omitempty"`
	Error   string            `json:"error,omitempty"`
}

type eachOut struct {
	Items    int        `json:"items"`
	Yes      *[]string  `json:"yes,omitempty"`
	Failed   int        `json:"failed"`
	Results  []eachItem `json:"results,omitempty"`
	Errors   []eachItem `json:"errors,omitempty"`
	Warnings []string   `json:"warnings,omitempty"`
}

func (t *tools) askEach(ctx context.Context, req *mcp.CallToolRequest, a askEachArgs) ([]mcp.Content, error) {
	qs, schema, err := schemaArg(req, "questions")
	if err != nil {
		return nil, err
	}
	threshold := 0.5
	if a.Threshold != nil {
		threshold = *a.Threshold
	}
	if a.YesOnly && (len(qs) != 1 || qs[0].Question.Type != prompt.Noul) {
		return nil, errors.New("yes_only needs exactly one noul (yes-or-no) question")
	}
	limit := a.Limit
	if limit <= 0 {
		limit = defaultEachLimit
	}
	limit = min(limit, maxEachLimit)
	jobs := a.Jobs
	if jobs <= 0 {
		jobs = defaultJobs
	}
	jobs = min(jobs, maxJobs)

	paths, err := t.paths("paths", a.Paths, &files.Options{Include: a.Include, Exclude: a.Exclude})
	if err != nil {
		return nil, err
	}
	var items []input.Source
	items = append(items, t.fileSources(paths)...)
	for i, s := range a.Texts {
		items = append(items, input.Source{Name: fmt.Sprintf("text %d", i+1), Data: []byte(s), Kind: input.Text})
	}
	if len(items) == 0 {
		return nil, errors.New("no items: give paths (globs) or texts")
	}
	if len(items) > limit {
		return nil, fmt.Errorf("%d items, more than the limit of %d: narrow the paths, or raise limit (at most %d)", len(items), limit, maxEachLimit)
	}
	sharedFiles, err := t.paths("shared", a.Shared, nil)
	if err != nil {
		return nil, err
	}
	shared := t.fileSources(sharedFiles)
	if a.SharedTxt != "" {
		shared = append(shared, input.Source{Name: "shared_text", Data: []byte(a.SharedTxt), Kind: input.Text})
	}

	tr := trackerOf(ctx)
	progress := progressOf(ctx, req)
	asking := tr.progress(progress)
	var warn warnings
	in, err := a.input(warn.add)
	if err != nil {
		return nil, err
	}
	if tr != nil {
		c := activity.Call{Questions: schema, Inputs: activityInputs(append(slices.Clip(items), shared...))}
		for i, it := range items {
			c.Items = append(c.Items, activity.Item{I: i, Name: it.Name, State: activity.Waiting, Inputs: append([]int{i}, upto(len(items), len(items)+len(shared))...)})
		}
		tr.start(c)
	}
	results := make([]eachItem, len(items))
	yes := make([]bool, len(items))
	var wg sync.WaitGroup
	var mu sync.Mutex
	done := 0
	sem := make(chan struct{}, jobs)
	for i, it := range items {
		select {
		case sem <- struct{}{}:
		case <-ctx.Done():
			wg.Wait()
			return nil, ctx.Err()
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() { <-sem }()
			r := eachItem{Input: it.Name}
			sources := append([]input.Source{it}, shared...)
			job := engine.Job{Questions: qs, Sources: sources, Options: a.options(), Input: in}
			tr.running(i)
			res, err := t.opts.Backend.Ask(ctx, session.Work{Job: job, Schema: schema}, asking)
			tr.answered(ctx, i, res, err)
			switch {
			case err != nil:
				r.Error = err.Error()
			case a.Brief == nil || *a.Brief:
				r.Brief = brief(res)
			default:
				if r.Answers, err = res.MarshalAnswers(); err != nil {
					r.Error = err.Error()
				}
			}
			if err == nil && a.YesOnly {
				if m, ok := res.Answers[qs[0].Name].(map[string]any); ok {
					p, _ := m[prompt.Noul].(float64)
					yes[i] = p >= threshold
				}
			}
			results[i] = r
			mu.Lock()
			done++
			n := done
			mu.Unlock()
			if progress != nil {
				progress(fmt.Sprintf("%d of %d items", n, len(items)), float64(n), float64(len(items)))
			}
		}()
	}
	wg.Wait()
	tr.model()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	failed := 0
	var errs []eachItem
	for _, r := range results {
		if r.Error != "" {
			failed++
			errs = append(errs, eachItem{Input: r.Input, Error: r.Error})
		}
	}
	if failed == len(results) {
		return nil, fmt.Errorf("every item failed; the first: %s: %s", results[0].Input, results[0].Error)
	}
	if a.YesOnly {
		matched := []string{}
		for i, r := range results {
			if yes[i] {
				matched = append(matched, r.Input)
			}
		}
		return jsonText(eachOut{Items: len(results), Yes: &matched, Failed: failed, Errors: errs, Warnings: warn.get()})
	}
	return jsonText(eachOut{Items: len(results), Failed: failed, Results: results, Warnings: warn.get()})
}

// absUnder is p made absolute against base.
func absUnder(p, base string) string {
	p = files.Home(p)
	if !filepath.IsAbs(p) {
		p = filepath.Join(base, p)
	}
	return filepath.Clean(p)
}
