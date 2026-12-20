package deciders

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

	"github.com/xen0bit/dcide/internal/harness"
)

// Asker is how a person answers one request: the GUI's dialog, or a
// terminal's prompts. It returns the answers to every question, or an error
// to stop the case (ErrSkipped to fail just this request).
type Asker func(ctx context.Context, req harness.Request) (harness.Answers, error)

// ErrSkipped is a request the person chose not to answer: the run fails
// there, as when a model refuses.
var ErrSkipped = errors.New("the person skipped this request")

// Human is a person standing in for the model: to author a flow step by
// step, or to make labels a model is later scored against.
type Human struct {
	Name  string
	Ask   Asker
	Now   func() time.Time
	mu    sync.Mutex
	count int
}

// Model is human/<name>.
func (h *Human) Model() string {
	if h.Name == "" {
		return "human/you"
	}
	return h.Name
}

// Window is large: a person reads what they read.
func (h *Human) Window() int { return 1 << 20 }

// CharsPerToken is 3.
func (h *Human) CharsPerToken() float64 { return 3 }

// Decide asks the person, one request at a time.
func (h *Human) Decide(ctx context.Context, req harness.Request) (harness.Result, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.count++
	now := time.Now
	if h.Now != nil {
		now = h.Now
	}
	start := now()
	res := harness.Result{API: "human", Provider: "human", Model: h.Model(), Timestamp: start.UnixMilli(), Answers: harness.Answers{}}
	as, err := h.Ask(ctx, req)
	res.Milliseconds = float64(now().Sub(start).Microseconds()) / 1000
	if errors.Is(err, ErrSkipped) {
		res.StopReason, res.ErrorMessage = harness.StopError, err.Error()
		return res, nil
	}
	if err != nil {
		return res, err
	}
	for _, n := range req.Questions {
		a, ok := as[n.ID]
		if !ok {
			return res, fmt.Errorf("no answer to %s", n.ID)
		}
		res.Answers[n.ID] = a
	}
	res.StopReason = harness.StopOK
	res.Usage = &harness.Usage{}
	return res, nil
}

// Terminal is an Asker that prompts on w and reads answers from r: y/n or a
// probability for a bool, a label or its number for a choice, a level's
// number for a score; "s" skips the request.
func Terminal(r io.Reader, w io.Writer) Asker {
	in := bufio.NewReader(r)
	return func(ctx context.Context, req harness.Request) (harness.Answers, error) {
		state, _ := json.MarshalIndent(req.State, "", "  ")
		_, _ = fmt.Fprintf(w, "\n--- state ---\n%s\n", state)
		for _, im := range req.Images {
			_, _ = fmt.Fprintf(w, "[picture: %s, %d bytes]\n", im.Label, len(im.Data))
		}
		as := harness.Answers{}
		for _, n := range req.Questions {
			for {
				if err := ctx.Err(); err != nil {
					return nil, err
				}
				a, err := promptOne(in, w, n)
				if errors.Is(err, ErrSkipped) || errors.Is(err, io.EOF) {
					if errors.Is(err, io.EOF) {
						return nil, errors.New("the answers ran out (end of input)")
					}
					return nil, err
				}
				if err != nil {
					_, _ = fmt.Fprintf(w, "  %v\n", err)
					continue
				}
				as[n.ID] = a
				break
			}
		}
		return as, nil
	}
}

func promptOne(in *bufio.Reader, w io.Writer, n harness.Named) (harness.Answer, error) {
	q := n.Question
	_, _ = fmt.Fprintf(w, "\n[%s] %s\n", n.ID, q.Instructions)
	switch q.Type {
	case harness.TypeBool:
		_, _ = fmt.Fprintf(w, "  yes: %s\n  no:  %s\n  y/n or P(yes) > ", q.True, q.False)
	case harness.TypeChoice:
		for i, l := range q.Labels {
			_, _ = fmt.Fprintf(w, "  %d) %s  %s\n", i+1, l.Label, l.Text)
		}
		_, _ = fmt.Fprint(w, "  number or label > ")
	case harness.TypeScore:
		for i, l := range q.Levels {
			_, _ = fmt.Fprintf(w, "  %d) %s\n", i, l)
		}
		_, _ = fmt.Fprint(w, "  level > ")
	}
	line, err := in.ReadString('\n')
	if err != nil && line == "" {
		return harness.Answer{}, err
	}
	return ParseHumanAnswer(q, line)
}

// ParseHumanAnswer reads what a person typed for q.
func ParseHumanAnswer(q harness.Question, text string) (harness.Answer, error) {
	s := strings.TrimSpace(strings.ToLower(text))
	if s == "s" || s == "skip" {
		return harness.Answer{}, ErrSkipped
	}
	switch q.Type {
	case harness.TypeBool:
		switch s {
		case "y", "yes", "true", "1":
			return harness.BoolAnswer(1), nil
		case "n", "no", "false", "0":
			return harness.BoolAnswer(0), nil
		}
		p, err := strconv.ParseFloat(s, 64)
		if err != nil || p < 0 || p > 1 {
			return harness.Answer{}, errors.New("y, n, or a probability from 0 to 1")
		}
		return harness.BoolAnswer(p), nil
	case harness.TypeChoice:
		pick := -1
		if i, err := strconv.Atoi(s); err == nil && i >= 1 && i <= len(q.Labels) {
			pick = i - 1
		}
		for i, l := range q.Labels {
			if strings.EqualFold(l.Label, strings.TrimSpace(text)) {
				pick = i
			}
		}
		if pick < 0 {
			return harness.Answer{}, fmt.Errorf("a number from 1 to %d, or a label", len(q.Labels))
		}
		return ChoiceCertain(q, pick), nil
	case harness.TypeScore:
		f, err := strconv.ParseFloat(s, 64)
		if err != nil || f < 0 || f > float64(len(q.Levels)-1) {
			return harness.Answer{}, fmt.Errorf("a level from 0 to %d", len(q.Levels)-1)
		}
		return harness.ScoreAnswer(f, 1), nil
	}
	return harness.Answer{}, fmt.Errorf("a %s question", q.Type)
}

// ChoiceCertain is a person's pick of the i-th label: probability 1.
func ChoiceCertain(q harness.Question, i int) harness.Answer {
	probs := map[string]float64{}
	for j, l := range q.Labels {
		probs[l.Label] = 0
		if j == i {
			probs[l.Label] = 1
		}
	}
	return harness.ChoiceAnswer(q.Labels[i].Label, probs)
}
