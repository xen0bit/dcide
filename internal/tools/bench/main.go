// Command bench times dcide's typical workflows end to end, with the real
// model, and says where the time goes: each workflow's wall time, and the
// time spent in each stage its progress reports (package progress) -
// reading the inputs, transcribing, looking, thinking - so a change can be
// measured before and after.
//
//	go run ./internal/tools/bench                  # every workflow, 3 runs each
//	go run ./internal/tools/bench -only text,video-4min -runs 5
//	go run ./internal/tools/bench -json before.json
//	go run ./internal/tools/bench -compare before.json
//
// The model loads in this process (as `dcide --no-daemon` would), from the
// usual cache; DCIDE_DEVICE and the other DCIDE_ settings apply. Videos are
// made with ffmpeg into a temporary folder; without ffmpeg their workflows
// are skipped.
package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/pprof"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/asr"
	"github.com/xen0bit/dcide/internal/cli"
	"github.com/xen0bit/dcide/internal/d1"
	"github.com/xen0bit/dcide/internal/engine"
	"github.com/xen0bit/dcide/internal/flow"
	"github.com/xen0bit/dcide/internal/input"
	"github.com/xen0bit/dcide/internal/progress"
	"github.com/xen0bit/dcide/internal/session"
)

// workflow is one thing a person does with dcide.
type workflow struct {
	name, about string
	needs       string // "video" when it needs the made videos
	run         func(ctx context.Context, b *bench) error
}

type bench struct {
	asker    session.Asker
	examples string // the example flows, copied out
	media    string // the made videos
}

func main() {
	runs := flag.Int("runs", 3, "timed runs of each workflow (after one untimed warm-up)")
	only := flag.String("only", "", "comma-separated workflows to run (default: all)")
	jsonOut := flag.String("json", "", "write the results as JSON to this file")
	compare := flag.String("compare", "", "a -json file of an earlier run to compare with")
	list := flag.Bool("list", false, "list the workflows")
	cpuProfile := flag.String("cpuprofile", "", "write a CPU profile of the timed runs to this file")
	flag.Parse()

	wfs := workflows()
	if *list {
		for _, w := range wfs {
			fmt.Printf("%-14s %s\n", w.name, w.about)
		}
		return
	}
	if *only != "" {
		want := map[string]bool{}
		for n := range strings.SplitSeq(*only, ",") {
			want[strings.TrimSpace(n)] = true
		}
		wfs = slices.DeleteFunc(wfs, func(w workflow) bool { return !want[w.name] })
		if len(wfs) == 0 {
			fail(fmt.Errorf("no workflow named %s (-list lists them)", *only))
		}
	}

	ctx := context.Background()
	tmp, err := os.MkdirTemp("", "dcide-bench")
	if err != nil {
		fail(err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	b := &bench{examples: filepath.Join(tmp, "examples"), media: filepath.Join(tmp, "media")}
	if err := os.CopyFS(b.examples, flow.ExamplesFS()); err != nil {
		fail(err)
	}
	haveVideo := makeVideos(b.media) == nil

	settings := session.Settings{D1: d1.OptionsFromEnv(), ASR: asr.OptionsFromEnv(), Daemon: session.DaemonNever}
	settings.ASR.CacheDir, settings.ASR.ORTLib, settings.ASR.GPUID = settings.D1.CacheDir, settings.D1.ORTLib, settings.D1.GPUID
	b.asker, err = session.NewAsker(ctx, settings, session.Openers{Open: cli.OpenD1, OpenASR: cli.OpenASR}, session.Hooks{})
	if err != nil {
		fail(err)
	}
	defer b.asker.Close()

	// The model loads with the first request: timed on its own.
	loadBegan := time.Now()
	if _, err := b.ask(ctx, `{"ok": {"type": "noul", "instructions": "Is this a greeting?"}}`, input.Source{Name: "text", Data: []byte("hello")}); err != nil {
		fail(fmt.Errorf("loading the model: %w", err))
	}
	report := Report{Started: time.Now(), Load: time.Since(loadBegan).Seconds(), Runs: *runs}
	fmt.Fprintf(os.Stderr, "model loaded and first ask answered in %.1fs\n", report.Load)

	if *cpuProfile != "" {
		f, err := os.Create(*cpuProfile)
		if err != nil {
			fail(err)
		}
		if err := pprof.StartCPUProfile(f); err != nil {
			fail(err)
		}
		defer pprof.StopCPUProfile()
	}
	for _, w := range wfs {
		if w.needs == "video" && !haveVideo {
			fmt.Fprintf(os.Stderr, "%s: skipped (no ffmpeg to make its video)\n", w.name)
			continue
		}
		if err := w.run(ctx, b); err != nil { // warm-up
			fail(fmt.Errorf("%s: %w", w.name, err))
		}
		r := Result{Name: w.name, About: w.about}
		for range *runs {
			rec := newRecorder()
			began := time.Now()
			err := w.run(progress.With(ctx, rec.event), b)
			total := time.Since(began).Seconds()
			if err != nil {
				fail(fmt.Errorf("%s: %w", w.name, err))
			}
			r.Totals = append(r.Totals, total)
			r.stages = append(r.stages, rec.close())
		}
		r.summarize()
		report.Results = append(report.Results, r)
		fmt.Fprintf(os.Stderr, "%-14s p50 %7.2fs\n", w.name, r.P50)
	}

	var prev *Report
	if *compare != "" {
		raw, err := os.ReadFile(*compare)
		if err != nil {
			fail(err)
		}
		prev = &Report{}
		if err := json.Unmarshal(raw, prev); err != nil {
			fail(fmt.Errorf("%s: %w", *compare, err))
		}
	}
	report.print(prev)
	if *jsonOut != "" {
		raw, _ := json.MarshalIndent(report, "", "  ")
		if err := os.WriteFile(*jsonOut, append(raw, '\n'), 0o644); err != nil {
			fail(err)
		}
	}
}

func fail(err error) {
	fmt.Fprintln(os.Stderr, "bench:", err)
	os.Exit(1)
}

// Report is a bench run.
type Report struct {
	Started time.Time `json:"started"`
	// Load is the model's load and first answer, in seconds.
	Load    float64  `json:"load"`
	Runs    int      `json:"runs"`
	Results []Result `json:"results"`
}

// Result is one workflow's timings.
type Result struct {
	Name  string `json:"name"`
	About string `json:"about"`
	// Totals are each run's wall time; P50 and Min theirs.
	Totals []float64 `json:"totals"`
	P50    float64   `json:"p50"`
	Min    float64   `json:"min"`
	// Stages are the median seconds spent in each stage.
	Stages map[string]float64 `json:"stages"`
	stages []map[string]float64
}

func (r *Result) summarize() {
	r.P50, r.Min = median(r.Totals), slices.Min(r.Totals)
	r.Stages = map[string]float64{}
	names := map[string]bool{}
	for _, s := range r.stages {
		for k := range s {
			names[k] = true
		}
	}
	for k := range names {
		var v []float64
		for _, s := range r.stages {
			v = append(v, s[k])
		}
		r.Stages[k] = median(v)
	}
}

func median(v []float64) float64 {
	s := slices.Sorted(slices.Values(v))
	if len(s) == 0 {
		return 0
	}
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

func (r *Report) print(prev *Report) {
	was := map[string]Result{}
	if prev != nil {
		for _, p := range prev.Results {
			was[p.Name] = p
		}
		fmt.Printf("model load + first ask: %.2fs (was %.2fs)\n\n", r.Load, prev.Load)
	} else {
		fmt.Printf("model load + first ask: %.2fs\n\n", r.Load)
	}
	fmt.Printf("%-14s %9s %9s", "workflow", "p50 s", "min s")
	if prev != nil {
		fmt.Printf(" %9s %8s", "was p50", "change")
	}
	fmt.Println("  where the time goes (median s)")
	for _, res := range r.Results {
		fmt.Printf("%-14s %9.2f %9.2f", res.Name, res.P50, res.Min)
		if p, ok := was[res.Name]; ok {
			fmt.Printf(" %9.2f %+7.0f%%", p.P50, 100*(res.P50-p.P50)/p.P50)
		} else if prev != nil {
			fmt.Printf(" %9s %8s", "-", "")
		}
		keys := slices.Collect(maps.Keys(res.Stages))
		sort.Slice(keys, func(i, j int) bool {
			return cmp.Or(cmp.Compare(res.Stages[keys[j]], res.Stages[keys[i]]), strings.Compare(keys[i], keys[j])) < 0
		})
		var parts []string
		for _, k := range keys {
			if res.Stages[k] >= 0.005 {
				parts = append(parts, fmt.Sprintf("%s %.2f", k, res.Stages[k]))
			}
		}
		fmt.Printf("  %s\n", strings.Join(parts, ", "))
	}
}

// recorder adds up the time spent in each stage: from a stage's report
// to the next report of any kind that changes what is being done.
type recorder struct {
	mu    sync.Mutex
	stage string
	at    time.Time
	spent map[string]float64
}

func newRecorder() *recorder {
	return &recorder{stage: "starting", at: time.Now(), spent: map[string]float64{}}
}

func (r *recorder) event(e progress.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := time.Now()
	r.spent[r.stage] += now.Sub(r.at).Seconds()
	r.at = now
	if e.Stage != "" {
		r.stage = e.Stage
	} else if e.Unit != "" && e.Done == e.Total && e.Total > 0 {
		r.stage = "between " + e.Unit + "s"
	}
}

func (r *recorder) close() map[string]float64 {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.spent[r.stage] += time.Since(r.at).Seconds()
	return r.spent
}

// ask asks the questions (a JSON object) about sources.
func (b *bench) ask(ctx context.Context, questions string, sources ...input.Source) (*engine.Result, error) {
	sc, err := session.ParseSchema([]byte(questions))
	if err != nil {
		return nil, err
	}
	return b.asker.Ask(ctx, session.Work{Job: engine.Job{Questions: sc.Named, Sources: sources, Input: input.Options{Segment: input.SegmentAuto}}, Schema: []byte(questions)})
}

func (b *bench) file(rel string) input.Source {
	p := filepath.Join(b.examples, rel)
	return input.Source{Name: filepath.Base(p), Path: p}
}

func (b *bench) video(name string) input.Source {
	p := filepath.Join(b.media, name)
	return input.Source{Name: name, Path: p}
}

// suite runs an example flow's test set, as the Flows tab's Run tests does.
func (b *bench) suite(ctx context.Context, name string, jobs int) error {
	dir := filepath.Join(b.examples, name)
	f, err := flow.LoadChecked(filepath.Join(dir, name+".flow.json"))
	if err != nil {
		return err
	}
	sp := filepath.Join(dir, name+".tests.json")
	s, err := flow.LoadSuite(sp)
	if err != nil {
		return err
	}
	r := flow.Runner{Ask: session.FlowAsk(b.asker, engine.Options{}, input.Options{Segment: input.SegmentAuto})}
	rep := flow.RunSuite(ctx, s, sp, f, filepath.Join(dir, name+".flow.json"), r, jobs, nil)
	for _, res := range rep.Results {
		if res.Error != "" {
			return fmt.Errorf("case %s: %s", res.Case, res.Error)
		}
	}
	return nil
}

// videoFlow is a flow of three asks about one video, as one that sorts
// clips would be.
const videoFlow = `{"name": "clip", "start": "s", "nodes": [
 {"id": "s", "kind": "start", "next": "look"},
 {"id": "look", "kind": "ask", "questions": {"moving": {"type": "noul", "instructions": "Is something moving?"}}, "next": "colour"},
 {"id": "colour", "kind": "ask", "questions": {"colour": {"type": "choice", "instructions": "Main colour?", "criteria": {"red": null, "green": null, "blue": null, "other": null}}}, "next": "text"},
 {"id": "text", "kind": "ask", "questions": {"text": {"type": "noul", "instructions": "Is there writing on screen?"}}, "next": "e"},
 {"id": "e", "kind": "end", "ending": "done"}]}`

func workflows() []workflow {
	ticket := `{"spam": {"type": "noul", "instructions": "Is this email spam?"}, "urgent": {"type": "noul", "instructions": "Is the sender blocked right now?"}, "topic": {"type": "choice", "instructions": "What is the email about?", "criteria": {"billing": null, "bug": null, "account": null, "question": null}}}`
	receipt := `{"receipt": {"type": "noul", "instructions": "Is this a photo of a receipt?"}, "total": {"type": "number", "instructions": "The total amount"}}`
	moving := `{"moving": {"type": "noul", "instructions": "Is something moving?"}, "colour": {"type": "choice", "instructions": "Main colour?", "criteria": {"red": null, "green": null, "blue": null, "other": null}}}`
	return []workflow{
		{name: "text", about: "Ask: three questions about an email", run: func(ctx context.Context, b *bench) error {
			_, err := b.ask(ctx, ticket, b.file("support-triage/emails/refund.txt"))
			return err
		}},
		{name: "picture", about: "Ask: two questions about a photo", run: func(ctx context.Context, b *bench) error {
			_, err := b.ask(ctx, receipt, b.file("check-receipt/photos/lunch.png"))
			return err
		}},
		{name: "video-20s", about: "Ask: two questions about a 20 s video, no sound", needs: "video", run: func(ctx context.Context, b *bench) error {
			_, err := b.ask(ctx, moving, b.video("short.mp4"))
			return err
		}},
		{name: "video-4min", about: "Ask: two questions about a 4 min video with sound, read in segments", needs: "video", run: func(ctx context.Context, b *bench) error {
			_, err := b.ask(ctx, moving, b.video("long.mp4"))
			return err
		}},
		{name: "flow-text", about: "Flows: support-triage's test set (5 emails), one at a time", run: func(ctx context.Context, b *bench) error {
			return b.suite(ctx, "support-triage", 1)
		}},
		{name: "flow-photo", about: "Flows: check-receipt's test set (3 photos), one at a time", run: func(ctx context.Context, b *bench) error {
			return b.suite(ctx, "check-receipt", 1)
		}},
		{name: "flow-video", about: "Flows: three asks about one 20 s video", needs: "video", run: func(ctx context.Context, b *bench) error {
			f, err := flow.Parse([]byte(videoFlow))
			if err != nil {
				return err
			}
			r := flow.Runner{Ask: session.FlowAsk(b.asker, engine.Options{}, input.Options{Segment: input.SegmentAuto})}
			run := r.Run(ctx, f, "", []flow.Input{{Path: filepath.Join(b.media, "short.mp4")}})
			if run.Error != "" {
				return fmt.Errorf("%s", run.Error)
			}
			return nil
		}},
		{name: "batch-40", about: "Batch: three questions of 40 lines, 1 at a time", run: func(ctx context.Context, b *bench) error {
			return b.batch(ctx, ticket, 40, 1)
		}},
		{name: "batch-40-j4", about: "Batch: the same, 4 at a time", run: func(ctx context.Context, b *bench) error {
			return b.batch(ctx, ticket, 40, 4)
		}},
	}
}

// batch asks questions of n lines, jobs at a time.
func (b *bench) batch(ctx context.Context, questions string, n, jobs int) error {
	var emails []string
	_ = fs.WalkDir(os.DirFS(b.examples), "support-triage/emails", func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			raw, _ := os.ReadFile(filepath.Join(b.examples, p))
			emails = append(emails, strings.Join(strings.Fields(string(raw)), " "))
		}
		return nil
	})
	var list strings.Builder
	for i := range n {
		list.WriteString(emails[i%len(emails)] + "\n")
	}
	sc, err := session.ParseSchema([]byte(questions))
	if err != nil {
		return err
	}
	spec := session.BatchSpec{Mode: session.EachLines, List: strings.NewReader(list.String()), Jobs: jobs, Total: n}
	var firstErr error
	err = session.RunBatch(ctx, b.asker, spec, func(sources []input.Source) session.Work {
		return session.Work{Job: engine.Job{Questions: sc.Named, Sources: sources}, Schema: []byte(questions)}
	}, func(oc session.Outcome) {
		if oc.Err != nil && firstErr == nil {
			firstErr = oc.Err
		}
	})
	return cmp.Or(err, firstErr)
}

// makeVideos makes the test videos: 20 s without sound, and 4 min with
// a tone.
func makeVideos(dir string) error {
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	for _, args := range [][]string{
		{"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24:duration=20", "-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p", filepath.Join(dir, "short.mp4")},
		{"-f", "lavfi", "-i", "testsrc2=size=640x360:rate=24:duration=240", "-f", "lavfi", "-i", "sine=frequency=440:duration=240",
			"-c:v", "libx264", "-preset", "veryfast", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", filepath.Join(dir, "long.mp4")},
	} {
		cmd := exec.Command("ffmpeg", append([]string{"-loglevel", "error", "-y"}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("ffmpeg: %v: %s", err, out)
		}
	}
	return nil
}
