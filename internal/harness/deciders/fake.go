package deciders

import (
	"context"
	"fmt"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/xen0bit/dcide/internal/harness"
)

// FakeUsage is what a fake request costs: 10 input tokens at a tenth of a
// cent, so totals and budgets have something to count.
var FakeUsage = harness.Usage{Input: 10, TotalTokens: 10, Cost: harness.UsageUSD{Input: 0.001, Total: 0.001}}

// Policy answers a fake's request, by the request and its number from 1.
type Policy func(req harness.Request, call int) harness.Result

// Fake answers with a policy and keeps every request, so tests and dry runs
// ask no model.
type Fake struct {
	Name   string
	Tokens int
	Policy Policy
	// Delay is how long each request takes.
	Delay time.Duration

	mu       sync.Mutex
	requests []harness.Request
}

// Model is the fake's name.
func (f *Fake) Model() string {
	if f.Name == "" {
		return "fake/decider"
	}
	return f.Name
}

// Window is 64000 tokens unless set.
func (f *Fake) Window() int {
	if f.Tokens > 0 {
		return f.Tokens
	}
	return 64000
}

// CharsPerToken is 3.
func (f *Fake) CharsPerToken() float64 { return 3 }

// Requests are the requests so far.
func (f *Fake) Requests() []harness.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]harness.Request(nil), f.requests...)
}

// Decide answers by the policy.
func (f *Fake) Decide(ctx context.Context, req harness.Request) (harness.Result, error) {
	f.mu.Lock()
	f.requests = append(f.requests, req)
	n := len(f.requests)
	f.mu.Unlock()
	if f.Delay > 0 {
		select {
		case <-ctx.Done():
			return harness.Result{}, ctx.Err()
		case <-time.After(f.Delay):
		}
	}
	if err := ctx.Err(); err != nil {
		return harness.Result{}, err
	}
	return f.Policy(req, n), nil
}

// Answered is a fake's result with answers.
func Answered(as harness.Answers) harness.Result {
	u := FakeUsage
	return harness.Result{Answers: as, Usage: &u, API: "fake", Provider: "fake", Model: "decider", StopReason: harness.StopOK, Milliseconds: 1}
}

// Failing is a fake's failed result; tooLong when it did not fit.
func Failing(msg string, tooLong bool) harness.Result {
	u := FakeUsage
	return harness.Result{Answers: harness.Answers{}, Usage: &u, API: "fake", Provider: "fake", Model: "decider", StopReason: harness.StopError, ErrorMessage: msg, TooLong: tooLong, Milliseconds: 1}
}

// Answering answers every bool with p, every choice with pick(labels) at
// 0.9 (the last label when pick is nil), and every score with 1.
func Answering(p float64, pick func(labels []string) string) Policy {
	if pick == nil {
		pick = func(ls []string) string { return ls[len(ls)-1] }
	}
	return func(req harness.Request, _ int) harness.Result {
		as := harness.Answers{}
		for _, n := range req.Questions {
			q := n.Question
			switch q.Type {
			case harness.TypeChoice:
				ls := make([]string, len(q.Labels))
				for i, l := range q.Labels {
					ls[i] = l.Label
				}
				c := pick(ls)
				as[n.ID] = harness.Answer{Type: harness.TypeChoice, Choice: c, Probabilities: map[string]float64{c: 0.9}, Confidence: 0.8}
			case harness.TypeBool:
				as[n.ID] = harness.BoolAnswer(p)
			default:
				as[n.ID] = harness.ScoreAnswer(1, 0.5)
			}
		}
		return Answered(as)
	}
}

// Random answers every question at random from seed, with a spread of
// probabilities, for dry runs that should not all go one way.
func Random(seed uint64) Policy {
	var mu sync.Mutex
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	return func(req harness.Request, _ int) harness.Result {
		mu.Lock()
		defer mu.Unlock()
		as := harness.Answers{}
		for _, n := range req.Questions {
			q := n.Question
			switch q.Type {
			case harness.TypeChoice:
				ws := make([]float64, len(q.Labels))
				sum := 0.0
				for i := range ws {
					ws[i] = r.Float64() + 0.01
					sum += ws[i]
				}
				probs := map[string]float64{}
				best, bi := -1.0, 0
				for i, l := range q.Labels {
					probs[l.Label] = ws[i] / sum
					if ws[i] > best {
						best, bi = ws[i], i
					}
				}
				as[n.ID] = harness.ChoiceAnswer(q.Labels[bi].Label, probs)
			case harness.TypeBool:
				as[n.ID] = harness.BoolAnswer(r.Float64())
			default:
				as[n.ID] = harness.ScoreAnswer(r.Float64()*float64(len(q.Levels)-1), r.Float64())
			}
		}
		return Answered(as)
	}
}

// FakeNamed is the fake a model spec fake/<policy> names: yes, no, first,
// last, random or random-<seed>.
func FakeNamed(policy string) (*Fake, error) {
	f := &Fake{Name: "fake/" + policy}
	switch {
	case policy == "yes":
		f.Policy = Answering(0.9, func(ls []string) string { return ls[0] })
	case policy == "no":
		f.Policy = Answering(0.1, nil)
	case policy == "first":
		f.Policy = Answering(0.5, func(ls []string) string { return ls[0] })
	case policy == "last", policy == "":
		f.Policy = Answering(0.5, nil)
	case policy == "random":
		f.Policy = Random(1)
	case strings.HasPrefix(policy, "random-"):
		var seed uint64
		if _, err := fmt.Sscanf(policy, "random-%d", &seed); err != nil {
			return nil, fmt.Errorf("fake/%s: a random fake's seed is a whole number", policy)
		}
		f.Policy = Random(seed)
	default:
		return nil, fmt.Errorf("a fake model is fake/yes, fake/no, fake/first, fake/last, fake/random or fake/random-<seed>, not fake/%s", policy)
	}
	return f, nil
}

// Budget stops a run once its requests have cost more than a cap.
type Budget struct {
	harness.Decider
	// USD is the cap.
	USD float64

	mu    sync.Mutex
	spent float64
}

// BudgetError is a request refused because the budget is spent.
type BudgetError struct{ Spent, Cap float64 }

func (e *BudgetError) Error() string {
	return fmt.Sprintf("the budget of $%.4f is spent ($%.4f so far)", e.Cap, e.Spent)
}

// Spent is what the requests have cost so far.
func (b *Budget) Spent() float64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.spent
}

// Decide refuses once the budget is spent: the case stops there, and runs
// again when the run goes on with a larger budget.
func (b *Budget) Decide(ctx context.Context, req harness.Request) (harness.Result, error) {
	b.mu.Lock()
	if b.spent >= b.USD {
		e := &BudgetError{b.spent, b.USD}
		b.mu.Unlock()
		return harness.Result{}, e
	}
	b.mu.Unlock()
	res, err := b.Decider.Decide(ctx, req)
	if res.Usage != nil {
		b.mu.Lock()
		b.spent += res.Usage.Cost.Total
		b.mu.Unlock()
	}
	return res, err
}
