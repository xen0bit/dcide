package harness_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/xen0bit/dcide/internal/harness"
	"github.com/xen0bit/dcide/internal/harness/deciders"
)

// counter counts up by the picked step until it reaches its target.
type counterState struct {
	N      int    `json:"n"`
	Target int    `json:"target"`
	Last   string `json:"last,omitempty"`
}

type counter struct {
	target int
	limit  int
	view   func(s counterState, tokens int) harness.View
	fail   error
}

func (c *counter) pick() harness.Picking[counterState] {
	return harness.Picking[counterState]{Spec: harness.PickSpec[counterState]{
		Instructions: "How far to count?",
		Limit:        c.limit,
		Choices: func(s counterState) ([]harness.Choice, error) {
			if s.N >= s.Target {
				return nil, nil
			}
			return []harness.Choice{
				{Type: "step", Key: "one", Text: "Count one", Data: json.RawMessage(`{"by":1}`)},
				{Type: "step", Key: "two", Text: "Count two"},
				{Type: "stop", Key: "stop", Text: "Stop", Priority: -1},
			}, nil
		},
		Transition: func(_ context.Context, s counterState, ch harness.Choice) (counterState, error) {
			if c.fail != nil {
				return s, c.fail
			}
			switch ch.Key {
			case "one":
				s.N++
			case "two":
				s.N += 2
			case "stop":
				s.Target = s.N
			}
			s.Last = ch.Key
			return s, nil
		},
	}}
}

func (c *counter) Initial(context.Context) (counterState, error) {
	return counterState{Target: c.target}, nil
}
func (c *counter) Questions(s counterState) (harness.Questions, error) { return c.pick().Questions(s) }
func (c *counter) Transition(ctx context.Context, s counterState, a harness.Answers, _ *harness.Session) (counterState, error) {
	return c.pick().Transition(ctx, s, a)
}

type viewCounter struct{ *counter }

func (v viewCounter) View(_ context.Context, s counterState, tokens int, _ float64) (harness.View, error) {
	return v.view(s, tokens), nil
}

var shared = harness.Shared{Name: "counter", Version: "0.1.0", Limits: harness.Limits{WindowShare: 0.9}}

func pickFirst(ls []string) string { return ls[0] }

func TestRunAsksUntilDone(t *testing.T) {
	f := &deciders.Fake{Policy: deciders.Answering(0.5, pickFirst)}
	r, err := harness.Run(context.Background(), shared, &counter{target: 3, limit: 10}, f, harness.RunOptions{Case: "c1"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Ended != harness.Done || r.Steps != 3 || r.State.N != 3 {
		t.Fatalf("got %+v", r)
	}
	es := r.Trace.Entries()
	types := []string{}
	for _, e := range es {
		types = append(types, e.Type)
	}
	want := "start state questions answers state questions answers state questions answers state ended"
	if strings.Join(types, " ") != want {
		t.Fatalf("entries %v", types)
	}
	s := es[0].Start
	if s.Domain != "counter" || s.Case != "c1" || s.Model != "fake/decider" || s.Definition != shared.Def().Hash {
		t.Fatalf("start %+v", s)
	}
	// The model never sees the pick's facts; the trace keeps them.
	sent := f.Requests()[0].Questions[0].Question
	if sent.Data != nil {
		t.Fatalf("sent data %s", sent.Data)
	}
	asked := es[2].Questions[0].Question
	keys := harness.PickKeys(asked)
	if keys["o1"] != "one" || keys["o3"] != "stop" {
		t.Fatalf("keys %v", keys)
	}
}

func TestTraceJSONRoundTrip(t *testing.T) {
	f := &deciders.Fake{Policy: deciders.Answering(0.5, pickFirst)}
	r, err := harness.Run(context.Background(), shared, &counter{target: 2, limit: 10}, f, harness.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	for _, e := range r.Trace.Entries() {
		b, err := json.Marshal(e)
		if err != nil {
			t.Fatal(err)
		}
		buf.Write(b)
		buf.WriteByte('\n')
	}
	first := strings.SplitN(buf.String(), "\n", 2)[0]
	if !strings.HasPrefix(first, `{"type":"start","domain":"counter","version":"0.1.0","definition":"`) || !strings.Contains(first, `"case":null`) {
		t.Fatalf("start line %s", first)
	}
	if !strings.Contains(buf.String(), `"criteria":{"o1":"Count one","o2":"Count two","o3":"Stop"}`) {
		t.Fatalf("criteria not in order: %s", buf.String())
	}
	back, err := harness.ParseTrace(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if len(back) != len(r.Trace.Entries()) {
		t.Fatalf("read %d entries", len(back))
	}
	if back[2].Questions[0].Question.Labels[2].Text != "Stop" {
		t.Fatalf("questions %+v", back[2].Questions)
	}
}

func TestStepLimitAndNoSteps(t *testing.T) {
	sh := shared
	sh.Limits.Steps = 2
	f := &deciders.Fake{Policy: deciders.Answering(0.5, pickFirst)}
	r, err := harness.Run(context.Background(), sh, &counter{target: 10, limit: 10}, f, harness.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Ended != harness.StepLimit || r.Steps != 2 {
		t.Fatalf("got %+v", r)
	}
	r, err = harness.Run(context.Background(), shared, &counter{target: 0, limit: 10}, f, harness.RunOptions{})
	if err != nil || r.Ended != harness.Done || r.Steps != 0 {
		t.Fatalf("got %+v %v", r, err)
	}
}

func TestFailures(t *testing.T) {
	f := &deciders.Fake{Policy: func(harness.Request, int) harness.Result { return deciders.Failing("boom", false) }}
	r, err := harness.Run(context.Background(), shared, &counter{target: 3, limit: 10}, f, harness.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Ended != harness.Failed || r.Error != "boom" || r.Steps != 1 {
		t.Fatalf("got %+v", r)
	}
	end, _ := harness.EndOf(r.Trace.Entries())
	if end.Error != "boom" {
		t.Fatalf("end %+v", end)
	}
	// An answer outside the question.
	f = &deciders.Fake{Policy: func(req harness.Request, _ int) harness.Result {
		return deciders.Answered(harness.Answers{"pick": harness.ChoiceAnswer("o9", map[string]float64{"o9": 1})})
	}}
	r, _ = harness.Run(context.Background(), shared, &counter{target: 3, limit: 10}, f, harness.RunOptions{})
	if r.Ended != harness.Failed || !strings.Contains(r.Error, "none of its labels") {
		t.Fatalf("got %+v", r)
	}
	// No answer at all.
	f = &deciders.Fake{Policy: func(harness.Request, int) harness.Result { return deciders.Answered(harness.Answers{}) }}
	r, _ = harness.Run(context.Background(), shared, &counter{target: 3, limit: 10}, f, harness.RunOptions{})
	if r.Ended != harness.Failed || r.Error != "no answer to pick" {
		t.Fatalf("got %+v", r)
	}
	// A transition that fails stops the case.
	f = &deciders.Fake{Policy: deciders.Answering(0.5, pickFirst)}
	_, err = harness.Run(context.Background(), shared, &counter{target: 3, limit: 10, fail: errors.New("broken")}, f, harness.RunOptions{})
	if err == nil || err.Error() != "broken" {
		t.Fatalf("err %v", err)
	}
}

func TestShrinkingViews(t *testing.T) {
	var rooms []int
	c := &counter{target: 1, limit: 10, view: func(s counterState, tokens int) harness.View {
		rooms = append(rooms, tokens)
		return harness.View{State: s}
	}}
	f := &deciders.Fake{Tokens: 1000, Policy: func(_ harness.Request, call int) harness.Result {
		if call < 3 {
			return deciders.Failing("context length exceeded", true)
		}
		return deciders.Answering(0.5, pickFirst)(harness.Request{Questions: c.questionsNow()}, call)
	}}
	r, err := harness.Run(context.Background(), shared, viewCounter{c}, f, harness.RunOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if r.Ended != harness.Done || len(rooms) != 3 || rooms[1] != int(float64(rooms[0])*0.7) {
		t.Fatalf("rooms %v result %+v", rooms, r)
	}
	notes := 0
	for _, e := range r.Trace.Entries() {
		if e.Type == harness.EntryNote {
			notes++
		}
	}
	if notes != 2 {
		t.Fatalf("notes %d", notes)
	}
	// Without a view, a too-long request is sent once.
	f = &deciders.Fake{Policy: func(harness.Request, int) harness.Result { return deciders.Failing("too long", true) }}
	r, _ = harness.Run(context.Background(), shared, &counter{target: 1, limit: 10}, f, harness.RunOptions{})
	if len(f.Requests()) != 1 || r.Ended != harness.Failed {
		t.Fatalf("requests %d", len(f.Requests()))
	}
}

func (c *counter) questionsNow() harness.Questions {
	qs, _ := c.Questions(counterState{Target: c.target})
	return qs
}

// many asks several bool questions in one step.
type many struct{ n int }

func (m many) Initial(context.Context) (map[string]any, error) {
	return map[string]any{"done": false}, nil
}
func (m many) Questions(s map[string]any) (harness.Questions, error) {
	if s["done"] == true {
		return nil, nil
	}
	var qs harness.Questions
	for i := range m.n {
		qs = append(qs, harness.Named{ID: fmt.Sprintf("q%d", i), Question: harness.BoolQuestion(strings.Repeat("Is it so? ", 20), "yes", "no")})
	}
	return qs, nil
}
func (m many) Transition(_ context.Context, s map[string]any, a harness.Answers, _ *harness.Session) (map[string]any, error) {
	return map[string]any{"done": true, "answers": len(a)}, nil
}

func TestBatchesAndHalves(t *testing.T) {
	qs, _ := many{6}.Questions(map[string]any{})
	one := harness.EstimateTokens(harness.Questions{qs[0]}, 3)
	bs := harness.Batches(qs, one*2, 3)
	if len(bs) != 3 || len(bs[0]) != 2 {
		t.Fatalf("batches %d", len(bs))
	}
	// A window that fits two questions a batch: three requests.
	f := &deciders.Fake{Tokens: int(float64(one*2)/0.9/0.4) + 3, Policy: deciders.Answering(0.7, nil)}
	r, err := harness.Run(context.Background(), shared, many{6}, f, harness.RunOptions{})
	if err != nil || r.Ended != harness.Done {
		t.Fatalf("%+v %v", r, err)
	}
	if n := len(f.Requests()); n != 3 {
		t.Fatalf("requests %d", n)
	}
	// Too long until single questions: halves down to one.
	f = &deciders.Fake{Policy: func(req harness.Request, _ int) harness.Result {
		if len(req.Questions) > 1 {
			return deciders.Failing("too many tokens", true)
		}
		return deciders.Answering(0.7, nil)(req, 0)
	}}
	r, err = harness.Run(context.Background(), shared, many{4}, f, harness.RunOptions{})
	if err != nil || r.Ended != harness.Done || r.State["answers"] != float64(4) && r.State["answers"] != 4 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestPickLimitKeepsStop(t *testing.T) {
	f := &deciders.Fake{Policy: deciders.Answering(0.5, pickFirst)}
	r, _ := harness.Run(context.Background(), shared, &counter{target: 1, limit: 2}, f, harness.RunOptions{})
	q := r.Trace.Entries()[2].Questions[0].Question
	if len(q.Labels) != 2 || q.Labels[0].Text != "Count one" || q.Labels[1].Text != "Stop" || harness.PickCut(q) != 1 {
		t.Fatalf("labels %+v cut %d", q.Labels, harness.PickCut(q))
	}
	facts := harness.PickFacts(q)
	if string(facts["o1"].Data) != `{"by":1}` {
		t.Fatalf("facts %+v", facts)
	}
}

func TestOfferChoices(t *testing.T) {
	cs := []harness.Choice{{Key: "a", Text: "A", Priority: 1}, {Key: "b", Text: "B"}, {Key: "c", Text: "C", Priority: -1}}
	got, err := harness.OfferChoices(cs, 2)
	if err != nil || len(got) != 2 || got[0].Key != "b" || got[1].Key != "c" {
		t.Fatalf("got %+v %v", got, err)
	}
	if got, _ := harness.OfferChoices(cs, 0); len(got) != 0 {
		t.Fatalf("room 0: %v", got)
	}
	if _, err := harness.OfferChoices([]harness.Choice{{Key: "a", Text: "A"}, {Key: "a", Text: "B"}}, 5); err == nil {
		t.Fatal("two keys")
	}
	if _, err := harness.OfferChoices([]harness.Choice{{Key: "a", Text: "A"}, {Key: "b", Text: "A"}}, 5); err == nil {
		t.Fatal("two texts")
	}
	p, err := harness.PickQuestion(nil, "x", 5)
	if p != nil || err != nil {
		t.Fatal("no choices is no pick")
	}
}

func TestJoinTypes(t *testing.T) {
	type st struct{ Log []string }
	moves := harness.Bind(harness.ChoiceType[st, int]{
		Type: "move",
		Choices: func(st) ([]harness.TypedChoice[int], error) {
			return []harness.TypedChoice[int]{{Key: "1", Text: "Move 1", Arg: 1}, {Key: "2", Text: "Move 2", Arg: 2}}, nil
		},
		Transition: func(_ context.Context, s st, arg int, key string) (st, error) {
			s.Log = append(s.Log, fmt.Sprintf("%s=%d", key, arg))
			return s, nil
		},
	})
	stop := harness.Bind(harness.ChoiceType[st, struct{}]{
		Type: "stop",
		Choices: func(st) ([]harness.TypedChoice[struct{}], error) {
			return []harness.TypedChoice[struct{}]{{Key: "now", Text: "Stop"}}, nil
		},
		Transition: func(_ context.Context, s st, _ struct{}, key string) (st, error) {
			s.Log = append(s.Log, key)
			return s, nil
		},
	})
	choices, transition := harness.JoinTypes(moves, stop)
	cs, _ := choices(st{})
	if len(cs) != 3 || cs[1].Key != "move:2" || cs[2].Type != "stop" {
		t.Fatalf("choices %+v", cs)
	}
	s, err := transition(context.Background(), st{}, cs[1])
	if err != nil || s.Log[0] != "move:2=2" {
		t.Fatalf("%+v %v", s, err)
	}
}

func TestReplay(t *testing.T) {
	f := &deciders.Fake{Policy: deciders.Answering(0.5, pickFirst)}
	c := &counter{target: 3, limit: 10}
	r, err := harness.Run(context.Background(), shared, c, f, harness.RunOptions{Case: "c"})
	if err != nil {
		t.Fatal(err)
	}
	entries := r.Trace.Entries()
	rep, err := harness.ReplayOf(entries, 0, false)
	if err != nil {
		t.Fatal(err)
	}
	// A whole replay asks no model, under the trace's limits.
	sh := shared
	sh.Limits.Steps = 1
	r2, err := harness.Run(context.Background(), sh, c, harness.RecordedModel(entries), harness.RunOptions{Case: "c", Replay: rep})
	if err != nil || r2.Ended != harness.Done || r2.Steps != 3 || r2.State.N != 3 {
		t.Fatalf("%+v %v", r2, err)
	}
	for _, e := range r2.Trace.Entries() {
		if e.Type == harness.EntryAnswers && !e.Repeated {
			t.Fatal("answers not marked repeated")
		}
	}
	// A fork repeats one step and lets the model go on; transitions run.
	fork, err := harness.ReplayOf(entries, 1, true)
	if err != nil {
		t.Fatal(err)
	}
	f2 := &deciders.Fake{Policy: deciders.Answering(0.5, func(ls []string) string { return ls[1] })}
	r3, err := harness.Run(context.Background(), shared, c, f2, harness.RunOptions{Case: "c", Replay: fork})
	if err != nil || r3.State.N != 3 || r3.State.Last != "two" || len(f2.Requests()) != 1 {
		t.Fatalf("%+v %v requests %d", r3.State, err, len(f2.Requests()))
	}
	// Another case is refused.
	if _, err := harness.Run(context.Background(), shared, c, f, harness.RunOptions{Case: "other", Replay: rep}); err == nil || !strings.Contains(err.Error(), "case c, not of other") {
		t.Fatalf("err %v", err)
	}
	// A fork past the trace is refused.
	if _, err := harness.ReplayOf(entries, 9, true); err == nil {
		t.Fatal("fork past the end")
	}
	// A trace that did not end cannot be replayed whole.
	if _, err := harness.ReplayOf(entries[:len(entries)-1], 0, false); err == nil {
		t.Fatal("unended trace")
	}
}

func TestReplayFindsPickByKey(t *testing.T) {
	f := &deciders.Fake{Policy: deciders.Answering(0.5, func(ls []string) string { return ls[1] })}
	c := &counter{target: 2, limit: 10}
	r, _ := harness.Run(context.Background(), shared, c, f, harness.RunOptions{})
	rep, _ := harness.ReplayOf(r.Trace.Entries(), 0, false)
	// The domain now offers its choices in another order, with other texts.
	reordered := &reorderedCounter{c}
	r2, err := harness.Run(context.Background(), shared, reordered, harness.RecordedModel(r.Trace.Entries()), harness.RunOptions{Replay: rep})
	if err != nil || r2.Ended != harness.Done {
		t.Fatalf("%+v %v", r2, err)
	}
	ans := r2.Trace.Entries()[3].Answers["pick"]
	if ans.Choice != "o1" { // "two" is first now
		t.Fatalf("relabeled %+v", ans)
	}
}

type reorderedCounter struct{ *counter }

func (r *reorderedCounter) Questions(s counterState) (harness.Questions, error) {
	if s.N >= s.Target {
		return nil, nil
	}
	p, _ := harness.PickQuestion([]harness.Choice{{Key: "two", Text: "Add 2"}, {Key: "one", Text: "Add 1"}, {Key: "stop", Text: "Halt"}}, "?", 10)
	return harness.Questions{{ID: "pick", Question: p.Question}}, nil
}

func TestRuleParseAndEvaluate(t *testing.T) {
	var r harness.Rule
	src := `{"all":["a",{"any":["b",{"not":"c"}]},{"if":"d","then":"e"},{"atLeast":1,"of":["a","b"]}]}`
	if err := json.Unmarshal([]byte(src), &r); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(r.Leaves(), ","); got != "a,b,c,d,e" {
		t.Fatalf("leaves %s", got)
	}
	back, _ := json.Marshal(r)
	if string(back) != src {
		t.Fatalf("round trip %s", back)
	}
	for _, bad := range []string{`""`, `{"all":[]}`, `{"atLeast":-1,"of":["a"]}`, `{"all":["a"],"x":1}`, `{"if":"a"}`} {
		var x harness.Rule
		if err := json.Unmarshal([]byte(bad), &x); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
	vals := map[string]bool{"a": true, "b": false, "c": true, "d": false, "e": false}
	var calls sync.Map
	var e atomic.Int32
	v, err := harness.EvaluateRule(context.Background(), r, func(_ context.Context, id string) (bool, error) {
		if _, dup := calls.LoadOrStore(id, true); dup {
			t.Errorf("%s checked twice", id)
		}
		if id == "e" {
			e.Add(1)
		}
		return vals[id], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	// a, any(b, not c)=false -> all false
	if v {
		t.Fatal("expected false")
	}
	if e.Load() != 0 {
		t.Fatal("then ran when if was false")
	}
	if err := r.Check(map[string]bool{"a": true}); err == nil {
		t.Fatal("unknown leaf accepted")
	}
}

func TestRuleParallel(t *testing.T) {
	var r harness.Rule
	_ = json.Unmarshal([]byte(`{"all":["a","b","c"]}`), &r)
	var inFlight, most atomic.Int32
	_, err := harness.EvaluateRule(context.Background(), r, func(context.Context, string) (bool, error) {
		n := inFlight.Add(1)
		for {
			m := most.Load()
			if n <= m || most.CompareAndSwap(m, n) {
				break
			}
		}
		time.Sleep(20 * time.Millisecond)
		inFlight.Add(-1)
		return true, nil
	})
	if err != nil || most.Load() < 2 {
		t.Fatalf("parallel %d %v", most.Load(), err)
	}
}

// parent runs two child counters in parallel, then ends.
type parentState struct {
	Done  bool `json:"done"`
	Total int  `json:"total"`
}
type parent struct{ fail bool }

func (p parent) Initial(context.Context) (parentState, error) { return parentState{}, nil }
func (p parent) Questions(s parentState) (harness.Questions, error) {
	if s.Done {
		return nil, nil
	}
	return harness.Q("go", harness.BoolQuestion("Go?", "yes", "no")), nil
}
func (p parent) Transition(ctx context.Context, s parentState, _ harness.Answers, sess *harness.Session) (parentState, error) {
	var a, b harness.RunResult[counterState]
	err := harness.Parallel(
		func() (err error) {
			a, err = harness.RunChild(ctx, sess, "a", &counter{target: 2, limit: 9}, nil)
			return
		},
		func() (err error) {
			b, err = harness.RunChild(ctx, sess, "b", &counter{target: 1, limit: 9}, nil)
			return
		},
	)
	if err != nil {
		return s, err
	}
	if p.fail {
		if _, err := harness.RunChild(ctx, sess, "a", &counter{target: 1, limit: 9}, nil); err == nil {
			return s, errors.New("a repeated name was accepted")
		}
	}
	return parentState{Done: true, Total: a.State.N + b.State.N}, nil
}

func TestSessionsAndThrottle(t *testing.T) {
	var inFlight, most atomic.Int32
	inner := &deciders.Fake{Delay: 10 * time.Millisecond, Policy: func(req harness.Request, n int) harness.Result {
		return deciders.Answering(0.5, pickFirst)(req, n)
	}}
	counting := countingDecider{inner, &inFlight, &most}
	d := harness.Throttled(counting, harness.NewSemaphore(1))
	sess := harness.NewSession(harness.SessionOptions{Shared: shared, Decider: d, Case: "p"})
	r, err := harness.Run(context.Background(), shared, parent{fail: true}, d, harness.RunOptions{Case: "p", Session: sess})
	if err != nil {
		t.Fatal(err)
	}
	if r.State.Total != 3 {
		t.Fatalf("total %d", r.State.Total)
	}
	if most.Load() != 1 {
		t.Fatalf("throttle let %d in at once", most.Load())
	}
	sum := sess.Summary()
	if sum.Steps != 3 || sum.Ended != harness.Done {
		t.Fatalf("summary %+v", sum)
	}
}

type countingDecider struct {
	harness.Decider
	in, most *atomic.Int32
}

func (c countingDecider) Decide(ctx context.Context, r harness.Request) (harness.Result, error) {
	n := c.in.Add(1)
	defer c.in.Add(-1)
	for {
		m := c.most.Load()
		if n <= m || c.most.CompareAndSwap(m, n) {
			break
		}
	}
	return c.Decider.Decide(ctx, r)
}

func TestQuestionJSON(t *testing.T) {
	for _, src := range []string{
		`{"type":"bool","instructions":"Is it?","criteria":{"true":"yes","false":"no"}}`,
		`{"type":"choice","instructions":"Which?","criteria":{"b":"B","a":"A"},"data":{"x":1}}`,
		`{"type":"score","instructions":"How?","criteria":["low","high"]}`,
	} {
		var q harness.Question
		if err := json.Unmarshal([]byte(src), &q); err != nil {
			t.Fatal(err)
		}
		back, _ := json.Marshal(q)
		if string(back) != src {
			t.Errorf("round trip\n got %s\nwant %s", back, src)
		}
	}
	var q harness.Question
	if err := json.Unmarshal([]byte(`{"type":"noul","instructions":"x"}`), &q); err == nil {
		t.Fatal("noul is not a switch question type")
	}
	a := harness.ChoiceAnswer("b", map[string]float64{"b": 0.75, "a": 0.25})
	b, _ := json.Marshal(a)
	if string(b) != `{"type":"choice","choice":"b","probabilities":{"a":0.25,"b":0.75},"confidence":0.75}` {
		t.Fatalf("answer %s", b)
	}
}
