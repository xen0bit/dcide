package gui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	tk "modernc.org/tk9.0"

	"github.com/xen0bit/dcide/internal/d1/prompt"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/session"
)

// askView is one question set about one set of inputs: the command line's
// plain `dcide ...`.
type askView struct {
	w     *window
	frame *tk.TFrameWidget
	in    *inputsPanel
	q     *questionsPanel
	res   *resultsPanel

	advanced  *tk.TFrameWidget
	advShown  bool
	advToggle *tk.TButtonWidget
	setSize   *tk.TSpinboxWidget
	uncal     *tk.TCheckbuttonWidget
	readout   *tk.TComboboxWidget
	abstain   *tk.TEntryWidget
	threshold *tk.TEntryWidget

	runBtn    *tk.TButtonWidget
	cancelBtn *tk.TButtonWidget
	progress  *tk.TProgressbarWidget
	why       *tk.TLabelWidget

	cancelRun context.CancelFunc
	// perFile are the answers of files asked about each on its own.
	perFile map[string]*fileAnswer
	last    *engine.Result
	lastErr error
	lastQs  []prompt.Named
	lastSrc []input.Source
}

func newAskView(w *window, parent *tk.Window) *askView {
	a := &askView{w: w, frame: parent.TFrame()}
	pw := a.frame.TPanedwindow(tk.Orient("horizontal"))
	a.in = newInputsPanel(w, pw.Window)
	mid := pw.TFrame()
	a.q = newQuestionsPanel(w, mid.Window)
	a.q.onEdit = func() { a.checkReady() }
	a.res = newResultsPanel(w, pw.Window)
	a.res.onSegment = func(start float64) { a.in.preview.seekTime(start) }
	a.in.onSelect = func(path string) {
		if path != "" && a.perFile != nil {
			a.showFile(path)
		}
	}
	pw.Add(a.in.frame.Window, tk.Weight(2))
	pw.Add(mid.Window, tk.Weight(3))
	pw.Add(a.res.frame.Window, tk.Weight(4))
	tk.Grid(pw, tk.Row(0), tk.Column(0), tk.Sticky("news"))
	tk.GridRowConfigure(a.frame, 0, tk.Weight(1))
	tk.GridColumnConfigure(a.frame, 0, tk.Weight(1))

	m := mid.Window
	tk.Grid(a.q.frame, tk.Row(0), tk.Column(0), tk.Sticky("news"))

	a.advToggle = m.TButton(tk.Txt("▸ Advanced"), tk.Style("Toolbutton"), tk.Command(func() { a.toggleAdvanced() }))
	tk.Grid(a.advToggle, tk.Row(1), tk.Column(0), tk.Sticky("w"), tk.Padx("1m"))
	a.advanced = m.TFrame(tk.Padding("1m"))
	adv := a.advanced.Window
	a.setSize = adv.TSpinbox(tk.From(1), tk.To(64), tk.Width(5), tk.Textvariable(""))
	a.uncal = adv.TCheckbutton(tk.Txt("Uncalibrated: the model's raw probabilities"), tk.Variable(false))
	a.readout = combo(adv, "median", 8, "median", "mean", "argmax")
	a.abstain = adv.TEntry(tk.Width(6), tk.Textvariable(""))
	a.threshold = adv.TEntry(tk.Width(6), tk.Textvariable("0.5"))
	rows := []struct {
		text string
		w    tk.Widget
		tip  string
	}{
		{"Questions a pass", a.setSize, "--set-size: questions read together in one pass (empty: 16, as trained)"},
		{"Score reads", a.readout, "--score-readout: how a score reads its level"},
		{"Abstain below", a.abstain, "--abstain-below: pick a choice's \"I don't know\" option below this confidence (empty: never)"},
		{"Yes from", a.threshold, "--threshold: the probability of yes that counts as yes, for the verdict shown"},
	}
	for i, r := range rows {
		tk.Grid(label(adv, r.text, "Muted"), tk.Row(i), tk.Column(0), tk.Sticky("w"), tk.Padx("0 2m"))
		tk.Grid(r.w, tk.Row(i), tk.Column(1), tk.Sticky("w"), tk.Pady("0.3m"))
		tip(r.w, r.tip)
	}
	tk.Grid(a.uncal, tk.Row(len(rows)), tk.Column(0), tk.Columnspan(2), tk.Sticky("w"))

	bar := m.TFrame(tk.Padding("1m"))
	a.runBtn = bar.TButton(tk.Txt("Ask  (Ctrl+Enter)"), tk.Style("Accent.TButton"), tk.Command(func() { a.run() }))
	a.cancelBtn = bar.TButton(tk.Txt("Cancel"), tk.State("disabled"), tk.Command(func() { a.cancel() }))
	a.progress = bar.TProgressbar(tk.Mode("indeterminate"), tk.Length(120))
	a.why = label(bar.Window, "", "Muted", tk.Wraplength("70m"))
	tk.Grid(a.runBtn, tk.Row(0), tk.Column(0), tk.Sticky("w"))
	tk.Grid(a.cancelBtn, tk.Row(0), tk.Column(1), tk.Padx("1m"))
	tk.Grid(a.progress, tk.Row(0), tk.Column(2), tk.Sticky("we"))
	mk := bar.TButton(tk.Txt("Make a flow"), tk.Command(func() { a.makeFlow() }))
	tip(mk, "branch on the answers: these questions and inputs as a flow, in the Flows tab, to add what happens after each answer")
	tk.Grid(mk, tk.Row(0), tk.Column(3), tk.Padx("1m 0"))
	tk.Grid(a.why, tk.Row(1), tk.Column(0), tk.Columnspan(4), tk.Sticky("we"))
	tk.GridColumnConfigure(bar, 2, tk.Weight(1))
	tk.GridRemove(a.progress.Window)
	tk.Grid(bar, tk.Row(3), tk.Column(0), tk.Sticky("we"))
	tk.GridRowConfigure(m, 0, tk.Weight(1))
	tk.GridColumnConfigure(m, 0, tk.Weight(1))

	a.q.addCard(&session.QuestionSpec{Type: prompt.Noul})
	a.checkReady()
	return a
}

func (a *askView) toggleAdvanced() {
	a.advShown = !a.advShown
	if a.advShown {
		tk.Grid(a.advanced, tk.Row(2), tk.Column(0), tk.Sticky("we"))
		a.advToggle.Configure(tk.Txt("▾ Advanced"))
		return
	}
	tk.GridRemove(a.advanced.Window)
	a.advToggle.Configure(tk.Txt("▸ Advanced"))
}

func (a *askView) addFile(path string) { a.in.add(path) }
func (a *askView) addFiles()           { a.w.nb.Select(0); a.in.addDialog() }
func (a *askView) pastePaths()         { a.w.nb.Select(0); a.in.pastePaths() }

// checkReady says why asking would fail, before it is tried.
func (a *askView) checkReady() string {
	why := ""
	qs, _, err := a.q.questions()
	empty := false
	for _, c := range a.q.cards {
		if strings.TrimSpace(c.text.Textvariable()) == "" && !a.q.onJSONTab() {
			empty = true
		}
	}
	switch {
	case empty:
		why = "Type a question, or pick one from Examples."
	case err != nil:
		why = err.Error()
	case len(qs) == 0:
		why = "Add a question."
	default:
		if prompt.NeedsOneImage(qs) && a.in.eachMode() {
			if a.in.pictures() != len(a.in.files) {
				why = "Box and boxes questions need a picture: each file asked about on its own must be one."
			}
		} else if prompt.NeedsOneImage(qs) && a.in.pictures() != 1 {
			why = "Box and boxes questions need exactly one picture among the inputs."
		}
	}
	a.why.Configure(tk.Txt(why), tk.Style("Muted.TLabel"))
	return why
}

// questionsWork is the form's questions and how to ask them, with no
// input yet: what a batch asks of each item.
func (a *askView) questionsWork() (session.Work, []prompt.Named, error) {
	qs, obj, err := a.q.questions()
	if err != nil {
		return session.Work{}, nil, err
	}
	if len(qs) == 0 {
		return session.Work{}, nil, errors.New("no question: add one")
	}
	start, end, noAudio, err := a.in.mediaWindow()
	if err != nil {
		return session.Work{}, nil, err
	}
	segment, err := a.in.segment()
	if err != nil {
		return session.Work{}, nil, err
	}
	opts, err := a.options()
	if err != nil {
		return session.Work{}, nil, err
	}
	schema, err := session.SchemaJSON(obj)
	if err != nil {
		return session.Work{}, nil, err
	}
	w := a.w
	job := engine.Job{Questions: qs, Options: opts,
		Input: input.Options{Start: start, End: end, NoAudio: noAudio, Segment: segment, MinFrameSide: w.prefs.minFrameSide(), Warn: func(f string, args ...any) {
			s := fmt.Sprintf(f, args...)
			post(func() { w.warnf("%s", s) })
		}}}
	return session.Work{Job: job, Schema: schema}, qs, nil
}

// job is the work the form describes, or why there is none.
func (a *askView) job() (session.Work, []prompt.Named, error) {
	work, qs, err := a.questionsWork()
	if err != nil {
		return work, nil, err
	}
	if msg := a.in.check(); msg != "" {
		return session.Work{}, nil, errors.New(msg)
	}
	work.Job.Sources = a.in.sources()
	if len(work.Job.Sources) == 0 {
		return session.Work{}, nil, errors.New("nothing to ask about: add files or type text")
	}
	return work, qs, nil
}

func (a *askView) options() (engine.Options, error) {
	var o engine.Options
	if s := strings.TrimSpace(a.setSize.Textvariable()); s != "" {
		o.SetSize = atoi(s)
		if o.SetSize <= 0 {
			return o, fmt.Errorf("questions a pass is a positive whole number, not %q", s)
		}
	}
	o.Uncalibrated = checked(a.uncal.Variable())
	if r := a.readout.Textvariable(); r != "median" {
		o.ScoreReadout = r
	}
	if s := strings.TrimSpace(a.abstain.Textvariable()); s != "" {
		v, err := atof(s)
		if err != nil {
			return o, fmt.Errorf("abstain below is a number, not %q", s)
		}
		o.AbstainBelow = &v
	}
	return o, nil
}

func (a *askView) thresholdValue() float64 {
	v, err := atof(a.threshold.Textvariable())
	if err != nil {
		return 0.5
	}
	return v
}

func (a *askView) run() {
	if a.cancelRun != nil {
		return
	}
	work, qs, err := a.job()
	if err != nil {
		a.why.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
		a.lastErr = err
		return
	}
	if a.in.eachMode() {
		a.runEach(work, qs)
		return
	}
	a.perFile = nil
	a.in.clearAnswers()
	ctx, cancel := context.WithCancel(context.Background())
	a.cancelRun = cancel
	a.busy(true)
	a.why.Configure(tk.Txt("Asking…"), tk.Style("Muted.TLabel"))
	settings := a.w.settingsNow()
	began := time.Now()
	sources := work.Job.Sources
	inputs := a.in.flowInputs()
	go func() {
		asker, err := a.w.getAsker(ctx, settings)
		var res *engine.Result
		fromDaemon := false
		model := session.ModelName(settings)
		if _, ok := asker.(humanAsker); ok {
			model = humanDevice
		}
		if err == nil {
			fromDaemon = asker.Daemon() != nil
			if asker.Daemon() == nil && a.w.localDevice() == "" {
				post(func() { a.w.statusModel.Configure(tk.Txt("Loading " + a.w.modelName() + " in this window…")) })
			}
			res, err = asker.Ask(ctx, work)
			if err == nil && asker.Daemon() == nil {
				a.w.setLocalDevice(res.Device)
			}
		}
		post(func() {
			a.cancelRun = nil
			cancel()
			a.busy(false)
			a.w.refreshStatus()
			if err != nil {
				a.lastErr = err
				a.showError(err, ctx.Err() != nil)
				return
			}
			a.last, a.lastErr, a.lastQs, a.lastSrc = res, nil, qs, sources
			a.keepAsk(res, work.Schema, inputs, model, began)
			a.why.Configure(tk.Txt(""))
			// One picture is what the answer is about; several together
			// are not one picture's.
			pic := ""
			if a.in.pictures() == 1 {
				pic = a.in.firstPicture()
			}
			a.res.show(res, qs, sources, "", pic, a.thresholdValue(), fromDaemon)
			a.w.statusRunf("Answered in %.1f s (%d tokens, %s)%s", time.Since(began).Seconds(), res.InputTokens, res.Device, fallbackNote(res.Fallback))
			if res.Fallback != "" {
				a.w.warnf("%s", res.Fallback)
			}
		})
	}()
}

func fallbackNote(f string) string {
	if f == "" {
		return ""
	}
	return " — not on the GPU, see the log"
}

func (a *askView) showError(err error, cancelled bool) {
	if cancelled {
		a.why.Configure(tk.Txt("Cancelled."), tk.Style("Muted.TLabel"))
		return
	}
	var ie *engine.InputError
	var ue session.UsageError
	switch {
	case errors.As(err, &ie):
		a.in.note.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
	case errors.As(err, &ue):
	default:
		if strings.Contains(err.Error(), "offline") || strings.Contains(err.Error(), "not downloaded") {
			err = fmt.Errorf("%w\n\nDownload the model on the Models tab", err)
		}
	}
	a.why.Configure(tk.Txt(err.Error()), tk.Style("Error.TLabel"))
	a.w.errorf("ask: %v", err)
}

func (a *askView) busy(on bool) {
	if on {
		a.runBtn.Configure(tk.State("disabled"))
		a.cancelBtn.Configure(tk.State("normal"))
		tk.Grid(a.progress)
		a.progress.Start(15)
		return
	}
	a.progress.Stop()
	tk.GridRemove(a.progress.Window)
	a.runBtn.Configure(tk.State("normal"))
	a.cancelBtn.Configure(tk.State("disabled"))
}

func (a *askView) cancel() {
	if a.cancelRun != nil {
		a.cancelRun()
	}
}

// envelope is the answer as `dcide` prints it.
func envelope(res *engine.Result) (string, error) {
	answers, err := res.MarshalAnswers()
	if err != nil {
		return "", err
	}
	out := session.Envelope{Answers: answers, InputTokens: res.InputTokens, Seconds: res.Seconds, Device: res.Device, Fallback: res.Fallback, Segments: res.Segments}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	enc.SetIndent("", "  ")
	if err := enc.Encode(out); err != nil {
		return "", err
	}
	return b.String(), nil
}

// answersText is the answer as `dcide -a` prints it.
func (a *askView) answersText() string {
	if a.last == nil {
		return ""
	}
	return answerLines(a.last)
}

func answerLines(res *engine.Result) string {
	var b strings.Builder
	for _, n := range res.Names {
		s, err := session.Scalar(res.Answers[n])
		if err != nil {
			s = "(" + err.Error() + ")"
		}
		b.WriteString(s + "\n")
	}
	return b.String()
}

func (a *askView) saveResult() {
	if a.last == nil {
		a.w.warnf("nothing to save yet: ask first")
		return
	}
	res := a.last
	saveFile("Save answer", "answer.json", func(path string) { a.writeResult(res, path) })
}

func (a *askView) writeResult(res *engine.Result, path string) {
	js, err := envelope(res)
	if err == nil {
		err = os.WriteFile(path, []byte(js), 0o644)
	}
	if err != nil {
		a.w.errorf("%v", err)
		return
	}
	a.w.infof("saved the answer to %s", path)
}

// command is the form as a dcide command line that asks the same.
func (a *askView) command() (string, error) {
	_, obj, err := a.q.questions()
	if err != nil {
		return "", err
	}
	schema, err := prompt.PythonJSON(obj, -1)
	if err != nil {
		return "", err
	}
	args := []string{"dcide"}
	if a.in.eachMode() {
		args = append(args, "--each", "files")
	}
	for _, f := range a.in.files {
		args = append(args, "-f", shellQuote(f.path))
	}
	if s := a.in.state.text(); strings.TrimSpace(s) != "" {
		args = append(args, "--state", shellQuote(s))
		if k := a.in.kind.Textvariable(); k != "auto" {
			args = append(args, "-t", k)
		}
	}
	if s := strings.TrimSpace(a.in.start.Textvariable()); s != "" {
		args = append(args, "--start", shellQuote(s))
	}
	if s := strings.TrimSpace(a.in.end.Textvariable()); s != "" {
		args = append(args, "--end", shellQuote(s))
	}
	if checked(a.in.noAudio.Variable()) {
		args = append(args, "--no-audio")
	}
	if seg, err := a.in.segment(); err == nil && seg != input.SegmentAuto {
		args = append(args, "--segment", input.FormatSegment(seg))
	}
	if n := a.w.prefs.MinFrameSide; n > 0 {
		args = append(args, "--min-frame-side", strconv.Itoa(n))
	}
	args = append(args, "-s", shellQuote(schema))
	if s := strings.TrimSpace(a.setSize.Textvariable()); s != "" {
		args = append(args, "--set-size", s)
	}
	if checked(a.uncal.Variable()) {
		args = append(args, "--uncalibrated")
	}
	if r := a.readout.Textvariable(); r != "median" {
		args = append(args, "--score-readout", r)
	}
	if s := strings.TrimSpace(a.abstain.Textvariable()); s != "" {
		args = append(args, "--abstain-below", shellQuote(s))
	}
	args = append(args, a.w.modelArgs()...)
	return strings.Join(args, " "), nil
}

func (a *askView) copyCommand() {
	cmd, err := a.command()
	if err != nil {
		a.w.errorf("copy as command: %v", err)
		return
	}
	tk.ClipboardClear()
	tk.ClipboardAppend(cmd)
	a.w.statusRunf("Copied the command")
	a.w.infof("copied: %s", cmd)
}

// modelArgs are the settings that differ from the environment, as flags.
func (w *window) modelArgs() []string {
	p := w.prefs
	var args []string
	str := func(flag, v string) {
		if v != "" {
			args = append(args, "--"+flag, shellQuote(v))
		}
	}
	num := func(flag string, v int) {
		if v != 0 {
			args = append(args, "--"+flag, fmt.Sprint(v))
		}
	}
	str("device", p.Device)
	num("threads", p.Threads)
	num("gpu-id", p.GPUID)
	num("max-tokens", p.MaxTokens)
	str("model-dir", p.ModelDir)
	str("cache-dir", p.CacheDir)
	str("ort-lib", p.ORTLib)
	str("asr-dir", p.ASRDir)
	str("asr-device", p.ASRDevice)
	str("language", p.Language)
	if p.Offline {
		args = append(args, "--offline")
	}
	if p.FetchGPU {
		args = append(args, "--fetch-gpu")
	}
	str("daemon", p.Daemon)
	str("socket", p.Socket)
	return args
}

// fileAnswer is one file's answer, asked about on its own.
type fileAnswer struct {
	res        *engine.Result
	err        error
	qs         []prompt.Named
	sources    []input.Source
	fromDaemon bool
}

// showFile shows the answer of the file at path, if it was asked about on
// its own.
func (a *askView) showFile(path string) {
	fa, ok := a.perFile[path]
	if !ok {
		return
	}
	title := filepath.Base(path)
	if fa.err != nil {
		a.res.message(title, title+" was not answered:\n\n"+fa.err.Error())
		return
	}
	pic := ""
	for _, f := range a.in.files {
		if f.path == path && f.kind == input.Image {
			pic = path
		}
	}
	a.last, a.lastQs, a.lastSrc = fa.res, fa.qs, fa.sources
	a.res.show(fa.res, fa.qs, fa.sources, title, pic, a.thresholdValue(), fa.fromDaemon)
}

// selectedFile is the file selected in the inputs list, else the first.
func (a *askView) selectedFile() string {
	if idx := a.in.selectedIndexes(); len(idx) > 0 {
		return a.in.files[idx[0]].path
	}
	if len(a.in.files) > 0 {
		return a.in.files[0].path
	}
	return ""
}

// runEach asks the questions of each file on its own, one after another,
// as dcide --each files does.
func (a *askView) runEach(work session.Work, qs []prompt.Named) {
	jobs := a.in.eachSources()
	paths := make([]string, len(a.in.files))
	for i, f := range a.in.files {
		paths[i] = f.path
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancelRun = cancel
	a.busy(true)
	a.perFile = map[string]*fileAnswer{}
	a.in.clearAnswers()
	a.res.message("", "Asking about each file…")
	settings := a.w.settingsNow()
	began := time.Now()
	go func() {
		asker, err := a.w.getAsker(ctx, settings)
		failed := 0
		for i := 0; err == nil && i < len(jobs); i++ {
			post(func() {
				a.why.Configure(tk.Txt(fmt.Sprintf("Asking about %s (%d of %d)…", filepath.Base(paths[i]), i+1, len(jobs))), tk.Style("Muted.TLabel"))
			})
			w := work
			w.Job.Sources = jobs[i]
			res, aerr := asker.Ask(ctx, w)
			if ctx.Err() != nil {
				err = ctx.Err()
				break
			}
			if aerr == nil && asker.Daemon() == nil {
				a.w.setLocalDevice(res.Device)
			}
			if aerr != nil {
				failed++
			}
			fa := &fileAnswer{res: res, err: aerr, qs: qs, sources: jobs[i], fromDaemon: asker.Daemon() != nil}
			post(func() {
				a.perFile[paths[i]] = fa
				summary := "failed"
				if fa.err == nil {
					summary, _ = session.Scalar(fa.res.Answers[fa.res.Names[0]])
					if f, perr := strconv.ParseFloat(summary, 64); perr == nil && strings.Contains(summary, ".") {
						summary = strconv.FormatFloat(f, 'f', 3, 64)
					}
				} else {
					a.w.errorf("%s: %v", filepath.Base(paths[i]), fa.err)
				}
				a.in.setAnswer(i, summary)
				if sel := a.selectedFile(); sel == paths[i] || (i == 0 && a.perFile[sel] == nil) {
					a.showFile(paths[i])
				}
			})
		}
		post(func() {
			a.cancelRun = nil
			cancel()
			a.busy(false)
			a.w.refreshStatus()
			switch {
			case err != nil && ctx.Err() != nil:
				a.why.Configure(tk.Txt("Cancelled."), tk.Style("Muted.TLabel"))
			case err != nil:
				a.lastErr = err
				a.showError(err, false)
			default:
				a.lastErr = nil
				msg := fmt.Sprintf("Answered %d files; select one to see its answer.", len(jobs)-failed)
				if failed > 0 {
					msg += fmt.Sprintf(" %d failed (see the log).", failed)
				}
				a.why.Configure(tk.Txt(msg), tk.Style("Muted.TLabel"))
				a.w.statusRunf("Answered %d files in %.1f s", len(jobs)-failed, time.Since(began).Seconds())
				a.showFile(a.selectedFile())
			}
		})
	}()
}

// example is a ready-made question about a ready-made input.
type example struct {
	title  string
	state  string
	schema string
}

var examples_ = []example{
	{"Support ticket: refund, topic, urgency", "Hi, I was charged twice for order #4417 (€48.50 each). Please refund the duplicate today — I need the money for rent.",
		`{"refund": {"type": "noul", "instructions": "Is the customer asking for a refund?"},
 "topic": {"type": "choice", "instructions": "What is the ticket about?", "criteria": {"billing": "payments, charges, refunds", "shipping": null, "account": null, "other": null}},
 "urgency": {"type": "score", "instructions": "How urgent is it?", "criteria": ["low", "medium", "high"]},
 "amount": {"type": "number", "instructions": "How much was charged each time?", "unit": "EUR"},
 "order": {"type": "text", "instructions": "The order number"}}`},
	{"Review: sentiment and stars", "The battery lasts two days and the screen is gorgeous, but the speaker crackles at full volume. Still, for the price I'd buy it again.",
		`{"positive": {"type": "noul", "instructions": "Is the review positive overall?"},
 "stars": {"type": "number", "instructions": "How many stars would the reviewer give?", "range": [1, 5], "step": 1},
 "flaws": {"type": "choice", "instructions": "What does the reviewer complain about?", "multiple": true, "criteria": {"battery": null, "screen": null, "sound": null, "price": null}}}`},
	{"Meeting note: date and owner", "Notes 3 March: Priya will send the revised budget to finance by Friday 7 March 2025; the launch moves to Q3.",
		`{"due": {"type": "date", "instructions": "When is the budget due?"},
 "owner": {"type": "text", "instructions": "Who sends the budget?"},
 "delayed": {"type": "noul", "instructions": "Was the launch delayed?"}}`},
	{"Picture: where are the things (add a picture)", "",
		`{"thing": {"type": "box", "instructions": "The main subject of the picture"},
 "people": {"type": "boxes", "instructions": "Each person", "max": 8}}`},
}

func (a *askView) loadExample(ex example) {
	a.w.nb.Select(0)
	if ex.state != "" {
		a.in.state.set(ex.state)
	}
	sc, err := session.ParseSchema([]byte(ex.schema))
	if err != nil {
		a.w.errorf("example: %v", err)
		return
	}
	a.q.nb.Select(0)
	a.q.loadSchema(sc.Object)
	a.in.check()
	a.checkReady()
}
